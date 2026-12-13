// 职责: 处理管理端退款接口：发起全额或部分退款、查看订单的退款、同步待定退款状态与人工定夺待定退款。
// 关联文件:
//   internal/commercial/service_refunds.go
//   internal/commercial/store_refunds.go
//   internal/commercial/handlers.go
// 注意事项:
//   出错响应带 code 字段，前端按 code 而不是 error 文案识别；退款已落账后出错（渠道拒绝、结果未知）时响应里仍带 refund 和 order。

package commercial

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/commercial/payment"
)

func (h *Handlers) registerRefundRoutes(m *gin.RouterGroup) {
	m.POST("/orders/:orderNo/refunds", h.AdminCreateRefund)
	m.GET("/orders/:orderNo/refunds", h.AdminListRefunds)
	m.POST("/refunds/:refundNo/sync", h.AdminSyncRefund)
	m.POST("/refunds/:refundNo/resolve", h.AdminResolveRefund)
}

// refundErrorStatus maps an error of a refund action to its HTTP status and code.
func refundErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, ErrRefundUnknown):
		return http.StatusAccepted, "refund_unknown"
	case errors.Is(err, payment.ErrRefundNotSupported):
		return http.StatusBadGateway, "refund_not_supported"
	case errors.Is(err, ErrGatewayRefund):
		return http.StatusBadGateway, "refund_failed"
	case errors.Is(err, ErrInsufficientBalance):
		return http.StatusConflict, "insufficient_balance"
	case errors.Is(err, ErrRefundConflict):
		return http.StatusConflict, "refund_no_conflict"
	case errors.Is(err, ErrOrderNotRefundable):
		return http.StatusConflict, "order_not_refundable"
	case errors.Is(err, ErrRefundSettled):
		return http.StatusConflict, "refund_not_pending"
	case errors.Is(err, payment.ErrQueryNotSupported):
		return http.StatusBadRequest, "query_not_supported"
	case errors.Is(err, ErrInvalidInput):
		return http.StatusBadRequest, "invalid_input"
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, "not_found"
	}
	return http.StatusInternalServerError, "internal_error"
}

func writeRefundOutcome(c *gin.Context, out *RefundOutcome, err error) {
	if err == nil {
		c.JSON(http.StatusOK, out)
		return
	}
	status, code := refundErrorStatus(err)
	body := gin.H{"error": err.Error(), "code": code}
	if out != nil {
		body["refund"], body["order"], body["replayed"], body["result"] = out.Refund, out.Order, out.Replayed, out.Result
	}
	c.JSON(status, body)
}

// AdminCreateRefund refunds a paid order; the body is a RefundInput.
func (h *Handlers) AdminCreateRefund(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var in RefundInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_input"})
		return
	}
	out, err := h.svc.CreateRefund(c.Request.Context(), u.ID, c.Param("orderNo"), in, requestOrigin(c))
	writeRefundOutcome(c, out, err)
}

// AdminListRefunds lists an order's refunds oldest first, with the order.
func (h *Handlers) AdminListRefunds(c *gin.Context) {
	ord, items, err := h.svc.ListOrderRefunds(c.Request.Context(), c.Param("orderNo"))
	if err != nil {
		status, code := refundErrorStatus(err)
		c.JSON(status, gin.H{"error": err.Error(), "code": code})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "order": ord})
}

// AdminSyncRefund asks the gateway about a pending refund now.
func (h *Handlers) AdminSyncRefund(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	out, err := h.svc.SyncRefund(c.Request.Context(), u.ID, c.Param("refundNo"))
	writeRefundOutcome(c, out, err)
}

// AdminResolveRefund settles a pending refund by hand; the body needs status (succeeded or failed) and note.
func (h *Handlers) AdminResolveRefund(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var req struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_input"})
		return
	}
	out, err := h.svc.ResolveRefund(c.Request.Context(), u.ID, c.Param("refundNo"), req.Status, req.Note)
	writeRefundOutcome(c, out, err)
}
