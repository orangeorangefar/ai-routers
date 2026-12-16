// 职责: 用 Cloudflare Turnstile 校验注册、发送邮箱验证码和找回密码请求里的人机验证 token。
// 关联文件:
//   internal/commercial/service_accounts.go
//   internal/commercial/service_register.go
//   internal/commercial/models.go
// 注意事项:
//   site key 与 secret key 都填写才启用。校验服务不可达或 secret 无效时拒绝请求（fail closed）并告警，不算用户的错。
//   以后换极验、腾讯验证码，只需在 verifyCaptcha 里按设置分支，调用方不变。

package commercial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/server/biz"
)

var (
	ErrCaptchaFailed      = errors.New("captcha verification failed, please try again")
	ErrCaptchaUnavailable = errors.New("captcha verification is unavailable, please try again later")
)

// turnstileVerifyURL is a variable so tests can point it at a local server.
var turnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

var captchaHTTPClient = &http.Client{Timeout: 10 * time.Second}

func captchaEnabled(rs *RuntimeSettings) bool {
	return rs.TurnstileSiteKey != "" && rs.TurnstileSecretKey != ""
}

func normalizeCaptchaSettings(rs *RuntimeSettings) error {
	rs.TurnstileSiteKey = strings.TrimSpace(rs.TurnstileSiteKey)
	rs.TurnstileSecretKey = strings.TrimSpace(rs.TurnstileSecretKey)
	if (rs.TurnstileSiteKey == "") != (rs.TurnstileSecretKey == "") {
		return errors.New("turnstile_site_key and turnstile_secret_key must be set or cleared together")
	}
	return nil
}

// verifyCaptcha checks token when a captcha is configured and passes otherwise.
func (s *Service) verifyCaptcha(ctx context.Context, rs *RuntimeSettings, token string) error {
	if !captchaEnabled(rs) {
		return nil
	}
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 2048 {
		return ErrCaptchaFailed
	}
	unavailable := func(err error) error {
		s.Alerter().Notify(ctx, "captcha_unavailable", "turnstile", map[string]any{"error": err.Error()})
		return fmt.Errorf("%w: %w", ErrCaptchaUnavailable, err)
	}

	form := url.Values{"secret": {rs.TurnstileSecretKey}, "response": {token}}
	if ip := clientIPFromContext(ctx); ip != "" {
		form.Set("remoteip", ip)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, turnstileVerifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := captchaHTTPClient.Do(req)
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()

	var out struct {
		Success    bool     `json:"success"`
		ErrorCodes []string `json:"error-codes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return unavailable(fmt.Errorf("turnstile answered %s: %w", resp.Status, err))
	}
	if out.Success {
		return nil
	}
	// A wrong secret or a Cloudflare fault fails every visitor; only token errors are the visitor's.
	if slices.ContainsFunc(out.ErrorCodes, func(code string) bool {
		return strings.HasSuffix(code, "-secret") || code == "internal-error"
	}) {
		return unavailable(fmt.Errorf("turnstile error codes %v", out.ErrorCodes))
	}
	return ErrCaptchaFailed
}

// provideSignInCaptcha wires Turnstile verification into POST /admin/auth/signin when commercial mode is enabled.
func provideSignInCaptcha(svc *Service) biz.SignInCaptcha {
	if svc == nil || !svc.cfg.Enabled {
		return nil
	}
	return func(ctx context.Context, clientIP, token string) error {
		rs, err := svc.GetSettings(ctx)
		if err != nil {
			return fmt.Errorf("%w: %w", biz.ErrCaptchaUnavailable, err)
		}
		if err := svc.verifyCaptcha(withClientIP(ctx, clientIP), rs, token); err != nil {
			if errors.Is(err, ErrCaptchaFailed) {
				return biz.ErrCaptchaFailed
			}
			return fmt.Errorf("%w: %w", biz.ErrCaptchaUnavailable, err)
		}
		return nil
	}
}
