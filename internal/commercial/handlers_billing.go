// 职责: 计费线的 Owner 管理接口：按次价格的增删改查。
// 关联文件:
//   internal/commercial/store_charges.go
//   internal/commercial/handlers.go
//   internal/commercial/service_audit.go

package commercial

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

func (h *Handlers) registerBillingRoutes(_, m *gin.RouterGroup) {
	m.GET("/call-prices", h.AdminListCallPrices)
	m.POST("/call-prices", h.AdminCreateCallPrice)
	m.PUT("/call-prices/:id", h.AdminUpdateCallPrice)
	m.DELETE("/call-prices/:id", h.AdminDeleteCallPrice)
}

// callPriceInput is the body of create and update; enabled left out means true on create and unchanged on update.
type callPriceInput struct {
	Model      string `json:"model"`
	PriceMicro int64  `json:"price_micro"`
	Enabled    *bool  `json:"enabled"`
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
		CallPrice{Model: in.Model, PriceMicro: in.PriceMicro, Enabled: lo.FromPtrOr(in.Enabled, true)})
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
		CallPrice{ID: id, Model: in.Model, PriceMicro: in.PriceMicro, Enabled: lo.FromPtrOr(in.Enabled, before.Enabled)})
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
