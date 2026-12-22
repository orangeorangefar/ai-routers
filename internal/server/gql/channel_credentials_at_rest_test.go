// 职责: 用真实 /admin/graphql 请求验证渠道密钥落库加密后：updateChannel 落库为密文并返回明文，系统 Owner 读到明文，租户的渠道列表既不含明文也不含密文。
// 关联文件:
//   internal/commercial/channel_credentials.go
//   internal/server/gql/tenant_isolation_test.go

package gql

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/commercial"
	"github.com/looplj/axonhub/internal/ent/channel"
)

func TestChannelCredentialsSealedAtRestReadPlainThroughGraphQL(t *testing.T) {
	const apiKey = "sk-rotated-at-rest"
	cfg := commercial.DefaultConfig()
	cfg.SecretKey = strings.Repeat("ab", 32)
	fx := newTenantFixture(t, func(d *Dependencies) { commercial.DecorateEntClient(cfg, d.Ent) })
	ch, err := fx.db.Channel.Query().Only(fx.setupCtx)
	require.NoError(t, err)
	require.Equal(t, "sk-upstream-secret", ch.Credentials.APIKey, "rows written before encryption still read")

	status, body := fx.post(t, fx.ownerToken, 0, `mutation($id:ID!,$i:UpdateChannelInput!){updateChannel(id:$id,input:$i){id credentials{apiKeys}}}`,
		map[string]any{"id": fmt.Sprintf("gid://axonhub/Channel/%d", ch.ID), "i": map[string]any{"credentials": map[string]any{"apiKey": apiKey}}})
	require.Equal(t, http.StatusOK, status, body)
	require.False(t, gjson.Get(body, "errors.0").Exists(), body)
	// The resolver lists a non-OAuth channel's keys under apiKeys, as before encryption.
	require.Equal(t, apiKey, gjson.Get(body, "data.updateChannel.credentials.apiKeys.0").String(), body)

	var stored []struct {
		Credentials string `json:"credentials"`
	}
	require.NoError(t, fx.db.Channel.Query().Select(channel.FieldCredentials).Scan(fx.setupCtx, &stored))
	require.Len(t, stored, 1)
	require.NotContains(t, stored[0].Credentials, apiKey)
	require.Contains(t, stored[0].Credentials, "enc:v1:")

	_, body = fx.post(t, fx.ownerToken, 0, `{ channels(first: 5) { edges { node { name credentials { apiKeys } } } } }`, nil)
	require.Equal(t, apiKey, gjson.Get(body, "data.channels.edges.0.node.credentials.apiKeys.0").String(), body)

	raw := fx.tenantPost(t, `{ allChannelSummarys { name } }`, nil)
	require.Equal(t, "upstream", gjson.Get(raw, "data.allChannelSummarys.0.name").String(), raw)
	require.NotContains(t, raw, apiKey)
	require.NotContains(t, raw, "enc:v1:")
}
