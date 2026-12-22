// 职责: 定义商业化账务、钱包、套餐、支付订单、兑换码、返佣与毛利对账的领域模型与 DTO。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/service.go
//   internal/commercial/handlers.go

package commercial

import (
	"strings"
	"time"
)

const (
	LedgerTypeTopup        = "topup"
	LedgerTypeUsage        = "usage"
	LedgerTypeWelcomeBonus = "welcome_bonus"
	LedgerTypeRedeem       = "redeem"
	LedgerTypeInviteRebate = "invite_rebate"
	LedgerTypePlanPurchase = "plan_purchase"
	LedgerTypeAdminAdjust  = "admin_adjust"
	LedgerTypeRefund       = "refund"
	LedgerTypePlanRefund   = "plan_refund" // pro-rata refund of a cancelled plan to the wallet

	OrderTypeTopup = "topup"
	OrderTypePlan  = "plan"

	OrderStatusPending   = "pending"
	OrderStatusPaid      = "paid"
	OrderStatusExpired   = "expired"
	OrderStatusCancelled = "cancelled" // closed at the gateway on request; a payment that still arrives settles it
	OrderStatusFailed    = "failed"
	OrderStatusRefunded  = "refunded"

	SubStatusActive    = "active"
	SubStatusExpired   = "expired"
	SubStatusCancelled = "cancelled"
)

// PaymentProviderSettings stores runtime gateway credentials in commercial_settings.
type PaymentProviderSettings struct {
	EasyPayEnabled bool   `json:"easypay_enabled"`
	EasyPayBaseURL string `json:"easypay_base_url"`
	EasyPayPID     string `json:"easypay_pid"`
	EasyPayKey     string `json:"easypay_key,omitempty"`
	EasyPayAlipay  bool   `json:"easypay_alipay"`
	EasyPayWechat  bool   `json:"easypay_wechat"`

	AlipayEnabled    bool   `json:"alipay_enabled"`
	AlipayAppID      string `json:"alipay_app_id"`
	AlipaySellerID   string `json:"alipay_seller_id"`
	AlipayPrivateKey string `json:"alipay_private_key,omitempty"`
	AlipayPublicKey  string `json:"alipay_public_key,omitempty"`
	AlipayGatewayURL string `json:"alipay_gateway_url"`
	// AlipayWapEnabled pays phone browsers with alipay.trade.wap.pay, which needs the 手机网站支付 product
	// signed; off, they get the desktop cashier (alipay.trade.page.pay).
	AlipayWapEnabled bool `json:"alipay_wap_enabled"`

	WechatEnabled     bool   `json:"wechat_enabled"`
	WechatAppID       string `json:"wechat_app_id"`
	WechatMchID       string `json:"wechat_mch_id"`
	WechatSerialNo    string `json:"wechat_serial_no"`
	WechatAPIv3Key    string `json:"wechat_apiv3_key,omitempty"`
	WechatPrivateKey  string `json:"wechat_private_key,omitempty"`
	WechatPlatformPub string `json:"wechat_platform_pub,omitempty"`
	// Public key mode, the default for merchants since 2024: the key ID (PUB_KEY_ID_…) and the WeChat Pay
	// public key. Platform certificates are downloaded by themselves; wechat_platform_pub is only a fallback.
	WechatPublicKeyID string `json:"wechat_public_key_id"`
	WechatPublicKey   string `json:"wechat_public_key,omitempty"`
	// WechatH5Enabled pays phone browsers with WeChat Pay H5, which needs the H5 product approved and the
	// site's domain set as its H5 domain; off, they get the Native QR code.
	WechatH5Enabled bool `json:"wechat_h5_enabled"`

	StripeEnabled       bool   `json:"stripe_enabled"`
	StripeSecretKey     string `json:"stripe_secret_key,omitempty"`
	StripeWebhookSecret string `json:"stripe_webhook_secret,omitempty"`

	NowPaymentsEnabled   bool   `json:"nowpayments_enabled"`
	NowPaymentsAPIKey    string `json:"nowpayments_api_key,omitempty"`
	NowPaymentsIPNSecret string `json:"nowpayments_ipn_secret,omitempty"`
	NowPaymentsBaseURL   string `json:"nowpayments_base_url"`

	SandboxEnabled bool `json:"sandbox_enabled"`
}

