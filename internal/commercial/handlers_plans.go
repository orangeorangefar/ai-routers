// 职责: 处理在售套餐列表与钱包订阅接口，以及管理员套餐增删改查与参数校验。
// 关联文件:
//   internal/commercial/service_plans.go
//   internal/commercial/store_plans.go
//   internal/commercial/handlers.go

package commercial

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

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
	if err := validatePlanInput(req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	req.ID = id
	before, _ := h.svc.Store().GetPlan(c.Request.Context(), id)
	updated, err := h.svc.Store().UpdatePlan(c.Request.Context(), req)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "plan not found"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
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
