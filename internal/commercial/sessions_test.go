// 职责: 测试会话吊销：判定规则、自己改密保留当前会话、找回密码与 Owner 改密结束全部会话、退出所有设备与 Owner 强制下线接口及审计、缓存周期与故障处理、商业模块关闭时不安装钩子。
// 关联文件:
//   internal/commercial/sessions.go
//   internal/commercial/store_accounts.go
//   internal/server/biz/auth.go
//   internal/server/middleware/auth.go

package commercial

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
)

type sessionsFixture struct {
	svc    *Service
	client *ent.Client
	router *gin.Engine
}

// newSessionsFixture serves the commercial routes behind the real JWT middleware. POST /admin/password
// stands in for the GraphQL updateMyPassword mutation, which calls UpdateOwnProfile the same way.
func newSessionsFixture(t *testing.T, cfg Config) *sessionsFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc, client := newAccountsService(t, cfg)
	router := gin.New()
	admin := router.Group("/admin", middleware.WithJWTAuth(svc.authService))
	admin.GET("/ping", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	admin.POST("/password", func(c *gin.Context) {
		_, err := svc.authService.UserService.UpdateOwnProfile(c.Request.Context(), ent.UpdateUserInput{Password: lo.ToPtr("changed-password")})
		require.NoError(t, err)
		c.Status(http.StatusOK)
	})
	NewHandlers(svc).RegisterAdminRoutes(admin)
	return &sessionsFixture{svc: svc, client: client, router: router}
}

func (f *sessionsFixture) user(t *testing.T, email string, owner bool) *ent.User {
	t.Helper()
	hashed, err := biz.HashPassword("password-1")
	require.NoError(t, err)
	return f.client.User.Create().SetEmail(email).SetPassword(hashed).SetIsOwner(owner).SaveX(authz.WithTestBypass(context.Background()))
}

// token signs a session that started at authTime.
func (f *sessionsFixture) token(t *testing.T, u *ent.User, authTime time.Time) string {
	t.Helper()
	token, err := f.svc.authService.GenerateJWTTokenAt(context.Background(), u, authTime, authTime)
	require.NoError(t, err)
	return token
}

func (f *sessionsFixture) call(method, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func (f *sessionsFixture) alive(token string) bool {
	return f.call(http.MethodGet, "/admin/ping", token).Code == http.StatusNoContent
}

func TestSessionRevocationRule(t *testing.T) {
	cut := time.Unix(1_800_000_000, 0)
	all := sessionRevocation{before: cut}
	require.True(t, all.revokes(cut.Add(-time.Second)))
	require.True(t, all.revokes(time.Time{}), "tokens without auth_time")
	require.False(t, all.revokes(cut), "a sign-in in the cut-off second survives")
	require.False(t, all.revokes(cut.Add(time.Second)))

	keep := sessionRevocation{before: cut, kept: cut.Add(-time.Hour).Unix()}
	require.False(t, keep.revokes(cut.Add(-time.Hour)))
	require.True(t, keep.revokes(cut.Add(-2*time.Hour)))
	require.False(t, sessionRevocation{}.revokes(time.Time{}), "no record, no revocation")
}

func TestSessionRevocation_PasswordChanges(t *testing.T) {
	f := newSessionsFixture(t, DefaultConfig())
	u := f.user(t, "me@example.com", false)
	current, other := f.token(t, u, time.Now().Add(-time.Hour)), f.token(t, u, time.Now().Add(-2*time.Hour))
	require.True(t, f.alive(other))

	require.Equal(t, http.StatusOK, f.call(http.MethodPost, "/admin/password", current).Code)
	require.True(t, f.alive(current), "the session that changed the password stays signed in")
	require.False(t, f.alive(other))

	owner := f.user(t, "owner@example.com", true)
	ownerCtx := contexts.WithUser(authz.WithTestBypass(ent.NewContext(context.Background(), f.client)), owner)
	_, err := f.svc.authService.UserService.UpdateUser(ownerCtx, u.ID, ent.UpdateUserInput{Password: lo.ToPtr("set-by-owner")})
	require.NoError(t, err)
	require.False(t, f.alive(current), "a password set by someone else ends every session")
	require.True(t, f.alive(f.token(t, u, time.Now())), "signing in again works")
}

func TestSessionRevocation_PasswordResetEndsEverySession(t *testing.T) {
	smtpSrv := startFakeSMTP(t, false)
	f := newSessionsFixture(t, DefaultConfig())
	saveSettings(t, f.svc, enableSMTP(smtpSrv))
	ctx := context.Background()
	u := f.user(t, "me@example.com", false)
	a, b := f.token(t, u, time.Now().Add(-time.Hour)), f.token(t, u, time.Now().Add(-2*time.Hour))

	require.NoError(t, f.svc.RequestEmailCode(ctx, EmailCodeRequest{Email: u.Email, Purpose: EmailPurposeResetPassword}, "", ""))
	code := codeFrom(t, smtpSrv.next(t))
	require.NoError(t, f.svc.ResetPassword(ctx, ResetPasswordInput{Email: u.Email, Code: code, NewPassword: "after-reset"}))
	require.False(t, f.alive(a))
	require.False(t, f.alive(b))

	_, _, err := f.svc.authService.RefreshJWTToken(ctx, a, time.Now().Add(biz.AdminSessionIdle))
	require.ErrorIs(t, err, biz.ErrInvalidJWT, "a revoked session cannot be renewed")
}

func TestSessionRevocation_Endpoints(t *testing.T) {
	f := newSessionsFixture(t, DefaultConfig())
	past := time.Now().Add(-time.Hour)
	owner := f.user(t, "owner@example.com", true)
	alice, bob, carol := f.user(t, "alice@example.com", false), f.user(t, "bob@example.com", false), f.user(t, "carol@example.com", false)
	ownerTok, aliceTok, bobTok, carolTok := f.token(t, owner, past), f.token(t, alice, past), f.token(t, bob, past), f.token(t, carol, past)

	require.Equal(t, http.StatusOK, f.call(http.MethodPost, "/admin/commercial/sessions/logout-all", aliceTok).Code)
	require.False(t, f.alive(aliceTok))
	require.True(t, f.alive(bobTok), "signing out everywhere touches only the caller")

	revokeUser := func(id, token string) *httptest.ResponseRecorder {
		return f.call(http.MethodPost, "/admin/commercial/manage/users/"+id+"/sessions/revoke", token)
	}
	bobID := strconv.Itoa(bob.ID)
	require.Equal(t, http.StatusForbidden, revokeUser(bobID, carolTok).Code)
	require.Equal(t, http.StatusBadRequest, revokeUser("abc", ownerTok).Code)
	w := revokeUser("999999", ownerTok)
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Contains(t, w.Body.String(), `"not_found"`)
	require.Equal(t, http.StatusOK, revokeUser(bobID, ownerTok).Code)
	require.False(t, f.alive(bobTok))
	require.True(t, f.alive(carolTok))

	require.Equal(t, http.StatusOK, f.call(http.MethodPost, "/admin/commercial/manage/sessions/revoke-all", ownerTok).Code)
	require.False(t, f.alive(carolTok))
	require.False(t, f.alive(ownerTok), "the Owner is signed out too")

	ctx := context.Background()
	items, _, err := f.svc.store.ListAuditLogs(ctx, "session.revoke_user", 10, 0)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, bobID, items[0].TargetID)
	require.Equal(t, owner.ID, items[0].ActorUserID)
	items, _, err = f.svc.store.ListAuditLogs(ctx, "session.revoke_all", 10, 0)
	require.NoError(t, err)
	require.Len(t, items, 1)
}

