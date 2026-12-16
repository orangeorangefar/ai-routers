// 职责: 为商业层 Redis 测试提供可切换客户端：设置了 AXONHUB_COMMERCIAL_TEST_REDIS_URL 时连真实 Redis（并清空测试 DB），否则回落 miniredis。
// 关联文件:
//   internal/commercial/reservation.go
//   internal/commercial/ratelimit.go
//   internal/commercial/billing_reserve_test.go
//   internal/commercial/commercial_test.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   只给正常路径测试使用；需要关闭实例做故障注入的测试应继续直接调用 miniredis.RunT。
//   AXONHUB_COMMERCIAL_TEST_REDIS_URL 必须指向专用测试库，测试前后会执行 FlushDB。

package commercial

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

const testRedisURLEnv = "AXONHUB_COMMERCIAL_TEST_REDIS_URL"

func newTestRedisClient(t *testing.T) *redis.Client {
	t.Helper()
	if raw := strings.TrimSpace(os.Getenv(testRedisURLEnv)); raw != "" {
		opts, err := redis.ParseURL(raw)
		require.NoError(t, err, "parse %s", testRedisURLEnv)
		client := redis.NewClient(opts)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		require.NoError(t, client.FlushDB(ctx).Err())
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cleanCancel()
			_ = client.FlushDB(cleanCtx).Err()
			_ = client.Close()
		})
		return client
	}
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client
}
