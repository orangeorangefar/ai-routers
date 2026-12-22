// 职责: 验证项目成员身份（项目 Owner、成员 scopes、项目角色）只能授予项目级 scope，系统级 scope 只来自系统授权。
// 关联文件:
//   internal/authz/scope.go
//   internal/scopes/rule_user_project_scope.go
//   internal/scopes/scopes.go
// 注意事项:
//   商业自助注册让每个注册用户都是个人项目的 Owner，带上 X-Project-ID 就能走到项目分支；这里的断言就是那条攻击路径。

package authz

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/scopes"
)

func projectUserContext(user *ent.User, projectID int) context.Context {
	ctx := NewUserContext(context.Background(), user.ID)
	ctx = contexts.WithUser(ctx, user)
	return contexts.WithProjectID(ctx, projectID)
}

func systemOnlyScopes() []scopes.ScopeSlug {
	var out []scopes.ScopeSlug
	for _, s := range scopes.AllScopes(nil) {
		if scopes.IsSystemOnlyScope(string(s.Slug)) {
			out = append(out, s.Slug)
		}
	}
	return out
}

func TestHasScope_ProjectOwnerGetsOnlyProjectLevelScopes(t *testing.T) {
	tenant := &ent.User{ID: 7, Edges: ent.UserEdges{ProjectUsers: []*ent.UserProject{{ProjectID: 100, IsOwner: true}}}}
	ctx := projectUserContext(tenant, 100)

	require.NotEmpty(t, systemOnlyScopes())
	for _, s := range systemOnlyScopes() {
		require.Falsef(t, HasScope(ctx, s), "project owner must not get system scope %s", s)
	}
	require.False(t, HasScope(ctx, "not_a_scope"), "unknown scopes are never granted through a project")

	for _, s := range []scopes.ScopeSlug{
		scopes.ScopeReadAPIKeys, scopes.ScopeWriteAPIKeys,
		scopes.ScopeReadRequests, scopes.ScopeWriteRequests,
		scopes.ScopeReadUsers, scopes.ScopeWriteUsers,
		scopes.ScopeReadRoles, scopes.ScopeWriteRoles,
		scopes.ScopeReadPrompts, scopes.ScopeWritePrompts,
	} {
		require.Truef(t, HasScope(ctx, s), "project owner keeps project scope %s", s)
	}

	// The decision context is what dashboards hand to Ent: it must deny, not allow everything.
	_, err := RunWithScopeDecision(ctx, scopes.ScopeReadDashboard, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, RequireScope(ctx, scopes.ScopeReadDashboard)
	})
	require.Error(t, err)
}

func TestHasScope_ProjectGrantsCannotCarrySystemScopes(t *testing.T) {
	projectID := 100
	member := &ent.User{ID: 8, Edges: ent.UserEdges{
		ProjectUsers: []*ent.UserProject{{ProjectID: projectID, Scopes: []string{"write_channels", "read_requests"}}},
		Roles:        []*ent.Role{{ProjectID: &projectID, Scopes: []string{"read_settings", "read_api_keys"}}},
	}}
	ctx := projectUserContext(member, projectID)

	require.False(t, HasScope(ctx, scopes.ScopeWriteChannels), "membership scopes cannot grant a system scope")
	require.False(t, HasScope(ctx, scopes.ScopeReadSettings), "project roles cannot grant a system scope")
	require.True(t, HasScope(ctx, scopes.ScopeReadRequests))
	require.True(t, HasScope(ctx, scopes.ScopeReadAPIKeys))
}

func TestHasScope_SystemGrantsStillApplyInsideProjects(t *testing.T) {
	systemRole := &ent.Role{Scopes: []string{"read_dashboard"}} // ProjectID nil: a system role
	admin := &ent.User{ID: 9, Scopes: []string{"write_channels"}, Edges: ent.UserEdges{
		Roles:        []*ent.Role{systemRole},
		ProjectUsers: []*ent.UserProject{{ProjectID: 100}},
	}}
	ctx := projectUserContext(admin, 100)

	require.True(t, HasScope(ctx, scopes.ScopeWriteChannels), "direct user scope")
	require.True(t, HasScope(ctx, scopes.ScopeReadDashboard), "system role scope")
	require.False(t, HasScope(ctx, scopes.ScopeReadSettings))

	owner := &ent.User{ID: 1, IsOwner: true}
	require.True(t, HasScope(projectUserContext(owner, 100), scopes.ScopeWriteSettings), "system owner")
}
