// 职责: 处理在售套餐列表（带 can_renew、switch_blocked_until）与钱包订阅（含续费、换套餐 409）接口，管理员套餐增删改查与参数校验，以及管理员查看、取消用户订阅。
// 关联文件:
//   internal/commercial/service_plans.go
//   internal/commercial/store_plans.go
//   internal/commercial/store_subscriptions.go
//   internal/commercial/handlers.go
// 注意事项:
//   持有其他有效套餐时购买返回 409 plan_switch_blocked，不再静默作废旧套餐；到期时间会到 2038-01-19 或更晚时返回 409
//   plan_expiry_too_late。下单接口复用同样的响应。
//   取消订阅默认不退款；prorated_refund 只按剩余整天数折算已付金额，不看已用额度。

package commercial

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

func (h *Handlers) registerPlanRoutes(u, m *gin.RouterGroup) {
	u.GET("/plans", h.ListPublicPlans)
	u.POST("/plans/:id/subscribe", h.SubscribePlanFromWallet)
	m.GET("/plans", h.AdminListPlans)
	m.POST("/plans", h.AdminCreatePlan)
	m.PUT("/plans/:id", h.AdminUpdatePlan)
	m.DELETE("/plans/:id", h.AdminDeletePlan)
	m.GET("/wallets/:userId/subscription", h.AdminGetSubscription)
	m.POST("/wallets/:userId/subscription/cancel", h.AdminCancelSubscription)
}

const (
	maxPlanSlugLen     = 64                // commercial_plans.slug is VARCHAR(64) on MySQL
	maxPlanNameLen     = 128               // name_zh and name_en are VARCHAR(128) on MySQL
	maxPlanAmountMicro = 1_000_000_000_000 // $1,000,000, for prices and quotas alike
	maxPlanDays        = 3650
)

// validatePlanInput normalizes p for saving. Plan quotas are what a plan meters its usage by, so a plan without a
// daily or a period quota would sell nothing. The price stays positive: a free plan could be renewed over and
// over, each renewal adding a period of quota.
func validatePlanInput(p *Plan) error {
	p.Slug = strings.TrimSpace(p.Slug)
	if p.DurationDays == 0 {
		p.DurationDays = p.PeriodDays
	}
	if p.MonthlyQuotaMicro == 0 {
		p.MonthlyQuotaMicro = p.PeriodQuotaMicro
	}
	switch {
	case p.PeriodDays != 0 && p.PeriodDays != p.DurationDays, p.PeriodQuotaMicro != 0 && p.PeriodQuotaMicro != p.MonthlyQuotaMicro:
		return errors.New("period_days and period_quota_micro restate duration_days and monthly_quota_micro: send one name, or equal values")
	case p.Slug == "" || len(p.Slug) > maxPlanSlugLen:
		return fmt.Errorf("slug is required and must be at most %d characters", maxPlanSlugLen)
	case len(p.NameZh) > maxPlanNameLen || len(p.NameEn) > maxPlanNameLen:
		return fmt.Errorf("name_zh and name_en must be at most %d characters", maxPlanNameLen)
	case p.PriceMicro <= 0 || p.PriceMicro > maxPlanAmountMicro:
		return fmt.Errorf("price_micro must be between 1 and %d", maxPlanAmountMicro)
	case p.DurationDays < 1 || p.DurationDays > maxPlanDays:
		return fmt.Errorf("duration_days must be between 1 and %d", maxPlanDays)
	case p.DailyQuotaMicro < 0 || p.MonthlyQuotaMicro < 0 || p.DailyQuotaMicro > maxPlanAmountMicro || p.MonthlyQuotaMicro > maxPlanAmountMicro:
		return fmt.Errorf("daily_quota_micro and monthly_quota_micro must be between 0 and %d", maxPlanAmountMicro)
	case p.DailyQuotaMicro == 0 && p.MonthlyQuotaMicro == 0:
		return errors.New("a plan needs a daily_quota_micro or a monthly_quota_micro: without either it covers no usage")
	}
	p.syncPeriod()
	return nil
}

// writePlanSwitchBlocked answers 409 plan_switch_blocked, with the plan held and when it ends, when err refuses a
// plan purchase for another active plan, and 409 plan_expiry_too_late when it would run too long; it reports
// whether it did.
func writePlanSwitchBlocked(c *gin.Context, err error) bool {
	if errors.Is(err, ErrPlanExpiryTooLate) {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "plan_expiry_too_late"})
		return true
	}
	var blocked *PlanSwitchBlockedError
	if !errors.As(err, &blocked) {
		return false
	}
	cur := blocked.Current
	c.JSON(http.StatusConflict, gin.H{
		"error": err.Error(),
		"code":  "plan_switch_blocked",
		"current_plan": gin.H{
			"plan_id": cur.PlanID, "slug": cur.PlanSlug, "name_zh": cur.PlanNameZh, "name_en": cur.PlanNameEn,
		},
		"expires_at": cur.ExpiresAt,
	})
	return true
}

