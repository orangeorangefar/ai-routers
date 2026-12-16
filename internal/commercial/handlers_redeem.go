// 职责: 处理用户兑换码领取，以及管理员兑换码列表、批量生成与删除接口。
// 关联文件:
//   internal/commercial/store_redeem.go
//   internal/commercial/handlers.go

package commercial

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) registerRedeemRoutes(u, m *gin.RouterGroup) {
	u.POST("/redeem", h.ClaimRedeemCode)
	m.GET("/redeem-codes", h.AdminListRedeemCodes)
	m.POST("/redeem-codes/batch", h.AdminBatchCreateRedeemCodes)
	m.DELETE("/redeem-codes/:id", h.AdminDeleteRedeemCode)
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
		ExpiresInDays int     `json:"expires_in_days" binding:"max=3650"` // MySQL TIMESTAMP ends in 2038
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
	// Never audit the codes themselves: they are bearer credentials.
	detail := gin.H{"count": len(items), "value_micro": USDToMicro(req.ValueUSD), "max_uses": req.MaxUses, "expires_at": expiresAt, "prefix": req.Prefix}
	if len(items) > 0 {
		detail["first_id"], detail["last_id"] = items[0].ID, items[len(items)-1].ID
	}
	h.svc.Audit(c.Request.Context(), "redeem.batch_create", "redeem_batch", req.BatchLabel, detail)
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
	h.svc.Audit(c.Request.Context(), "redeem.delete", "redeem_code", strconv.FormatInt(id, 10), nil)
	c.JSON(http.StatusOK, gin.H{"deleted": true})
}
