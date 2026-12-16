// 职责: 验证商业模式下租户不能用 where 过滤条件反推隐藏数据：上游成本、执行记录的上游 URL 和模型名，以及经由共享渠道、数据存储连到的其他项目记录。
// 关联文件:
//   internal/server/gql/costmask/costmask.go
//   internal/commercial/cost_visibility.go
//   internal/server/gql/tenant_isolation_test.go
// 注意事项:
//   ent 的 hasXWith 过滤条件是普通 SQL 子查询，不经过被连实体的隐私策略；只看返回条数就能逐位试出被遮蔽的值。

package gql

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/commercial"
)

func TestTenantFiltersCannotProbeHiddenData(t *testing.T) {
	withHook := func(d *Dependencies) { d.HideUpstreamCost = commercial.HideUpstreamCost }
	// Matches the tenant's own request only because the victim's request went through the same channel.
	victimViaChannel := fmt.Sprintf(`{hasChannelWith: [{hasRequestsWith: [{hasProjectWith: [{hasUsersWith: [{email: %q}]}]}]}]}`, victimEmail)
	probes := map[string]string{
		"cost range":              `{ usageLogs(first: 5, where: {totalCostGTE: 1.2, totalCostLT: 1.3}) { totalCount } }`,
		"cost under not":          `{ usageLogs(first: 5, where: {not: {totalCostIsNil: true}}) { totalCount } }`,
		"cost through requests":   `{ requests(first: 5, where: {hasUsageLogsWith: [{totalCostGT: 1}]}) { totalCount } }`,
		"price reference":         `{ usageLogs(first: 5, where: {costPriceReferenceIDNotNil: true}) { totalCount } }`,
		"channel remark":          fmt.Sprintf(`{ requests(first: 5, where: {hasChannelWith: [{remarkHasPrefix: %q}]}) { totalCount } }`, channelRemarkSecret[:6]),
		"victim via channel":      `{ requests(first: 5, where: ` + victimViaChannel + `) { totalCount } }`,
		"victim via variables":    `query($w: RequestWhereInput) { requests(first: 5, where: $w) { totalCount } }`,
		"victim via storage":      `{ usageLogs(first: 5, where: {hasRequestWith: [{hasDataStorageWith: [{hasRequestsWith: [{hasProjectWith: [{name: "Victim Co"}]}]}]}]}) { totalCount } }`,
		"member's other projects": `{ users(first: 5, where: {hasProjectsWith: [{name: "Victim Co"}]}) { totalCount } }`,
		"upstream URL":            `{ requests(first: 5, where: {hasExecutionsWith: [{requestURLContains: "api.openai"}]}) { totalCount } }`,
		"mapped model":            `{ requests(first: 5, where: {hasExecutionsWith: [{modelIDHasPrefix: "gpt"}]}) { totalCount } }`,
		"reported model":          `{ requests(first: 5, where: {hasExecutionsWith: [{upstreamModelIDNotNil: true}]}) { totalCount } }`,
	}
	vars := map[string]any{"w": map[string]any{"hasChannelWith": []any{map[string]any{"hasRequestsWith": []any{map[string]any{
		"hasProjectWith": []any{map[string]any{"hasUsersWith": []any{map[string]any{"email": victimEmail}}}},
	}}}}}}

	t.Run("tenant probes are rejected", func(t *testing.T) {
		fx := newTenantFixture(t, withHook)
		for name, query := range probes {
			raw := fx.tenantPost(t, query, vars)
			require.Truef(t, gjson.Get(raw, "errors.0").Exists(), "%s must be rejected: %s", name, raw)
			require.Falsef(t, gjson.Get(raw, "data.usageLogs.totalCount").Exists() || gjson.Get(raw, "data.requests.totalCount").Exists() ||
				gjson.Get(raw, "data.users.totalCount").Exists(), "%s must not answer: %s", name, raw)
			require.Equalf(t, "FORBIDDEN", gjson.Get(raw, "errors.0.extensions.code").String(), "%s: %s", name, raw)
		}
	})

	t.Run("tenant keeps ordinary filters", func(t *testing.T) {
		fx := newTenantFixture(t, withHook)
		raw := fx.tenantPost(t, `{ usageLogs(first: 5, where: {modelID: "gpt-4", hasRequestWith: [{status: completed}]}) { totalCount } }`, nil)
		require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
		require.EqualValues(t, 1, gjson.Get(raw, "data.usageLogs.totalCount").Int(), raw)
	})

	t.Run("system owner keeps every filter", func(t *testing.T) {
		fx := newTenantFixture(t, withHook)
		_, raw := fx.post(t, fx.ownerToken, 0, probes["victim via channel"], nil)
		require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
		require.EqualValues(t, 2, gjson.Get(raw, "data.requests.totalCount").Int(), raw)
		_, raw = fx.post(t, fx.ownerToken, 0, probes["cost range"], nil)
		require.EqualValues(t, 2, gjson.Get(raw, "data.usageLogs.totalCount").Int(), raw)
	})

	t.Run("without the hook cross-tenant hasXWith is still blocked while cost stays readable", func(t *testing.T) {
		fx := newTenantFixture(t)
		raw := fx.tenantPost(t, probes["victim via channel"], nil)
		require.True(t, gjson.Get(raw, "errors.0").Exists(), "cross-tenant probe must stay blocked: %s", raw)
		rawCost := fx.tenantPost(t, probes["cost range"], nil)
		require.False(t, gjson.Get(rawCost, "errors.0").Exists(), rawCost)
	})
}
