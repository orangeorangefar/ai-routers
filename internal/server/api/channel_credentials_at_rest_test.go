// 职责: 测试渠道密钥落库加密后，网关转发上游时仍带明文 API Key，而库里只有密文。
// 关联文件:
//   internal/commercial/channel_credentials.go
//   internal/server/api/stream_delivery_e2e_test.go

package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/commercial"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
)

func TestGatewayForwardsDecryptedChannelKey(t *testing.T) {
	const apiKey = "sk-upstream-at-rest"
	authorization := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case authorization <- r.Header.Get("Authorization"):
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, streamDeliveryChat(12, 34, true))
	}))
	t.Cleanup(upstream.Close)

	f := newStreamDeliveryE2EFixture(t, llm.APIFormatOpenAIChatCompletion, "", false)
	cfg := commercial.DefaultConfig()
	cfg.SecretKey = strings.Repeat("ab", 32)
	commercial.DecorateEntClient(cfg, f.client)
	var err error
	f.channel, err = f.channel.Update().
		SetBaseURL(upstream.URL).
		SetEndpoints([]objects.ChannelEndpoint{{APIFormat: f.format.String(), BaseURL: upstream.URL, Transport: objects.ChannelEndpointTransportHTTP}}).
		SetCredentials(objects.ChannelCredentials{APIKey: apiKey}).
		Save(f.ctx)
	require.NoError(t, err)

	var stored []struct {
		Credentials string `json:"credentials"`
	}
	require.NoError(t, f.client.Channel.Query().Where(channel.ID(f.channel.ID)).Select(channel.FieldCredentials).Scan(f.ctx, &stored))
	require.Len(t, stored, 1)
	require.NotContains(t, stored[0].Credentials, apiKey, "the database holds ciphertext")
	require.Contains(t, stored[0].Credentials, "enc:v1:")

	f.runHTTP(t, "/v1/chat/completions")
	select {
	case got := <-authorization:
		require.Equal(t, "Bearer "+apiKey, got, "the upstream receives the plaintext key")
	default:
		t.Fatal("the upstream was not called")
	}
}
