// 职责: 验证 Phase 5A 安全加固：同秒会话吊销与 singleflight、内存限流器跨窗口不误淘汰、活跃 WebSocket 停用断开与属主缓存失效、审计日志时间范围筛选、MFA 限流失败关闭 503、登录 Turnstile 钩子、存量设置加密回填与上游错误 URL 脱敏。
// 关联文件:
//   internal/commercial/sessions.go
//   internal/commercial/ratelimit.go
//   internal/commercial/billing.go
//   internal/commercial/handlers_audit.go
//   internal/server/gql/costmask/costmask.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package commercial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/gql/costmask"
)

type failingRateLimiter struct{}

func (failingRateLimiter) Allow(context.Context, string, int, time.Duration) (bool, time.Duration, error) {
	return false, 0, errors.New("redis down")
}

func TestRevokeSessions_InvalidatesPriorSecondAndKeepsFreshSignIn(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")

	nowSec := time.Now().Truncate(time.Second)
	priorSec := nowSec.Add(-time.Second)
	require.NoError(t, svc.ValidateSession(ctx, 42, priorSec))
	require.NoError(t, svc.revokeSessions(ctx, 42, time.Time{}))
	afterSec := time.Now().Truncate(time.Second)
	require.ErrorIs(t, svc.ValidateSession(ctx, 42, priorSec), ErrSessionRevoked)
	require.NoError(t, svc.ValidateSession(ctx, 42, afterSec))
}

