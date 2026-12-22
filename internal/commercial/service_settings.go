// 职责: 读取（10 秒内存缓存）、脱敏返回与校验保存商业运行时设置，secretFields 落库加密、读出解密。
// 关联文件:
//   internal/commercial/store_settings.go
//   internal/commercial/models.go
//   internal/commercial/config.go
//   internal/commercial/secretbox.go
//   internal/commercial/service_audit.go
// 注意事项:
//   secretFields 列出的密钥在管理端读取时脱敏为 "***"，更新时遇到 "***" 自动保留原值；新增密钥设置必须加入该列表。
//   secretFields 只在落库时加密（saveSettings），loadSettings 读出后立即解密，内存和缓存里都是明文。
//   saveSettings 加密的是浅拷贝，secretFields 只能指向 RuntimeSettings 的值字段（不能经过指针或 map），否则缓存里的明文会被改成密文。
//   解密失败时 loadSettings 报错并告警，整份设置不可用（计费随之失败关闭），绝不把密钥当成空值继续运行。
//   以 "enc:v1:" 开头的密钥输入会被拒绝：Encrypt 会把它当成密文原样落库，之后整份设置都读不出来。
//   DB 中存在设置后整体以 DB 为准，配置文件只在首次保存前提供默认值；applyServerLocks 锁定的字段例外，
//   由服务器配置强制（commercial.enable_sandbox_payment=false 时沙箱支付恒为关闭），读设置必须经过 GetSettings；
//   只有 UpdateSettings 用 loadSettings 取库中原值，审计比对的是实际写入的变化。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/log"
)

const secretMaskPlaceholder = "***"

// secretFields lists every secret in RuntimeSettings: masked as "***" for the Admin UI and kept when "***"
// is saved back. Add new secret settings here.
func (rs *RuntimeSettings) secretFields() []*string {
	p := &rs.Payment
	return []*string{
		&p.EasyPayKey, &p.AlipayPrivateKey, &p.AlipayPublicKey, &p.WechatAPIv3Key,
		&p.WechatPrivateKey, &p.WechatPlatformPub, &p.StripeSecretKey, &p.StripeWebhookSecret,
		&rs.AlertWebhookSecret,
		&rs.AlertWebhookURL, // chat webhooks carry their token in the URL

		// Work-stream regions: each stream appends only under its own heading.
		// billing

		// payments
		&p.WechatPublicKey,
		&p.NowPaymentsAPIKey,
		&p.NowPaymentsIPNSecret,

		// security

		// accounts
		&rs.SMTPPassword,
		&rs.TurnstileSecretKey,
	}
}

func (s *Service) defaultRuntimeSettings() *RuntimeSettings {
	return &RuntimeSettings{
		BrandName:             s.cfg.BrandName,
		BrandNameZh:           s.cfg.BrandNameZh,
		BrandTagline:          s.cfg.BrandTagline,
		BrandTaglineZh:        s.cfg.BrandTaglineZh,
		BrandDescription:      s.cfg.BrandDescription,
		BrandDescriptionZh:    s.cfg.BrandDescriptionZh,
		BrandLogoURL:          s.cfg.BrandLogoURL,
		SupportEmail:          s.cfg.SupportEmail,
		DocsURL:               s.cfg.DocsURL,
		PublicAPIBaseURL:      s.cfg.PublicAPIBaseURL,
		PublicWebBaseURL:      s.publicURL,
		AllowSelfRegistration: s.cfg.AllowSelfRegistration,
		EnforceBilling:        s.cfg.EnforceBilling,
		EnforceForOwners:      s.cfg.EnforceForOwners,
		DefaultCurrency:       s.cfg.DefaultCurrency,
		CNYPerUSD:             s.cfg.CNYPerUSD,
		SellPriceMultiplier:   s.cfg.SellPriceMultiplier,
		FallbackPer1KMicroUSD: s.cfg.FallbackPer1KMicroUSD,
		WelcomeCreditMicroUSD: s.cfg.WelcomeCreditMicroUSD,
		MinReserveMicroUSD:    s.cfg.MinReserveMicroUSD,
		InviteRebateEnabled:   s.cfg.InviteRebateEnabled,
		InviteRebateMode:      s.cfg.InviteRebateMode,
		InviteRebatePercent:   s.cfg.InviteRebatePercent,
		InviteRebateFixed:     s.cfg.InviteRebateFixed,
		Payment: PaymentProviderSettings{
			SandboxEnabled: s.cfg.EnableSandboxPayment,
		},
	}
}

