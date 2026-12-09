// 职责: 提供商业化模块的公开、用户态与管理员态 Gin REST API 处理器及路由注册函数。
// 关联文件:
//   internal/commercial/service.go
//   internal/commercial/models.go
//   internal/server/routes.go
// 注意事项:
//   /admin/commercial/manage/* 所有接口强制校验 System Owner 权限，防止普通用户越权访问商业后台。
//   支付回调路由位于 /commercial/payments/webhook/:provider，由各网关适配器完成密码学验签。

package commercial

import (
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

type Handlers struct {
	svc *Service
}

func NewHandlers(svc *Service) *Handlers {
	return &Handlers{svc: svc}
}

// RegisterPublicRoutes mounts unauthenticated commercial endpoints (brand, pricing, self-registration, payment webhooks).
func (h *Handlers) RegisterPublicRoutes(group *gin.RouterGroup) {
	c := group.Group("/commercial")
	{
		c.GET("/public/brand", h.GetPublicBrand)
		c.GET("/public/pricing", h.GetPublicPricing)
		c.POST("/auth/register", h.Register)
		c.GET("/payments/webhook/:provider", h.PaymentWebhook)
		c.POST("/payments/webhook/:provider", h.PaymentWebhook)
	}
}

// RegisterAdminRoutes mounts JWT-authenticated user billing routes and Owner-only commercial admin routes under /admin.
func (h *Handlers) RegisterAdminRoutes(adminGroup *gin.RouterGroup) {
	u := adminGroup.Group("/commercial")
	{
		// User self-service billing endpoints.
		u.GET("/wallet", h.GetWallet)
		u.GET("/ledger", h.ListLedger)
		u.GET("/plans", h.ListPublicPlans)
		u.POST("/plans/:id/subscribe", h.SubscribePlanFromWallet)
		u.GET("/payment-channels", h.ListPaymentChannels)
		u.POST("/orders", h.CreateOrder)
		u.GET("/orders", h.ListMyOrders)
		u.GET("/orders/:orderNo", h.GetOrder)
		u.POST("/orders/:orderNo/sandbox-pay", h.SandboxPayOrder)
		u.POST("/redeem", h.ClaimRedeemCode)
		u.GET("/invites", h.GetMyInvites)

		// System Owner commercial operations endpoints.
		m := u.Group("/manage", h.requireOwner())
		{
			m.GET("/overview", h.AdminOverview)
			m.GET("/settings", h.AdminGetSettings)
			m.PUT("/settings", h.AdminUpdateSettings)
			m.GET("/orders", h.AdminListOrders)
			m.GET("/wallets", h.AdminListWallets)
			m.POST("/wallets/:userId/adjust", h.AdminAdjustWallet)
			m.GET("/plans", h.AdminListPlans)
			m.POST("/plans", h.AdminCreatePlan)
			m.PUT("/plans/:id", h.AdminUpdatePlan)
			m.DELETE("/plans/:id", h.AdminDeletePlan)
			m.GET("/redeem-codes", h.AdminListRedeemCodes)
			m.POST("/redeem-codes/batch", h.AdminBatchCreateRedeemCodes)
			m.DELETE("/redeem-codes/:id", h.AdminDeleteRedeemCode)
		}
	}
}

func (h *Handlers) requireOwner() gin.HandlerFunc {
	return func(c *gin.Context) {
		u, ok := contexts.GetUser(c.Request.Context())
		if !ok || u == nil || !u.IsOwner {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "system owner permission required"})
			return
		}
		c.Next()
	}
}

func currentUser(c *gin.Context) (*ent.User, bool) {
	return contexts.GetUser(c.Request.Context())
}

func requestOrigin(c *gin.Context) string {
	scheme := "http"
	// Only trust X-Forwarded-Proto when Gin verified the peer is in server.trusted_proxies.
	trustedProxy := c.ClientIP() != c.RemoteIP()
	if c.Request.TLS != nil || (trustedProxy && strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")) {
		scheme = "https"
	}
	// Never trust unvalidated X-Forwarded-Host from arbitrary clients; rely on Host (or configured public_web_base_url).
	host := strings.TrimSpace(c.Request.Host)
	if host == "" || strings.ContainsAny(host, " \t\r\n/@\\") {
		return ""
	}
	return scheme + "://" + host
}

