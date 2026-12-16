// 职责: 定义商业化扩展模块的配置结构、默认值及公开品牌配置对象。
// 关联文件:
//   conf/conf.go
//   internal/commercial/fx_module.go
//   internal/commercial/service_settings.go
//   internal/commercial/billing.go

package commercial

import "time"

// Config controls startup defaults for the commercial layer.
// Runtime settings persisted in commercial_settings override these defaults
// once an administrator saves changes from the Commercial Admin console.
type Config struct {
	Enabled bool `conf:"enabled" yaml:"enabled" json:"enabled"`

	// White-label brand defaults (configurable at runtime in Admin Console).
	BrandName          string `conf:"brand_name" yaml:"brand_name" json:"brand_name"`
	BrandNameZh        string `conf:"brand_name_zh" yaml:"brand_name_zh" json:"brand_name_zh"`
	BrandTagline       string `conf:"brand_tagline" yaml:"brand_tagline" json:"brand_tagline"`
	BrandTaglineZh     string `conf:"brand_tagline_zh" yaml:"brand_tagline_zh" json:"brand_tagline_zh"`
	BrandDescription   string `conf:"brand_description" yaml:"brand_description" json:"brand_description"`
	BrandDescriptionZh string `conf:"brand_description_zh" yaml:"brand_description_zh" json:"brand_description_zh"`
	BrandLogoURL       string `conf:"brand_logo_url" yaml:"brand_logo_url" json:"brand_logo_url"`
	SupportEmail       string `conf:"support_email" yaml:"support_email" json:"support_email"`
	DocsURL            string `conf:"docs_url" yaml:"docs_url" json:"docs_url"`
	PublicAPIBaseURL   string `conf:"public_api_base_url" yaml:"public_api_base_url" json:"public_api_base_url"`

	// Registration & billing policy defaults.
	AllowSelfRegistration    bool          `conf:"allow_self_registration" yaml:"allow_self_registration" json:"allow_self_registration"`
	EnforceBilling           bool          `conf:"enforce_billing" yaml:"enforce_billing" json:"enforce_billing"`
	EnforceForOwners         bool          `conf:"enforce_for_owners" yaml:"enforce_for_owners" json:"enforce_for_owners"`
	DefaultCurrency          string        `conf:"default_currency" yaml:"default_currency" json:"default_currency"`
	CNYPerUSD                float64       `conf:"cny_per_usd" yaml:"cny_per_usd" json:"cny_per_usd"`
	SellPriceMultiplier      float64       `conf:"sell_price_multiplier" yaml:"sell_price_multiplier" json:"sell_price_multiplier"`
	FallbackPer1KMicroUSD    int64         `conf:"fallback_per_1k_micro_usd" yaml:"fallback_per_1k_micro_usd" json:"fallback_per_1k_micro_usd"`
	WelcomeCreditMicroUSD    int64         `conf:"welcome_credit_micro_usd" yaml:"welcome_credit_micro_usd" json:"welcome_credit_micro_usd"`
	MinReserveMicroUSD       int64         `conf:"min_reserve_micro_usd" yaml:"min_reserve_micro_usd" json:"min_reserve_micro_usd"`
	InflightTTL              time.Duration `conf:"inflight_ttl" yaml:"inflight_ttl" json:"inflight_ttl"`
	RegisterRateLimitPerHour int           `conf:"register_rate_limit_per_hour" yaml:"register_rate_limit_per_hour" json:"register_rate_limit_per_hour"`

	// Referral rebate defaults.
	InviteRebateEnabled bool    `conf:"invite_rebate_enabled" yaml:"invite_rebate_enabled" json:"invite_rebate_enabled"`
	InviteRebateMode    string  `conf:"invite_rebate_mode" yaml:"invite_rebate_mode" json:"invite_rebate_mode"` // "percent" | "fixed"
	InviteRebatePercent float64 `conf:"invite_rebate_percent" yaml:"invite_rebate_percent" json:"invite_rebate_percent"`
	InviteRebateFixed   int64   `conf:"invite_rebate_fixed_micro_usd" yaml:"invite_rebate_fixed_micro_usd" json:"invite_rebate_fixed_micro_usd"`

	// MigrationTimeout bounds the commercial schema migrations at startup; zero means 30 minutes. A migration
	// cut off by it rolls back and runs again on the next start, so it must cover the largest table's DDL.
	MigrationTimeout time.Duration `conf:"migration_timeout" yaml:"migration_timeout" json:"migration_timeout"`

	// EnableSandboxPayment exposes a deterministic test payment gateway for local dev / CI.
	// Always keep false in production: false locks sandbox payment off whatever the runtime settings say.
	EnableSandboxPayment bool `conf:"enable_sandbox_payment" yaml:"enable_sandbox_payment" json:"enable_sandbox_payment"`

	// SecretKey encrypts commercial secrets at rest: 64-char hex or base64 of 32 bytes, e.g. from
	// `openssl rand -hex 32`; any other value is hashed once with SHA-256. Set it via
	// AXONHUB_COMMERCIAL_SECRET_KEY; config preview never prints it.
	SecretKey string `conf:"secret_key" yaml:"-" json:"-"`

	// Work-stream regions: each stream appends only under its own heading.
	// billing
	// SettlementGrace is how long a finished request waits for its usage to settle before it is charged by estimate.
	SettlementGrace time.Duration `conf:"settlement_grace" yaml:"settlement_grace" json:"settlement_grace"`
	// The reconcile job settles, every ReconcileInterval, up to ReconcileBatch usage logs per page from the last
	// ReconcileWindow that the request path left unsettled.
	ReconcileInterval time.Duration `conf:"reconcile_interval" yaml:"reconcile_interval" json:"reconcile_interval"`
	ReconcileBatch    int           `conf:"reconcile_batch" yaml:"reconcile_batch" json:"reconcile_batch"`
	ReconcileWindow   time.Duration `conf:"reconcile_window" yaml:"reconcile_window" json:"reconcile_window"`

	// payments

	// security
	// EncryptChannelCredentials seals channel API keys, OAuth tokens and service-account JSON at rest
	// with SecretKey, and does nothing without one. false stores them in plaintext and decrypts the
	// rows already sealed: the way to roll back, or to upgrade replicas one at a time before enabling it.
	EncryptChannelCredentials bool `conf:"encrypt_channel_credentials" yaml:"encrypt_channel_credentials" json:"encrypt_channel_credentials"`
	// RequireRedis fails startup instead of falling back to in-memory reservations and rate limiters
	// when commercial.enabled is true and Redis is unconfigured or unreachable. Enable in multi-replica deployments.
	RequireRedis bool `conf:"require_redis" yaml:"require_redis" json:"require_redis"`

	// accounts
}

