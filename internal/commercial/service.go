// 职责: 实现商业化核心业务编排：自助注册、运行时配置、公开价格表、钱包充值下单、支付回调核销、套餐订阅、兑换码、邀请返佣与毛利对账。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/reservation.go
//   internal/commercial/payment/provider.go
//   internal/commercial/handlers.go
//   internal/server/biz/auth.go
//   internal/server/biz/project.go
// 注意事项:
//   用户自助注册在 authz.RunWithSystemBypass 下同时创建 AxonHub User 与个人 Project，保证注册后立即可建 API Key。
//   管理端读取设置时会脱敏支付密钥，更新设置时遇到 "***" 会自动保留原密钥。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/commercial/payment"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
)

const secretMaskPlaceholder = "***"

var (
	ErrRegistrationDisabled = errors.New("public self-registration is disabled")
	ErrEmailAlreadyExists   = errors.New("an account with this email already exists")
	ErrProviderDisabled     = errors.New("selected payment provider is not enabled")
	ErrForbidden            = errors.New("permission denied")
	ErrRateLimited          = errors.New("too many registration attempts from this IP, please try again later")
	ErrInvalidInput         = errors.New("invalid input")
)

type cachedOwner struct {
	userID    int
	isOwner   bool
	expiresAt time.Time
}

type Service struct {
	cfg            Config
	store          *Store
	reservations   ReservationStore
	rateLimiter    RateLimiter
	entClient      *ent.Client
	authService    *biz.AuthService
	projectService *biz.ProjectService
	systemService  *biz.SystemService
	publicURL      string

	settingsMu     sync.RWMutex
	cachedSettings *RuntimeSettings
	settingsLoaded time.Time

	ownerCacheMu sync.RWMutex
	ownerCache   map[int]cachedOwner
}

func NewService(
	cfg Config,
	store *Store,
	reservations ReservationStore,
	entClient *ent.Client,
	authService *biz.AuthService,
	projectService *biz.ProjectService,
	systemService *biz.SystemService,
	publicURL string,
) *Service {
	if reservations == nil {
		reservations = NewMemoryReservationStore()
	}
	return &Service{
		cfg:            cfg,
		store:          store,
		reservations:   reservations,
		rateLimiter:    NewMemoryRateLimiter(),
		entClient:      entClient,
		authService:    authService,
		projectService: projectService,
		systemService:  systemService,
		publicURL:      strings.TrimRight(strings.TrimSpace(publicURL), "/"),
		ownerCache:     make(map[int]cachedOwner),
	}
}

func (s *Service) Store() *Store                  { return s.store }
func (s *Service) Reservations() ReservationStore { return s.reservations }
func (s *Service) StartupConfig() Config          { return s.cfg }

// SetRateLimiter replaces the default in-memory rate limiter (e.g., with RedisRateLimiter).
func (s *Service) SetRateLimiter(rl RateLimiter) {
	if rl != nil {
		s.rateLimiter = rl
	}
}

// CheckRegisterRateLimit limits public self-registration attempts per client IP.
func (s *Service) CheckRegisterRateLimit(ctx context.Context, clientIP string) (bool, time.Duration, error) {
	if s.rateLimiter == nil {
		return true, 0, nil
	}
	limit := s.cfg.RegisterRateLimitPerHour
	if limit <= 0 {
		limit = 5
	}
	ip := strings.TrimSpace(clientIP)
	if ip == "" {
		ip = "unknown"
	}
	return s.rateLimiter.Allow(ctx, "register:"+ip, limit, time.Hour)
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

	return s.GetMaskedSettings(ctx)
}

