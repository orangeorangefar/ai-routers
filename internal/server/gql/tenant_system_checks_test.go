// 职责: 回归测试：租户不能触发渠道配额巡检、GitHub 版本检查和提示词防护正则预览这类系统级操作。
// 关联文件:
//   internal/server/gql/system.resolvers.go
//   internal/server/biz/prompt_protection_preview.go
//   internal/server/gql/tenant_isolation_test.go

package gql

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestTenantCannotTriggerSystemChecks(t *testing.T) {
	fx := newTenantFixture(t)

	raw := fx.tenantPost(t, `mutation { checkProviderQuotas }`, nil)
	requireDenied(t, raw, "checkProviderQuotas")
	require.Contains(t, raw, "permission denied")

	// Denied before any request to GitHub is made.
	raw = fx.tenantPost(t, `{ checkForUpdate(includeBeta: false) { latestVersion } }`, nil)
	requireDenied(t, raw, "checkForUpdate")
	require.Contains(t, raw, "does not have required scope read_settings")
}

func TestTenantCannotRunPromptProtectionPreview(t *testing.T) {
	fx := newTenantFixture(t, func(d *Dependencies) {
		d.PromptProtectionRuleService = biz.NewPromptProtectionRuleService(biz.PromptProtectionRuleServiceParams{
			CacheConfig: xcache.Config{Mode: xcache.ModeMemory}, Ent: d.Ent,
		})
		t.Cleanup(d.PromptProtectionRuleService.Stop)
	})
	query := `mutation($p: String!) { previewPromptProtectionRule(input: {pattern: $p, testText: "card 4111", settings: {action: mask, replacement: "[x]", scopes: [user]}}) { result hasMatch } }`

	// The pattern is never compiled for a tenant, so a backtracking-heavy one cannot pin a CPU.
	raw := fx.tenantPost(t, query, map[string]any{"p": `(a+)+$`})
	requireDenied(t, raw, "previewPromptProtectionRule")
	require.Contains(t, raw, "does not have required scope read_channels")

	_, raw = fx.post(t, fx.ownerToken, 0, query, map[string]any{"p": `\d+`})
	require.False(t, gjson.Get(raw, "errors").Exists(), raw)
	require.Equal(t, "card [x]", gjson.Get(raw, "data.previewPromptProtectionRule.result").String(), raw)
}
