// 职责: 回归测试：租户不能触发渠道配额巡检和 GitHub 版本检查这两类系统级外呼。
// 关联文件:
//   internal/server/gql/system.resolvers.go
//   internal/server/gql/tenant_isolation_test.go

package gql

import (
	"testing"

	"github.com/stretchr/testify/require"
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
