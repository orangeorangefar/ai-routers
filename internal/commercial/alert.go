// 职责: 把运营告警写成 WARN 日志，并在配置了 alert_webhook_url 时异步、带 HMAC 签名和重试地推送到 Webhook。
// 关联文件:
//   internal/commercial/service.go
//   internal/commercial/service_settings.go
//   internal/commercial/billing.go
//   llm/httpclient/ssrf.go
// 注意事项:
//   同一 (kind, key) 10 分钟内只推送一次：key 要用稳定的类别（如 "settle_usage"），带上请求或用户 ID 会让去重失效、告警刷屏。
//   settings 由 Service.alertSettings 提供：读库失败时回落到最近一次读到的设置，数据库故障本身的告警仍能发出。
//   Webhook URL 常带访问令牌（钉钉、企业微信、飞书、Slack），日志和返回的错误里都不能出现完整 URL。
//   投递走出站守卫：拒绝云元数据和链路本地地址（含重定向），内网地址放行。

package commercial

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm/httpclient"
)

const (
	alertDedupWindow     = 10 * time.Minute
	alertMaxRetries      = 2
	alertSignatureHeader = "X-Airouters-Signature" // hex(HMAC-SHA256(body, alert_webhook_secret))
)

// Alerter delivers operational alerts; safe for concurrent use.
type Alerter struct {
	settings   func(context.Context) (*RuntimeSettings, error)
	client     *http.Client
	retryDelay time.Duration

	mu       sync.Mutex
	lastSent map[string]time.Time
}

func NewAlerter(settings func(context.Context) (*RuntimeSettings, error)) *Alerter {
	return &Alerter{
		settings:   settings,
		client:     &http.Client{Timeout: 5 * time.Second, Transport: httpclient.NewHttpClient(httpclient.WithOutboundGuard(true)).GetNativeClient().Transport},
		retryDelay: time.Second,
		lastSent:   map[string]time.Time{},
	}
}

// Notify always logs the alert at WARN. At most once per (kind, key) every 10 minutes it also POSTs
// {"kind","key","payload","at"} to alert_webhook_url in the background, when one is configured.
func (a *Alerter) Notify(ctx context.Context, kind, key string, payload map[string]any) {
	log.Warn(ctx, "commercial alert", log.String("kind", kind), log.String("key", key), log.Any("payload", payload))

	at := time.Now().UTC()
	// Dedup before any I/O, so an outage that fails every request spawns one delivery per window.
	if !a.claim(kind+"\x00"+key, at) {
		return
	}
	body, err := json.Marshal(map[string]any{"kind": kind, "key": key, "payload": payload, "at": at})
	if err != nil {
		log.Error(ctx, "commercial alert payload is not JSON serializable", log.String("kind", kind), log.Cause(err))
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error(ctx, "commercial alert delivery panicked", log.Any("panic", r))
			}
		}()
		endpoint, secret := a.webhook(ctx)
		if endpoint == "" {
			return
		}
		if err := a.post(ctx, endpoint, secret, body); err != nil {
			log.Error(ctx, "commercial alert webhook delivery failed", log.String("kind", kind), log.String("key", key), log.Cause(err))
		}
	}()
}

func (a *Alerter) webhook(ctx context.Context) (string, string) {
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rs, err := a.settings(sctx)
	if err != nil || rs == nil {
		return "", ""
	}
	return strings.TrimSpace(rs.AlertWebhookURL), rs.AlertWebhookSecret
}

// claim records a send of key at now, or reports false if key was sent within the dedup window.
// ponytail: in-process dedup, so each replica sends its own copy per window; use Redis SET NX EX if that matters.
func (a *Alerter) claim(key string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if last, ok := a.lastSent[key]; ok && now.Sub(last) < alertDedupWindow {
		return false
	}
	if len(a.lastSent) >= 1024 {
		for k, t := range a.lastSent {
			if now.Sub(t) >= alertDedupWindow {
				delete(a.lastSent, k)
			}
		}
	}
	a.lastSent[key] = now
	return true
}

// post delivers body, retrying failures twice. The error it returns leaves out the URL, which may carry
// an access token: *url.Error would repeat it in full.
func (a *Alerter) post(ctx context.Context, endpoint, secret string, body []byte) error {
	var signature string
	if secret != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		signature = hex.EncodeToString(mac.Sum(nil))
	}

	var lastErr error
	for attempt := range alertMaxRetries + 1 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * a.retryDelay)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			lastErr = err
			break
		}
		req.Header.Set("Content-Type", "application/json")
		if signature != "" {
			req.Header.Set(alertSignatureHeader, signature)
		}
		resp, err := a.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			err = fmt.Errorf("webhook responded %s", resp.Status)
		}
		lastErr = err
	}
	if uerr, ok := errors.AsType[*url.Error](lastErr); ok {
		return uerr.Err
	}
	return lastErr
}