// GetSettings returns the effective runtime settings: the stored settings with server locks applied.
// Every reader goes through here, so a locked field cannot be switched on from the database.
func (s *Service) GetSettings(ctx context.Context) (*RuntimeSettings, error) {
	rs, err := s.loadSettings(ctx)
	if err != nil {
		return nil, err
	}
	s.applyServerLocks(rs)
	return rs, nil
}

// LockedByServer returns the JSON paths of settings the server config currently forces.
func (s *Service) LockedByServer() []string {
	return s.applyServerLocks(&RuntimeSettings{})
}

// applyServerLocks forces the settings locked by the server config and returns their JSON paths.
// commercial.enable_sandbox_payment=false keeps sandbox payment off whatever the stored setting says.
func (s *Service) applyServerLocks(rs *RuntimeSettings) []string {
	locked := []string{}
	if !s.cfg.EnableSandboxPayment {
		rs.Payment.SandboxEnabled = false
		locked = append(locked, "payment.sandbox_enabled")
	}
	return locked
}

// loadSettings returns a copy of the stored runtime settings, cached in memory for 10 seconds.
func (s *Service) loadSettings(ctx context.Context) (*RuntimeSettings, error) {
	s.settingsMu.RLock()
	if s.cachedSettings != nil && time.Since(s.settingsLoaded) < 10*time.Second {
		cp := *s.cachedSettings
		s.settingsMu.RUnlock()
		return &cp, nil
	}
	s.settingsMu.RUnlock()

	stored, err := s.store.LoadRuntimeSettings(ctx)
	if err != nil {
		return nil, err
	}
	var merged *RuntimeSettings
	if stored != nil {
		if err := s.decryptSecrets(stored); err != nil {
			s.alerter.Notify(ctx, "settings_decrypt_failed", "runtime_settings", map[string]any{"error": err.Error()})
			return nil, fmt.Errorf("load commercial settings: %w", err)
		}
		merged = stored
		// Apply safe fallbacks for zero numeric values.
		if merged.CNYPerUSD <= 0 {
			merged.CNYPerUSD = defaultCNYPerUSD
		}
		if merged.SellPriceMultiplier <= 0 {
			merged.SellPriceMultiplier = 1.0
		}
		if merged.DefaultCurrency == "" {
			merged.DefaultCurrency = "CNY"
		}
		if merged.BrandName == "" {
			merged.BrandName = s.cfg.BrandName
		}
		if merged.BrandNameZh == "" {
			merged.BrandNameZh = s.cfg.BrandNameZh
		}
		if merged.PublicWebBaseURL == "" {
			merged.PublicWebBaseURL = s.publicURL
		}
	} else {
		merged = s.defaultRuntimeSettings()
	}

	s.settingsMu.Lock()
	cp := *merged
	s.cachedSettings = &cp
	s.settingsLoaded = time.Now()
	s.settingsMu.Unlock()

	return merged, nil
}

// backfillSettingsSecretsHook encrypts any legacy plaintext secret fields in commercial_settings once on startup
// when commercial.secret_key is configured, instead of waiting for an operator to re-save settings.
func backfillSettingsSecretsHook(lc fx.Lifecycle, svc *Service) {
	if svc == nil || !svc.cfg.Enabled || !svc.secrets.Enabled() {
		return
	}
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			if err := svc.backfillSettingsSecrets(ctx); err != nil {
				log.Warn(ctx, "backfill commercial settings encryption failed", log.Cause(err))
			}
			return nil
		},
	})
}