func TestValidateSession_CacheAndFailures(t *testing.T) {
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	ctx := context.Background()
	hourAgo := time.Now().Add(-time.Hour)

	require.NoError(t, svc.ValidateSession(ctx, 1, hourAgo))
	require.NoError(t, store.RevokeSessions(ctx, 1, time.Now().UTC().Truncate(time.Second), 0), "as another replica would")
	require.NoError(t, svc.ValidateSession(ctx, 1, hourAgo), "seen only after the cache period")
	svc.acct.revocations.loadedAt = time.Now().Add(-sessionRevocationTTL)
	require.ErrorIs(t, svc.ValidateSession(ctx, 1, hourAgo), ErrSessionRevoked)

	require.NoError(t, svc.revokeSessions(ctx, 2, time.Time{}))
	require.ErrorIs(t, svc.ValidateSession(ctx, 2, hourAgo), biz.ErrInvalidJWT, "a local revocation applies at once")

	// A client that went away does not fail the reload the others wait on.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	// Truncate to whole seconds so MySQL TIMESTAMP (no fractional digits) does not round revoked_before into the future.
	nowSec := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, store.RevokeSessions(ctx, 4, nowSec, 0), "as another replica would")
	svc.acct.revocations.loadedAt = time.Time{}
	require.ErrorIs(t, svc.ValidateSession(gone, 4, hourAgo), ErrSessionRevoked)

	require.NoError(t, store.RevokeSessions(ctx, 0, nowSec, 0))
	svc.acct.revocations.loadedAt = time.Time{}
	require.ErrorIs(t, svc.ValidateSession(ctx, 3, hourAgo), ErrSessionRevoked, "user 0 is everyone")

	_, err := store.db.Exec(`DROP TABLE commercial_session_revocations`)
	require.NoError(t, err)
	svc.acct.revocations.loadedAt = time.Time{}
	require.ErrorIs(t, svc.ValidateSession(ctx, 3, hourAgo), ErrSessionRevoked, "a failed reload keeps the last snapshot")
	require.NoError(t, svc.ValidateSession(ctx, 3, nowSec.Add(time.Second)))

	fresh := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	err = fresh.ValidateSession(ctx, 3, hourAgo)
	require.Error(t, err, "with no snapshot at all it fails closed")
	require.NotErrorIs(t, err, biz.ErrInvalidJWT, "as a server error, not a bad token")

	tx, err := store.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, migrateSessionRevocations(ctx, tx, store.dialect))
	require.NoError(t, tx.Commit())
	require.Error(t, fresh.ValidateSession(ctx, 3, time.Now()), "right after a failed first load, requests fail without loading again")
	fresh.acct.revocations.retryAt = time.Now()
	require.NoError(t, fresh.ValidateSession(ctx, 3, time.Now()), "then it loads again")
}

func TestSessionRevocation_DisabledLeavesUpstreamAuthAlone(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = false
	f := newSessionsFixture(t, cfg)
	require.Nil(t, f.svc.authService.SessionValidator)
	require.Nil(t, f.svc.authService.UserService.OnPasswordChanged)

	u := f.user(t, "me@example.com", false)
	tok := f.token(t, u, time.Now().Add(-time.Hour))
	w := f.call(http.MethodPost, "/admin/commercial/sessions/logout-all", tok)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), `"commercial_disabled"`)
	require.True(t, f.alive(tok))
	require.Equal(t, http.StatusOK, f.call(http.MethodPost, "/admin/password", tok).Code)
	require.True(t, f.alive(tok))
	require.True(t, f.alive(f.token(t, u, time.Now().Add(-2*time.Hour))), "no revocation without commercial")
}
