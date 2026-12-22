// 职责: 验证共享 HTTP 客户端（渠道、模型拉取、配额检查、Webhook 共用）始终拒绝云元数据地址，内网是否放行跟随配置。
// 关联文件:
//   internal/server/dependencies/fx_module.go
//   llm/httpclient/ssrf.go

package dependencies

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/httpclient"
)

func TestSharedHttpClientGuardsOutboundTargets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()

	for _, allowPrivate := range []bool{true, false} {
		client := NewHttpClient(NewHttpClientParams{AllowPrivateNetworks: allowPrivate}).GetNativeClient()

		_, err := client.Get("http://169.254.169.254/latest/meta-data/")
		require.ErrorIs(t, err, httpclient.ErrBlockedDestination)

		resp, err := client.Get(srv.URL)
		if allowPrivate {
			require.NoError(t, err, "loopback channels stay reachable by default")
			_ = resp.Body.Close()
		} else {
			require.ErrorIs(t, err, httpclient.ErrBlockedDestination)
		}
	}
}
