// 职责: 通过 /admin/commercial/mfa 接口测试两步验证的完整流程：凭密码开通、验证码启用、重放拒绝、恢复码一次性、停用、尝试次数上限、Owner 重置和审计。
// 关联文件:
//   internal/commercial/handlers_mfa.go
//   internal/commercial/service_mfa.go
//   internal/commercial/store_mfa.go

package commercial

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/server/biz"
)

const mfaTestPassword = "correct-horse-battery"

type mfaFixture struct {
	svc    *Service
	router *gin.Engine
	client *ent.Client
	user   *ent.User
	sso    *ent.User
	owner  *ent.User
	now    time.Time
}

// newMFAFixture serves the commercial routes as the user carried in the request's X-Test-User header.
func newMFAFixture(t *testing.T, cfg Config) *mfaFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	client := enttest.NewEntClient(t, "sqlite3", "file:mfa-"+name+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	hash, err := biz.HashPassword(mfaTestPassword)
	require.NoError(t, err)
	f := &mfaFixture{client: client, now: time.Unix(1_800_000_000, 0)}
	f.user = client.User.Create().SetEmail("mfa@example.com").SetPassword(hash).SetStatus(user.StatusActivated).SaveX(ctx)
	f.sso = client.User.Create().SetEmail("sso@example.com").SetPassword(biz.OIDC_ONLY_PLACEHOLDER).SetStatus(user.StatusActivated).SaveX(ctx)
	f.owner = client.User.Create().SetEmail("owner@example.com").SetPassword(hash).SetIsOwner(true).SetStatus(user.StatusActivated).SaveX(ctx)

	oidc, err := biz.NewOIDCService(biz.OIDCServiceParams{DB: client})
	require.NoError(t, err)
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: client, OIDCService: oidc, SystemService: biz.NewSystemService(biz.SystemServiceParams{Ent: client})})
	f.svc = NewService(cfg, newTestStore(t), NewMemoryReservationStore(), client, auth, nil, nil, "")

	clock := mfaNow
	mfaNow = func() time.Time { return f.now }
	t.Cleanup(func() { mfaNow = clock })

	users := map[string]*ent.User{"user": f.user, "sso": f.sso, "owner": f.owner}
	f.router = gin.New()
	admin := f.router.Group("/admin", func(c *gin.Context) {
		reqCtx := ent.NewContext(c.Request.Context(), client)
		if u := users[c.GetHeader("X-Test-User")]; u != nil {
			reqCtx = contexts.WithUser(reqCtx, u)
		}
		c.Request = c.Request.WithContext(reqCtx)
		c.Next()
	})
	NewHandlers(f.svc).RegisterAdminRoutes(admin)
	return f
}

func (f *mfaFixture) do(t *testing.T, as, method, path string, body any) (int, string) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", as)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// code returns the TOTP code the authenticator app would show offset steps from the fixture clock.
func (f *mfaFixture) code(t *testing.T, secret string, offset int64) string {
	t.Helper()
	key, err := totpEncoding.DecodeString(secret)
	require.NoError(t, err)
	return hotp(key, uint64(f.now.Unix()/totpPeriod+offset), totpDigits)
}

func (f *mfaFixture) advance() { f.now = f.now.Add(totpPeriod * time.Second) }

// enable runs setup and enable for the test user and returns the secret and recovery codes.
func (f *mfaFixture) enable(t *testing.T) (string, []string) {
	t.Helper()
	status, body := f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/setup", map[string]string{"password": mfaTestPassword})
	require.Equal(t, http.StatusOK, status, body)
	secret := gjson.Get(body, "secret").String()
	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/enable", map[string]string{"totp_code": f.code(t, secret, 0)})
	require.Equal(t, http.StatusOK, status, body)
	var codes []string
	for _, c := range gjson.Get(body, "recovery_codes").Array() {
		codes = append(codes, c.String())
	}
	require.Len(t, codes, recoveryCodeCount)
	return secret, codes
}

func (f *mfaFixture) auditActions(t *testing.T) []string {
	t.Helper()
	logs, _, err := f.svc.Store().ListAuditLogs(context.Background(), "", 50, 0)
	require.NoError(t, err)
	var actions []string
	for _, entry := range slices.Backward(logs) {
		actions = append(actions, entry.Action+" "+string(entry.Detail))
	}
	return actions
}

