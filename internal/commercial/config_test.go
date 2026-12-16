// 职责: 测试商业配置能由 AXONHUB_COMMERCIAL_* 环境变量注入，且 secret_key 不会出现在配置预览输出中。
// 关联文件:
//   internal/commercial/config.go
//   conf/conf.go
//   cmd/axonhub/main.go

package commercial_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/looplj/axonhub/conf"
)

func TestCommercialConfigFromEnvironment(t *testing.T) {
	t.Cleanup(func() { conf.SetConfigFile("") })
	t.Setenv("AXONHUB_COMMERCIAL_SECRET_KEY", "env-commercial-secret")
	t.Setenv("AXONHUB_COMMERCIAL_REGISTER_RATE_LIMIT_PER_HOUR", "9")

	path := filepath.Join(t.TempDir(), "config.yml")
	require.NoError(t, os.WriteFile(path, []byte("commercial:\n  enabled: true\n"), 0o600))
	conf.SetConfigFile(path)

	cfg, _, err := conf.NewLoader()
	require.NoError(t, err)
	require.Equal(t, "env-commercial-secret", cfg.Commercial.SecretKey)
	require.Equal(t, 9, cfg.Commercial.RegisterRateLimitPerHour)

	y, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(y), "env-commercial-secret")
	j, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(j), "env-commercial-secret")
}
