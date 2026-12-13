// 职责: 验证拉取模型列表时，带出站守卫的客户端拒绝云元数据地址，直连和渠道代理两条路径都不会发出请求。
// 关联文件:
//   internal/server/biz/model_fetcher.go
//   llm/httpclient/ssrf.go
//   internal/server/dependencies/fx_module.go

package biz

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/httpclient"
)

func TestModelFetcherRefusesMetadataTargets(t *testing.T) {
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"leaked","object":"model"}]}`))
	}))
	defer proxy.Close()
	fetcher := NewModelFetcher(httpclient.NewHttpClient(httpclient.WithOutboundGuard(true)), nil)

	for name, input := range map[string]FetchModelsInput{
		"direct": {ChannelType: "openai", BaseURL: "http://169.254.169.254/v1", APIKey: lo.ToPtr("sk-test")},
		"proxied": {
			ChannelType: "openai", BaseURL: "http://169.254.169.254/v1", APIKey: lo.ToPtr("sk-test"),
			Proxy: &httpclient.ProxyConfig{Type: httpclient.ProxyTypeURL, URL: proxy.URL},
		},
	} {
		result, err := fetcher.FetchModels(t.Context(), input)
		require.NoError(t, err, name)
		require.Empty(t, result.Models, name)
		require.NotNil(t, result.Error, name)
		require.Contains(t, *result.Error, httpclient.ErrBlockedDestination.Error(), name)
	}
	require.Zero(t, hits.Load(), "the proxy must never be asked to fetch a metadata URL")
}