func (s *Service) backfillSettingsSecrets(ctx context.Context) error {
	if !s.secrets.Enabled() || s.store == nil {
		return nil
	}
	stored, err := s.store.LoadRuntimeSettings(ctx)
	if err != nil || stored == nil {
		return err
	}
	needsSeal := false
	for _, f := range stored.secretFields() {
		if *f != "" && !strings.HasPrefix(*f, secretBoxPrefix) {
			needsSeal = true
			break
		}
	}
	if !needsSeal {
		return nil
	}
	if err := s.decryptSecrets(stored); err != nil {
		return err
	}
	return s.saveSettings(ctx, stored)
}

// decryptSecrets opens the secret fields of settings read from the database, in place. Legacy plaintext
// passes through; a value that cannot be decrypted is an error, never an empty secret.
func (s *Service) decryptSecrets(rs *RuntimeSettings) error {
	for _, f := range rs.secretFields() {
		plain, err := s.secrets.Decrypt(*f)
		if err != nil {
			return err
		}
		*f = plain
	}
	return nil
}

// saveSettings stores rs with every secret field encrypted; rs itself keeps the plaintext.
func (s *Service) saveSettings(ctx context.Context, rs *RuntimeSettings) error {
	sealed := *rs
	for _, f := range sealed.secretFields() {
		enc, err := s.secrets.Encrypt(*f)
		if err != nil {
			return fmt.Errorf("encrypt commercial secret: %w", err)
		}
		*f = enc
	}
	return s.store.SaveRuntimeSettings(ctx, &sealed)
}

// alertSettings feeds the Alerter: when the settings cannot be read it falls back to the last settings
// loaded, so the alert about that very outage still reaches the webhook.
func (s *Service) alertSettings(ctx context.Context) (*RuntimeSettings, error) {
	rs, err := s.GetSettings(ctx)
	if err == nil {
		return rs, nil
	}
	s.settingsMu.RLock()
	defer s.settingsMu.RUnlock()
	if s.cachedSettings == nil {
		return nil, err
	}
	cp := *s.cachedSettings
	s.applyServerLocks(&cp)
	return &cp, nil
}

// GetMaskedSettings returns settings safe to serialize to the Admin UI without leaking raw payment secrets.
func (s *Service) GetMaskedSettings(ctx context.Context) (*RuntimeSettings, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	masked := *rs
	for _, f := range masked.secretFields() {
		if strings.TrimSpace(*f) != "" {
			*f = secretMaskPlaceholder
		} else {
			*f = ""
		}
	}
	return &masked, nil
}