// RuntimeSettings represents the editable commercial platform settings stored in DB.
type RuntimeSettings struct {
	BrandName             string                  `json:"brand_name"`
	BrandNameZh           string                  `json:"brand_name_zh"`
	BrandTagline          string                  `json:"brand_tagline"`
	BrandTaglineZh        string                  `json:"brand_tagline_zh"`
	BrandDescription      string                  `json:"brand_description"`
	BrandDescriptionZh    string                  `json:"brand_description_zh"`
	BrandLogoURL          string                  `json:"brand_logo_url"`
	SupportEmail          string                  `json:"support_email"`
	DocsURL               string                  `json:"docs_url"`
	PublicAPIBaseURL      string                  `json:"public_api_base_url"`
	PublicWebBaseURL      string                  `json:"public_web_base_url"`
	AllowSelfRegistration bool                    `json:"allow_self_registration"`
	EnforceBilling        bool                    `json:"enforce_billing"`
	EnforceForOwners      bool                    `json:"enforce_for_owners"`
	DefaultCurrency       string                  `json:"default_currency"`
	CNYPerUSD             float64                 `json:"cny_per_usd"`
	SellPriceMultiplier   float64                 `json:"sell_price_multiplier"`
	FallbackPer1KMicroUSD int64                   `json:"fallback_per_1k_micro_usd"`
	WelcomeCreditMicroUSD int64                   `json:"welcome_credit_micro_usd"`
	MinReserveMicroUSD    int64                   `json:"min_reserve_micro_usd"`
	InviteRebateEnabled   bool                    `json:"invite_rebate_enabled"`
	InviteRebateMode      string                  `json:"invite_rebate_mode"` // "percent" | "fixed"
	InviteRebatePercent   float64                 `json:"invite_rebate_percent"`
	InviteRebateFixed     int64                   `json:"invite_rebate_fixed_micro_usd"`
	AlertWebhookURL       string                  `json:"alert_webhook_url"`
	AlertWebhookSecret    string                  `json:"alert_webhook_secret,omitempty"`
	Payment               PaymentProviderSettings `json:"payment"`

	// Work-stream regions: each stream appends only under its own heading.
	// billing
	DefaultMaxOutputTokens int64 `json:"default_max_output_tokens"` // output cap the reserve assumes when a request sets none; 0: 4096
	MaxInflightPerUser     int   `json:"max_inflight_per_user"`     // concurrent metered requests per user; 0: 8
	AllowUnpricedModels    bool  `json:"allow_unpriced_models"`     // admit models some route has no price for, charged the fallback rate
	// QuotaTimezone is the IANA time zone daily limits count days in; "": Asia/Shanghai.
	QuotaTimezone string `json:"quota_timezone"`
	// DefaultDailySpendCapMicro caps what a user is charged per day unless their wallet sets its own cap; 0: no cap.
	DefaultDailySpendCapMicro int64 `json:"default_daily_spend_cap_micro"`
	// DefaultRPMPerUser limits each user's metered requests per minute; 0: no limit.
	DefaultRPMPerUser int `json:"default_rpm_per_user"`
	// MaxChargePerCallMicro caps the estimated reserve of a single request and triggers an alert if actual
	// settlement exceeds it. nil means the default ($50); 0 disables the cap.
	MaxChargePerCallMicro *int64 `json:"max_charge_per_call_micro,omitempty"`

	// payments
	RebateFirstOrderOnly     *bool  `json:"rebate_first_order_only"`      // null means true: only the invitee's first paid order earns a rebate
	RebateMaxPerInviteeMicro int64  `json:"rebate_max_per_invitee_micro"` // lifetime cap on the rebates one invitee earns; 0 = no cap
	RebateFixedCapMicro      int64  `json:"rebate_fixed_cap_micro"`       // cap on one fixed-mode rebate; 0 = no cap
	NewAccountDays           *int   `json:"new_account_days"`             // null means 7; 0 = no new-account limit
	NewAccountMaxTopupMicro  *int64 `json:"new_account_max_topup_micro"`  // most a new account pays per order; null means $200, 0 = no limit

	// security

	// accounts
	SMTPHost     string `json:"smtp_host"`
	SMTPPort     int    `json:"smtp_port"`
	SMTPUsername string `json:"smtp_username"`
	SMTPPassword string `json:"smtp_password,omitempty"`
	SMTPFrom     string `json:"smtp_from"`
	SMTPTLSMode  string `json:"smtp_tls_mode"` // starttls | tls | none
	// EmailVerificationRequired makes registration require an emailed code; it needs SMTP.
	EmailVerificationRequired bool `json:"email_verification_required"`
	// Cloudflare Turnstile: setting both keys turns the check on.
	TurnstileSiteKey   string `json:"turnstile_site_key"`
	TurnstileSecretKey string `json:"turnstile_secret_key,omitempty"`
	// RegistrationMode is open, invite_only or closed; "" means open. allow_self_registration=false
	// and commercial.enabled=false close sign-up whatever this says.
	RegistrationMode string `json:"registration_mode"`
	// Footer site info for GET /commercial/public/site, next to support_email: a help page and the ICP
	// and public security filing numbers that sites served from mainland China must show.
	SupportURL         string `json:"support_url"`
	ICPNumber          string `json:"icp_number"`
	PoliceRecordNumber string `json:"police_record_number"`
	PoliceRecordURL    string `json:"police_record_url"`
	// Keyword moderation of request input. moderation_keywords holds one rule per line: a keyword matched as
	// a case-insensitive substring, or a Go regular expression after "re:". moderation_action is block or
	// log; "" means block.
	ModerationEnabled  bool   `json:"moderation_enabled"`
	ModerationKeywords string `json:"moderation_keywords"`
	ModerationAction   string `json:"moderation_action"`
	// ModerationHitRetentionDays deletes moderation hits older than this many days; nil defaults to 180, 0 keeps forever.
	ModerationHitRetentionDays *int `json:"moderation_hit_retention_days,omitempty"`
}

