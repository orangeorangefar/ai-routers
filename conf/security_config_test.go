// 职责: 验证安全相关的 server 配置项的默认值和环境变量覆盖，以及它们交给 fx 命名值的字段。
// 关联文件:
//   conf/conf.go
//   internal/server/config.go
// 注意事项:
//   多副本部署靠 AXONHUB_SERVER_INIT_TOKEN 共用一个初始化令牌；环境变量要生效，conf.go 里必须有对应的 SetDefault。

package conf

import "testing"

func TestSecurityConfigDefaults(t *testing.T) {
	cfg, _, err := loadConfig(writeTestConfig(t, ""))
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if !cfg.AllowPrivateNets || cfg.GQLIntrospection || cfg.InitToken != "" {
		t.Fatalf("defaults: allow private networks %v, introspection %v, init token %q; want true, false, empty",
			cfg.AllowPrivateNets, cfg.GQLIntrospection, cfg.InitToken)
	}
}

func TestSecurityConfigFromEnvironment(t *testing.T) {
	t.Setenv("AXONHUB_SERVER_OUTBOUND_ALLOW_PRIVATE_NETWORKS", "false")
	t.Setenv("AXONHUB_SERVER_GRAPHQL_INTROSPECTION", "true")
	t.Setenv("AXONHUB_SERVER_INIT_TOKEN", "  shared-by-every-replica  ")

	cfg, _, err := loadConfig(writeTestConfig(t, ""))
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.AllowPrivateNets || !cfg.GQLIntrospection || cfg.InitToken != "shared-by-every-replica" {
		t.Fatalf("from env: allow private networks %v, introspection %v, init token %q; want false, true, trimmed token",
			cfg.AllowPrivateNets, cfg.GQLIntrospection, cfg.InitToken)
	}
}