// UpdateSettings saves updated commercial settings while preserving masked secrets.
func (s *Service) UpdateSettings(ctx context.Context, incoming RuntimeSettings) (*RuntimeSettings, error) {
	// Compare with the stored settings, not GetSettings: server locks rewrite the effective values, and
	// the audit diff must describe what is actually written.
	current, err := s.loadSettings(ctx)
	if err != nil {
		return nil, err
	}

	preserveSecret := func(newVal, oldVal string) string {
		trimmed := strings.TrimSpace(newVal)
		if trimmed == secretMaskPlaceholder {
			return oldVal
		}
		return trimmed
	}

	in, cur := incoming.secretFields(), current.secretFields()
	for i := range in {
		*in[i] = preserveSecret(*in[i], *cur[i])
		if strings.HasPrefix(*in[i], secretBoxPrefix) {
			return nil, fmt.Errorf("%w: a secret setting must not start with %q", ErrInvalidInput, secretBoxPrefix)
		}
	}

	if err := normalizeCoreSettings(&incoming); err != nil {
		return nil, err
	}

	// Work-stream regions: each stream appends only under its own heading.
	// billing
	incoming.DefaultMaxOutputTokens = max(incoming.DefaultMaxOutputTokens, 0)
	incoming.MaxInflightPerUser = max(incoming.MaxInflightPerUser, 0)
	if incoming.QuotaTimezone = strings.TrimSpace(incoming.QuotaTimezone); incoming.QuotaTimezone != "" { // "": Asia/Shanghai
		if _, err := time.LoadLocation(incoming.QuotaTimezone); err != nil || strings.EqualFold(incoming.QuotaTimezone, "Local") {
			return nil, fmt.Errorf("%w: quota_timezone must be an IANA time zone such as Asia/Shanghai", ErrInvalidInput)
		}
	}
	if incoming.DefaultDailySpendCapMicro < 0 || incoming.DefaultRPMPerUser < 0 {
		return nil, fmt.Errorf("%w: default_daily_spend_cap_micro and default_rpm_per_user must not be negative", ErrInvalidInput)
	}
	if incoming.MaxChargePerCallMicro != nil && *incoming.MaxChargePerCallMicro < 0 {
		return nil, fmt.Errorf("%w: max_charge_per_call_micro must not be negative", ErrInvalidInput)
	}

	// payments
	// Unchanged payment settings skip the checks, so values saved before them keep working. The admin page
	// sends back what GetSettings showed, with server locks applied, so that counts as unchanged too.
	shown := *current
	s.applyServerLocks(&shown)
	if incoming.Payment != current.Payment && incoming.Payment != shown.Payment {
		if err := validatePaymentSettings(&incoming.Payment); err != nil {
			return nil, err
		}
	}
	if err := validateRebateSettings(&incoming); err != nil {
		return nil, err
	}
	if err := validateTopupLimitSettings(&incoming); err != nil {
		return nil, err
	}

	// security

	// accounts
	if err := normalizeSMTPSettings(&incoming); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	if incoming.EmailVerificationRequired && !smtpConfigured(&incoming) {
		return nil, fmt.Errorf("%w: email_verification_required needs smtp_host and smtp_from", ErrInvalidInput)
	}
	if err := normalizeCaptchaSettings(&incoming); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	switch incoming.RegistrationMode = strings.TrimSpace(incoming.RegistrationMode); incoming.RegistrationMode {
	case "", RegistrationOpen, RegistrationInviteOnly, RegistrationClosed:
	default:
		return nil, fmt.Errorf("%w: registration_mode must be open, invite_only or closed", ErrInvalidInput)
	}
	if err := normalizeSiteInfo(&incoming); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	if err := normalizeModerationSettings(&incoming); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	if incoming.ModerationHitRetentionDays != nil && (*incoming.ModerationHitRetentionDays < 0 || *incoming.ModerationHitRetentionDays > 3650) {
		return nil, fmt.Errorf("%w: moderation_hit_retention_days must be between 0 and 3650", ErrInvalidInput)
	}

	if err := s.saveSettings(ctx, &incoming); err != nil {
		return nil, err
	}

	// Also sync BrandName into AxonHub SystemService when available so core UI stays consistent.
	if s.systemService != nil && strings.TrimSpace(incoming.BrandName) != "" {
		_ = authz.RunWithSystemBypassVoid(ctx, "commercial-sync-brand", func(bctx context.Context) error {
			return s.systemService.SetBrandName(bctx, incoming.BrandName)
		})
	}

	s.settingsMu.Lock()
	cp := incoming
	if cp.PublicWebBaseURL == "" {
		cp.PublicWebBaseURL = s.publicURL
	}
	s.cachedSettings = &cp
	s.settingsLoaded = time.Now()
	s.settingsMu.Unlock()

	s.Audit(ctx, "settings.update", "settings", runtimeSettingsKey, map[string]any{"changed_keys": changedKeys(current, &incoming)})

	return s.GetMaskedSettings(ctx)
}

