// 职责: 测试 Turnstile 校验（通过、失败、服务不可用）、设置项与公开 auth-config，以及注册、发码、找回密码三处都要求 token。
// 关联文件:
//   internal/commercial/captcha.go
//   internal/commercial/service_accounts.go
//   internal/commercial/handlers_accounts.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	testTurnstileSecret = "turnstile-test-secret"
	goodCaptcha         = "good-token"
)

// fakeTurnstile answers siteverify: goodCaptcha passes, other tokens fail, a different secret is a
// config error. It records the remoteip of the last call.
func fakeTurnstile(t *testing.T) (calls *atomic.Int32, lastIP *atomic.Value) {
	t.Helper()
	calls, lastIP = &atomic.Int32{}, &atomic.Value{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.NoError(t, r.ParseForm())
		lastIP.Store(r.PostForm.Get("remoteip"))
		switch {
		case r.PostForm.Get("secret") != testTurnstileSecret:
			_, _ = w.Write([]byte(`{"success":false,"error-codes":["invalid-input-secret"]}`))
		case r.PostForm.Get("response") == goodCaptcha:
			_, _ = w.Write([]byte(`{"success":true,"error-codes":[]}`))
		default:
			_, _ = w.Write([]byte(`{"success":false,"error-codes":["invalid-input-response"]}`))
		}
	}))
	t.Cleanup(srv.Close)
	old := turnstileVerifyURL
	turnstileVerifyURL = srv.URL
	t.Cleanup(func() { turnstileVerifyURL = old })
	return calls, lastIP
}

func enableTurnstile(rs *RuntimeSettings) {
	rs.TurnstileSiteKey, rs.TurnstileSecretKey = "site-key-1", testTurnstileSecret
}

func TestVerifyCaptcha(t *testing.T) {
	calls, lastIP := fakeTurnstile(t)
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	ctx := withClientIP(context.Background(), "203.0.113.9")

	off := &RuntimeSettings{}
	require.NoError(t, svc.verifyCaptcha(ctx, off, ""), "no keys, no check")
	require.Zero(t, calls.Load())

	on := &RuntimeSettings{}
	enableTurnstile(on)
	require.ErrorIs(t, svc.verifyCaptcha(ctx, on, " "), ErrCaptchaFailed)
	require.ErrorIs(t, svc.verifyCaptcha(ctx, on, "forged"), ErrCaptchaFailed)
	require.NoError(t, svc.verifyCaptcha(ctx, on, goodCaptcha))
	require.Equal(t, "203.0.113.9", lastIP.Load())

	on.TurnstileSecretKey = "rotated-elsewhere"
	require.ErrorIs(t, svc.verifyCaptcha(ctx, on, goodCaptcha), ErrCaptchaUnavailable, "a bad secret is not the visitor's fault")

	turnstileVerifyURL = "http://127.0.0.1:1/siteverify"
	enableTurnstile(on)
	require.ErrorIs(t, svc.verifyCaptcha(ctx, on, goodCaptcha), ErrCaptchaUnavailable, "fail closed when Cloudflare is unreachable")
}

func TestTurnstileSettingsAndAuthConfig(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	ctx := context.Background()
	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group(""))
	authConfig := func() map[string]any {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/commercial/public/auth-config", nil))
		require.Equal(t, http.StatusOK, w.Code)
		require.NotContains(t, w.Body.String(), testTurnstileSecret)
		var out map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}
	require.Equal(t, map[string]any{
		"commercial_enabled": true, "registration_mode": "open", "email_verification_required": false,
		"password_reset_enabled": false, "turnstile_enabled": false, "turnstile_site_key": "",
	}, authConfig())

	_, err := svc.UpdateSettings(ctx, RuntimeSettings{TurnstileSiteKey: "site-key-1"})
	require.ErrorIs(t, err, ErrInvalidInput, "keys go together")

	saveSettings(t, svc, enableTurnstile)
	masked, err := svc.GetMaskedSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, secretMaskPlaceholder, masked.TurnstileSecretKey)
	_, err = svc.UpdateSettings(ctx, *masked)
	require.NoError(t, err)
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, testTurnstileSecret, rs.TurnstileSecretKey, "the masked value keeps the stored secret")

	cfg := authConfig()
	require.Equal(t, true, cfg["turnstile_enabled"])
	require.Equal(t, "site-key-1", cfg["turnstile_site_key"])

	disabledCfg := DefaultConfig()
	disabledCfg.Enabled = false
	disabled, err := NewService(disabledCfg, svc.store, nil, nil, nil, nil, nil, "").GetAuthConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, &AuthConfig{RegistrationMode: "closed"}, disabled)

	// The route stays mounted with commercial mode off, so the web app reads the mode from the body, not the status.
	off := gin.New()
	NewHandlers(NewService(disabledCfg, svc.store, nil, nil, nil, nil, nil, "")).RegisterPublicRoutes(off.Group(""))
	w := httptest.NewRecorder()
	off.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/commercial/public/auth-config", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"commercial_enabled": false, "registration_mode": "closed", "email_verification_required": false,
		"password_reset_enabled": false, "turnstile_enabled": false, "turnstile_site_key": ""}`, w.Body.String())
}

func TestTurnstileGuardsRegisterEmailCodeAndReset(t *testing.T) {
	gin.SetMode(gin.TestMode)
	calls, _ := fakeTurnstile(t)
	smtpSrv := startFakeSMTP(t, false)
	svc, _ := newAccountsService(t, DefaultConfig())
	saveSettings(t, svc, enableSMTP(smtpSrv))
	saveSettings(t, svc, enableTurnstile)
	limiter := &recordingLimiter{}
	svc.SetRateLimiter(limiter)
	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group(""))
	post := func(path, body string) (int, string) {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		code, _ := resp["code"].(string)
		return w.Code, code
	}

	status, code := post("/commercial/auth/register", `{"email":"a@example.com","password":"password-1","firstName":"A"}`)
	require.Equal(t, []any{http.StatusBadRequest, "captcha_failed"}, []any{status, code})
	status, _ = post("/commercial/auth/register", `{"email":"a@example.com","password":"password-1","firstName":"A","turnstileToken":"good-token"}`)
	require.Equal(t, http.StatusCreated, status)

	limiter.budgets = nil
	status, code = post("/commercial/public/email-code", `{"email":"a@example.com","purpose":"reset_password","turnstile_token":"forged"}`)
	require.Equal(t, []any{http.StatusBadRequest, "captcha_failed"}, []any{status, code})
	require.Empty(t, limiter.budgets, "a failed captcha spends no rate-limit budget")
	status, _ = post("/commercial/public/email-code", `{"email":"a@example.com","purpose":"reset_password","turnstile_token":"good-token"}`)
	require.Equal(t, http.StatusOK, status)
	resetCode := codeFrom(t, smtpSrv.next(t))

	status, code = post("/commercial/auth/reset-password", `{"email":"a@example.com","code":"`+resetCode+`","new_password":"password-2"}`)
	require.Equal(t, []any{http.StatusBadRequest, "captcha_failed"}, []any{status, code})
	status, _ = post("/commercial/auth/reset-password", `{"email":"a@example.com","code":"`+resetCode+`","new_password":"password-2","turnstile_token":"good-token"}`)
	require.Equal(t, http.StatusOK, status, "a failed captcha does not spend the code")
	require.EqualValues(t, 4, calls.Load(), "empty tokens never reach Cloudflare")
}
