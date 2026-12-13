// 职责: 读取（10 秒内存缓存）、脱敏返回与校验保存商业运行时设置。
// 关联文件:
//   internal/commercial/store_settings.go
//   internal/commercial/models.go
//   internal/commercial/config.go
//   internal/commercial/handlers_settings.go
//   internal/commercial/service_audit.go
// 注意事项:
//   管理端读取设置时会脱敏支付密钥，更新设置时遇到 "***" 会自动保留原密钥。
//   DB 中存在设置后整体以 DB 为准，配置文件只在首次保存前提供默认值。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/authz"
)

const secretMaskPlaceholder = "***"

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

// GetSettings returns live runtime commercial settings (cached briefly in memory).
func (s *Service) GetSettings(ctx context.Context) (*RuntimeSettings, error) {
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
		merged = stored
		// Apply safe fallbacks for zero numeric values.
		if merged.CNYPerUSD <= 0 {
			merged.CNYPerUSD = 7.2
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

// GetMaskedSettings returns settings safe to serialize to the Admin UI without leaking raw payment secrets.
func (s *Service) GetMaskedSettings(ctx context.Context) (*RuntimeSettings, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	masked := *rs
	maskSecret := func(v string) string {
		if strings.TrimSpace(v) != "" {
			return secretMaskPlaceholder
		}
		return ""
	}
	masked.Payment.EasyPayKey = maskSecret(masked.Payment.EasyPayKey)
	masked.Payment.AlipayPrivateKey = maskSecret(masked.Payment.AlipayPrivateKey)
	masked.Payment.AlipayPublicKey = maskSecret(masked.Payment.AlipayPublicKey)
	masked.Payment.WechatAPIv3Key = maskSecret(masked.Payment.WechatAPIv3Key)
	masked.Payment.WechatPrivateKey = maskSecret(masked.Payment.WechatPrivateKey)
	masked.Payment.WechatPlatformPub = maskSecret(masked.Payment.WechatPlatformPub)
	masked.Payment.StripeSecretKey = maskSecret(masked.Payment.StripeSecretKey)
	masked.Payment.StripeWebhookSecret = maskSecret(masked.Payment.StripeWebhookSecret)
	return &masked, nil
}

// UpdateSettings saves updated commercial settings while preserving masked secrets.
func (s *Service) UpdateSettings(ctx context.Context, incoming RuntimeSettings) (*RuntimeSettings, error) {
	current, err := s.GetSettings(ctx)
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

	incoming.Payment.EasyPayKey = preserveSecret(incoming.Payment.EasyPayKey, current.Payment.EasyPayKey)
	incoming.Payment.AlipayPrivateKey = preserveSecret(incoming.Payment.AlipayPrivateKey, current.Payment.AlipayPrivateKey)
	incoming.Payment.AlipayPublicKey = preserveSecret(incoming.Payment.AlipayPublicKey, current.Payment.AlipayPublicKey)
	incoming.Payment.WechatAPIv3Key = preserveSecret(incoming.Payment.WechatAPIv3Key, current.Payment.WechatAPIv3Key)
	incoming.Payment.WechatPrivateKey = preserveSecret(incoming.Payment.WechatPrivateKey, current.Payment.WechatPrivateKey)
	incoming.Payment.WechatPlatformPub = preserveSecret(incoming.Payment.WechatPlatformPub, current.Payment.WechatPlatformPub)
	incoming.Payment.StripeSecretKey = preserveSecret(incoming.Payment.StripeSecretKey, current.Payment.StripeSecretKey)
	incoming.Payment.StripeWebhookSecret = preserveSecret(incoming.Payment.StripeWebhookSecret, current.Payment.StripeWebhookSecret)

	if math.IsNaN(incoming.CNYPerUSD) || math.IsInf(incoming.CNYPerUSD, 0) || incoming.CNYPerUSD <= 0 {
		incoming.CNYPerUSD = 7.2
	}
	if math.IsNaN(incoming.SellPriceMultiplier) || math.IsInf(incoming.SellPriceMultiplier, 0) || incoming.SellPriceMultiplier <= 0 {
		incoming.SellPriceMultiplier = 1.0
	}
	if incoming.DefaultCurrency == "" {
		incoming.DefaultCurrency = "CNY"
	}
	if incoming.WelcomeCreditMicroUSD < 0 {
		incoming.WelcomeCreditMicroUSD = 0
	}
	if incoming.MinReserveMicroUSD < 0 {
		incoming.MinReserveMicroUSD = 0
	}
	if incoming.FallbackPer1KMicroUSD < 0 {
		incoming.FallbackPer1KMicroUSD = 0
	}
	if incoming.InviteRebateFixed < 0 {
		incoming.InviteRebateFixed = 0
	}
	if incoming.InviteRebateMode != "fixed" {
		incoming.InviteRebateMode = "percent"
	}
	if math.IsNaN(incoming.InviteRebatePercent) || math.IsInf(incoming.InviteRebatePercent, 0) || incoming.InviteRebatePercent < 0 {
		incoming.InviteRebatePercent = 0
	}
	if incoming.InviteRebatePercent > 50 {
		incoming.InviteRebatePercent = 50
	}
	if err := validateOptionalHTTPURL(incoming.BrandLogoURL, true); err != nil {
		return nil, fmt.Errorf("%w: invalid brand_logo_url: %w", ErrInvalidInput, err)
	}
	if err := validateOptionalHTTPURL(incoming.DocsURL, false); err != nil {
		return nil, fmt.Errorf("%w: invalid docs_url: %w", ErrInvalidInput, err)
	}
	if err := validateOptionalHTTPURL(incoming.PublicAPIBaseURL, false); err != nil {
		return nil, fmt.Errorf("%w: invalid public_api_base_url: %w", ErrInvalidInput, err)
	}
	if err := validateOptionalHTTPURL(incoming.PublicWebBaseURL, false); err != nil {
		return nil, fmt.Errorf("%w: invalid public_web_base_url: %w", ErrInvalidInput, err)
	}

	if err := s.store.SaveRuntimeSettings(ctx, &incoming); err != nil {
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
	s.cachedSettings = &cp
	s.settingsLoaded = time.Now()
	s.settingsMu.Unlock()

	s.Audit(ctx, "settings.update", "settings", runtimeSettingsKey, map[string]any{"changed_keys": changedKeys(current, &incoming)})

	return s.GetMaskedSettings(ctx)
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
