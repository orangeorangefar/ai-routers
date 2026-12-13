// 职责: 处理支付渠道列表、下单、订单查询、沙箱付款与支付回调接口，以及管理员订单列表与支付事件查询。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/store_orders.go
//   internal/commercial/handlers.go
// 注意事项:
//   支付回调路由位于 /commercial/payments/webhook/:provider，由各网关适配器完成密码学验签。

package commercial

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) registerOrderRoutes(u, m *gin.RouterGroup) {
	u.GET("/payment-channels", h.ListPaymentChannels)
	u.POST("/orders", h.CreateOrder)
	u.GET("/orders", h.ListMyOrders)
	u.GET("/orders/:orderNo", h.GetOrder)
	u.POST("/orders/:orderNo/sandbox-pay", h.SandboxPayOrder)
	m.GET("/orders", h.AdminListOrders)
	m.GET("/payment-events", h.AdminListPaymentEvents)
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

// AdminListPaymentEvents lists payment events newest first, optionally for one order_no.
func (h *Handlers) AdminListPaymentEvents(c *gin.Context) {
	limit, offset := parsePage(c)
	items, total, err := h.svc.Store().ListPaymentEvents(c.Request.Context(), strings.TrimSpace(c.Query("order_no")), limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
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
