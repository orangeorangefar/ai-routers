// 职责: 处理支付渠道列表、下单、订单查询、取消订单、沙箱付款与支付回调接口，以及管理员订单列表、支付事件查询、手动同步订单状态、人工标记已付与渠道凭证测试。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/service_order_close.go
//   internal/commercial/store_orders.go
//   internal/commercial/handlers.go
// 注意事项:
//   支付回调路由位于 /commercial/payments/webhook/:provider，由各网关适配器完成密码学验签。
//   下单超出新账号单笔限额时 400 带 code=topup_limit_new_account，前端按 code 而不是 error 文案识别。
//   下单不带 client 时按 User-Agent 猜设备；微信内置浏览器按 pc 处理（微信 H5 支付不能在微信里调起）。

package commercial

import (
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/commercial/payment"
	"github.com/looplj/axonhub/internal/log"
)

func (h *Handlers) registerOrderRoutes(u, m *gin.RouterGroup) {
	u.GET("/payment-channels", h.ListPaymentChannels)
	u.POST("/orders", h.CreateOrder)
	u.GET("/orders", h.ListMyOrders)
	u.GET("/orders/:orderNo", h.GetOrder)
	u.POST("/orders/:orderNo/sandbox-pay", h.SandboxPayOrder)
	u.POST("/orders/:orderNo/cancel", h.CancelOrder)
	m.GET("/orders", h.AdminListOrders)
	m.GET("/payment-events", h.AdminListPaymentEvents)
	m.POST("/orders/:orderNo/sync", h.AdminSyncOrder)
	m.POST("/orders/:orderNo/mark-paid", h.AdminMarkOrderPaid)
	m.POST("/payment-channels/:provider/test", h.AdminTestPaymentChannel)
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
		log.Error(c.Request.Context(), "commercial list payment channels failed", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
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
	if req.Client == "" {
		req.Client = clientOf(c.Request.UserAgent())
	}
	ord, err := h.svc.CreateOrder(c.Request.Context(), u.ID, req, requestOrigin(c), c.ClientIP())
	if writePlanSwitchBlocked(c, err) {
		return
	}
	if limit, ok := errors.AsType[*TopupLimitError](err); ok {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": err.Error(), "code": "topup_limit_new_account",
			"max_amount_micro": limit.MaxMicro, "limit_lifts_at": limit.Until,
		})
		return
	}
	if errors.Is(err, ErrPlanUnavailable) {
		// Same answer as buying the plan from the wallet, so the page knows to reload the plan list.
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "plan_unavailable"})
		return
	}
	if errors.Is(err, ErrGatewayCheckout) {
		c.JSON(http.StatusBadGateway, gin.H{
			"error": "Payment gateway failed to create checkout. Please retry or choose another method.",
			"code":  "gateway_checkout_failed",
		})
		return
	}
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

var mobileUserAgent = regexp.MustCompile(`(?i)Mobi|Android|iPhone|iPad|iPod|HarmonyOS`)

// clientOf guesses the payer's device from the User-Agent. WeChat's own browser counts as pc: WeChat Pay
// H5 refuses to run inside WeChat, while a QR code there can be paid with a long press.
func clientOf(userAgent string) string {
	if !strings.Contains(userAgent, "MicroMessenger") && mobileUserAgent.MatchString(userAgent) {
		return ClientMobile
	}
	return ClientPC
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
		log.Error(c.Request.Context(), "commercial list orders failed", log.Int("user_id", u.ID), log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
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
		log.Error(c.Request.Context(), "commercial get order failed", log.Int("user_id", u.ID), log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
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
		case errors.Is(err, ErrOrderExpired), errors.Is(err, ErrOrderCancelled):
			c.JSON(http.StatusGone, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"order": ord, "already_paid": alreadyPaid})
}

// CancelOrder cancels one of the caller's unpaid orders (any order for a System Owner), closing it at the
// gateway first; an order the gateway reports paid is settled instead.
func (h *Handlers) CancelOrder(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	ord, result, err := h.svc.CancelOrder(c.Request.Context(), u.ID, u.IsOwner, c.Param("orderNo"))
	if err != nil {
		c.JSON(orderActionStatus(err), gin.H{"error": err.Error(), "result": result})
		return
	}
	c.JSON(http.StatusOK, gin.H{"order": ord, "result": result})
}

// AdminMarkOrderPaid settles an order by hand; the body needs provider_trade_no and note.
func (h *Handlers) AdminMarkOrderPaid(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var req struct {
		ProviderTradeNo string `json:"provider_trade_no"`
		Note            string `json:"note"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ord, result, err := h.svc.MarkOrderPaid(c.Request.Context(), u.ID, c.Param("orderNo"), req.ProviderTradeNo, req.Note)
	if err != nil {
		c.JSON(orderActionStatus(err), gin.H{"error": err.Error(), "result": result})
		return
	}
	c.JSON(http.StatusOK, gin.H{"order": ord, "result": result})
}

// AdminTestPaymentChannel checks a channel's saved credentials against its gateway. A gateway that refuses
// them is a test result, answered 200 with ok false and the reason.
func (h *Handlers) AdminTestPaymentChannel(c *gin.Context) {
	provider := c.Param("provider")
	tradeStatus, err := h.svc.TestPaymentChannel(c.Request.Context(), provider)
	switch {
	case err == nil:
		c.JSON(http.StatusOK, gin.H{"ok": true, "provider": provider, "trade_status": tradeStatus})
	case errors.Is(err, ErrGatewayQuery):
		c.JSON(http.StatusOK, gin.H{"ok": false, "provider": provider, "error": err.Error()})
	default:
		c.JSON(orderActionStatus(err), gin.H{"error": err.Error()})
	}
}

// orderActionStatus maps an error of an order action (sync, cancel, mark paid) to its HTTP status.
func orderActionStatus(err error) int {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, ErrInvalidInput), errors.Is(err, payment.ErrQueryNotSupported), errors.Is(err, ErrProviderDisabled):
		return http.StatusBadRequest
	case errors.Is(err, ErrPaymentMismatch), errors.Is(err, ErrAlreadyPaid):
		return http.StatusConflict
	case errors.Is(err, ErrGatewayQuery), errors.Is(err, ErrGatewayClose):
		return http.StatusBadGateway
	}
	return http.StatusInternalServerError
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

// AdminSyncOrder asks the gateway about one order now and settles it if paid.
func (h *Handlers) AdminSyncOrder(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	ord, result, tradeStatus, err := h.svc.SyncOrder(c.Request.Context(), u.ID, c.Param("orderNo"))
	if err != nil {
		c.JSON(orderActionStatus(err), gin.H{"error": err.Error(), "result": result, "trade_status": tradeStatus})
		return
	}
	c.JSON(http.StatusOK, gin.H{"order": ord, "result": result, "trade_status": tradeStatus})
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
