// 职责: 验证告警 Webhook 投递拒绝云元数据地址，且返回的错误不带 URL 路径和查询参数。
// 关联文件:
//   internal/commercial/alert.go
//   llm/httpclient/ssrf.go

package commercial

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/httpclient"
)

func TestAlerter_RefusesMetadataWebhook(t *testing.T) {
	a := NewAlerter(staticAlertSettings("", ""))
	a.retryDelay = 0

	for _, endpoint := range []string{
		"http://169.254.169.254/latest/meta-data/iam?token=leak",
		"http://metadata.google.internal/computeMetadata/v1/?token=leak",
	} {
		err := a.post(context.Background(), endpoint, "", []byte(`{}`))
		require.ErrorIs(t, err, httpclient.ErrBlockedDestination, endpoint)
		require.NotContains(t, err.Error(), "leak")
	}
}