func TestMFAEnrollmentLifecycle(t *testing.T) {
	f := newMFAFixture(t, DefaultConfig())
	status, body := f.do(t, "user", http.MethodGet, "/admin/commercial/mfa", nil)
	require.Equal(t, http.StatusOK, status, body)
	require.JSONEq(t, `{"enabled":false,"pending":false,"enabled_at":null,"recovery_codes_remaining":0}`, body)

	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/setup", map[string]string{"password": "wrong"})
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_password", gjson.Get(body, "code").String())

	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/setup", map[string]string{"password": mfaTestPassword})
	require.Equal(t, http.StatusOK, status, body)
	secret := gjson.Get(body, "secret").String()
	require.Len(t, secret, 32)
	require.Equal(t, "otpauth://totp/AI%20Routers:mfa@example.com?algorithm=SHA1&digits=6&issuer=AI%20Routers&period=30&secret="+secret,
		gjson.Get(body, "otpauth_uri").String(), "the issuer is the brand name")

	m, err := f.svc.Store().GetUserMFA(context.Background(), f.user.ID)
	require.NoError(t, err)
	require.Equal(t, secret, m.SecretEnc, "without commercial.secret_key the secret is stored as is")

	status, body = f.do(t, "user", http.MethodGet, "/admin/commercial/mfa", nil)
	require.Equal(t, http.StatusOK, status)
	require.True(t, gjson.Get(body, "pending").Bool())
	require.False(t, gjson.Get(body, "enabled").Bool(), "setup alone does not turn MFA on")

	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/enable", map[string]string{"totp_code": "000000"})
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "mfa_invalid", gjson.Get(body, "code").String())

	enableCode := f.code(t, secret, 0)
	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/enable", map[string]string{"totp_code": enableCode})
	require.Equal(t, http.StatusOK, status, body)
	require.True(t, gjson.Get(body, "enabled").Bool())
	recovery := gjson.Get(body, "recovery_codes").Array()
	require.Len(t, recovery, recoveryCodeCount)

	for _, path := range []string{"/admin/commercial/mfa/setup", "/admin/commercial/mfa/enable"} {
		status, body = f.do(t, "user", http.MethodPost, path, map[string]string{"password": mfaTestPassword, "totp_code": f.code(t, secret, 1)})
		require.Equal(t, http.StatusConflict, status, body)
		require.Equal(t, "mfa_already_enabled", gjson.Get(body, "code").String(), path)
	}

	status, body = f.do(t, "user", http.MethodGet, "/admin/commercial/mfa", nil)
	require.Equal(t, http.StatusOK, status)
	require.True(t, gjson.Get(body, "enabled").Bool())
	require.EqualValues(t, recoveryCodeCount, gjson.Get(body, "recovery_codes_remaining").Int())
	require.NotEmpty(t, gjson.Get(body, "enabled_at").String())

	f.svc.SetRateLimiter(NewMemoryRateLimiter()) // the steps below would exceed one user's attempt budget
	t.Run("regenerate refuses a replayed code", func(t *testing.T) {
		status, body := f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/regenerate-recovery-codes", map[string]string{"totp_code": enableCode})
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, "mfa_invalid", gjson.Get(body, "code").String())
	})

	f.advance()
	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/regenerate-recovery-codes", map[string]string{"totp_code": f.code(t, secret, 0)})
	require.Equal(t, http.StatusOK, status, body)
	fresh := gjson.Get(body, "recovery_codes").Array()
	require.Len(t, fresh, recoveryCodeCount)

	f.advance()
	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/disable", map[string]string{"password": mfaTestPassword, "recovery_code": recovery[0].String()})
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "mfa_invalid", gjson.Get(body, "code").String(), "regenerating retires the old recovery codes")

	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/disable", map[string]string{"password": "wrong", "recovery_code": fresh[0].String()})
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_password", gjson.Get(body, "code").String())

	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/disable", map[string]string{"password": mfaTestPassword})
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_request", gjson.Get(body, "code").String())

	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/disable", map[string]string{"password": mfaTestPassword, "recovery_code": fresh[0].String()})
	require.Equal(t, http.StatusOK, status, body)
	require.JSONEq(t, `{"enabled":false}`, body)

	status, body = f.do(t, "user", http.MethodGet, "/admin/commercial/mfa", nil)
	require.Equal(t, http.StatusOK, status)
	require.False(t, gjson.Get(body, "enabled").Bool())
	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/regenerate-recovery-codes", map[string]string{"totp_code": f.code(t, secret, 0)})
	require.Equal(t, http.StatusConflict, status, body)
	require.Equal(t, "mfa_not_enabled", gjson.Get(body, "code").String())

	actions := f.auditActions(t)
	require.Equal(t, []string{
		"mfa.enable {}",
		"mfa.regenerate_recovery_codes {}",
		`mfa.disable {"method":"recovery_code"}`,
	}, actions)
	for _, a := range actions {
		require.NotContains(t, a, secret)
		require.NotContains(t, a, fresh[0].String())
	}
}

func TestMFADisableWithTOTPAndReEnrollRetiresOldCodes(t *testing.T) {
	f := newMFAFixture(t, DefaultConfig())
	secret, recovery := f.enable(t)
	f.advance()
	status, body := f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/disable", map[string]string{"password": mfaTestPassword, "totp_code": f.code(t, secret, 0)})
	require.Equal(t, http.StatusOK, status, body)

	f.advance()
	secret2, _ := f.enable(t)
	require.NotEqual(t, secret, secret2, "each setup issues a new secret")
	f.advance()
	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/disable", map[string]string{"password": mfaTestPassword, "recovery_code": recovery[1]})
	require.Equal(t, http.StatusBadRequest, status, body)
	status, body = f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/disable", map[string]string{"password": mfaTestPassword, "totp_code": f.code(t, secret, 0)})
	require.Equal(t, http.StatusBadRequest, status, body, "the old secret no longer works")
	require.Contains(t, f.auditActions(t), `mfa.disable {"method":"totp"}`)
}

