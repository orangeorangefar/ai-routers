// 职责: 验证商业守卫与上游 authz 一致：系统角色授予的系统 scope 能通过，项目成员身份拿不到系统 scope；开放注册时项目 Owner 能建邀请。
// 关联文件:
//   internal/commercial/billing.go
//   internal/scopes/rule_user_scope.go

package commercial

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/scopes"
)

const guardProjectID = 7

func guardUsers(scope scopes.ScopeSlug) map[string]*ent.User {
	return map[string]*ent.User{
		"owner":        {ID: 1, IsOwner: true},
		"direct scope": {ID: 2, Scopes: []string{string(scope)}},
		"system role":  {ID: 3, Edges: ent.UserEdges{Roles: []*ent.Role{{Name: "ops", Scopes: []string{string(scope)}}}}},
		"project owner": {ID: 4, Edges: ent.UserEdges{
			ProjectUsers: []*ent.UserProject{{ProjectID: guardProjectID, IsOwner: true}},
		}},
		"project role": {ID: 5, Edges: ent.UserEdges{
			ProjectUsers: []*ent.UserProject{{ProjectID: guardProjectID}},
			Roles:        []*ent.Role{{Name: "project admin", ProjectID: new(guardProjectID), Scopes: []string{string(scope)}}},
		}},
		"wildcard scope": {ID: 6, Scopes: []string{"*"}},
		"member":         {ID: 7},
	}
}

// serveGuard runs guard for u inside the guard test project and reports the status.
func serveGuard(guard gin.HandlerFunc, u *ent.User, target string, header http.Header) int {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ctx := contexts.WithProjectID(c.Request.Context(), guardProjectID)
		if u != nil {
			ctx = contexts.WithUser(ctx, u)
		}
		c.Request = c.Request.WithContext(ctx)
	})
	r.POST("/*path", guard, func(c *gin.Context) { c.Status(http.StatusNoContent) })
	req := httptest.NewRequest(http.MethodPost, target, nil)
	req.Header = header
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code
}

func TestChannelAdminGuardFollowsSystemScopes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	want := map[string]int{
		"owner": http.StatusNoContent, "direct scope": http.StatusNoContent, "system role": http.StatusNoContent,
		"project owner": http.StatusForbidden, "project role": http.StatusForbidden,
		"wildcard scope": http.StatusForbidden, "member": http.StatusForbidden,
	}
	for name, u := range guardUsers(scopes.ScopeWriteChannels) {
		require.Equal(t, want[name], serveGuard(ChannelAdminGuardMiddleware(), u, "/admin/codex/oauth/start", http.Header{}), name)
	}
	require.Equal(t, http.StatusForbidden, serveGuard(ChannelAdminGuardMiddleware(), nil, "/admin/codex/oauth/start", http.Header{}))
}

func TestPlaygroundChannelGuardFollowsSystemScopes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	want := map[string]int{
		"owner": http.StatusNoContent, "direct scope": http.StatusNoContent, "system role": http.StatusNoContent,
		"project owner": http.StatusForbidden, "project role": http.StatusForbidden,
		"wildcard scope": http.StatusForbidden, "member": http.StatusForbidden,
	}
	for name, u := range guardUsers(scopes.ScopeReadChannels) {
		require.Equal(t, want[name], serveGuard(PlaygroundChannelGuardMiddleware(), u, "/admin/playground/chat?channel_id=1", http.Header{}), name)
		require.Equal(t, want[name], serveGuard(PlaygroundChannelGuardMiddleware(), u, "/admin/playground/chat", http.Header{"X-Channel-Id": {"1"}}), name)
		require.Equal(t, http.StatusNoContent, serveGuard(PlaygroundChannelGuardMiddleware(), u, "/admin/playground/chat", http.Header{}), "%s without an override", name)
	}
}

func TestInvitationCreateGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newSvc := func(t *testing.T, enabled, openRegistration bool) *Service {
		cfg := DefaultConfig()
		cfg.Enabled, cfg.AllowSelfRegistration = enabled, openRegistration
		return NewService(cfg, newTestStore(t), nil, nil, nil, nil, nil, "")
	}
	users := guardUsers(scopes.ScopeWriteUsers)

	t.Run("commercial disabled", func(t *testing.T) {
		require.Equal(t, http.StatusNoContent, serveGuard(InvitationCreateGuardMiddleware(nil), users["member"], "/admin/invitations", http.Header{}))
		guard := InvitationCreateGuardMiddleware(newSvc(t, false, false))
		require.Equal(t, http.StatusNoContent, serveGuard(guard, users["member"], "/admin/invitations", http.Header{}))
	})

	closed := map[string]int{
		"owner": http.StatusNoContent, "direct scope": http.StatusNoContent, "system role": http.StatusNoContent,
		"project owner": http.StatusForbidden, "project role": http.StatusForbidden,
		"wildcard scope": http.StatusForbidden, "member": http.StatusForbidden,
	}
	t.Run("self-registration closed", func(t *testing.T) {
		guard := InvitationCreateGuardMiddleware(newSvc(t, true, false))
		for name, u := range users {
			require.Equal(t, closed[name], serveGuard(guard, u, "/admin/invitations", http.Header{}), name)
		}
	})

	t.Run("registration mode closed", func(t *testing.T) {
		svc := newSvc(t, true, true)
		saveSettings(t, svc, func(rs *RuntimeSettings) { rs.RegistrationMode = RegistrationClosed })
		guard := InvitationCreateGuardMiddleware(svc)
		for name, u := range users {
			require.Equal(t, closed[name], serveGuard(guard, u, "/admin/invitations", http.Header{}), name)
		}
	})

	// Open registration restores upstream's rule: project write_users holders, project Owners
	// included, invite to their own project.
	t.Run("self-registration open", func(t *testing.T) {
		guard := InvitationCreateGuardMiddleware(newSvc(t, true, true))
		want := map[string]int{
			"owner": http.StatusNoContent, "direct scope": http.StatusNoContent, "system role": http.StatusNoContent,
			"project owner": http.StatusNoContent, "project role": http.StatusNoContent,
			"wildcard scope": http.StatusForbidden, "member": http.StatusForbidden,
		}
		for name, u := range users {
			require.Equal(t, want[name], serveGuard(guard, u, "/admin/invitations", http.Header{}), name)
		}
	})
}