// GetPublicBrand returns unauthenticated white-label brand info for the portal, login, and title sync.
func (s *Service) GetPublicBrand(ctx context.Context, requestOrigin string) (*PublicBrandInfo, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	apiBase := strings.TrimRight(strings.TrimSpace(rs.PublicAPIBaseURL), "/")
	if apiBase == "" {
		apiBase = strings.TrimRight(strings.TrimSpace(rs.PublicWebBaseURL), "/")
	}
	if apiBase == "" {
		apiBase = strings.TrimRight(strings.TrimSpace(requestOrigin), "/")
	}

	brandName := strings.TrimSpace(rs.BrandName)
	brandLogo := strings.TrimSpace(rs.BrandLogoURL)
	if s.systemService != nil && (brandName == "" || brandLogo == "") {
		_ = authz.RunWithSystemBypassVoid(ctx, "commercial-read-brand", func(bctx context.Context) error {
			if brandName == "" {
				if bn, err := s.systemService.BrandName(bctx); err == nil && strings.TrimSpace(bn) != "" && bn != "AxonHub" {
					brandName = bn
				}
			}
			if brandLogo == "" {
				if bl, err := s.systemService.BrandLogo(bctx); err == nil && strings.TrimSpace(bl) != "" {
					brandLogo = bl
				}
			}
			return nil
		})
	}

	return &PublicBrandInfo{
		BrandName:             brandName,
		BrandNameZh:           rs.BrandNameZh,
		BrandTagline:          rs.BrandTagline,
		BrandTaglineZh:        rs.BrandTaglineZh,
		BrandDescription:      rs.BrandDescription,
		BrandDescriptionZh:    rs.BrandDescriptionZh,
		BrandLogoURL:          brandLogo,
		SupportEmail:          rs.SupportEmail,
		PublicAPIBaseURL:      apiBase,
		AllowSelfRegistration: rs.AllowSelfRegistration,
		DefaultCurrency:       rs.DefaultCurrency,
		CNYPerUSD:             rs.CNYPerUSD,
		WelcomeCreditUSD:      MicroToUSD(rs.WelcomeCreditMicroUSD),
	}, nil
}

// GetPublicPricing returns all enabled AxonHub models with retail pricing (upstream cost * SellPriceMultiplier) and active plans.
func (s *Service) GetPublicPricing(ctx context.Context) ([]PublicModelPricing, []Plan, *RuntimeSettings, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	plans, err := s.store.ListPlans(ctx, true)
	if err != nil {
		return nil, nil, nil, err
	}

	models := make([]PublicModelPricing, 0)
	if s.entClient != nil {
		rows, err := authz.RunWithSystemBypass(ctx, "commercial-public-models", func(bctx context.Context) ([]*ent.Model, error) {
			return s.entClient.Model.Query().
				Where(model.StatusEQ(model.StatusEnabled)).
				Order(ent.Asc(model.FieldDeveloper), ent.Asc(model.FieldName)).
				All(bctx)
		})
		if err == nil {
			mult := rs.SellPriceMultiplier
			if mult <= 0 {
				mult = 1.0
			}
			round4 := func(v float64) float64 {
				return math.Round(v*10000) / 10000
			}
			for _, m := range rows {
				item := PublicModelPricing{
					ModelID:   m.ModelID,
					Name:      m.Name,
					Developer: m.Developer,
					Type:      string(m.Type),
					Group:     m.Group,
				}
				if m.ModelCard != nil {
					item.InputPer1MUSD = round4(m.ModelCard.Cost.Input * mult)
					item.OutputPer1MUSD = round4(m.ModelCard.Cost.Output * mult)
					item.CacheReadPer1M = round4(m.ModelCard.Cost.CacheRead * mult)
					item.CacheWritePer1M = round4(m.ModelCard.Cost.CacheWrite * mult)
					item.ContextWindow = m.ModelCard.Limit.Context
					item.MaxOutputTokens = m.ModelCard.Limit.Output
					item.Reasoning = m.ModelCard.Reasoning.Supported
					item.Vision = m.ModelCard.Vision
					item.ToolCall = m.ModelCard.ToolCall
					item.ModalitiesInput = m.ModelCard.Modalities.Input
					item.ModalitiesOutput = m.ModelCard.Modalities.Output
				}
				models = append(models, item)
			}
		}
	}
	return models, plans, rs, nil
}

