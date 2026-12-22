// 职责: 验证安全相关的 server 与 commercial 配置项的默认值和环境变量覆盖，以及它们交给 fx 的字段。
// 关联文件:
//   conf/conf.go
//   internal/server/config.go
//   internal/commercial/config.go
// 注意事项:
//   多副本部署靠 AXONHUB_SERVER_INIT_TOKEN 共用一个初始化令牌；环境变量要生效，conf.go 里必须有对应的 SetDefault。

package conf

import (
	"testing"

	"github.com/looplj/axonhub/internal/server/biz"
)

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

func TestChannelCredentialEncryptionConfig(t *testing.T) {
	cfg, _, err := loadConfig(writeTestConfig(t, ""))
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if !cfg.Commercial.EncryptChannelCredentials {
		t.Fatal("commercial.encrypt_channel_credentials must default to true")
	}

	t.Setenv("AXONHUB_COMMERCIAL_ENCRYPT_CHANNEL_CREDENTIALS", "false")
	cfg, _, err = loadConfig(writeTestConfig(t, ""))
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.Commercial.EncryptChannelCredentials {
		t.Fatal("AXONHUB_COMMERCIAL_ENCRYPT_CHANNEL_CREDENTIALS=false must turn it off, the rollback path")
	}
}

func TestRedactConfigForLog(t *testing.T) {
	orig := Config{}
	orig.DB.DSN = "postgres://user:supersecret@db:5432/app"
	orig.DB.ReadReplica.DSN = "postgres://ro:rosecret@ro:5432/app"
	orig.Cache.Redis.URL = "redis://:redissecret@redis:6379/0"
	orig.Cache.Redis.Password = "pw1"
	orig.Cache.Redis.SentinelPassword = "pw2"
	orig.Commercial.SecretKey = "commercial-secret-key"
	orig.APIServer.InitToken = "init-secret"
	orig.InitToken = "init-secret"
	orig.OIDC.Providers = []biz.OIDCProvider{{ID: "google", ClientID: "pub-id", ClientSecret: "oidc-secret"}}

	safe := redactConfigForLog(orig)
	for name, got := range map[string]string{
		"DB.DSN":                       safe.DB.DSN,
		"DB.ReadReplica.DSN":           safe.DB.ReadReplica.DSN,
		"Cache.Redis.URL":              safe.Cache.Redis.URL,
		"Cache.Redis.Password":         safe.Cache.Redis.Password,
		"Cache.Redis.SentinelPassword": safe.Cache.Redis.SentinelPassword,
		"Commercial.SecretKey":         safe.Commercial.SecretKey,
		"APIServer.InitToken":          safe.APIServer.InitToken,
		"InitToken":                    safe.InitToken,
		"OIDC.Providers[0].Secret":     safe.OIDC.Providers[0].ClientSecret,
	} {
		if got != redactedLogValue {
			t.Fatalf("%s = %q, want %q", name, got, redactedLogValue)
		}
	}
	if safe.OIDC.Providers[0].ClientID != "pub-id" {
		t.Fatalf("non-secret ClientID mutated: %q", safe.OIDC.Providers[0].ClientID)
	}
	if orig.OIDC.Providers[0].ClientSecret != "oidc-secret" {
		t.Fatalf("original OIDC provider slice was mutated: %q", orig.OIDC.Providers[0].ClientSecret)
	}
}
