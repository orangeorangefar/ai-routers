// 职责: 计费线接口：用户按日期或按请求 ID 查看自己的扣费明细；Owner 增删改查按次价格，设置或清除单个用户的每日消费上限。
// 关联文件:
//   internal/commercial/store_user_charges.go
//   internal/commercial/store_charges.go
//   internal/commercial/billing_limits.go
//   internal/commercial/handlers.go
//   internal/commercial/service_audit.go

package commercial

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

func (h *Handlers) registerBillingRoutes(u, m *gin.RouterGroup) {
	u.GET("/charges", h.ListMyCharges)
	m.GET("/call-prices", h.AdminListCallPrices)
	m.POST("/call-prices", h.AdminCreateCallPrice)
	m.PUT("/call-prices/:id", h.AdminUpdateCallPrice)
	m.DELETE("/call-prices/:id", h.AdminDeleteCallPrice)
	m.GET("/wallets/:userId/daily-spend-cap", h.AdminGetDailySpendCap)
	m.PUT("/wallets/:userId/daily-spend-cap", h.AdminSetDailySpendCap)
	m.DELETE("/wallets/:userId/daily-spend-cap", h.AdminClearDailySpendCap)
}

// maxChargeRequestIDs caps request_ids at one page of the request list.
const maxChargeRequestIDs = 200

// ListMyCharges pages the current user's charges, newest first, over the days the query asks for as reports do:
// from and to, or days, in the quota time zone; the last 30 days by default. With request_ids=1,2,3 it lists
// instead every charge of those requests, whatever their day, unpaged.
func (h *Handlers) ListMyCharges(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if raw, ok := c.GetQuery("request_ids"); ok {
		ids, err := parseRequestIDs(raw)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		items, err := h.svc.Store().ListUserChargesForRequests(c.Request.Context(), u.ID, ids)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": items, "total": len(items)})
		return
	}
	r, ok := h.reportRange(c)
	if !ok {
		return
	}
	limit, offset := parsePage(c)
	items, total, err := h.svc.Store().ListUserCharges(c.Request.Context(), u.ID, r, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"items": items, "total": total, "from": r.day(0), "to": r.day(r.days() - 1),
		"quota_timezone": r.zone.String(),
	})
}

// parseRequestIDs reads request_ids: 1 to maxChargeRequestIDs positive request ids, comma separated.
func parseRequestIDs(raw string) ([]int64, error) {
	parts := strings.Split(raw, ",")
	if strings.TrimSpace(raw) == "" || len(parts) > maxChargeRequestIDs {
		return nil, fmt.Errorf("request_ids must list 1 to %d request ids", maxChargeRequestIDs)
	}
	ids := make([]int64, len(parts))
	for i, part := range parts {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("request_ids: %q is not a request id", part)
		}
		ids[i] = id
	}
	return ids, nil
}

// callPriceInput is the body of create and update; enabled left out means true on create and unchanged on update.
type callPriceInput struct {
	Model       string  `json:"model"`
	PriceMicro  int64   `json:"price_micro"`
	Description *string `json:"description"`
	Enabled     *bool   `json:"enabled"`
}

func writeCallPriceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrInvalidInput):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	case errors.Is(err, ErrCallPriceExists):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	case errors.Is(err, ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "call price not found"})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
	}
}

func callPriceID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid call price id"})
		return 0, false
	}
	return id, true
}

