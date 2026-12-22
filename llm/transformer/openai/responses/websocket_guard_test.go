// 职责: 验证 Responses WebSocket 执行器沿用内层 HTTP 客户端的出站守卫，拨号和代理两条路径都拒绝云元数据地址。
// 关联文件:
//   llm/transformer/openai/responses/websocket_executor.go
//   llm/httpclient/ssrf.go

package responses

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/httpclient"
)

func TestWebSocketExecutorKeepsOutboundGuard(t *testing.T) {
	executor := NewWebSocketExecutor(httpclient.NewHttpClient(httpclient.WithOutboundGuard(true)))

	_, err := executor.transport.DialContext(context.Background(), "tcp", "169.254.169.254:443")
	require.ErrorIs(t, err, httpclient.ErrBlockedDestination)
	_, err = executor.transport.Proxy(&http.Request{URL: mustParseURL(t, "wss://169.254.169.254/v1/responses")})
	require.ErrorIs(t, err, httpclient.ErrBlockedDestination)
}