// PublicBrandInfo is returned by GET /commercial/public/brand without authentication.
type PublicBrandInfo struct {
	BrandName             string  `json:"brand_name"`
	BrandNameZh           string  `json:"brand_name_zh"`
	BrandTagline          string  `json:"brand_tagline"`
	BrandTaglineZh        string  `json:"brand_tagline_zh"`
	BrandDescription      string  `json:"brand_description"`
	BrandDescriptionZh    string  `json:"brand_description_zh"`
	BrandLogoURL          string  `json:"brand_logo_url"`
	SupportEmail          string  `json:"support_email,omitempty"` // left out until the operator sets one
	DocsURL               string  `json:"docs_url,omitempty"`      // left out until the operator sets one
	PublicAPIBaseURL      string  `json:"public_api_base_url"`
	AllowSelfRegistration bool    `json:"allow_self_registration"`
	DefaultCurrency       string  `json:"default_currency"`
	CNYPerUSD             float64 `json:"cny_per_usd"`
	WelcomeCreditUSD      float64 `json:"welcome_credit_usd"`
}

// Wallet represents a user's commercial balance and referral identity.
type Wallet struct {
	UserID              int       `json:"user_id"`
	UserEmail           string    `json:"user_email,omitempty"`
	BalanceMicro        int64     `json:"balance_micro"`
	TotalRechargedMicro int64     `json:"total_recharged_micro"`
	TotalConsumedMicro  int64     `json:"total_consumed_micro"`
	TotalBonusMicro     int64     `json:"total_bonus_micro"`
	InflightMicro       int64     `json:"inflight_micro"`
	AvailableMicro      int64     `json:"available_micro"`
	InviteCode          string    `json:"invite_code"`
	InvitedByUserID     *int      `json:"invited_by_user_id,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// LedgerEntry is an immutable audit record for any wallet mutation. Tenants read their own entries
// (GET /admin/commercial/ledger), so the upstream cost is never serialized; Owner views need their own type.
type LedgerEntry struct {
	ID                int64     `json:"id"`
	UserID            int       `json:"user_id"`
	EntryType         string    `json:"entry_type"`
	DeltaMicro        int64     `json:"delta_micro"`
	BalanceAfterMicro int64     `json:"balance_after_micro"`
	UpstreamCostMicro int64     `json:"-"`
	RetailChargeMicro int64     `json:"retail_charge_micro"`
	Currency          string    `json:"currency"`
	RefID             string    `json:"ref_id"`
	ModelID           string    `json:"model_id,omitempty"`
	RequestID         int       `json:"request_id,omitempty"`
	UsageLogID        int       `json:"usage_log_id,omitempty"`
	Note              string    `json:"note,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
}

