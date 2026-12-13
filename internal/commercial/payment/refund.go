// 职责: 定义渠道无关的退款请求与结果、退款状态和「渠道没有退款接口」错误，以及分转元字符串的整数格式化。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/payment/alipay.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/stripe.go
//   internal/commercial/service_refunds.go
// 注意事项:
//   Refund 返回 error 表示结果未知（可能已退），调用方只能保持退款待定、稍后查询；只有 ErrRefundNotSupported 确定什么都没退。
//   RefundNotFound 只由 QueryRefund 返回，表示渠道没收到这笔退款：用同一退款单号重发是安全的。

package payment

import (
	"errors"
	"fmt"
)

// RefundRequest asks a gateway to return part or all of a paid order.
type RefundRequest struct {
	OrderNo          string // merchant order number (out_trade_no)
	ProviderTradeNo  string // the gateway's trade id saved at settlement; Stripe: the Checkout Session id
	PaymentID        string // Stripe PaymentIntent id, when known
	RefundNo         string // merchant refund number: the gateway's idempotency key for this refund
	ProviderRefundID string // the gateway's own refund id, once known
	AmountCents      int64  // this refund in the order's minor unit: CNY fen or USD cents
	TotalCents       int64  // what the order was paid, same unit (WeChat Pay wants it)
	Reason           string
	NotifyURL        string // where WeChat Pay posts the refund result; "" uses the merchant platform setting
}

// Refund statuses, see RefundResult.Status.
const (
	RefundSucceeded = "succeeded"
	RefundPending   = "pending"   // accepted but not finished: a callback or a later query tells the outcome
	RefundFailed    = "failed"    // refused or closed: nothing went back to the buyer
	RefundNotFound  = "not_found" // QueryRefund only: the gateway never got this refund
)

// RefundResult is a gateway's word about one refund.
type RefundResult struct {
	OrderNo          string
	RefundNo         string
	ProviderRefundID string
	Status           string
	AmountCents      int64  // the refund amount the gateway reports; 0 when it does not say
	GatewayStatus    string // the gateway's own status or error code, for the payment event log
	FailureReason    string
	// Abnormal marks a WeChat Pay refund that could not be paid back (ABNORMAL): it stays pending until
	// the merchant handles it in the merchant platform.
	Abnormal bool
}

// ErrRefundNotSupported is Refund's answer for a channel without a refund API. Nothing was refunded.
var ErrRefundNotSupported = errors.New("this payment channel has no refund API (线下退款后人工登记): refund in its merchant portal, then register it here with offline=true")

// yuan formats fen as a decimal yuan amount such as "12.34", without going through floating point.
func yuan(fen int64) string { return fmt.Sprintf("%d.%02d", fen/100, fen%100) }
