// 职责: 处理付款结果以外的已验签渠道事件：付款在下单后失败时把订单置为 failed；渠道报告退款时同步本站待定退款、渠道退得比本站记的多就告警；拒付只记事件并告警。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/service_refunds.go
//   internal/commercial/store_orders.go
//   internal/commercial/payment/stripe.go
// 注意事项:
//   拒付（dispute）不扣钱包也不撤返佣：银行还可能判商户胜诉，由 Owner 在渠道后台应诉，败诉后再走退款或人工处理。
//   渠道侧多出来的退款（在渠道后台直接退的）不自动入账扣款，只告警 payment_refund_unmatched，由 Owner 用 offline=true 登记。
//   订单号对不上本站订单的事件也回 200：重发不会让它对上。

package commercial

import (
	"context"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/commercial/payment"
	"github.com/looplj/axonhub/internal/log"
)

// Payment event results of the callbacks below, see PaymentEvent.
const (
	paymentResultFailed  = "failed"  // the gateway reports the payment failed
	paymentResultDispute = "dispute" // the payer disputed the payment
)

// orderOfNotify returns the order a verified callback is about, or nil when no order of this site and
// gateway has its order number.
func (s *Service) orderOfNotify(ctx context.Context, providerName string, res *payment.NotifyResult) (*Order, error) {
	if res.OrderNo == "" {
		return nil, nil
	}
	ord, err := s.store.GetOrderByNo(ctx, res.OrderNo)
	if errors.Is(err, ErrNotFound) || err == nil && !strings.EqualFold(ord.Provider, providerName) {
		return nil, nil
	}
	return ord, err
}

// applyPaymentFailed marks the order failed when its payment failed after checkout, e.g. a bank debit that
// was returned: the payer has to order again. A settled order is left as it is.
func (s *Service) applyPaymentFailed(ctx context.Context, providerName string, res *payment.NotifyResult) error {
	event := PaymentEvent{OrderNo: res.OrderNo, Provider: providerName, EventType: paymentEventCallback, Verified: true, Result: paymentResultFailed}
	detail := map[string]any{"trade_no": res.ProviderTradeNo, "trade_status": res.TradeStatus, "gateway_event": res.EventType}
	ord, err := s.orderOfNotify(ctx, providerName, res)
	if err != nil {
		return err
	}
	if ord == nil {
		event.Result, detail["error"] = paymentResultRejected, "no such order here"
		s.recordPaymentEvent(ctx, event, detail)
		return nil
	}
	if err := s.store.FailOrder(ctx, ord.OrderNo, time.Now().UTC()); err != nil {
		return err
	}
	if ord, err = s.store.GetOrderByNo(ctx, ord.OrderNo); err != nil {
		return err
	}
	detail["order_status"] = ord.Status
	s.recordPaymentEvent(ctx, event, detail)
	return nil
}

// applyChargeRefunded syncs the pending refunds of an order whose payment the gateway reports refunded,
// then compares what the gateway has refunded in all with what this site booked. More at the gateway
// means a refund made in its dashboard, which an Owner has to register here.
func (s *Service) applyChargeRefunded(ctx context.Context, rs *RuntimeSettings, providerName string, res *payment.NotifyResult) error {
	if res.OrderNo == "" {
		return nil // not a payment of this site's checkout
	}
	event := PaymentEvent{OrderNo: res.OrderNo, Provider: providerName, EventType: paymentEventCallback, Verified: true, Result: paymentResultRefunded}
	detail := map[string]any{"trade_no": res.ProviderTradeNo, "gateway_event": res.EventType, "gateway_refunded_cents": res.RefundedCents}
	ord, err := s.orderOfNotify(ctx, providerName, res)
	if err != nil {
		return err
	}
	var booked int64
	if ord != nil {
		refunds, err := s.store.ListRefunds(ctx, ord.OrderNo)
		if err != nil {
			return err
		}
		for i := range refunds {
			r := &refunds[i]
			if r.Status == RefundStatusPending {
				latest, err := s.syncRefund(ctx, rs, r, map[string]any{"trigger": "callback"})
				if err != nil && !errors.Is(err, ErrGatewayRefund) {
					log.Warn(ctx, "commercial refund sync on callback failed", log.String("refund_no", r.RefundNo), log.Cause(err))
				}
				if latest != nil {
					r = latest
				}
			}
			if r.Status != RefundStatusFailed { // pending refunds count: the gateway's total includes them
				booked += r.gatewayCents()
			}
		}
	} else {
		detail["error"] = "no such order here"
	}
	detail["booked_refund_cents"] = booked
	if res.RefundedCents > booked {
		event.Result = paymentResultRejected
		s.alerter.Notify(ctx, "payment_refund_unmatched", providerName, map[string]any{
			"order_no": res.OrderNo, "gateway_refunded_cents": res.RefundedCents, "booked_refund_cents": booked,
		})
	}
	s.recordPaymentEvent(ctx, event, detail)
	return nil
}

// applyDispute files a payer's dispute of a payment on its order and alerts the Owners, who answer it in
// the gateway's dashboard. Nothing is taken back: the bank may still rule for the merchant.
func (s *Service) applyDispute(ctx context.Context, providerName string, res *payment.NotifyResult) {
	d := res.Dispute
	detail := map[string]any{
		"gateway_event": res.EventType, "dispute_id": d.ID, "charge_id": d.ChargeID, "amount_cents": d.AmountCents,
		"currency": d.Currency, "reason": d.Reason, "status": d.Status,
	}
	s.recordPaymentEvent(ctx, PaymentEvent{OrderNo: res.OrderNo, Provider: providerName, EventType: paymentEventCallback, Verified: true, Result: paymentResultDispute}, detail)
	alert := map[string]any{"order_no": res.OrderNo}
	maps.Copy(alert, detail)
	s.alerter.Notify(ctx, "payment_dispute", providerName, alert)
}
