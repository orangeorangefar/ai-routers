// 职责: 验证 OpenAPI GraphQL 的内省默认关闭，server.graphql_introspection 打开后才可用。
// 关联文件:
//   internal/server/gql/openapi/graphql.go
//   conf/conf.go

package openapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/server/gql/openapi"
)

func TestOpenAPIIntrospectionIsOptIn(t *testing.T) {
	introspect := func(env e2eEnv) string {
		payload, err := json.Marshal(map[string]any{"query": `{ __schema { queryType { name } } }`})
		require.NoError(t, err)
		req, err := http.NewRequest(http.MethodPost, env.server.URL+"/openapi/v1/graphql", bytes.NewReader(payload))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+env.saKey)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return string(body)
	}

	raw := introspect(setupE2E(t))
	require.Contains(t, gjson.Get(raw, "errors.0.message").String(), "introspection disabled", raw)

	raw = introspect(setupE2E(t, func(d *openapi.Dependencies) { d.GraphqlIntrospection = true }))
	require.Equal(t, "Query", gjson.Get(raw, "data.__schema.queryType.name").String(), raw)
}