// ---------- Self-Registration ----------

type RegisterInput struct {
	Email          string `json:"email" binding:"required,email"`
	Password       string `json:"password" binding:"required,min=7"`
	FirstName      string `json:"firstName" binding:"required"`
	LastName       string `json:"lastName"`
	PreferLanguage string `json:"preferLanguage"`
	InviteCode     string `json:"inviteCode"`
}

type RegisterResult struct {
	User   *objects.UserInfo `json:"user"`
	Token  string            `json:"token"`
	Wallet *Wallet           `json:"wallet"`
}

// RegisterUser creates an AxonHub user, provisions a dedicated personal Project with owner scopes,
// initializes their Commercial Wallet + welcome bonus + optional inviter link, and returns a live JWT.
func (s *Service) RegisterUser(ctx context.Context, input RegisterInput) (*RegisterResult, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	if !rs.AllowSelfRegistration {
		return nil, ErrRegistrationDisabled
	}

	email := strings.ToLower(strings.TrimSpace(input.Email))
	firstName := strings.TrimSpace(input.FirstName)
	lastName := strings.TrimSpace(input.LastName)
	if lastName == "" {
		lastName = "-"
	}
	preferLang := strings.TrimSpace(input.PreferLanguage)
	if preferLang == "" {
		preferLang = "zh-CN"
	}

	var invitedBy *int
	if code := strings.TrimSpace(input.InviteCode); code != "" {
		if inviterID, err := s.store.FindUserIDByInviteCode(ctx, code); err == nil && inviterID > 0 {
			invitedBy = &inviterID
		}
	}

	var createdUser *ent.User
	err = authz.RunWithSystemBypassVoid(ctx, "commercial-self-register", func(bctx context.Context) error {
		tx, txErr := s.entClient.BeginTx(bctx, nil)
		if txErr != nil {
			return fmt.Errorf("begin register tx: %w", txErr)
		}
		committed := false
		defer func() {
			if !committed {
				_ = tx.Rollback()
			}
		}()

		txCtx := ent.NewContext(ent.NewTxContext(bctx, tx), tx.Client())

		exists, err := tx.User.Query().Where(user.EmailEQ(email)).Exist(txCtx)
		if err != nil {
			return err
		}
		if exists {
			return ErrEmailAlreadyExists
		}

		hashed, err := biz.HashPassword(input.Password)
		if err != nil {
			return err
		}

		u, err := tx.User.Create().
			SetEmail(email).
			SetPassword(hashed).
			SetFirstName(firstName).
			SetLastName(lastName).
			SetPreferLanguage(preferLang).
			SetIsOwner(false).
			Save(txCtx)
		if err != nil {
			if ent.IsConstraintError(err) {
				return ErrEmailAlreadyExists
			}
			return err
		}

		// Create a dedicated personal project owned by the newly registered user inside the same transaction.
		projCtx := contexts.WithUser(txCtx, u)
		projName := fmt.Sprintf("Personal-%d", u.ID)
		if _, err := s.projectService.CreateProject(projCtx, ent.CreateProjectInput{
			Name:        projName,
			Description: lo.ToPtr("Personal workspace for " + email),
		}); err != nil {
			return fmt.Errorf("create personal project: %w", err)
		}

		// Reload user with projects & roles for JWT/UserInfo conversion.
		createdUser, err = tx.User.Query().
			Where(user.IDEQ(u.ID)).
			WithRoles().
			WithProjectUsers(func(q *ent.UserProjectQuery) {
				q.WithProject()
			}).
			Only(txCtx)
		if err != nil {
			return err
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit register tx: %w", err)
		}
		committed = true
		return nil
	})
	if err != nil {
		return nil, err
	}

	wallet, err := s.store.EnsureWallet(ctx, createdUser.ID, rs.WelcomeCreditMicroUSD, invitedBy)
	if err != nil {
		return nil, err
	}

	token, err := authz.RunWithSystemBypass(ctx, "commercial-register-jwt", func(bctx context.Context) (string, error) {
		return s.authService.GenerateJWTToken(bctx, createdUser)
	})
	if err != nil {
		return nil, err
	}

	userInfo := biz.ConvertUserToUserInfo(ctx, createdUser)
	return &RegisterResult{
		User:   userInfo,
		Token:  token,
		Wallet: wallet,
	}, nil
}