func validatePlanInput(p Plan) error {
	if strings.TrimSpace(p.Slug) == "" {
		return errors.New("slug is required")
	}
	if p.PriceMicro <= 0 {
		return errors.New("price_micro must be positive")
	}
	if p.DurationDays <= 0 || p.DurationDays > 3650 {
		return errors.New("duration_days must be between 1 and 3650")
	}
	if p.DailyQuotaMicro < 0 || p.MonthlyQuotaMicro < 0 {
		return errors.New("daily_quota_micro and monthly_quota_micro must be non-negative")
	}
	return nil
}

func parsePage(c *gin.Context) (int, int) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "30"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// ---------- Public Handlers ----------

func (h *Handlers) GetPublicBrand(c *gin.Context) {
	info, err := h.svc.GetPublicBrand(c.Request.Context(), requestOrigin(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, info)
}

func (h *Handlers) GetPublicPricing(c *gin.Context) {
	models, plans, rs, err := h.svc.GetPublicPricing(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"models":                models,
		"plans":                 plans,
		"currency":              rs.DefaultCurrency,
		"cny_per_usd":           rs.CNYPerUSD,
		"sell_price_multiplier": rs.SellPriceMultiplier,
	})
}

func (h *Handlers) Register(c *gin.Context) {
	allowed, retryAfter, rlErr := h.svc.CheckRegisterRateLimit(c.Request.Context(), c.ClientIP())
	if rlErr == nil && !allowed {
		secs := int(math.Ceil(retryAfter.Seconds()))
		if secs < 1 {
			secs = 60
		}
		c.Header("Retry-After", strconv.Itoa(secs))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": ErrRateLimited.Error()})
		return
	}

	var req RegisterInput
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	res, err := h.svc.RegisterUser(c.Request.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, ErrRegistrationDisabled):
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		case errors.Is(err, ErrEmailAlreadyExists):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		}
		return
	}
	c.JSON(http.StatusCreated, res)
}

