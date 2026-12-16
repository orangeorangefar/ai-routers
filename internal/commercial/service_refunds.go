// 职责: 管理端退款：校验请求、先落账再调渠道退款接口，按答复完成或撤销；处理渠道退款回调、后台查询待定退款、手动同步与 Owner 人工定夺。
// 关联文件:
//   internal/commercial/store_refunds.go
//   internal/commercial/handlers_refunds.go
//   internal/commercial/payment/refund.go
//   internal/commercial/service_order_jobs.go
// 注意事项:
//   渠道调用出错（超时、5xx）时结果未知、可能已退：退款保持 pending 并告警，只能查询或用同一退款单号重发，不能当作失败撤销。
//   易支付退款接口没有退款单号、不幂等，也不能查询：结果未知的易支付退款不会自动重发，由 Owner 到易支付后台核对后 resolve。
//   渠道没有退款接口（payment.ErrRefundNotSupported）时退款记为 failed 并撤销，Owner 线下退款后用 offline=true 另起退款单号登记。
//   只有 pending 的退款会改状态；已成功或已失败的退款再收到相反答复只告警（payment_refund_conflict），由 Owner 处理。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/looplj/axonhub/internal/commercial/payment"
	"github.com/looplj/axonhub/internal/log"
)

// RefundInput is a System Owner's request to refund an order.
type RefundInput struct {
	RefundNo         string `json:"refund_no"`          // idempotency key: one number refunds once; generated when empty
	AmountMicro      int64  `json:"amount_micro"`       // credits to take back; 0 refunds all not refunded yet
	Reason           string `json:"reason"`             // required, at most 80 characters (WeChat Pay's limit)
	Force            bool   `json:"force"`              // deduct even when it takes the buyer's balance below zero
	Offline          bool   `json:"offline"`            // already refunded outside the gateway API: only book it
	ProviderRefundID string `json:"provider_refund_id"` // offline only: the gateway's or bank's reference
}

// RefundOutcome is what an Owner's refund action came to.
type RefundOutcome struct {
	Refund   *Refund `json:"refund"`
	Order    *Order  `json:"order"`
	Replayed bool    `json:"replayed"` // refund_no named an earlier refund, returned as it stands
	Result   string  `json:"result"`   // refunded | refund_pending | refund_failed
}

var (
	ErrGatewayRefund = errors.New("payment gateway refused the refund")
	ErrRefundUnknown = errors.New("payment gateway did not answer the refund; it stays pending until a query or callback tells")
	ErrRefundSettled = errors.New("refund is no longer pending")
)

var refundNoPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{6,64}$`)

// Refund payment events and results, see PaymentEvent.
const (
	paymentEventRefund      = "refund"       // a refund sent to the gateway, or registered offline
	paymentEventRefundQuery = "refund_query" // a gateway query about a refund

	paymentResultRefunded      = "refunded"
	paymentResultRefundPending = "refund_pending"
	paymentResultRefundFailed  = "refund_failed"
)

func refundResult(status string) string {
	switch status {
	case RefundStatusSucceeded:
		return paymentResultRefunded
	case RefundStatusFailed:
		return paymentResultRefundFailed
	}
	return paymentResultRefundPending
}

// CreateRefund refunds a paid order in full or in part for a System Owner: it books the refund, then asks
// the order's gateway to send the money back, unless Offline. The outcome comes back with the error, if
// any: ErrGatewayRefund or payment.ErrRefundNotSupported (refund failed and undone), ErrRefundUnknown
// (still pending), ErrInsufficientBalance, ErrRefundConflict, ErrOrderNotRefundable.
func (s *Service) CreateRefund(ctx context.Context, actorUserID int, orderNo string, in RefundInput, requestOrigin string) (*RefundOutcome, error) {
	in.RefundNo, in.Reason, in.ProviderRefundID = strings.TrimSpace(in.RefundNo), strings.TrimSpace(in.Reason), strings.TrimSpace(in.ProviderRefundID)
	if in.RefundNo == "" {
		in.RefundNo = fmt.Sprintf("RF%s%s", time.Now().UTC().Format("20060102150405"), generateCode("", 4))
	}
	switch {
	case !refundNoPattern.MatchString(in.RefundNo):
		return nil, fmt.Errorf("%w: refund_no must be 6 to 64 letters, digits, _ or -", ErrInvalidInput)
	case in.Reason == "":
		return nil, fmt.Errorf("%w: reason is required", ErrInvalidInput)
	case utf8.RuneCountInString(in.Reason) > 80:
		return nil, fmt.Errorf("%w: reason is longer than 80 characters", ErrInvalidInput)
	case in.AmountMicro < 0:
		return nil, fmt.Errorf("%w: amount_micro must not be negative", ErrInvalidInput)
	case in.ProviderRefundID != "" && !in.Offline:
		return nil, fmt.Errorf("%w: provider_refund_id is only for offline refunds", ErrInvalidInput)
	case len(in.ProviderRefundID) > 128:
		return nil, fmt.Errorf("%w: provider_refund_id is longer than 128 characters", ErrInvalidInput)
	}
	ord, err := s.store.GetOrderByNo(ctx, orderNo)
	if err != nil {
		return nil, err
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	// Like callbacks, refunds use the saved keys whatever the enabled switch says.
	provider, err := paymentProvider(rs, ord.Provider)
	if err != nil {
		return nil, err
	}

	r, replayed, err := s.store.BeginRefund(ctx, refundStart{
		OrderNo: orderNo, RefundNo: in.RefundNo, AmountMicro: in.AmountMicro, Reason: in.Reason,
		Force: in.Force, Offline: in.Offline, ProviderRefundID: in.ProviderRefundID, CreatedBy: actorUserID,
	})
	audit := map[string]any{"refund_no": in.RefundNo, "amount_micro": in.AmountMicro, "force": in.Force, "offline": in.Offline, "reason": in.Reason}
	if err != nil {
		audit["error"] = errText(err)
		s.Audit(ctx, "refund.create", "order", orderNo, audit)
		return nil, err
	}

	detail := map[string]any{
		"trigger": "admin", "actor_user_id": actorUserID, "amount_micro": r.AmountMicro, "refund_cents": r.gatewayCents(),
		"wallet_deducted_micro": r.WalletDeductedMicro, "rebate_reversed_micro": r.RebateReversedMicro,
		"rebate_shortfall_micro": r.RebateShortfallMicro, "force": in.Force,
	}
	switch {
	case replayed:
		audit["replayed"] = true
	case in.Offline:
		detail["offline"] = true
		s.recordPaymentEvent(ctx, PaymentEvent{OrderNo: orderNo, Provider: r.Provider, EventType: paymentEventRefund, Result: paymentResultRefunded}, detail)
	default:
		res, callErr := provider.Refund(ctx, refundRequest(ord, r, refundNotifyURL(rs, s.publicURL, requestOrigin, ord.Provider)))
		r, err = s.applyRefundAnswer(ctx, r, paymentEventRefund, res, callErr, detail)
	}
	out := &RefundOutcome{Refund: r, Replayed: replayed, Result: refundResult(r.Status)}
	audit["result"], audit["amount_micro"] = out.Result, r.AmountMicro
	if r.RebateShortfallMicro > 0 {
		audit["rebate_shortfall_micro"] = r.RebateShortfallMicro
	}
	if err != nil {
		audit["error"] = errText(err)
	}
	s.Audit(ctx, "refund.create", "order", orderNo, audit)
	if o, getErr := s.store.GetOrderByNo(ctx, orderNo); getErr == nil {
		out.Order = o
	}
	return out, err
}

// refundNotifyURL is where WeChat Pay posts the outcome of a refund: the order's webhook. Without a known
// public address it is left out, and WeChat Pay falls back to the merchant platform's setting.
func refundNotifyURL(rs *RuntimeSettings, configuredPublicURL, requestOrigin, provider string) string {
	base := publicBaseURL(rs, configuredPublicURL, requestOrigin)
	if base == "" {
		return ""
	}
	return base + "/commercial/payments/webhook/" + provider
}

func refundRequest(ord *Order, r *Refund, notifyURL string) payment.RefundRequest {
	return payment.RefundRequest{
		OrderNo: ord.OrderNo, ProviderTradeNo: ord.ProviderTradeNo, RefundNo: r.RefundNo, ProviderRefundID: r.ProviderRefundID,
		AmountCents: r.gatewayCents(), TotalCents: ord.paidCents(), Reason: r.Reason, NotifyURL: notifyURL,
	}
}

// applyRefundAnswer applies a gateway's answer about a pending refund, or the failed call that got none,
// and files it as a payment event: succeeded completes the refund, failed undoes it (ErrGatewayRefund),
// pending keeps it. No answer keeps it pending too (ErrRefundUnknown). It returns the refund afterwards.
func (s *Service) applyRefundAnswer(ctx context.Context, r *Refund, eventType string, res *payment.RefundResult, callErr error, detail map[string]any) (*Refund, error) {
	detail["refund_no"] = r.RefundNo
	event := PaymentEvent{OrderNo: r.OrderNo, Provider: r.Provider, EventType: eventType, Verified: eventType != paymentEventManual}
	alert := func(kind string) {
		s.alerter.Notify(ctx, kind, r.Provider, map[string]any{
			"order_no": r.OrderNo, "refund_no": r.RefundNo, "result": event.Result, "trigger": detail["trigger"], "error": detail["error"],
		})
	}
	if errors.Is(callErr, payment.ErrRefundNotSupported) {
		res = &payment.RefundResult{Status: payment.RefundFailed, FailureReason: callErr.Error()}
	} else if callErr != nil {
		detail["error"] = errText(callErr)
		event.Result = paymentResultError
		s.recordPaymentEvent(ctx, event, detail)
		alert("payment_refund_failed")
		return r, fmt.Errorf("%w: %w", ErrRefundUnknown, callErr)
	}
	for k, v := range map[string]string{"gateway_status": res.GatewayStatus, "provider_refund_id": res.ProviderRefundID, "failure_reason": res.FailureReason} {
		if v != "" {
			detail[k] = v
		}
	}
	if res.AmountCents != 0 {
		detail["gateway_cents"] = res.AmountCents
	}

	var latest *Refund
	var changed bool
	var err error
	switch res.Status {
	case payment.RefundSucceeded:
		event.Result = paymentResultRefunded
		latest, changed, err = s.store.CompleteRefund(ctx, r.RefundNo, res.ProviderRefundID)
	case payment.RefundFailed:
		event.Result = paymentResultRefundFailed
		latest, changed, err = s.store.FailRefund(ctx, r.RefundNo, failureReason(res))
	default:
		event.Result = paymentResultRefundPending
		if err = s.store.NoteRefundID(ctx, r.RefundNo, res.ProviderRefundID); err == nil {
			latest, err = s.store.GetRefund(ctx, r.RefundNo)
		}
		if res.Abnormal { // WeChat Pay could not pay it back: the merchant has to, in the merchant platform
			detail["abnormal"] = true
		}
	}
	if err != nil {
		detail["error"] = errText(err)
		event.Result = paymentResultError
		s.recordPaymentEvent(ctx, event, detail)
		return r, err
	}
	// An answer about a refund settled the other way before: only an Owner can sort that out.
	conflict := !changed && res.Status != payment.RefundPending && latest.Status != refundStatusFor(res.Status)
	if conflict {
		detail["local_status"] = latest.Status
	}
	s.recordPaymentEvent(ctx, event, detail)
	switch {
	case conflict:
		alert("payment_refund_conflict")
	case res.Abnormal, res.Status == payment.RefundFailed && changed && detail["trigger"] != "admin":
		alert("payment_refund_failed")
	}
	if res.Status == payment.RefundFailed && changed {
		if errors.Is(callErr, payment.ErrRefundNotSupported) {
			return latest, callErr
		}
		return latest, fmt.Errorf("%w: %s", ErrGatewayRefund, failureReason(res))
	}
	return latest, nil
}

// failureReason is why the gateway refused a refund, or at least its status code.
func failureReason(res *payment.RefundResult) string {
	if res.FailureReason != "" {
		return res.FailureReason
	}
	return res.GatewayStatus
}

func refundStatusFor(gatewayStatus string) string {
	switch gatewayStatus {
	case payment.RefundSucceeded:
		return RefundStatusSucceeded
	case payment.RefundFailed:
		return RefundStatusFailed
	}
	return RefundStatusPending
}

// applyRefundNotify applies a verified refund callback. A refund this site never made is acknowledged and
// alerted: retrying would not make it known.
func (s *Service) applyRefundNotify(ctx context.Context, providerName string, res *payment.NotifyResult) error {
	rr := res.Refund
	r, err := s.store.GetRefund(ctx, rr.RefundNo)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err != nil || r.OrderNo != res.OrderNo || !strings.EqualFold(r.Provider, providerName) {
		detail := map[string]any{"trigger": "callback", "refund_no": rr.RefundNo, "gateway_status": rr.GatewayStatus, "error": "no such refund here"}
		s.recordPaymentEvent(ctx, PaymentEvent{OrderNo: res.OrderNo, Provider: providerName, EventType: paymentEventCallback, Verified: true, Result: paymentResultRejected}, detail)
		s.alerter.Notify(ctx, "payment_refund_unmatched", providerName, map[string]any{"order_no": res.OrderNo, "refund_no": rr.RefundNo})
		return nil //nolint:nilerr // acknowledge unmatched refund callback after alerting so gateway stops retrying
	}
	_, err = s.applyRefundAnswer(ctx, r, paymentEventCallback, rr, nil, map[string]any{"trigger": "callback"})
	if errors.Is(err, ErrGatewayRefund) {
		return nil // the failure is booked
	}
	return err
}

// syncRefund asks the gateway about a pending refund and applies the answer. A refund the gateway never
// got is sent again under the same refund number, which keeps it from being made twice.
func (s *Service) syncRefund(ctx context.Context, rs *RuntimeSettings, r *Refund, detail map[string]any) (*Refund, error) {
	ord, err := s.store.GetOrderByNo(ctx, r.OrderNo)
	if err != nil {
		return nil, err
	}
	provider, err := paymentProvider(rs, r.Provider)
	if err != nil {
		return nil, err
	}
	req := refundRequest(ord, r, refundNotifyURL(rs, s.publicURL, "", r.Provider))
	res, err := provider.QueryRefund(ctx, req)
	if errors.Is(err, payment.ErrQueryNotSupported) {
		return r, err
	}
	if err == nil && res.Status == payment.RefundNotFound {
		detail["resent"] = true
		res, err = provider.Refund(ctx, req)
		return s.applyRefundAnswer(ctx, r, paymentEventRefund, res, err, detail)
	}
	return s.applyRefundAnswer(ctx, r, paymentEventRefundQuery, res, err, detail)
}

// pollRefunds queries the gateways about pending refunds whose next query is due.
func (s *Service) pollRefunds(ctx context.Context) {
	now := time.Now().UTC()
	due, err := s.store.DueRefundPolls(ctx, now, orderPollBatch)
	if err != nil || len(due) == 0 {
		if err != nil {
			log.Error(ctx, "commercial refund poll failed", log.Cause(err))
		}
		return
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		log.Error(ctx, "commercial refund poll skipped: settings unavailable", log.Cause(err))
		return
	}
	for _, p := range due {
		if ctx.Err() != nil {
			return
		}
		if claimed, err := s.store.ClaimRefundPoll(ctx, p.RefundNo, p.Attempts, now); err != nil || !claimed {
			if err != nil {
				log.Error(ctx, "commercial refund poll claim failed", log.String("refund_no", p.RefundNo), log.Cause(err))
			}
			continue
		}
		r, err := s.store.GetRefund(ctx, p.RefundNo)
		if err == nil {
			_, err = s.syncRefund(ctx, rs, r, map[string]any{"trigger": "poll", "attempt": p.Attempts + 1})
		}
		if err != nil && !errors.Is(err, ErrGatewayRefund) {
			log.Warn(ctx, "commercial refund poll failed", log.String("refund_no", p.RefundNo), log.Cause(err))
		}
	}
}

// SyncRefund is the Owner's "sync refund status": it asks the gateway about a pending refund now. A refund
// that is no longer pending comes back as it stands. ErrRefundUnknown comes back with the outcome.
func (s *Service) SyncRefund(ctx context.Context, actorUserID int, refundNo string) (*RefundOutcome, error) {
	r, err := s.store.GetRefund(ctx, refundNo)
	if err != nil {
		return nil, err
	}
	var syncErr error
	if r.Status == RefundStatusPending {
		rs, err := s.GetSettings(ctx)
		if err != nil {
			return nil, err
		}
		latest, err := s.syncRefund(ctx, rs, r, map[string]any{"trigger": "admin", "actor_user_id": actorUserID})
		audit := map[string]any{"order_no": r.OrderNo}
		if latest != nil {
			audit["result"] = refundResult(latest.Status)
		}
		if err != nil {
			audit["error"] = errText(err)
		}
		s.Audit(ctx, "refund.sync", "refund", refundNo, audit)
		switch {
		case err == nil, errors.Is(err, ErrGatewayRefund): // a refusal is an answer: the refund is failed now
		case errors.Is(err, ErrRefundUnknown):
			syncErr = err
		default:
			return nil, err
		}
		r = latest
	}
	out, err := s.refundOutcome(ctx, r)
	if err != nil {
		return nil, err
	}
	return out, syncErr
}

// ResolveRefund lets a System Owner settle a pending refund the gateway cannot tell about, after checking
// the gateway's merchant portal: an EasyPay refund that got no answer, or a WeChat Pay refund the bank
// returned (ABNORMAL) and the merchant paid back another way. status is succeeded or failed; failed undoes
// the refund. note is required.
func (s *Service) ResolveRefund(ctx context.Context, actorUserID int, refundNo, status, note string) (*RefundOutcome, error) {
	note = strings.TrimSpace(note)
	gatewayStatus := map[string]string{RefundStatusSucceeded: payment.RefundSucceeded, RefundStatusFailed: payment.RefundFailed}[status]
	switch {
	case gatewayStatus == "":
		return nil, fmt.Errorf("%w: status must be succeeded or failed", ErrInvalidInput)
	case note == "":
		return nil, fmt.Errorf("%w: note is required", ErrInvalidInput)
	case utf8.RuneCountInString(note) > 500:
		return nil, fmt.Errorf("%w: note is longer than 500 characters", ErrInvalidInput)
	}
	r, err := s.store.GetRefund(ctx, refundNo)
	if err != nil {
		return nil, err
	}
	if r.Status != RefundStatusPending {
		return nil, fmt.Errorf("%w: it is %s", ErrRefundSettled, r.Status)
	}
	res := &payment.RefundResult{Status: gatewayStatus, GatewayStatus: "MANUAL", FailureReason: "resolved by an Owner: " + note}
	if status == RefundStatusSucceeded {
		res.FailureReason = ""
	}
	r, err = s.applyRefundAnswer(ctx, r, paymentEventManual, res, nil, map[string]any{"trigger": "admin", "actor_user_id": actorUserID, "note": note})
	if errors.Is(err, ErrGatewayRefund) {
		err = nil // the Owner's own word, not a refusal
	}
	audit := map[string]any{"order_no": r.OrderNo, "status": status, "note": note, "result": refundResult(r.Status)}
	if err != nil {
		audit["error"] = errText(err)
	}
	s.Audit(ctx, "refund.resolve", "refund", refundNo, audit)
	if err != nil {
		return nil, err
	}
	return s.refundOutcome(ctx, r)
}

func (s *Service) refundOutcome(ctx context.Context, r *Refund) (*RefundOutcome, error) {
	ord, err := s.store.GetOrderByNo(ctx, r.OrderNo)
	if err != nil {
		return nil, err
	}
	return &RefundOutcome{Refund: r, Order: ord, Result: refundResult(r.Status)}, nil
}

// ListOrderRefunds returns an order's refunds for a System Owner; the lookup is audited like the other
// refund actions, as it reads payment records.
func (s *Service) ListOrderRefunds(ctx context.Context, orderNo string) (*Order, []Refund, error) {
	ord, err := s.store.GetOrderByNo(ctx, orderNo)
	if err != nil {
		return nil, nil, err
	}
	list, err := s.store.ListRefunds(ctx, orderNo)
	if err != nil {
		return nil, nil, err
	}
	s.Audit(ctx, "refund.list", "order", orderNo, map[string]any{"count": len(list)})
	return ord, list, nil
}
