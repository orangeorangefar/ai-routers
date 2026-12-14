// 职责: 商业模式下判断 GraphQL 调用方能否看到上游成本，并以 fx 命名值 hide_upstream_cost 交给 admin、插件和 OpenAPI 三个 GraphQL 端点；
//   同时锁住上游的「注入用量成本」开关，API 响应不带上游成本。
// 关联文件:
//   internal/commercial/fx_module.go
//   internal/server/gql/costmask/costmask.go
//   internal/server/gql/graphql.go
//   internal/server/gql/openapi/graphql.go
//   internal/server/biz/system.go
// 注意事项:
//   商业关闭时返回 nil，端点不挂中间件，行为与上游一致。
//   项目成员身份拿不到系统级 read_channels/read_dashboard；service account key 要带这两个 scope 只能由系统级持有者签发（CanGrantAPIKeyScopes）。
//   注入的用量成本和上游自己报的 usage.cost 都是上游成本，商业开启时一律不返回给 API 调用方，开关也打不开。

package commercial

import (
	"context"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/biz"
)

// lockUsageCostInjection keeps upstream costs out of API responses while commercial billing is on.
func lockUsageCostInjection(cfg Config, sys *biz.SystemService) {
	sys.UsageCostInjectionLocked = cfg.Enabled
}

func provideCostVisibility(cfg Config) func(context.Context) bool {
	if !cfg.Enabled {
		return nil
	}
	return HideUpstreamCost
}

// HideUpstreamCost reports whether the caller must not see upstream cost. Channel prices and
// dashboards already show it to holders of read_channels or read_dashboard, so only they keep it.
// The same callers are also refused where filters that test cost or reach other projects' records
// through shared channels and data storages (costmask.ErrHiddenFilter).
func HideUpstreamCost(ctx context.Context) bool {
	return !authz.HasScope(ctx, scopes.ScopeReadChannels) && !authz.HasScope(ctx, scopes.ScopeReadDashboard)
}