// ---------- Wallet & User Queries ----------

type WalletDashboard struct {
	Wallet          *Wallet           `json:"wallet"`
	Subscription    *UserSubscription `json:"subscription"`
	SubRemainMicro  int64             `json:"subscription_remaining_micro"`
	Currency        string            `json:"currency"`
	CNYPerUSD       float64           `json:"cny_per_usd"`
	InviteRebatePct float64           `json:"invite_rebate_percent"`
}

func (s *Service) GetUserWalletDashboard(ctx context.Context, userID int) (*WalletDashboard, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	wallet, err := s.store.EnsureWallet(ctx, userID, 0, nil)
	if err != nil {
		return nil, err
	}
	inflight, _ := s.reservations.ActiveSum(ctx, userID)
	wallet.InflightMicro = inflight
	wallet.AvailableMicro = wallet.BalanceMicro - inflight
	if wallet.AvailableMicro < 0 {
		wallet.AvailableMicro = 0
	}

	sub, err := s.store.GetActiveSubscription(ctx, userID)
	if err != nil {
		return nil, err
	}
	return &WalletDashboard{
		Wallet:          wallet,
		Subscription:    sub,
		SubRemainMicro:  SubscriptionRemainingMicro(sub),
		Currency:        rs.DefaultCurrency,
		CNYPerUSD:       rs.CNYPerUSD,
		InviteRebatePct: rs.InviteRebatePercent,
	}, nil
}

// SubscribePlanFromWallet atomically reserves the plan price against active in-flight API calls
// before debiting the wallet in SQL, preventing concurrent in-flight + subscription double-spend.
func (s *Service) SubscribePlanFromWallet(ctx context.Context, userID int, planID int64) (*UserSubscription, *Wallet, error) {
	wallet, err := s.store.EnsureWallet(ctx, userID, 0, nil)
	if err != nil {
		return nil, nil, err
	}
	plan, err := s.store.GetPlan(ctx, planID)
	if err != nil {
		return nil, nil, err
	}
	if !plan.Enabled {
		return nil, nil, ErrPlanUnavailable
	}

	reqID := "sub:" + uuid.NewString()
	allowed, _, err := s.reservations.Reserve(ctx, userID, reqID, plan.PriceMicro, wallet.BalanceMicro, 30*time.Second)
	if err != nil {
		return nil, nil, fmt.Errorf("reserve wallet for subscription: %w", err)
	}
	if !allowed {
		return nil, nil, ErrInsufficientBalance
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.reservations.Release(releaseCtx, userID, reqID)
	}()

	return s.store.SubscribeFromWallet(ctx, userID, planID)
}

// ---------- Payment Gateways & Checkout ----------

func (s *Service) ListEnabledPaymentChannels(ctx context.Context) ([]PaymentChannelInfo, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	p := rs.Payment
	channels := make([]PaymentChannelInfo, 0, 5)

	if p.AlipayEnabled {
		channels = append(channels, PaymentChannelInfo{
			Provider: "alipay", PayChannel: "alipay",
			LabelZh: "支付宝官方", LabelEn: "Alipay Official", Currency: "CNY",
		})
	} else if p.EasyPayEnabled && p.EasyPayAlipay {
		channels = append(channels, PaymentChannelInfo{
			Provider: "easypay", PayChannel: "alipay",
			LabelZh: "支付宝（易支付）", LabelEn: "Alipay (EasyPay)", Currency: "CNY",
		})
	}

	if p.WechatEnabled {
		channels = append(channels, PaymentChannelInfo{
			Provider: "wechat", PayChannel: "wxpay",
			LabelZh: "微信支付官方", LabelEn: "WeChat Pay Official", Currency: "CNY",
		})
	} else if p.EasyPayEnabled && p.EasyPayWechat {
		channels = append(channels, PaymentChannelInfo{
			Provider: "easypay", PayChannel: "wxpay",
			LabelZh: "微信支付（易支付）", LabelEn: "WeChat Pay (EasyPay)", Currency: "CNY",
		})
	}

	if p.StripeEnabled {
		channels = append(channels, PaymentChannelInfo{
			Provider: "stripe", PayChannel: "card",
			LabelZh: "Stripe 国际信用卡", LabelEn: "Stripe Card / Global", Currency: "USD",
		})
	}

	if p.SandboxEnabled {
		channels = append(channels, PaymentChannelInfo{
			Provider: "sandbox", PayChannel: "sandbox",
			LabelZh: "沙箱测试支付（演示）", LabelEn: "Sandbox Test Pay", Currency: "CNY",
		})
	}
	return channels, nil
}