func (h *Handlers) AdminListCallPrices(c *gin.Context) {
	items, err := h.svc.Store().ListCallPrices(c.Request.Context())
	if err != nil {
		writeCallPriceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h *Handlers) AdminCreateCallPrice(c *gin.Context) {
	var in callPriceInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	created, err := h.svc.Store().CreateCallPrice(c.Request.Context(),
		CallPrice{Model: in.Model, PriceMicro: in.PriceMicro, Description: lo.FromPtr(in.Description), Enabled: lo.FromPtrOr(in.Enabled, true)})
	if err != nil {
		writeCallPriceError(c, err)
		return
	}
	h.svc.Audit(c.Request.Context(), "call_price.create", "call_price", strconv.FormatInt(created.ID, 10),
		gin.H{"model": created.Model, "price_micro": created.PriceMicro, "enabled": created.Enabled})
	c.JSON(http.StatusCreated, created)
}

func (h *Handlers) AdminUpdateCallPrice(c *gin.Context) {
	id, ok := callPriceID(c)
	if !ok {
		return
	}
	var in callPriceInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	before, err := h.svc.Store().GetCallPrice(c.Request.Context(), id)
	if err != nil {
		writeCallPriceError(c, err)
		return
	}
	updated, err := h.svc.Store().UpdateCallPrice(c.Request.Context(),
		CallPrice{ID: id, Model: in.Model, PriceMicro: in.PriceMicro, Description: lo.FromPtrOr(in.Description, before.Description), Enabled: lo.FromPtrOr(in.Enabled, before.Enabled)})
	if err != nil {
		writeCallPriceError(c, err)
		return
	}
	h.svc.Audit(c.Request.Context(), "call_price.update", "call_price", strconv.FormatInt(id, 10),
		gin.H{"model": updated.Model, "price_micro": updated.PriceMicro, "changed_keys": lo.Without(changedKeys(before, updated), "updated_at")})
	c.JSON(http.StatusOK, updated)
}

func (h *Handlers) AdminDeleteCallPrice(c *gin.Context) {
	id, ok := callPriceID(c)
	if !ok {
		return
	}
	before, err := h.svc.Store().GetCallPrice(c.Request.Context(), id)
	if err != nil {
		writeCallPriceError(c, err)
		return
	}
	if err := h.svc.Store().DeleteCallPrice(c.Request.Context(), id); err != nil {
		writeCallPriceError(c, err)
		return
	}
	h.svc.Audit(c.Request.Context(), "call_price.delete", "call_price", strconv.FormatInt(id, 10),
		gin.H{"model": before.Model, "price_micro": before.PriceMicro})
	c.JSON(http.StatusOK, gin.H{"deleted": true})
}

// maxDailySpendCapMicro bounds a user's own daily spend cap: 1,000,000 USD, the wallet adjustment limit.
const maxDailySpendCapMicro = 1_000_000_000_000

// targetUser is the existing user a /wallets/:userId route names; otherwise it writes the error response.
func (h *Handlers) targetUser(c *gin.Context) (int, bool) {
	userID, err := strconv.Atoi(c.Param("userId"))
	if err != nil || userID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid userId"})
		return 0, false
	}
	exists, err := h.svc.UserExists(c.Request.Context(), userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return 0, false
	}
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "target user not found"})
		return 0, false
	}
	return userID, true
}

func (h *Handlers) writeDailySpendCap(c *gin.Context, userID int) {
	dc, err := h.svc.DailySpendCap(c.Request.Context(), userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, dc)
}

func (h *Handlers) AdminGetDailySpendCap(c *gin.Context) {
	if userID, ok := h.targetUser(c); ok {
		h.writeDailySpendCap(c, userID)
	}
}

// AdminSetDailySpendCap sets the user's own cap; 0 lifts the default cap for them.
func (h *Handlers) AdminSetDailySpendCap(c *gin.Context) {
	userID, ok := h.targetUser(c)
	if !ok {
		return
	}
	var in struct {
		DailySpendCapMicro *int64 `json:"daily_spend_cap_micro"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if in.DailySpendCapMicro == nil || *in.DailySpendCapMicro < 0 || *in.DailySpendCapMicro > maxDailySpendCapMicro {
		c.JSON(http.StatusBadRequest, gin.H{"error": "daily_spend_cap_micro must be between 0 (no cap) and 1000000000000"})
		return
	}
	h.setDailySpendCap(c, userID, in.DailySpendCapMicro, "wallet.set_daily_spend_cap")
}

// AdminClearDailySpendCap removes the user's own cap, so the default applies.
func (h *Handlers) AdminClearDailySpendCap(c *gin.Context) {
	if userID, ok := h.targetUser(c); ok {
		h.setDailySpendCap(c, userID, nil, "wallet.clear_daily_spend_cap")
	}
}

func (h *Handlers) setDailySpendCap(c *gin.Context, userID int, capMicro *int64, action string) {
	ctx := c.Request.Context()
	before, err := h.svc.Store().dailyUsage(ctx, userID, "")
	if err == nil {
		err = h.svc.Store().SetDailySpendCap(ctx, userID, capMicro)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.svc.Audit(ctx, action, "user", strconv.Itoa(userID),
		gin.H{"daily_spend_cap_micro": capMicro, "previous_daily_spend_cap_micro": before.capOverride})
	h.writeDailySpendCap(c, userID)
}