const (
	minCNYPerUSD           = 0.01
	maxCNYPerUSD           = 10_000.0
	minSellPriceMultiplier = 0.01
	maxSellPriceMultiplier = 1_000.0
	maxFallbackPer1KMicro  = 1_000_000_000_000 // $1M per 1K tokens
	maxMinReserveMicro     = 1_000_000_000_000 // $1M minimum reserve
)

func normalizeCoreSettings(incoming *RuntimeSettings) error {
	if math.IsNaN(incoming.CNYPerUSD) || math.IsInf(incoming.CNYPerUSD, 0) || incoming.CNYPerUSD <= 0 {
		incoming.CNYPerUSD = defaultCNYPerUSD
	} else if incoming.CNYPerUSD < minCNYPerUSD || incoming.CNYPerUSD > maxCNYPerUSD {
		return fmt.Errorf("%w: cny_per_usd must be between %.2f and %.0f", ErrInvalidInput, minCNYPerUSD, maxCNYPerUSD)
	}
	if math.IsNaN(incoming.SellPriceMultiplier) || math.IsInf(incoming.SellPriceMultiplier, 0) || incoming.SellPriceMultiplier <= 0 {
		incoming.SellPriceMultiplier = 1.0
	} else if incoming.SellPriceMultiplier < minSellPriceMultiplier || incoming.SellPriceMultiplier > maxSellPriceMultiplier {
		return fmt.Errorf("%w: sell_price_multiplier must be between %.2f and %.0f", ErrInvalidInput, minSellPriceMultiplier, maxSellPriceMultiplier)
	}
	if incoming.DefaultCurrency == "" {
		incoming.DefaultCurrency = "CNY"
	}
	incoming.WelcomeCreditMicroUSD = max(incoming.WelcomeCreditMicroUSD, 0)
	incoming.MinReserveMicroUSD = max(incoming.MinReserveMicroUSD, 0)
	incoming.FallbackPer1KMicroUSD = max(incoming.FallbackPer1KMicroUSD, 0)
	incoming.InviteRebateFixed = max(incoming.InviteRebateFixed, 0)
	if incoming.FallbackPer1KMicroUSD > maxFallbackPer1KMicro {
		return fmt.Errorf("%w: fallback_per_1k_micro_usd exceeds maximum", ErrInvalidInput)
	}
	if incoming.MinReserveMicroUSD > maxMinReserveMicro {
		return fmt.Errorf("%w: min_reserve_micro_usd exceeds maximum", ErrInvalidInput)
	}
	if incoming.InviteRebateMode != "fixed" {
		incoming.InviteRebateMode = "percent"
	}
	if math.IsNaN(incoming.InviteRebatePercent) || math.IsInf(incoming.InviteRebatePercent, 0) || incoming.InviteRebatePercent < 0 {
		incoming.InviteRebatePercent = 0
	}
	incoming.InviteRebatePercent = min(incoming.InviteRebatePercent, 50)
	incoming.AlertWebhookURL = strings.TrimSpace(incoming.AlertWebhookURL)
	for _, check := range []struct {
		name  string
		val   string
		allow bool
	}{
		{"brand_logo_url", incoming.BrandLogoURL, true},
		{"docs_url", incoming.DocsURL, false},
		{"public_api_base_url", incoming.PublicAPIBaseURL, false},
		{"public_web_base_url", incoming.PublicWebBaseURL, false},
		{"alert_webhook_url", incoming.AlertWebhookURL, false},
	} {
		if err := validateOptionalHTTPURL(check.val, check.allow); err != nil {
			return fmt.Errorf("%w: invalid %s: %w", ErrInvalidInput, check.name, err)
		}
	}
	return nil
}

func validateOptionalHTTPURL(raw string, allowRelativePath bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if allowRelativePath && strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//") {
		return nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return err
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return errors.New("URL must use http or https scheme")
	}
	if strings.TrimSpace(u.Host) == "" {
		return errors.New("URL must include host")
	}
	return nil
}
