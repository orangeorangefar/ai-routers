// 职责: 验证 admin GraphQL 的加固：内省默认关闭、server.graphql_introspection 打开后可用，超过复杂度上限的操作被拒绝。
// 关联文件:
//   internal/server/gql/graphql.go
//   conf/conf.go

package gql

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const introspectionQuery = `{ __schema { queryType { name } } }`

func TestAdminGraphqlIntrospectionIsOptIn(t *testing.T) {
	t.Run("disabled by default", func(t *testing.T) {
		fx := newTenantFixture(t)
		_, raw := fx.post(t, fx.ownerToken, 0, introspectionQuery, nil)
		require.Contains(t, gjson.Get(raw, "errors.0.message").String(), "introspection disabled", raw)
		require.False(t, gjson.Get(raw, "data.__schema").IsObject(), raw)

		_, raw = fx.post(t, fx.ownerToken, 0, `{ __typename }`, nil)
		require.Equal(t, "Query", gjson.Get(raw, "data.__typename").String(), "__typename is not introspection: %s", raw)
	})

	t.Run("enabled by server.graphql_introspection", func(t *testing.T) {
		fx := newTenantFixture(t, func(d *Dependencies) { d.GraphqlIntrospection = true })
		_, raw := fx.post(t, fx.ownerToken, 0, introspectionQuery, nil)
		require.Equal(t, "Query", gjson.Get(raw, "data.__schema.queryType.name").String(), raw)
	})
}

func TestAdminGraphqlComplexityLimit(t *testing.T) {
	fx := newTenantFixture(t)
	aliases := func(n int) string {
		var b strings.Builder
		b.WriteString("{")
		for i := range n {
			fmt.Fprintf(&b, " a%d: __typename", i)
		}
		b.WriteString(" }")
		return b.String()
	}

	_, raw := fx.post(t, fx.ownerToken, 0, aliases(adminGraphqlComplexityLimit), nil)
	require.False(t, gjson.Get(raw, "errors").Exists(), raw)

	_, raw = fx.post(t, fx.ownerToken, 0, aliases(adminGraphqlComplexityLimit+1), nil)
	require.Contains(t, gjson.Get(raw, "errors.0.message").String(), "exceeds the limit of 500", raw)
	require.False(t, gjson.Get(raw, "data.a0").Exists(), raw)
}
