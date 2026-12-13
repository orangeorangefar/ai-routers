// 职责: 用真实 /admin/graphql 请求验证商业模式的上游成本遮蔽：租户的 UsageLog 与统计成本字段为 null 或 0，系统 Owner 不受影响，未挂 hook 时与上游一致。
// 关联文件:
//   internal/server/gql/costmask/costmask.go
//   internal/commercial/cost_visibility.go
//   internal/server/gql/graphql.go
// 注意事项:
//   非空字段（如 usageStatsByUser.totalCost）必须回 0 而不是报错，否则 gqlgen 会把整个父对象置空。

package gql

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/commercial"
)

const upstreamCostQuery = `{
  usageLogs(first: 5) { edges { node { id totalCost costItems { itemCode } costPriceReferenceID } } }
  usageStatsByUser(timeWindow: "allTime") { userName totalCost }
}`

func TestUpstreamCostHiddenFromTenants(t *testing.T) {
	withHook := func(d *Dependencies) { d.HideUpstreamCost = commercial.HideUpstreamCost }

	t.Run("tenant gets null and zero", func(t *testing.T) {
		fx := newTenantFixture(t, withHook)
		raw := fx.tenantPost(t, upstreamCostQuery, nil)
		require.False(t, gjson.Get(raw, "errors").Exists(), raw)

		node := gjson.Get(raw, "data.usageLogs.edges.0.node")
		require.True(t, node.Get("id").Exists(), raw)
		for _, f := range []string{"totalCost", "costItems", "costPriceReferenceID"} {
			require.Truef(t, node.Get(f).Exists() && node.Get(f).Type == gjson.Null, "%s must be null: %s", f, raw)
		}
		stats := gjson.Get(raw, "data.usageStatsByUser").Array()
		require.NotEmpty(t, stats, raw)
		for _, s := range stats {
			require.True(t, s.Get("totalCost").Exists(), raw)
			require.Zero(t, s.Get("totalCost").Float(), raw)
		}
		require.NotContains(t, raw, "1.25")
	})

	t.Run("system owner keeps cost", func(t *testing.T) {
		fx := newTenantFixture(t, withHook)
		_, raw := fx.post(t, fx.ownerToken, fx.tenantProject.ID, upstreamCostQuery, nil)
		require.False(t, gjson.Get(raw, "errors").Exists(), raw)
		require.InDelta(t, 1.25, gjson.Get(raw, "data.usageLogs.edges.0.node.totalCost").Float(), 1e-9, raw)
		require.InDelta(t, 1.25, gjson.Get(raw, "data.usageStatsByUser.0.totalCost").Float(), 1e-9, raw)
	})

	t.Run("without the hook upstream behavior is unchanged", func(t *testing.T) {
		fx := newTenantFixture(t)
		raw := fx.tenantPost(t, upstreamCostQuery, nil)
		require.False(t, gjson.Get(raw, "errors").Exists(), raw)
		require.InDelta(t, 1.25, gjson.Get(raw, "data.usageLogs.edges.0.node.totalCost").Float(), 1e-9, raw)
		require.InDelta(t, 1.25, gjson.Get(raw, "data.usageStatsByUser.0.totalCost").Float(), 1e-9, raw)
	})
}
