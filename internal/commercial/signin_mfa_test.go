// 职责: 用真实的 POST /admin/auth/signin 处理器测试两步验证接入登录的每个分支：未开通照常登录、缺码 mfa_required、错码 mfa_invalid 并计入失败次数、验证码防重放、恢复码一次性、校验出错 500，以及商业关闭时与上游一致。
// 关联文件:
//   internal/commercial/service_mfa.go
//   internal/server/api/auth.go
//   internal/server/biz/signin_limiter.go

package commercial

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/server/api"
	"github.com/looplj/axonhub/internal/server/biz"
)

type signInFixture struct {
	svc    *Service
	client *ent.Client
	auth   *biz.AuthService
	now    time.Time
}

func newSignInFixture(t *testing.T) *signInFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	client := enttest.NewEntClient(t, "sqlite3", "file:signin-mfa-"+name+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	system := biz.NewSystemService(biz.SystemServiceParams{Ent: client})
	require.NoError(t, client.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("signin-mfa-secret").Exec(ctx))
	oidc, err := biz.NewOIDCService(biz.OIDCServiceParams{DB: client})
	require.NoError(t, err)
	f := &signInFixture{client: client, now: time.Unix(1_800_000_000, 0)}
	f.auth = biz.NewAuthService(biz.AuthServiceParams{Ent: client, OIDCService: oidc, SystemService: system})
	f.svc = NewService(DefaultConfig(), newTestStore(t), NewMemoryReservationStore(), client, f.auth, nil, nil, "")
	clock := mfaNow
	mfaNow = func() time.Time { return f.now }
	t.Cleanup(func() { mfaNow = clock })
	return f
}

func (f *signInFixture) addUser(t *testing.T, email string) *ent.User {
	t.Helper()
	hash, err := biz.HashPassword(mfaTestPassword)
	require.NoError(t, err)
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), f.client))
	return f.client.User.Create().SetEmail(email).SetPassword(hash).SetStatus(user.StatusActivated).SaveX(ctx)
}

// enroll turns MFA on for u and returns its secret and recovery codes.
func (f *signInFixture) enroll(t *testing.T, u *ent.User) (string, []string) {
	t.Helper()
	setup, err := f.svc.BeginMFASetup(context.Background(), u, mfaTestPassword)
	require.NoError(t, err)
	codes, err := f.svc.EnableMFA(context.Background(), u.ID, f.code(t, setup.Secret))
	require.NoError(t, err)
	f.now = f.now.Add(totpPeriod * time.Second) // the enabling code is spent
	return setup.Secret, codes
}

func (f *signInFixture) code(t *testing.T, secret string) string {
	t.Helper()
	key, err := totpEncoding.DecodeString(secret)
	require.NoError(t, err)
	return hotp(key, uint64(f.now.Unix()/totpPeriod), totpDigits)
}

// router serves sign-in with the second factor the commercial module would provide for svc.
func (f *signInFixture) router(t *testing.T, svc *Service) *gin.Engine {
	t.Helper()
	limiter, err := biz.NewSignInLimiter(biz.SignInLimiterParams{})
	require.NoError(t, err)
	h := api.NewAuthHandlers(api.AuthHandlersParams{AuthService: f.auth, SignInLimiter: limiter, SecondFactor: provideSignInSecondFactor(svc)})
	r := gin.New()
	r.POST("/admin/auth/signin", h.SignIn)
	return r
}

func signIn(t *testing.T, r *gin.Engine, ip string, body map[string]string) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/admin/auth/signin", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":40000"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestSignInWithTwoFactor(t *testing.T) {
	f := newSignInFixture(t)
	plain := f.addUser(t, "plain@example.com")
	mfaUser := f.addUser(t, "mfa@example.com")
	secret, recovery := f.enroll(t, mfaUser)
	r := f.router(t, f.svc)
	pw := func(email string, extra ...string) map[string]string {
		body := map[string]string{"email": email, "password": mfaTestPassword}
		for i := 0; i+1 < len(extra); i += 2 {
			body[extra[i]] = extra[i+1]
		}
		return body
	}

	t.Run("accounts without MFA sign in with the password alone", func(t *testing.T) {
		status, body := signIn(t, r, "192.0.2.1", pw(plain.Email))
		require.Equal(t, http.StatusOK, status, body)
		require.NotEmpty(t, gjson.Get(body, "token").String())
		status, body = signIn(t, r, "192.0.2.1", pw(plain.Email, "totp_code", "000000"))
		require.Equal(t, http.StatusOK, status, "a stray code is ignored: %s", body)
	})

	t.Run("password alone asks for the code without a token", func(t *testing.T) {
		status, body := signIn(t, r, "192.0.2.2", pw(mfaUser.Email))
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.JSONEq(t, `{"error":{"type":"Unauthorized","code":"mfa_required","message":"Two-factor authentication code required"}}`, body)
	})

	t.Run("a wrong password never reaches the second factor", func(t *testing.T) {
		status, body := signIn(t, r, "192.0.2.3", map[string]string{"email": mfaUser.Email, "password": "wrong", "totp_code": f.code(t, secret)})
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.JSONEq(t, `{"error":{"type":"Unauthorized","message":"Invalid email or password"}}`, body)
	})

	t.Run("a valid code signs in once", func(t *testing.T) {
		code := f.code(t, secret)
		status, body := signIn(t, r, "192.0.2.4", pw(mfaUser.Email, "totp_code", code))
		require.Equal(t, http.StatusOK, status, body)
		require.NotEmpty(t, gjson.Get(body, "token").String())
		require.Equal(t, mfaUser.Email, gjson.Get(body, "user.email").String())

		status, body = signIn(t, r, "192.0.2.4", pw(mfaUser.Email, "totp_code", code))
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.Equal(t, "mfa_invalid", gjson.Get(body, "error.code").String(), "a replayed code is refused")
	})

	t.Run("a recovery code signs in once", func(t *testing.T) {
		status, body := signIn(t, r, "192.0.2.5", pw(mfaUser.Email, "recovery_code", strings.ToUpper(recovery[2])))
		require.Equal(t, http.StatusOK, status, body)
		status, body = signIn(t, r, "192.0.2.5", pw(mfaUser.Email, "recovery_code", recovery[2]))
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.Equal(t, "mfa_invalid", gjson.Get(body, "error.code").String())

		st, err := f.svc.MFAStatus(context.Background(), mfaUser.ID)
		require.NoError(t, err)
		require.Equal(t, recoveryCodeCount-1, st.RecoveryCodesRemaining)
	})
}

