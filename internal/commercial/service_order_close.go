// 职责: 取消未付订单（先向渠道关单，渠道说已付就改走核销），以及 Owner 在渠道已到账但回调和查单都失败时人工标记订单已付。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/store_orders.go
//   internal/commercial/payment/provider.go
//   internal/commercial/handlers_orders.go
// 注意事项:
//   只有渠道确认关单、订单从未到达渠道或渠道不支持关单时才置为 cancelled；关单失败时订单保持未付，返回 ErrGatewayClose。
//   已取消的订单仍会被迟到的付款核销（CompleteOrderPaid 接受 cancelled，轮询查单也照常查它）：易支付不能关单，支付宝没人打开过的收银台在 time_expire 前仍能付款。
//   人工标记已付走 applyPaymentResult，不比对金额（由 Owner 凭渠道流水号担保），支付事件记为 verified=false；
//   流水号已记在同渠道另一订单上时拒绝（ErrPaymentMismatch），一笔到账不能入账两次。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/looplj/axonhub/internal/commercial/payment"
)

// ErrGatewayClose marks an order its gateway would not close; the order stays unpaid and payable.
var ErrGatewayClose = errors.New("payment gateway did not close the order")

// CancelOrder cancels an unpaid order for its buyer or a System Owner. The order is closed at its gateway
// first and marked cancelled only once the gateway will take no payment for it; if the gateway has taken
// the payment meanwhile, the order is settled instead. It returns the order as it stands afterwards and
// the outcome: cancelled, or the settlement result (credited, already_paid).
func (s *Service) CancelOrder(ctx context.Context, actorUserID int, isOwner bool, orderNo string) (*Order, string, error) {
	ord, err := s.store.GetOrderByNo(ctx, orderNo)
	if err != nil {
		return nil, "", err
	}
	if !isOwner && ord.UserID != actorUserID {
		return nil, "", ErrForbidden
	}
	switch ord.Status {
	case OrderStatusCancelled:
		return ord, paymentResultCancelled, nil
	case OrderStatusPending, OrderStatusExpired:
	default:
		return nil, "", ErrAlreadyPaid
	}
	result, err := s.cancelOrder(ctx, ord, actorUserID)
	if isOwner { // an Owner cancelling is an admin action, whatever came of it
		audit := map[string]any{"result": result, "user_id": ord.UserID}
		if err != nil {
			audit["error"] = errText(err)
		}
		s.Audit(ctx, "order.cancel", "order", orderNo, audit)
	}
	if err != nil {
		return nil, result, err
	}
	ord, err = s.store.GetOrderByNo(ctx, orderNo)
	return ord, result, err
}

// cancelOrder closes an unpaid order at its gateway and marks it cancelled, or settles it when the gateway
// already has the payment. It files a close event and returns its result.
func (s *Service) cancelOrder(ctx context.Context, ord *Order, actorUserID int) (string, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return "", err
	}
	event := PaymentEvent{OrderNo: ord.OrderNo, Provider: ord.Provider, EventType: paymentEventClose}
	detail := map[string]any{"actor_user_id": actorUserID}
	if ord.PayURL != "" || ord.QRCode != "" { // the order reached its gateway: close it there first
		// Like callbacks, closing uses the saved keys whatever the enabled switch says.
		provider, err := paymentProvider(rs, ord.Provider)
		if err != nil {
			return "", err
		}
		paid, err := provider.CloseOrder(ctx, ord.OrderNo, ord.ProviderTradeNo)
		switch {
		case err == nil && paid != nil: // the buyer paid before the close went through
			return s.applyPaymentResult(ctx, rs, ord.Provider, paymentEventClose, paid, detail)
		case errors.Is(err, payment.ErrCloseNotSupported):
			detail["gateway"] = "cannot close" // the payment page stays usable; a late payment still settles
		case err != nil:
			detail["error"] = errText(err)
			event.Result = paymentResultError
			s.recordPaymentEvent(ctx, event, detail)
			return paymentResultError, fmt.Errorf("%w: %w", ErrGatewayClose, err)
		default:
			event.Verified = true
		}
	}

	if err := s.store.CancelOrder(ctx, ord.OrderNo, time.Now().UTC()); err != nil {
		return "", err
	}
	// Read back rather than trust the UPDATE: a callback may have settled the order in between.
	now, err := s.store.GetOrderByNo(ctx, ord.OrderNo)
	if err != nil {
		return "", err
	}
	switch now.Status {
	case OrderStatusCancelled:
		event.Result = paymentResultCancelled
	case OrderStatusPaid:
		event.Result = paymentResultAlreadyPaid
	default:
		return "", ErrAlreadyPaid
	}
	s.recordPaymentEvent(ctx, event, detail)
	return event.Result, nil
}

// MarkOrderPaid lets a System Owner settle an order by hand, only for when the gateway has the money but
// neither its callback nor a query got through. It takes the callback's settlement path without the amount
// check: the Owner vouches for the payment with the gateway's trade number and a note, both required.
func (s *Service) MarkOrderPaid(ctx context.Context, actorUserID int, orderNo, providerTradeNo, note string) (*Order, string, error) {
	providerTradeNo, note = strings.TrimSpace(providerTradeNo), strings.TrimSpace(note)
	switch {
	case providerTradeNo == "" || note == "":
		return nil, "", fmt.Errorf("%w: provider_trade_no and note are both required", ErrInvalidInput)
	case len(providerTradeNo) > 128:
		return nil, "", fmt.Errorf("%w: provider_trade_no is longer than 128 characters", ErrInvalidInput)
	case utf8.RuneCountInString(note) > 500:
		return nil, "", fmt.Errorf("%w: note is longer than 500 characters", ErrInvalidInput)
	}
	ord, err := s.store.GetOrderByNo(ctx, orderNo)
	if err != nil {
		return nil, "", err
	}
	if ord.Provider == "sandbox" {
		return nil, "", fmt.Errorf("%w: sandbox orders are settled with sandbox-pay", ErrInvalidInput)
	}
	// One gateway payment settles one order: a trade number that another order holds is a typo or a
	// payment counted twice.
	other, err := s.store.OrderNoWithTradeNo(ctx, ord.Provider, providerTradeNo, ord.OrderNo)
	if err != nil {
		return nil, "", err
	}
	if other != "" {
		return nil, "", fmt.Errorf("%w: trade number %s is already recorded on order %s", ErrPaymentMismatch, providerTradeNo, other)
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, "", err
	}

	res := &payment.NotifyResult{OrderNo: ord.OrderNo, ProviderTradeNo: providerTradeNo, Paid: true, TradeStatus: "MANUAL"}
	result, err := s.applyPaymentResult(ctx, rs, ord.Provider, paymentEventManual, res,
		map[string]any{"trigger": "admin", "actor_user_id": actorUserID, "note": note})
	audit := map[string]any{"result": result, "trade_no": providerTradeNo, "note": note}
	if err != nil {
		audit["error"] = errText(err)
	}
	s.Audit(ctx, "order.mark_paid", "order", orderNo, audit)
	if err != nil {
		return nil, result, err
	}
	ord, err = s.store.GetOrderByNo(ctx, orderNo)
	return ord, result, err
}