func (s *Service) resolvePaymentProvider(rs *RuntimeSettings, providerName string) (payment.Provider, error) {
	p := rs.Payment
	switch strings.ToLower(strings.TrimSpace(providerName)) {
	case "easypay":
		if !p.EasyPayEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.EasyPayProvider{BaseURL: p.EasyPayBaseURL, PID: p.EasyPayPID, Key: p.EasyPayKey}, nil
	case "alipay":
		if !p.AlipayEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.AlipayProvider{
			AppID: p.AlipayAppID, PrivateKey: p.AlipayPrivateKey,
			PublicKey: p.AlipayPublicKey, GatewayURL: p.AlipayGatewayURL,
		}, nil
	case "wechat":
		if !p.WechatEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.WechatPayProvider{
			AppID: p.WechatAppID, MchID: p.WechatMchID, SerialNo: p.WechatSerialNo,
			APIv3Key: p.WechatAPIv3Key, PrivateKey: p.WechatPrivateKey, PlatformPub: p.WechatPlatformPub,
		}, nil
	case "stripe":
		if !p.StripeEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.StripeProvider{SecretKey: p.StripeSecretKey, WebhookSecret: p.StripeWebhookSecret}, nil
	case "sandbox":
		if !p.SandboxEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.SandboxProvider{}, nil
	default:
		return nil, ErrProviderDisabled
	}
}

type CreateOrderInput struct {
	OrderType  string  `json:"order_type"`  // "topup" | "plan"
	AmountUSD  float64 `json:"amount_usd"`  // for topup
	PlanID     *int64  `json:"plan_id"`     // for plan
	Provider   string  `json:"provider" binding:"required"`
	PayChannel string  `json:"pay_channel"`
}