func TestSignInTwoFactorFailuresCountTowardTheLockout(t *testing.T) {
	f := newSignInFixture(t)

	t.Run("wrong codes lock the email like wrong passwords", func(t *testing.T) {
		u := f.addUser(t, "guess@example.com")
		secret, _ := f.enroll(t, u)
		r := f.router(t, f.svc)
		for i := range 5 {
			status, body := signIn(t, r, fmt.Sprintf("198.51.100.%d", i+1), map[string]string{"email": u.Email, "password": mfaTestPassword, "totp_code": "000000"})
			require.Equal(t, http.StatusUnauthorized, status, body)
			require.Equal(t, "mfa_invalid", gjson.Get(body, "error.code").String())
		}
		status, body := signIn(t, r, "198.51.100.9", map[string]string{"email": u.Email, "password": mfaTestPassword, "totp_code": f.code(t, secret)})
		require.Equal(t, http.StatusTooManyRequests, status, body)
		require.NotEmpty(t, body)
	})

	t.Run("asking for the code neither counts nor clears earlier failures", func(t *testing.T) {
		u := f.addUser(t, "steps@example.com")
		f.enroll(t, u)
		r := f.router(t, f.svc)
		for range 4 {
			status, _ := signIn(t, r, "203.0.113.1", map[string]string{"email": u.Email, "password": "wrong"})
			require.Equal(t, http.StatusUnauthorized, status)
		}
		for range 10 {
			status, body := signIn(t, r, "203.0.113.1", map[string]string{"email": u.Email, "password": mfaTestPassword})
			require.Equal(t, http.StatusUnauthorized, status, body)
			require.Equal(t, "mfa_required", gjson.Get(body, "error.code").String())
		}
		status, _ := signIn(t, r, "203.0.113.1", map[string]string{"email": u.Email, "password": "wrong"})
		require.Equal(t, http.StatusUnauthorized, status, "the fifth failure")
		status, body := signIn(t, r, "203.0.113.1", map[string]string{"email": u.Email, "password": mfaTestPassword})
		require.Equal(t, http.StatusTooManyRequests, status, body)
	})
}

func TestSignInFailsClosedWhenTwoFactorStateIsUnreadable(t *testing.T) {
	f := newSignInFixture(t)
	u := f.addUser(t, "closed@example.com")
	f.enroll(t, u)
	r := f.router(t, f.svc)
	require.NoError(t, f.svc.Store().db.Close())

	status, body := signIn(t, r, "192.0.2.7", map[string]string{"email": u.Email, "password": mfaTestPassword})
	require.Equal(t, http.StatusInternalServerError, status, body)
	require.Empty(t, gjson.Get(body, "token").String())
}

func TestSignInIgnoresTwoFactorWithTheCommercialModuleOff(t *testing.T) {
	f := newSignInFixture(t)
	u := f.addUser(t, "off@example.com")
	f.enroll(t, u)

	cfg := DefaultConfig()
	cfg.Enabled = false
	off := NewService(cfg, f.svc.Store(), NewMemoryReservationStore(), f.client, f.auth, nil, nil, "")
	require.Nil(t, provideSignInSecondFactor(off), "no hook is provided, so api.AuthHandlers keeps the upstream flow")
	r := f.router(t, off)

	status, body := signIn(t, r, "192.0.2.8", map[string]string{"email": u.Email, "password": mfaTestPassword})
	require.Equal(t, http.StatusOK, status, body)
	require.NotEmpty(t, gjson.Get(body, "token").String())
}

func TestModuleHandsTheSecondFactorToSignIn(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		cfg := DefaultConfig()
		cfg.Enabled = enabled
		var h *api.AuthHandlers
		app := fx.New(fx.NopLogger, Module, moduleInvokeDeps(),
			fx.Replace(NewService(cfg, nil, nil, nil, nil, nil, nil, "")),
			fx.Supply(&biz.AuthService{}, &biz.SignInLimiter{}),
			fx.Provide(api.NewAuthHandlers),
			fx.Populate(&h),
		)
		require.NoError(t, app.Err())
		require.Equalf(t, enabled, h.SecondFactor != nil, "enabled=%v: commercial off must leave sign-in password-only", enabled)
	}
}