func TestMemoryRateLimiter_DoesNotEvictLongerWindow(t *testing.T) {
	ctx := t.Context()
	rl := NewMemoryRateLimiter()
	for range 2 {
		ok, _, err := rl.Allow(ctx, "reg:1.2.3.4", 2, time.Hour)
		require.NoError(t, err)
		require.True(t, ok)
	}
	// Backdate the registration entries by 2 minutes (still well within 1h).
	rl.mu.Lock()
	b := rl.buckets["reg:1.2.3.4"]
	for i := range b.ts {
		b.ts[i] = b.ts[i].Add(-2 * time.Minute)
	}
	b.expiresAt = b.ts[len(b.ts)-1].Add(time.Hour)
	rl.buckets["reg:1.2.3.4"] = b
	rl.mu.Unlock()

	// Exceed 1024 keys with 1-minute RPM buckets to trigger pruning.
	for i := range 1050 {
		_, _, err := rl.Allow(ctx, "rpm:"+strconv.Itoa(i), 10, time.Minute)
		require.NoError(t, err)
	}
	// The 1-hour bucket must remain intact and still block the 3rd attempt.
	ok, _, err := rl.Allow(ctx, "reg:1.2.3.4", 2, time.Hour)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestHandleUserDeactivated_CancelsWSAndDropsOwnerCache(t *testing.T) {
	svc := NewService(DefaultConfig(), nil, nil, nil, nil, nil, nil, "")
	wsCtx, cancel := context.WithCancel(t.Context())
	svc.registerActiveWS(7, "req-ws-1", cancel)
	svc.ownerCacheMu.Lock()
	payer := keyPayer{userID: 7, active: true}
	svc.ownerCache[99] = cachedOwner{keyPayer: payer, expiresAt: time.Now().Add(time.Minute)}
	svc.ownerCacheMu.Unlock()

	svc.HandleUserDeactivated(t.Context(), 7)
	require.ErrorIs(t, wsCtx.Err(), context.Canceled)
	svc.ownerCacheMu.RLock()
	_, exists := svc.ownerCache[99]
	svc.ownerCacheMu.RUnlock()
	require.False(t, exists)
}

func TestAuditLogs_TimeRangeFilter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := t.Context()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")

	d1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	require.NoError(t, store.InsertAuditLog(ctx, &AuditLog{ActorUserID: 1, Action: "a", TargetType: "t", TargetID: "1", Detail: json.RawMessage(`{}`), CreatedAt: d1}))
	require.NoError(t, store.InsertAuditLog(ctx, &AuditLog{ActorUserID: 1, Action: "a", TargetType: "t", TargetID: "2", Detail: json.RawMessage(`{}`), CreatedAt: d2}))

	h := NewHandlers(svc)
	r := gin.New()
	u := r.Group("/u")
	m := r.Group("/m")
	h.registerAuditRoutes(u, m)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/m/audit-logs?from=2026-12-04&to=2026-12-06", nil))
	require.Equal(t, http.StatusOK, w.Code)
	var out struct {
		Total int64      `json:"total"`
		Items []AuditLog `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.EqualValues(t, 1, out.Total)
	require.Equal(t, "2", out.Items[0].TargetID)

	wBad := httptest.NewRecorder()
	r.ServeHTTP(wBad, httptest.NewRequest(http.MethodGet, "/m/audit-logs?from=2026-12-10&to=2026-12-01", nil))
	require.Equal(t, http.StatusBadRequest, wBad.Code)
}

func TestMFALimiterFailsClosedAndBackfillSecrets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := t.Context()
	store := newTestStore(t)

	// Save a plaintext secret without a key first.
	plainSvc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	rs, err := plainSvc.GetSettings(ctx)
	require.NoError(t, err)
	rs.AlertWebhookSecret = "super-secret"
	require.NoError(t, plainSvc.saveSettings(ctx, rs))

	// Re-open with SecretKey and run backfill.
	cfg := DefaultConfig()
	cfg.SecretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	encSvc := NewService(cfg, store, nil, nil, nil, nil, nil, "")
	require.NoError(t, encSvc.backfillSettingsSecrets(ctx))

	raw, err := store.LoadRuntimeSettings(ctx)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(raw.AlertWebhookSecret, secretBoxPrefix))

	// Captcha hook returns nil when commercial disabled, and requires token when keys configured.
	offCfg := DefaultConfig()
	offCfg.Enabled = false
	require.Nil(t, provideSignInCaptcha(NewService(offCfg, store, nil, nil, nil, nil, nil, "")))

	raw.TurnstileSiteKey = "site"
	raw.TurnstileSecretKey = "secret"
	require.NoError(t, encSvc.decryptSecrets(raw))
	require.NoError(t, encSvc.saveSettings(ctx, raw))
	encSvc.settingsMu.Lock()
	encSvc.cachedSettings = nil
	encSvc.settingsMu.Unlock()
	check := provideSignInCaptcha(encSvc)
	require.ErrorIs(t, check(ctx, "1.2.3.4", ""), biz.ErrCaptchaFailed)

	// MFA rate limiter failure must fail closed with 503.
	encSvc.SetRateLimiter(failingRateLimiter{})
	h := NewHandlers(encSvc)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/mfa/start", strings.NewReader(`{"password":"x"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request = c.Request.WithContext(contexts.WithUser(ctx, &ent.User{ID: 1}))
	var body map[string]any
	_, ok := h.mfaRequest(c, &body)
	require.False(t, ok)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestCostmaskSanitizeErrorMessage(t *testing.T) {
	got := costmask.SanitizeErrorMessage(`Post "https://relay.internal:8443/v1/chat?key=sk-secret": dial tcp 10.0.0.5:8443: connect: connection refused`)
	require.NotContains(t, got, "relay.internal")
	require.NotContains(t, got, "sk-secret")
	require.NotContains(t, got, "10.0.0.5")
	require.Contains(t, got, "[redacted-url]")
	require.Contains(t, got, "dial tcp [redacted-host]")

	for _, raw := range []string{
		"dial tcp [2001:db8::1]:443: i/o timeout",
		"dial tcp [::1]:8080: connection refused",
		"read tcp 10.0.1.5:43210->10.0.2.8:8080: connection reset",
		"lookup relay.internal on 10.0.0.2:53: no such host",
		"proxyconnect: socks5://user:pass@10.0.0.5:1080 failed",
	} {
		clean := costmask.SanitizeErrorMessage(raw)
		for _, secret := range []string{"2001:db8::1", "::1", "10.0.1.5", "10.0.2.8", "relay.internal", "10.0.0.2", "user:pass", "10.0.0.5"} {
			require.NotContains(t, clean, secret, "raw=%q clean=%q", raw, clean)
		}
	}
}

func TestMemoryRateLimiterFailsClosedAtCapacity(t *testing.T) {
	rl := NewMemoryRateLimiter()
	future := time.Now().Add(time.Hour)
	for i := range maxMemoryRateBuckets {
		rl.buckets[fmt.Sprintf("k-%d", i)] = memRateBucket{ts: []time.Time{time.Now()}, expiresAt: future}
	}
	ok, _, err := rl.Allow(t.Context(), "brand-new", 5, time.Minute)
	require.False(t, ok)
	require.ErrorIs(t, err, ErrRateLimiterUnavailable)
}