func (s *Service) CreateOrder(ctx context.Context, userID int, input CreateOrderInput, requestOrigin, clientIP string) (*Order, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.store.EnsureWallet(ctx, userID, 0, nil); err != nil {
		return nil, err
	}

	provider, err := s.resolvePaymentProvider(rs, input.Provider)
	if err != nil {
		return nil, err
	}

	orderType := input.OrderType
	if orderType == "" {
		orderType = OrderTypeTopup
	}

	var (
		amountMicro int64
		subject     string
		planID      *int64
	)

	if orderType == OrderTypePlan {
		if input.PlanID == nil || *input.PlanID <= 0 {
			return nil, ErrPlanUnavailable
		}
		plan, err := s.store.GetPlan(ctx, *input.PlanID)
		if err != nil || !plan.Enabled {
			return nil, ErrPlanUnavailable
		}
		amountMicro = plan.PriceMicro
		planID = &plan.ID
		subject = fmt.Sprintf("%s - %s", rs.BrandName, plan.NameEn)
	} else {
		orderType = OrderTypeTopup
		if math.IsNaN(input.AmountUSD) || math.IsInf(input.AmountUSD, 0) || input.AmountUSD < 0.5 || input.AmountUSD > 100000 {
			return nil, errors.New("top-up amount must be between $0.50 and $100,000")
		}
		amountMicro = USDToMicro(input.AmountUSD)
		subject = fmt.Sprintf("%s API Credits ($%.2f)", rs.BrandName, input.AmountUSD)
	}

	currency := "CNY"
	if provider.Name() == "stripe" {
		currency = "USD"
	}
	cnyCents := MicroUSDToCNYCents(amountMicro, rs.CNYPerUSD)
	usdCents := MicroUSDToUSDCents(amountMicro)

	payChannel := strings.TrimSpace(input.PayChannel)
	if payChannel == "" {
		switch provider.Name() {
		case "alipay":
			payChannel = "alipay"
		case "wechat":
			payChannel = "wxpay"
		case "stripe":
			payChannel = "card"
		case "sandbox":
			payChannel = "sandbox"
		default:
			payChannel = "alipay"
		}
	}

	orderNo := fmt.Sprintf("ORD%s%s", time.Now().UTC().Format("20060102150405"), generateCode("", 4))
	order, err := s.store.CreateOrder(ctx, Order{
		OrderNo:          orderNo,
		UserID:           userID,
		OrderType:        orderType,
		PlanID:           planID,
		Provider:         provider.Name(),
		PayChannel:       payChannel,
		AmountMicro:      amountMicro,
		PayAmountCNYCent: cnyCents,
		Currency:         currency,
		Status:           OrderStatusPending,
		ExpiresAt:        time.Now().UTC().Add(30 * time.Minute),
	})
	if err != nil {
		return nil, err
	}

	baseURL := strings.TrimRight(strings.TrimSpace(rs.PublicWebBaseURL), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(requestOrigin), "/")
	}
	notifyURL := baseURL + "/commercial/payments/webhook/" + provider.Name()
	returnURL := baseURL + "/billing?order=" + orderNo

	checkout, err := provider.CreateCheckout(ctx, payment.CheckoutRequest{
		OrderNo:        orderNo,
		Subject:        subject,
		PayChannel:     payChannel,
		AmountCNYCents: cnyCents,
		AmountUSDCents: usdCents,
		Currency:       currency,
		NotifyURL:      notifyURL,
		ReturnURL:      returnURL,
		ClientIP:       clientIP,
	})
	if err != nil {
		return nil, err
	}

	if err := s.store.UpdateOrderCheckout(ctx, orderNo, checkout.PayURL, checkout.QRCode, checkout.ProviderTradeNo); err != nil {
		return nil, err
	}
	order.PayURL = checkout.PayURL
	order.QRCode = checkout.QRCode
	order.ProviderTradeNo = checkout.ProviderTradeNo
	return order, nil
}