func TestMFASetupSealsTheSecretWhenAKeyIsConfigured(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SecretKey = strings.Repeat("ab", 32)
	f := newMFAFixture(t, cfg)
	secret, _ := f.enable(t)
	m, err := f.svc.Store().GetUserMFA(context.Background(), f.user.ID)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(m.SecretEnc, secretBoxPrefix), m.SecretEnc)
	require.NotContains(t, m.SecretEnc, secret)
}

func TestMFAAttemptsAreLimitedPerUser(t *testing.T) {
	f := newMFAFixture(t, DefaultConfig())
	for i := range mfaAttemptLimit {
		status, body := f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/setup", map[string]string{"password": "wrong"})
		require.Equal(t, http.StatusBadRequest, status, "attempt %d: %s", i+1, body)
	}
	status, body := f.do(t, "user", http.MethodPost, "/admin/commercial/mfa/enable", map[string]string{"totp_code": "123456"})
	require.Equal(t, http.StatusTooManyRequests, status, body)
	require.Equal(t, "rate_limited", gjson.Get(body, "code").String())

	status, _ = f.do(t, "owner", http.MethodPost, "/admin/commercial/mfa/setup", map[string]string{"password": mfaTestPassword})
	require.Equal(t, http.StatusOK, status, "the budget is per user")
	status, _ = f.do(t, "user", http.MethodGet, "/admin/commercial/mfa", nil)
	require.Equal(t, http.StatusOK, status, "reading the status costs no attempt")
}

func TestMFASetupRefusesSSOOnlyAccounts(t *testing.T) {
	f := newMFAFixture(t, DefaultConfig())
	status, body := f.do(t, "sso", http.MethodPost, "/admin/commercial/mfa/setup", map[string]string{"password": "anything"})
	require.Equal(t, http.StatusConflict, status, body)
	require.Equal(t, "sso_only", gjson.Get(body, "code").String())
}

func TestMFAEndpointsNeedTheCommercialModule(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = false
	f := newMFAFixture(t, cfg)
	for _, path := range []string{"/admin/commercial/mfa", "/admin/commercial/mfa/setup", "/admin/commercial/mfa/enable", "/admin/commercial/mfa/disable", "/admin/commercial/mfa/regenerate-recovery-codes"} {
		method := http.MethodPost
		if path == "/admin/commercial/mfa" {
			method = http.MethodGet
		}
		status, body := f.do(t, "user", method, path, map[string]string{"password": mfaTestPassword})
		require.Equal(t, http.StatusNotFound, status, path)
		require.Equal(t, "mfa_unavailable", gjson.Get(body, "code").String(), path)
	}
}

func TestOwnerResetsALostAuthenticator(t *testing.T) {
	f := newMFAFixture(t, DefaultConfig())
	f.enable(t)
	path := "/admin/commercial/manage/mfa/" + strconv.Itoa(f.user.ID)

	status, _ := f.do(t, "user", http.MethodDelete, path, nil)
	require.Equal(t, http.StatusForbidden, status, "only the System Owner can reset")

	status, body := f.do(t, "owner", http.MethodDelete, path, nil)
	require.Equal(t, http.StatusOK, status, body)
	require.JSONEq(t, fmt.Sprintf(`{"user_id":%d,"reset":true}`, f.user.ID), body)
	st, err := f.svc.MFAStatus(context.Background(), f.user.ID)
	require.NoError(t, err)
	require.False(t, st.Enabled)
	require.NoError(t, f.svc.VerifySignInSecondFactor(context.Background(), f.user, "", ""), "the password alone signs in again")

	status, body = f.do(t, "owner", http.MethodDelete, path, nil)
	require.Equal(t, http.StatusOK, status, body)
	require.JSONEq(t, fmt.Sprintf(`{"user_id":%d,"reset":false}`, f.user.ID), body)

	status, body = f.do(t, "owner", http.MethodDelete, "/admin/commercial/manage/mfa/999999", nil)
	require.Equal(t, http.StatusNotFound, status, body)
	require.Equal(t, "user_not_found", gjson.Get(body, "code").String())
	status, _ = f.do(t, "owner", http.MethodDelete, "/admin/commercial/manage/mfa/abc", nil)
	require.Equal(t, http.StatusBadRequest, status)

	require.Equal(t, []string{
		"mfa.enable {}",
		`mfa.admin_reset {"had_mfa":true}`,
		`mfa.admin_reset {"had_mfa":false}`,
	}, f.auditActions(t))
}