const defaultCNYPerUSD = 7.2

// DefaultConfig returns sensible defaults for the AI Routers bilingual commercial gateway.
func DefaultConfig() Config {
	return Config{
		Enabled:                  true,
		BrandName:                "AI Routers",
		BrandNameZh:              "AI Routers",
		BrandTagline:             "One API key for many model providers.",
		BrandTaglineZh:           "一个 API Key 接入多家大模型。",
		BrandDescription:         "One API key for OpenAI, Claude, Gemini, DeepSeek and more, compatible with the SDKs you already use. Requests can be routed and retried across several channels, and each call reserves funds before it runs and is settled on actual usage.",
		BrandDescriptionZh:       "一个 API Key 调用 OpenAI、Claude、Gemini、DeepSeek 等模型，兼容现有 SDK。请求可以在多个渠道之间路由和重试；每次调用前预留额度，完成后按实际用量结算。",
		SupportEmail:             "", // no default: the operator sets a mailbox on a domain they own
		AllowSelfRegistration:    true,
		EnforceBilling:           true,
		EnforceForOwners:         false,
		DefaultCurrency:          "CNY",
		CNYPerUSD:                defaultCNYPerUSD,
		SellPriceMultiplier:      1.2,
		FallbackPer1KMicroUSD:    1000,  // $0.001 / 1K tokens when upstream model price is unset
		WelcomeCreditMicroUSD:    0,     // no sign-up credit unless the operator sets one
		MinReserveMicroUSD:       10000, // $0.01 atomic inflight reservation per concurrent request
		InflightTTL:              5 * time.Minute,
		RegisterRateLimitPerHour: 5,
		InviteRebateEnabled:      true,
		InviteRebateMode:         "percent",
		InviteRebatePercent:      10.0,
		InviteRebateFixed:        0,
		EnableSandboxPayment:     false,
		MigrationTimeout:         30 * time.Minute,

		// Work-stream regions: each stream appends only under its own heading.
		// billing
		SettlementGrace:   2 * time.Minute,
		ReconcileInterval: 5 * time.Minute,
		ReconcileBatch:    500,
		ReconcileWindow:   48 * time.Hour,

		// payments

		// security
		EncryptChannelCredentials: true,

		// accounts
	}
}