// HandlePaymentWebhook verifies an incoming gateway notification, validates order provider/currency/amount,
// and fulfills the order idempotently.
func (s *Service) HandlePaymentWebhook(ctx context.Context, providerName string, r *http.Request, body []byte) (*payment.NotifyResult, error) {
	normalized := strings.ToLower(strings.TrimSpace(providerName))
	// Sandbox orders must ONLY be settled via the authenticated /admin/commercial/orders/:orderNo/sandbox-pay endpoint.
	if normalized == "sandbox" {
		return nil, ErrForbidden
	}

	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	provider, err := s.resolvePaymentProvider(rs, normalized)
	if err != nil {
		return nil, err
	}
	res, err := provider.VerifyNotify(r, body)
	if err != nil {
		return nil, err
	}
	if res.Paid {
		ord, err := s.store.GetOrderByNo(ctx, res.OrderNo)
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(ord.Provider, normalized) {
			return nil, fmt.Errorf("payment provider mismatch for order %s: expected %s, got %s", ord.OrderNo, ord.Provider, normalized)
		}
		if res.VerifyAmount {
			if !strings.EqualFold(ord.Currency, res.Currency) {
				return nil, fmt.Errorf("payment currency mismatch for order %s: expected %s, got %s", ord.OrderNo, ord.Currency, res.Currency)
			}
			var expectedCents int64
			if strings.EqualFold(ord.Currency, "USD") {
				expectedCents = MicroUSDToUSDCents(ord.AmountMicro)
			} else {
				expectedCents = ord.PayAmountCNYCent
			}
			if res.PaidAmountCents != expectedCents {
				return nil, fmt.Errorf("payment amount mismatch for order %s: expected %d %s cents, got %d %s cents",
					ord.OrderNo, expectedCents, ord.Currency, res.PaidAmountCents, res.Currency)
			}
		}
		if _, _, err := s.store.CompleteOrderPaid(ctx, res.OrderNo, res.ProviderTradeNo, rs); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// CompleteSandboxOrder marks a sandbox order paid when sandbox gateway is enabled.
func (s *Service) CompleteSandboxOrder(ctx context.Context, userID int, isOwner bool, orderNo string) (*Order, bool, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, false, err
	}
	if !rs.Payment.SandboxEnabled {
		return nil, false, ErrProviderDisabled
	}
	ord, err := s.store.GetOrderByNo(ctx, orderNo)
	if err != nil {
		return nil, false, err
	}
	if ord.Provider != "sandbox" {
		return nil, false, errors.New("only sandbox orders can be settled via sandbox-pay")
	}
	if !isOwner && ord.UserID != userID {
		return nil, false, ErrForbidden
	}
	if ord.Status == OrderStatusPending && !ord.ExpiresAt.IsZero() && time.Now().UTC().After(ord.ExpiresAt) {
		return nil, false, ErrOrderExpired
	}
	return s.store.CompleteOrderPaid(ctx, orderNo, "SBX-PAID-"+orderNo, rs)
}

// ---------- User Email Enrichment Helpers ----------

func (s *Service) lookupEmails(ctx context.Context, userIDs []int) map[int]string {
	out := make(map[int]string, len(userIDs))
	if s.entClient == nil || len(userIDs) == 0 {
		return out
	}
	unique := lo.Uniq(userIDs)
	users, err := authz.RunWithSystemBypass(ctx, "commercial-lookup-emails", func(bctx context.Context) ([]*ent.User, error) {
		return s.entClient.User.Query().Where(user.IDIn(unique...)).All(bctx)
	})
	if err != nil {
		return out
	}
	for _, u := range users {
		out[u.ID] = u.Email
	}
	return out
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

// UserExists reports whether targetUserID exists in the AxonHub users table.
// When entClient is nil (standalone unit tests), it returns true.
func (s *Service) UserExists(ctx context.Context, targetUserID int) (bool, error) {
	if s.entClient == nil {
		return true, nil
	}
	return authz.RunWithSystemBypass(ctx, "commercial-user-exists", func(bctx context.Context) (bool, error) {
		return s.entClient.User.Query().Where(user.IDEQ(targetUserID)).Exist(bctx)
	})
}

// SearchWallets queries wallets across the entire store with optional email/userID/inviteCode filtering.
func (s *Service) SearchWallets(ctx context.Context, query string, limit, offset int) ([]Wallet, int64, error) {
	q := strings.TrimSpace(query)
	var matchedIDs []int
	if q != "" {
		if id, err := strconv.Atoi(q); err == nil && id > 0 {
			matchedIDs = append(matchedIDs, id)
		}
		if s.entClient != nil {
			users, err := authz.RunWithSystemBypass(ctx, "commercial-search-users", func(bctx context.Context) ([]*ent.User, error) {
				return s.entClient.User.Query().
					Where(user.EmailContainsFold(q)).
					Limit(200).
					All(bctx)
			})
			if err == nil {
				for _, u := range users {
					matchedIDs = append(matchedIDs, u.ID)
				}
			}
		}
		matchedIDs = lo.Uniq(matchedIDs)
	}
	items, total, err := s.store.ListWalletsFiltered(ctx, q, matchedIDs, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	return s.EnrichWallets(ctx, items), total, nil
}

func (s *Service) EnrichWallets(ctx context.Context, wallets []Wallet) []Wallet {
	ids := make([]int, 0, len(wallets))
	for _, w := range wallets {
		ids = append(ids, w.UserID)
	}
	emails := s.lookupEmails(ctx, ids)
	for i := range wallets {
		wallets[i].UserEmail = emails[wallets[i].UserID]
		inflight, _ := s.reservations.ActiveSum(ctx, wallets[i].UserID)
		wallets[i].InflightMicro = inflight
		wallets[i].AvailableMicro = wallets[i].BalanceMicro - inflight
		if wallets[i].AvailableMicro < 0 {
			wallets[i].AvailableMicro = 0
		}
	}
	return wallets
}

func (s *Service) EnrichOrders(ctx context.Context, orders []Order) []Order {
	ids := make([]int, 0, len(orders))
	for _, o := range orders {
		ids = append(ids, o.UserID)
	}
	emails := s.lookupEmails(ctx, ids)
	for i := range orders {
		orders[i].UserEmail = emails[orders[i].UserID]
	}
	return orders
}

func (s *Service) EnrichRebates(ctx context.Context, records []RebateRecord) []RebateRecord {
	ids := make([]int, 0, len(records))
	for _, r := range records {
		ids = append(ids, r.InviteeUserID)
	}
	emails := s.lookupEmails(ctx, ids)
	for i := range records {
		records[i].InviteeEmail = emails[records[i].InviteeUserID]
	}
	return records
}

// ResolveAPIKeyOwner resolves the billing user ID and owner flag for an API key or project,
// using a short-lived bounded in-memory cache keyed by APIKey ID to keep the gateway hot path fast.
func (s *Service) ResolveAPIKeyOwner(ctx context.Context, apiKey *ent.APIKey, projectID int) (userID int, isOwner bool, err error) {
	if s.entClient == nil {
		if apiKey != nil {
			return apiKey.UserID, false, nil
		}
		return 0, false, nil
	}

	if apiKey != nil && apiKey.ID > 0 {
		s.ownerCacheMu.RLock()
		if entry, ok := s.ownerCache[apiKey.ID]; ok && time.Now().Before(entry.expiresAt) {
			s.ownerCacheMu.RUnlock()
			return entry.userID, entry.isOwner, nil
		}
		s.ownerCacheMu.RUnlock()
	}

	cacheResult := func(uid int, owner bool) (int, bool, error) {
		if apiKey != nil && apiKey.ID > 0 && uid > 0 {
			s.ownerCacheMu.Lock()
			if len(s.ownerCache) >= 10000 {
				s.ownerCache = make(map[int]cachedOwner)
			}
			s.ownerCache[apiKey.ID] = cachedOwner{
				userID:    uid,
				isOwner:   owner,
				expiresAt: time.Now().Add(60 * time.Second),
			}
			s.ownerCacheMu.Unlock()
		}
		return uid, owner, nil
	}

	if apiKey != nil && apiKey.UserID > 0 {
		u, err := authz.RunWithSystemBypass(ctx, "commercial-resolve-key-user", func(bctx context.Context) (*ent.User, error) {
			return s.entClient.User.Query().Where(user.IDEQ(apiKey.UserID)).Only(bctx)
		})
		if err == nil && u != nil {
			return cacheResult(u.ID, u.IsOwner)
		}
	}

	pid := projectID
	if pid == 0 && apiKey != nil {
		pid = apiKey.ProjectID
	}
	if pid <= 0 {
		return 0, false, nil
	}

	up, err := authz.RunWithSystemBypass(ctx, "commercial-resolve-project-owner", func(bctx context.Context) (*ent.UserProject, error) {
		return s.entClient.UserProject.Query().
			Where(userproject.ProjectIDEQ(pid), userproject.IsOwnerEQ(true)).
			WithUser().
			First(bctx)
	})
	if err != nil {
		return 0, false, nil
	}
	if up.Edges.User != nil {
		return cacheResult(up.Edges.User.ID, up.Edges.User.IsOwner)
	}
	return cacheResult(up.UserID, false)
}