// Plan defines a purchasable subscription package.
type Plan struct {
	ID                int64     `json:"id"`
	Slug              string    `json:"slug"`
	NameZh            string    `json:"name_zh"`
	NameEn            string    `json:"name_en"`
	DescZh            string    `json:"desc_zh"`
	DescEn            string    `json:"desc_en"`
	PriceMicro        int64     `json:"price_micro"`
	DurationDays      int       `json:"duration_days"`
	DailyQuotaMicro   int64     `json:"daily_quota_micro"`
	MonthlyQuotaMicro int64     `json:"monthly_quota_micro"`
	AllowedModels     []string  `json:"allowed_models"`
	SortOrder         int       `json:"sort_order"`
	Enabled           bool      `json:"enabled"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`

	// PeriodDays and PeriodQuotaMicro restate duration_days and monthly_quota_micro: a plan runs for a number of
	// days, not a calendar month, and its period quota covers those days. Saves accept either name.
	PeriodDays       int   `json:"period_days"`
	PeriodQuotaMicro int64 `json:"period_quota_micro"`
}

// UserSubscription represents an active or historical user subscription.
type UserSubscription struct {
	ID                int64     `json:"id"`
	UserID            int       `json:"user_id"`
	PlanID            int64     `json:"plan_id"`
	PlanSlug          string    `json:"plan_slug,omitempty"`
	PlanNameZh        string    `json:"plan_name_zh,omitempty"`
	PlanNameEn        string    `json:"plan_name_en,omitempty"`
	DailyQuotaMicro   int64     `json:"daily_quota_micro,omitempty"`
	MonthlyQuotaMicro int64     `json:"monthly_quota_micro,omitempty"`
	AllowedModels     []string  `json:"allowed_models,omitempty"`
	Status            string    `json:"status"`
	StartedAt         time.Time `json:"started_at"`
	ExpiresAt         time.Time `json:"expires_at"`
	DailyUsedMicro    int64     `json:"daily_used_micro"`
	DailyResetAt      time.Time `json:"daily_reset_at"`
	PeriodUsedMicro   int64     `json:"period_used_micro"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`

	// Plan terms kept from the purchase, with the quotas and whitelist above: later plan edits do not reach them.
	PriceMicro        int64 `json:"price_micro"`        // price the plan was bought at
	PaidMicro         int64 `json:"paid_micro"`         // paid in all: the purchase and its renewals
	PeriodDays        int   `json:"period_days"`        // days one purchase lasts
	PeriodQuotaMicro  int64 `json:"period_quota_micro"` // quota for the whole subscription; monthly_quota_micro restates it
	SellMultiplierPPM int64 `json:"-"`                  // sell multiplier ×1e6 the plan spends quota at; 0: the current one

	Renewed bool `json:"renewed,omitempty"` // set on the purchase that renewed this subscription; not stored
}

