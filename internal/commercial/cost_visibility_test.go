// 职责: 验证上游成本的可见性判定：商业关闭时不挂 hook；租户的项目身份和项目级 service account 看不到，系统级查看者看得到。
// 关联文件:
//   internal/commercial/cost_visibility.go
//   internal/commercial/fx_module.go
//   internal/authz/scope.go

package commercial

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/scheduler"
)

// moduleInvokeDeps supplies the upstream services the Module's invokes take, so a test can build the Module
// with fx.New, fx.Supply(cfg) and fx.Replace(NewService(...)) without a database. Nothing is started, so zero
// values do; the auth service has a user service because the account hooks install on it.
func moduleInvokeDeps() fx.Option {
	return fx.Supply(&biz.ChannelService{}, &biz.ModelService{}, &scheduler.Scheduler{},
		&biz.AuthService{UserService: &biz.UserService{}}, &biz.SystemService{})
}

func TestModuleProvidesCostHookOnlyWhenEnabled(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		var hook func(context.Context) bool
		var sys *biz.SystemService
		cfg := Config{Enabled: enabled}
		app := fx.New(fx.NopLogger, Module, moduleInvokeDeps(), fx.Supply(cfg), fx.Replace(NewService(cfg, nil, nil, nil, nil, nil, nil, "")), fx.Invoke(fx.Annotate(
			func(h func(context.Context) bool) { hook = h },
			fx.ParamTags(`name:"hide_upstream_cost" optional:"true"`),
		)), fx.Populate(&sys))
		require.NoError(t, app.Err())
		require.Equalf(t, enabled, hook != nil, "enabled=%v: commercial off must leave GraphQL untouched", enabled)
		require.Equalf(t, enabled, sys.UsageCostInjectionLocked, "enabled=%v: usage cost injection is locked off under billing only", enabled)
	}
}

func TestHideUpstreamCost(t *testing.T) {
	userCtx := func(u *ent.User, projectID int) context.Context {
		ctx := contexts.WithUser(authz.NewUserContext(context.Background(), u.ID), u)
		if projectID != 0 {
			ctx = contexts.WithProjectID(ctx, projectID)
		}
		return ctx
	}
	keyCtx := func(keyScopes ...string) context.Context {
		key := &ent.APIKey{ID: 9, ProjectID: 100, Scopes: keyScopes}
		return contexts.WithAPIKey(authz.NewAPIKeyContext(context.Background(), key.ID, key.ProjectID), key)
	}
	tenant := &ent.User{ID: 7, Edges: ent.UserEdges{ProjectUsers: []*ent.UserProject{
		{ProjectID: 100, IsOwner: true, Scopes: []string{string(scopes.ScopeReadChannels)}},
	}}}
	projectRole := &ent.User{ID: 8, Edges: ent.UserEdges{Roles: []*ent.Role{
		{ProjectID: new(100), Scopes: []string{string(scopes.ScopeReadDashboard)}},
	}}}
	systemRole := &ent.User{ID: 10, Edges: ent.UserEdges{Roles: []*ent.Role{
		{Scopes: []string{string(scopes.ScopeReadDashboard)}},
	}}}

	for name, ctx := range map[string]context.Context{
		"no principal":                   context.Background(),
		"project owner in own project":   userCtx(tenant, 100),
		"project role with system scope": userCtx(projectRole, 100),
		"project service account":        keyCtx(string(scopes.ScopeReadAPIKeys), string(scopes.ScopeReadRequests)),
	} {
		require.Truef(t, HideUpstreamCost(ctx), "%s must not see upstream cost", name)
	}
	for name, ctx := range map[string]context.Context{
		"system owner":               userCtx(&ent.User{ID: 1, IsOwner: true}, 0),
		"direct read_channels":       userCtx(&ent.User{ID: 2, Scopes: []string{string(scopes.ScopeReadChannels)}}, 100),
		"system role read_dashboard": userCtx(systemRole, 0),
		"operator service account":   keyCtx(string(scopes.ScopeReadChannels)),
		"system principal":           authz.WithSystemBypass(context.Background(), "test"),
	} {
		require.Falsef(t, HideUpstreamCost(ctx), "%s keeps upstream cost", name)
	}
}
