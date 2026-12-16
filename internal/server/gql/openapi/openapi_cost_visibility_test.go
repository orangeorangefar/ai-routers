// 职责: 验证商业模式下 OpenAPI GraphQL 的 apiKeyQuotaUsages 不向项目 service account 暴露上游成本，其余用量字段照常返回。
// 关联文件:
//   internal/server/gql/openapi/graphql.go
//   internal/server/gql/costmask/costmask.go
//   internal/commercial/cost_visibility.go

package openapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/commercial"
	"github.com/looplj/axonhub/internal/server/gql/openapi"
)

func TestE2E_APIKeyQuotaUsages_HidesUpstreamCost(t *testing.T) {
	env := setupE2E(t, func(d *openapi.Dependencies) { d.HideUpstreamCost = commercial.HideUpstreamCost })

	code, body := gqlPost(t, env.server.URL, env.saKey, map[string]any{"id": fmt.Sprintf("gid://axonhub/APIKey/%d", env.targetID)})
	require.Equal(t, http.StatusOK, code)
	var r gqlResponse
	require.NoError(t, json.Unmarshal(body, &r))
	require.Empty(t, r.Errors, string(body))
	require.Len(t, r.Data.APIKeyQuotaUsages, 1)
	usage := r.Data.APIKeyQuotaUsages[0].Usage
	require.Equal(t, 2, usage.RequestCount, "only cost is masked")
	require.Equal(t, 300, usage.TotalTokens)
	require.Equal(t, "0", string(usage.TotalCost))
}
