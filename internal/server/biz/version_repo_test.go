// 职责: 验证更新检查读取并链接 AI Routers 自己的 GitHub releases，而不是上游 looplj/axonhub。
// 关联文件:
//   internal/server/biz/version.go
// 注意事项:
//   同步上游时 version.go 容易在冲突里被换回上游地址，这个测试就是护栏。

package biz

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckForUpdateUsesAIRoutersReleases(t *testing.T) {
	var requested string
	releaseCheckTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requested = req.URL.String()
		body := `[{"tag_name":"v999.0.0","published_at":"2026-01-01T00:00:00Z"}]`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})
	t.Cleanup(func() { releaseCheckTransport = nil })

	result, err := (&SystemService{}).CheckForUpdate(t.Context(), false)
	require.NoError(t, err)
	require.Equal(t, "https://api.github.com/repos/orangeorangefar/ai-routers/releases?page=1&per_page=100", requested)
	require.Equal(t, "https://github.com/orangeorangefar/ai-routers/releases/tag/v999.0.0", result.ReleaseURL)
	require.True(t, result.HasUpdate)
}