func (h *Handlers) PaymentWebhook(c *gin.Context) {
	providerName := c.Param("provider")
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 2<<20))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to read webhook body"})
		return
	}
	res, err := h.svc.HandlePaymentWebhook(c.Request.Context(), providerName, c.Request, body)
	if err != nil {
		if errors.Is(err, ErrForbidden) {
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ct := res.AckContentType
	if ct == "" {
		ct = "text/plain; charset=utf-8"
	}
	c.Data(http.StatusOK, ct, []byte(res.AckBody))
}

// ---------- User Self-Service Handlers ----------

func (h *Handlers) GetWallet(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	dash, err := h.svc.GetUserWalletDashboard(c.Request.Context(), u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, dash)
}

func (h *Handlers) ListLedger(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	limit, offset := parsePage(c)
	entryType := c.Query("entry_type")
	items, total, err := h.svc.Store().ListLedger(c.Request.Context(), u.ID, entryType, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if items == nil {
		items = []LedgerEntry{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

func (h *Handlers) ListPublicPlans(c *gin.Context) {
	plans, err := h.svc.Store().ListPlans(c.Request.Context(), true)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if plans == nil {
		plans = []Plan{}
	}
	c.JSON(http.StatusOK, gin.H{"items": plans})
}

func (h *Handlers) SubscribePlanFromWallet(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	planID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || planID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid plan id"})
		return
	}
	sub, wallet, err := h.svc.SubscribePlanFromWallet(c.Request.Context(), u.ID, planID)
	if err != nil {
		if errors.Is(err, ErrInsufficientBalance) {
			c.JSON(http.StatusPaymentRequired, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrPlanUnavailable) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": sub, "wallet": wallet})
}

func (h *Handlers) ListPaymentChannels(c *gin.Context) {
	channels, err := h.svc.ListEnabledPaymentChannels(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": channels})
}

func (h *Handlers) CreateOrder(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var req CreateOrderInput
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ord, err := h.svc.CreateOrder(c.Request.Context(), u.ID, req, requestOrigin(c), c.ClientIP())
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrProviderDisabled) {
			status = http.StatusServiceUnavailable
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, ord)
}

func (h *Handlers) ListMyOrders(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	limit, offset := parsePage(c)
	uid := u.ID
	items, total, err := h.svc.Store().ListOrders(c.Request.Context(), &uid, c.Query("status"), limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if items == nil {
		items = []Order{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

func (h *Handlers) GetOrder(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	ord, err := h.svc.Store().GetOrderByNo(c.Request.Context(), c.Param("orderNo"))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "order not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !u.IsOwner && ord.UserID != u.ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return
	}
	c.JSON(http.StatusOK, ord)
}

func (h *Handlers) SandboxPayOrder(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	ord, alreadyPaid, err := h.svc.CompleteSandboxOrder(c.Request.Context(), u.ID, u.IsOwner, c.Param("orderNo"))
	if err != nil {
		switch {
		case errors.Is(err, ErrProviderDisabled):
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		case errors.Is(err, ErrForbidden):
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		case errors.Is(err, ErrNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		case errors.Is(err, ErrOrderExpired):
			c.JSON(http.StatusGone, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"order": ord, "already_paid": alreadyPaid})
}

func (h *Handlers) ClaimRedeemCode(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var req struct {
		Code string `json:"code" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	creditedMicro, wallet, err := h.svc.Store().ClaimRedeemCode(c.Request.Context(), u.ID, req.Code)
	if err != nil {
		switch {
		case errors.Is(err, ErrRedeemAlreadyClaimed):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		case errors.Is(err, ErrRedeemUnavailable):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"credited_micro": creditedMicro,
		"wallet":         wallet,
	})
}

func (h *Handlers) GetMyInvites(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	rs, err := h.svc.GetSettings(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	wallet, err := h.svc.Store().EnsureWallet(c.Request.Context(), u.ID, 0, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	invitedCount, totalRebateMicro, records, err := h.svc.Store().GetInviteStats(c.Request.Context(), u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	records = h.svc.EnrichRebates(c.Request.Context(), records)
	if records == nil {
		records = []RebateRecord{}
	}
	c.JSON(http.StatusOK, gin.H{
		"invite_code":        wallet.InviteCode,
		"invited_count":      invitedCount,
		"total_rebate_micro": totalRebateMicro,
		"rebate_enabled":     rs.InviteRebateEnabled,
		"rebate_mode":        rs.InviteRebateMode,
		"rebate_percent":     rs.InviteRebatePercent,
		"rebate_fixed_micro": rs.InviteRebateFixed,
		"records":            records,
	})
}

// ---------- Admin Owner-Only Handlers ----------

func (h *Handlers) AdminOverview(c *gin.Context) {
	days, _ := strconv.Atoi(c.DefaultQuery("days", "14"))
	ov, err := h.svc.Store().GetProfitOverview(c.Request.Context(), days)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, ov)
}

func (h *Handlers) AdminGetSettings(c *gin.Context) {
	rs, err := h.svc.GetMaskedSettings(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, rs)
}

func (h *Handlers) AdminUpdateSettings(c *gin.Context) {
	var req RuntimeSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	updated, err := h.svc.UpdateSettings(c.Request.Context(), req)
	if err != nil {
		if errors.Is(err, ErrInvalidInput) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, updated)
}

func (h *Handlers) AdminListOrders(c *gin.Context) {
	limit, offset := parsePage(c)
	items, total, err := h.svc.Store().ListOrders(c.Request.Context(), nil, c.Query("status"), limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	items = h.svc.EnrichOrders(c.Request.Context(), items)
	if items == nil {
		items = []Order{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

func (h *Handlers) AdminListWallets(c *gin.Context) {
	limit, offset := parsePage(c)
	items, total, err := h.svc.SearchWallets(c.Request.Context(), c.Query("q"), limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if items == nil {
		items = []Wallet{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

func (h *Handlers) AdminAdjustWallet(c *gin.Context) {
	targetUserID, err := strconv.Atoi(c.Param("userId"))
	if err != nil || targetUserID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid userId"})
		return
	}
	var req struct {
		DeltaUSD float64 `json:"delta_usd" binding:"required"`
		Note     string  `json:"note"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if math.IsNaN(req.DeltaUSD) || math.IsInf(req.DeltaUSD, 0) || req.DeltaUSD == 0 || math.Abs(req.DeltaUSD) > 1_000_000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "delta_usd must be a finite non-zero amount within ±1,000,000 USD"})
		return
	}
	adminUser, _ := currentUser(c)
	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = "Manual admin adjustment"
	}
	refID := "admin:0"
	if adminUser != nil {
		refID = "admin:" + strconv.Itoa(adminUser.ID)
	}
	exists, err := h.svc.UserExists(c.Request.Context(), targetUserID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "target user not found"})
		return
	}
	deltaMicro := USDToMicro(req.DeltaUSD)
	w, err := h.svc.Store().AdjustWallet(c.Request.Context(), targetUserID, deltaMicro, LedgerTypeAdminAdjust, refID, note, false, deltaMicro > 0)
	if err != nil {
		if errors.Is(err, ErrInsufficientBalance) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, w)
}

func (h *Handlers) AdminListPlans(c *gin.Context) {
	plans, err := h.svc.Store().ListPlans(c.Request.Context(), false)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if plans == nil {
		plans = []Plan{}
	}
	c.JSON(http.StatusOK, gin.H{"items": plans})
}

func (h *Handlers) AdminCreatePlan(c *gin.Context) {
	var req Plan
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := validatePlanInput(req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	created, err := h.svc.Store().CreatePlan(c.Request.Context(), req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, created)
}

func (h *Handlers) AdminUpdatePlan(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid plan id"})
		return
	}
	var req Plan
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := validatePlanInput(req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	req.ID = id
	updated, err := h.svc.Store().UpdatePlan(c.Request.Context(), req)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "plan not found"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, updated)
}

func (h *Handlers) AdminDeletePlan(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid plan id"})
		return
	}
	if err := h.svc.Store().DeletePlan(c.Request.Context(), id); err != nil {
		if errors.Is(err, ErrPlanInUse) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "plan not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": true})
}

func (h *Handlers) AdminListRedeemCodes(c *gin.Context) {
	limit, offset := parsePage(c)
	items, total, err := h.svc.Store().ListRedeemCodes(c.Request.Context(), limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if items == nil {
		items = []RedeemCode{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

func (h *Handlers) AdminBatchCreateRedeemCodes(c *gin.Context) {
	var req struct {
		Count         int     `json:"count" binding:"required,min=1,max=500"`
		Prefix        string  `json:"prefix"`
		ValueUSD      float64 `json:"value_usd" binding:"required,gt=0"`
		MaxUses       int     `json:"max_uses"`
		ExpiresInDays int     `json:"expires_in_days"`
		BatchLabel    string  `json:"batch_label"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if math.IsNaN(req.ValueUSD) || math.IsInf(req.ValueUSD, 0) || req.ValueUSD <= 0 || req.ValueUSD > 100_000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "value_usd must be a finite amount between $0.01 and $100,000"})
		return
	}
	var expiresAt *time.Time
	if req.ExpiresInDays > 0 {
		t := time.Now().UTC().Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
		expiresAt = &t
	}
	adminUser, _ := currentUser(c)
	createdBy := 0
	if adminUser != nil {
		createdBy = adminUser.ID
	}
	items, err := h.svc.Store().BatchCreateRedeemCodes(
		c.Request.Context(),
		req.Count,
		req.Prefix,
		USDToMicro(req.ValueUSD),
		req.MaxUses,
		expiresAt,
		req.BatchLabel,
		createdBy,
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"items": items})
}

func (h *Handlers) AdminDeleteRedeemCode(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid redeem code id"})
		return
	}
	if err := h.svc.Store().DeleteRedeemCode(c.Request.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "redeem code not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": true})
}