// Order represents a recharge or plan-purchase payment order.
type Order struct {
	ID               int64      `json:"id"`
	OrderNo          string     `json:"order_no"`
	UserID           int        `json:"user_id"`
	UserEmail        string     `json:"user_email,omitempty"`
	OrderType        string     `json:"order_type"`
	PlanID           *int64     `json:"plan_id,omitempty"`
	Provider         string     `json:"provider"`
	PayChannel       string     `json:"pay_channel"`
	AmountMicro      int64      `json:"amount_micro"`
	PayAmountCNYCent int64      `json:"pay_amount_cny_cents"`
	Currency         string     `json:"currency"`
	Status           string     `json:"status"`
	ProviderTradeNo  string     `json:"provider_trade_no,omitempty"`
	PayURL           string     `json:"pay_url,omitempty"`
	QRCode           string     `json:"qr_code,omitempty"`
	PaidAt           *time.Time `json:"paid_at,omitempty"`
	ExpiresAt        time.Time  `json:"expires_at"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	RefundedMicro    int64      `json:"refunded_micro"`            // credits refunded so far, pending refunds included
	SubscriptionID   *int64     `json:"subscription_id,omitempty"` // the plan subscription settling the order started
}

// RedeemCode represents an admin-issued prepaid gift/recharge voucher.
type RedeemCode struct {
	ID         int64      `json:"id"`
	Code       string     `json:"code"`
	ValueMicro int64      `json:"value_micro"`
	MaxUses    int        `json:"max_uses"`
	UsedCount  int        `json:"used_count"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	Enabled    bool       `json:"enabled"`
	BatchLabel string     `json:"batch_label,omitempty"`
	CreatedBy  int        `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
}

// RebateRecord logs a referral recharge rebate payout.
type RebateRecord struct {
	ID                int64     `json:"id"`
	InviterUserID     int       `json:"inviter_user_id"`
	InviteeUserID     int       `json:"invitee_user_id"`
	InviteeEmail      string    `json:"invitee_email,omitempty"`
	OrderID           int64     `json:"order_id"`
	OrderAmountMicro  int64     `json:"order_amount_micro"`
	RebateAmountMicro int64     `json:"rebate_amount_micro"`
	ReversedMicro     int64     `json:"reversed_micro"` // taken back by refunds of the order that have not failed
	RebateMode        string    `json:"rebate_mode"`
	CreatedAt         time.Time `json:"created_at"`
}

// UsageSettlement captures per-request upstream cost vs retail revenue for gross profit tracking.
type UsageSettlement struct {
	UsageLogID          int       `json:"usage_log_id"`
	RequestID           int       `json:"request_id"`
	UserID              int       `json:"user_id"`
	ProjectID           int       `json:"project_id"`
	ModelID             string    `json:"model_id"`
	ChannelID           int       `json:"channel_id"`
	PromptTokens        int64     `json:"prompt_tokens"`
	CompletionTokens    int64     `json:"completion_tokens"`
	CachedTokens        int64     `json:"cached_tokens"`
	UpstreamCostMicro   int64     `json:"upstream_cost_micro"`
	RetailChargeMicro   int64     `json:"retail_charge_micro"`
	SubDeductedMicro    int64     `json:"sub_deducted_micro"`
	WalletDeductedMicro int64     `json:"wallet_deducted_micro"`
	ProfitMicro         int64     `json:"profit_micro"`
	UpstreamCostUnknown bool      `json:"upstream_cost_unknown"` // no price: charged the fallback rate, upstream cost not 0 but unknown
	BalanceAfterMicro   int64     `json:"-"`                     // wallet balance after this settlement debited it; not stored
	RequestModel        string    `json:"-"`                     // model the user requested (after API key mapping): plan whitelists check it; not stored
	SpendDay            string    `json:"-"`                     // quota-time-zone day the charge counts toward daily spend caps on; "": not counted
	RetailMultiplierPPM int64     `json:"-"`                     // sell multiplier ×1e6 RetailChargeMicro applies to the upstream cost; 0: a flat rate
	CreatedAt           time.Time `json:"created_at"`

	QuotaZone *time.Location `json:"-"` // quota time zone, whose midnight resets plan daily quotas; nil: the default
}

// PaymentChannelInfo describes an enabled checkout method visible to end users.
type PaymentChannelInfo struct {
	Provider   string `json:"provider"`    // easypay | alipay | wechat | stripe | sandbox
	PayChannel string `json:"pay_channel"` // alipay | wxpay | card | sandbox
	LabelZh    string `json:"label_zh"`
	LabelEn    string `json:"label_en"`
	Currency   string `json:"currency"` // CNY | USD
}

// PublicModelPricing represents a model row in the public bilingual pricing table. Prices are retail USD.
type PublicModelPricing struct {
	ModelID          string   `json:"model_id"`
	Name             string   `json:"name"`
	Developer        string   `json:"developer"`
	Type             string   `json:"type"`
	Group            string   `json:"group"`
	InputPer1MUSD    float64  `json:"input_per_1m_usd"`
	OutputPer1MUSD   float64  `json:"output_per_1m_usd"`
	CacheReadPer1M   float64  `json:"cache_read_per_1m_usd"`
	CacheWritePer1M  float64  `json:"cache_write_per_1m_usd"`
	PerRequestUSD    float64  `json:"per_request_usd"`
	Priced           bool     `json:"priced"`              // false: some route has no price, or no channel serves the model
	PriceSource      string   `json:"price_source"`        // "channel" | "model_library" | "" (no priced route)
	HighestOfChannel bool     `json:"highest_of_channels"` // several channels serve the model; each price is the highest
	ContextWindow    int      `json:"context_window"`
	MaxOutputTokens  int      `json:"max_output_tokens"`
	Reasoning        bool     `json:"reasoning"`
	Vision           bool     `json:"vision"`
	ToolCall         bool     `json:"tool_call"`
	ModalitiesInput  []string `json:"modalities_input"`
	ModalitiesOutput []string `json:"modalities_output"`
}

// ReportFigures are the summable figures of a profit report, for one day or a whole range. Revenue is usage paid
// from wallets, and plans when sold; usage a plan's quota covers is not revenue again. A wallet does not tell paid
// credit from free credit, so the free credit granted (welcome bonus, redeem codes, invite rebates, admin credits)
// is an expense of the day granted. Refunds of credits and balances forfeited on account deletion are no revenue
// either way: they are listed on their own.
type ReportFigures struct {
	Requests               int64 `json:"requests"`
	WalletRevenueMicro     int64 `json:"wallet_revenue_micro"`      // usage paid from wallets
	PlanSalesMicro         int64 `json:"plan_sales_micro"`          // plan purchases and renewals, less plan refunds on the day refunded
	RevenueMicro           int64 `json:"revenue_micro"`             // wallet revenue + plan sales
	UpstreamCostMicro      int64 `json:"upstream_cost_micro"`       // upstream cost known
	ProfitMicro            int64 `json:"profit_micro"`              // revenue - upstream cost known - bonus credit granted
	UsageRetailMicro       int64 `json:"usage_retail_micro"`        // all usage at retail prices, whoever paid: not revenue
	PlanQuotaUsedMicro     int64 `json:"plan_quota_used_micro"`     // usage plans paid for
	UnknownCostRequests    int64 `json:"unknown_cost_requests"`     // charged without a known upstream cost: fallback rate, per call without usage, estimates
	UnknownCostRetailMicro int64 `json:"unknown_cost_retail_micro"` // usage at retail of those
	EstimatedCharges       int64 `json:"estimated_charges"`         // estimates charged for requests that never reported usage
	EstimatedRetailMicro   int64 `json:"estimated_retail_micro"`
	PaidOrders             int64 `json:"paid_orders"`         // refunded since or not
	TopupMicro             int64 `json:"topup_micro"`         // paid orders, top-ups and plans alike
	TopupRefundsMicro      int64 `json:"topup_refunds_micro"` // credits refunded (top-ups, plan orders paid into the wallet), unless the refund failed
	ForfeitedMicro         int64 `json:"forfeited_micro"`     // balances given up when accounts were deleted
	RebatesMicro           int64 `json:"rebates_micro"`       // invite rebates earned, net of rebate reversals
	BonusMicro             int64 `json:"bonus_micro"`         // free credit granted: welcome bonus, redeem codes, invite rebates less reversals, admin credits
}

func (f *ReportFigures) add(o ReportFigures) {
	f.Requests += o.Requests
	f.WalletRevenueMicro += o.WalletRevenueMicro
	f.PlanSalesMicro += o.PlanSalesMicro
	f.UpstreamCostMicro += o.UpstreamCostMicro
	f.UsageRetailMicro += o.UsageRetailMicro
	f.PlanQuotaUsedMicro += o.PlanQuotaUsedMicro
	f.UnknownCostRequests += o.UnknownCostRequests
	f.UnknownCostRetailMicro += o.UnknownCostRetailMicro
	f.EstimatedCharges += o.EstimatedCharges
	f.EstimatedRetailMicro += o.EstimatedRetailMicro
	f.PaidOrders += o.PaidOrders
	f.TopupMicro += o.TopupMicro
	f.TopupRefundsMicro += o.TopupRefundsMicro
	f.ForfeitedMicro += o.ForfeitedMicro
	f.RebatesMicro += o.RebatesMicro
	f.BonusMicro += o.BonusMicro
	f.derive()
}

func (f *ReportFigures) derive() {
	f.RevenueMicro = f.WalletRevenueMicro + f.PlanSalesMicro
	f.ProfitMicro = f.RevenueMicro - f.UpstreamCostMicro - f.BonusMicro
}

// DailyProfitPoint is one quota-time-zone day in the commercial admin profit chart.
type DailyProfitPoint struct {
	ReportFigures

	Date              string `json:"date"`
	RetailChargeMicro int64  `json:"retail_charge_micro"` // revenue_micro under its earlier name
}

// ModelProfitSummary aggregates a report's usage by model. Plan sales belong to no model, so a model's revenue is
// what wallets paid for it.
type ModelProfitSummary struct {
	ModelID             string `json:"model_id"`
	Requests            int64  `json:"requests"`
	TotalTokens         int64  `json:"total_tokens"`
	UpstreamCostMicro   int64  `json:"upstream_cost_micro"` // known
	WalletRevenueMicro  int64  `json:"wallet_revenue_micro"`
	ProfitMicro         int64  `json:"profit_micro"` // wallet revenue - upstream cost known
	UsageRetailMicro    int64  `json:"usage_retail_micro"`
	PlanQuotaUsedMicro  int64  `json:"plan_quota_used_micro"`
	UnknownCostRequests int64  `json:"unknown_cost_requests"`
	RetailChargeMicro   int64  `json:"retail_charge_micro"` // wallet_revenue_micro under its earlier name
}

// ProfitOverview powers the commercial admin reconciliation dashboard for the days From to To in QuotaTimezone.
// Users, wallet balances and active subscriptions are as of now; everything else is within the range.
type ProfitOverview struct {
	From                string               `json:"from"`
	To                  string               `json:"to"`
	QuotaTimezone       string               `json:"quota_timezone"`
	TotalUsers          int64                `json:"total_users"`
	ActiveSubscriptions int64                `json:"active_subscriptions"`
	TotalWalletBalMicro int64                `json:"total_wallet_balance_micro"`
	Totals              ReportFigures        `json:"totals"`
	GrossMarginPercent  float64              `json:"gross_margin_percent"` // profit / revenue
	DailySeries         []DailyProfitPoint   `json:"daily_series"`
	TopModels           []ModelProfitSummary `json:"top_models"`

	// Totals under their earlier names; total_retail_charge_micro is revenue_micro.
	PaidOrdersCount    int64 `json:"paid_orders_count"`
	TotalTopupMicro    int64 `json:"total_topup_micro"`
	TotalUpstreamMicro int64 `json:"total_upstream_cost_micro"`
	TotalRetailMicro   int64 `json:"total_retail_charge_micro"`
	GrossProfitMicro   int64 `json:"gross_profit_micro"`
	TotalRebatesMicro  int64 `json:"total_rebates_micro"`
}

// PlanAllowsModel returns true if the plan's allowed_models whitelist permits modelID, the model the user
// requested after their API key's model mapping; admission and settlement both check that name.
// An empty list (or containing "*") allows all models, an unknown ("") one included; a whitelist does not
// cover an unknown model. Prefix wildcards like "deepseek-*" are supported.
func PlanAllowsModel(allowed []string, modelID string) bool {
	if len(allowed) == 0 {
		return true
	}
	target := strings.ToLower(strings.TrimSpace(modelID))
	for _, pat := range allowed {
		p := strings.ToLower(strings.TrimSpace(pat))
		if p == "" {
			continue
		}
		if p == "*" || p == target {
			return true
		}
		if prefix, ok := strings.CutSuffix(p, "*"); ok && strings.HasPrefix(target, prefix) {
			return true
		}
	}
	return false
}