func writePlanSaveError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "plan not found"})
	case errors.Is(err, ErrPlanSlugExists):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
	}
}

// ListPublicPlans lists the plans the current user may buy, with whether buying renews or is blocked.
func (h *Handlers) ListPublicPlans(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	plans, err := h.svc.PurchasablePlans(c.Request.Context(), u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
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
	if writePlanSwitchBlocked(c, err) {
		return
	}
	if err != nil {
		if errors.Is(err, ErrInsufficientBalance) {
			c.JSON(http.StatusPaymentRequired, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrPlanUnavailable) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "plan_unavailable"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": sub, "wallet": wallet})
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
	if err := validatePlanInput(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	created, err := h.svc.Store().CreatePlan(c.Request.Context(), req)
	if err != nil {
		writePlanSaveError(c, err)
		return
	}
	h.svc.Audit(c.Request.Context(), "plan.create", "plan", strconv.FormatInt(created.ID, 10),
		gin.H{"slug": created.Slug, "price_micro": created.PriceMicro, "enabled": created.Enabled})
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
	if err := validatePlanInput(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	req.ID = id
	before, _ := h.svc.Store().GetPlan(c.Request.Context(), id)
	updated, err := h.svc.Store().UpdatePlan(c.Request.Context(), req)
	if err != nil {
		writePlanSaveError(c, err)
		return
	}
	action := "plan.update"
	if before != nil && before.Enabled != updated.Enabled {
		action = map[bool]string{true: "plan.enable", false: "plan.disable"}[updated.Enabled]
	}
	h.svc.Audit(c.Request.Context(), action, "plan", strconv.FormatInt(id, 10),
		gin.H{"slug": updated.Slug, "changed_keys": lo.Without(changedKeys(before, updated), "updated_at")})
	c.JSON(http.StatusOK, updated)
}

func (h *Handlers) AdminDeletePlan(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid plan id"})
		return
	}
	before, _ := h.svc.Store().GetPlan(c.Request.Context(), id)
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
	var detail gin.H
	if before != nil {
		detail = gin.H{"slug": before.Slug, "price_micro": before.PriceMicro}
	}
	h.svc.Audit(c.Request.Context(), "plan.delete", "plan", strconv.FormatInt(id, 10), detail)
	c.JSON(http.StatusOK, gin.H{"deleted": true})
}

// AdminGetSubscription shows a user's active subscription (null without one) and what cancelling it with a
// pro-rata refund would pay back.
func (h *Handlers) AdminGetSubscription(c *gin.Context) {
	userID, ok := h.targetUser(c)
	if !ok {
		return
	}
	rs, err := h.svc.GetSettings(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	sub, err := h.svc.Store().GetActiveSubscription(c.Request.Context(), userID, quotaLocation(rs))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var refund int64
	if sub != nil {
		refund = sub.proratedRefund(time.Now().UTC())
	}
	c.JSON(http.StatusOK, gin.H{"subscription": sub, "prorated_refund_micro": refund})
}

// AdminCancelSubscription ends a user's active subscription now. prorated_refund pays the wallet back for the
// whole days left; without it nothing is refunded.
func (h *Handlers) AdminCancelSubscription(c *gin.Context) {
	userID, ok := h.targetUser(c)
	if !ok {
		return
	}
	var req struct {
		ProratedRefund bool `json:"prorated_refund"`
	}
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ctx := c.Request.Context()
	sub, refund, wallet, err := h.svc.Store().CancelSubscription(ctx, userID, req.ProratedRefund)
	if errors.Is(err, ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "the user has no active subscription"})
		return
	}
	if errors.Is(err, ErrPlanPaymentRefunded) {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "plan_payment_refunded"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.svc.Audit(ctx, "subscription.cancel", "user", strconv.Itoa(userID), gin.H{
		"subscription_id": sub.ID, "plan_slug": sub.PlanSlug, "expires_at": sub.ExpiresAt,
		"prorated_refund": req.ProratedRefund, "refund_micro": refund,
	})
	c.JSON(http.StatusOK, gin.H{"subscription": sub, "refund_micro": refund, "wallet": wallet})
}
