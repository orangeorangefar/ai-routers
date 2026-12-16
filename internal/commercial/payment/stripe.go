// 职责: 实现 Stripe Checkout Session 下单、Stripe-Signature HMAC-SHA256 Webhook 验签与事件解析（付款、异步付款成败、退款、拒付）、Checkout Session 查单与过期关单，以及按 PaymentIntent 退款与查询退款。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/service_orders.go
//   internal/commercial/service_webhook_events.go
// 注意事项:
//   只处理列出的事件类型，其他已验签事件回 200 忽略，免得 Stripe 对不关心的事件重发三天。
//   charge.refunded 和 charge.dispute.created 的对象里不一定有订单号：经 PaymentIntent 反查创建它的 Checkout Session，查不到时订单号为空。

package payment

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const defaultStripeAPIBase = "https://api.stripe.com"

type StripeProvider struct {
	SecretKey     string
	WebhookSecret string
	APIBaseURL    string
	HTTPClient    *http.Client
}

func (p *StripeProvider) Name() string { return "stripe" }

func (p *StripeProvider) apiBase() string {
	if base := strings.TrimRight(strings.TrimSpace(p.APIBaseURL), "/"); base != "" {
		return base
	}
	return defaultStripeAPIBase
}

func (p *StripeProvider) CreateCheckout(ctx context.Context, req CheckoutRequest) (*CheckoutResult, error) {
	if strings.TrimSpace(p.SecretKey) == "" {
		return nil, errors.New("stripe secret key is not configured")
	}

	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("client_reference_id", req.OrderNo)
	form.Set("metadata[order_no]", req.OrderNo)
	form.Set("payment_intent_data[metadata][order_no]", req.OrderNo)
	cancelURL := req.ReturnURL
	if strings.Contains(cancelURL, "?") {
		cancelURL += "&cancelled=1"
	} else {
		cancelURL += "?cancelled=1"
	}
	form.Set("success_url", req.ReturnURL)
	form.Set("cancel_url", cancelURL)
	form.Set("line_items[0][quantity]", "1")
	form.Set("line_items[0][price_data][currency]", "usd")
	form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(req.AmountUSDCents, 10))
	form.Set("line_items[0][price_data][product_data][name]", req.Subject)
	if !req.ExpiresAt.IsZero() {
		form.Set("expires_at", strconv.FormatInt(stripeExpiresAt(req.ExpiresAt, time.Now()).Unix(), 10))
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiBase()+"/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	httpReq.Header.Set("Authorization", "Bearer "+p.SecretKey)

	client := p.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("stripe create checkout session: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("stripe api status %d: %s", resp.StatusCode, string(respBody))
	}

	var parsed struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("decode stripe session: %w", err)
	}
	return &CheckoutResult{
		PayURL:          parsed.URL,
		ProviderTradeNo: parsed.ID,
	}, nil
}

// stripeExpiresAt clamps an order expiry into what Stripe accepts for a Checkout Session: 30 minutes to
// 24 hours after creation, with a minute of margin on each side for clock skew.
func stripeExpiresAt(want, now time.Time) time.Time {
	if earliest := now.Add(31 * time.Minute); want.Before(earliest) {
		return earliest
	}
	if latest := now.Add(23*time.Hour + 59*time.Minute); want.After(latest) {
		return latest
	}
	return want
}

// ComputeStripeSignature builds a Stripe v1 HMAC-SHA256 signature for timestamp + "." + payload.
func ComputeStripeSignature(timestamp int64, payload []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	mac.Write([]byte("."))
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyStripeSignature validates the Stripe-Signature header within a 5-minute replay tolerance.
func VerifyStripeSignature(header string, payload []byte, secret string, now time.Time) error {
	if strings.TrimSpace(secret) == "" {
		return errors.New("stripe webhook secret not configured")
	}
	var ts int64
	var sigs []string
	for part := range strings.SplitSeq(header, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			if parsed, err := strconv.ParseInt(kv[1], 10, 64); err == nil {
				ts = parsed
			}
		case "v1":
			sigs = append(sigs, kv[1])
		}
	}
	if ts == 0 || len(sigs) == 0 {
		return errors.New("malformed Stripe-Signature header")
	}
	if math.Abs(float64(now.Unix()-ts)) > 300 {
		return errors.New("stripe webhook timestamp outside tolerance window")
	}
	expected := ComputeStripeSignature(ts, payload, secret)
	for _, s := range sigs {
		if hmac.Equal([]byte(strings.ToLower(s)), []byte(expected)) {
			return nil
		}
	}
	return errors.New("invalid stripe webhook signature")
}

func (p *StripeProvider) VerifyNotify(r *http.Request, body []byte) (*NotifyResult, error) {
	if err := VerifyStripeSignature(r.Header.Get("Stripe-Signature"), body, p.WebhookSecret, time.Now()); err != nil {
		return nil, err
	}
	var evt struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Object json.RawMessage `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &evt); err != nil {
		return nil, fmt.Errorf("parse stripe webhook event: %w", err)
	}
	res, err := p.eventResult(r.Context(), evt.Type, evt.Data.Object)
	if err != nil {
		return nil, err
	}
	res.EventID, res.EventType = evt.ID, evt.Type
	res.AckBody, res.AckContentType = `{"received":true}`, "application/json"
	return res, nil
}

// eventResult reads the events this site acts on; any other verified event is acknowledged and ignored.
func (p *StripeProvider) eventResult(ctx context.Context, eventType string, object json.RawMessage) (*NotifyResult, error) {
	switch eventType {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded",
		"checkout.session.async_payment_failed", "checkout.session.expired":
		var session stripeSession
		if err := json.Unmarshal(object, &session); err != nil {
			return nil, fmt.Errorf("parse stripe checkout session: %w", err)
		}
		// completed is paid at once for cards; a bank debit completes unpaid and is paid or failed later.
		paid := (eventType == "checkout.session.completed" || eventType == "checkout.session.async_payment_succeeded") &&
			session.PaymentStatus == "paid"
		res, err := session.result(paid)
		if err == nil && eventType == "checkout.session.async_payment_failed" {
			res.Kind = NotifyPaymentFailed
		}
		return res, err
	case "charge.refunded":
		var charge stripeCharge
		if err := json.Unmarshal(object, &charge); err != nil {
			return nil, fmt.Errorf("parse stripe charge: %w", err)
		}
		orderNo, err := p.orderOfPayment(ctx, charge.Metadata, charge.PaymentIntent, "")
		if err != nil {
			return nil, err
		}
		return &NotifyResult{
			Kind: NotifyChargeRefunded, OrderNo: orderNo, ProviderTradeNo: charge.ID,
			RefundedCents: charge.AmountRefunded, Currency: strings.ToUpper(charge.Currency),
		}, nil
	case "charge.dispute.created", "charge.dispute.updated", "charge.dispute.closed":
		var d stripeDispute
		if err := json.Unmarshal(object, &d); err != nil {
			return nil, fmt.Errorf("parse stripe dispute: %w", err)
		}
		orderNo, err := p.orderOfPayment(ctx, nil, d.PaymentIntent, d.Charge)
		if err != nil {
			return nil, err
		}
		currency := strings.ToUpper(d.Currency)
		return &NotifyResult{
			Kind: NotifyDispute, OrderNo: orderNo, ProviderTradeNo: d.Charge, TradeStatus: d.Status, Currency: currency,
			Dispute: &Dispute{ID: d.ID, ChargeID: d.Charge, AmountCents: d.Amount, Currency: currency, Reason: d.Reason, Status: d.Status},
		}, nil
	}
	return &NotifyResult{Kind: NotifyIgnored}, nil
}

// stripeCharge is the part of a Charge that ties it to an order.
type stripeCharge struct {
	ID             string            `json:"id"`
	PaymentIntent  string            `json:"payment_intent"`
	AmountRefunded int64             `json:"amount_refunded"`
	Currency       string            `json:"currency"`
	Metadata       map[string]string `json:"metadata"`
}

// stripeDispute is the part of a Dispute an alert tells.
type stripeDispute struct {
	ID            string `json:"id"`
	Charge        string `json:"charge"`
	PaymentIntent string `json:"payment_intent"`
	Amount        int64  `json:"amount"`
	Currency      string `json:"currency"`
	Reason        string `json:"reason"`
	Status        string `json:"status"`
}

// orderOfPayment finds the order a charge or dispute is about: metadata[order_no] when the charge carries
// it, else the order of the Checkout Session that made the PaymentIntent, looked up through the charge when
// the PaymentIntent is not given. "" means no checkout of this site made the payment.
func (p *StripeProvider) orderOfPayment(ctx context.Context, metadata map[string]string, paymentIntent, chargeID string) (string, error) {
	if orderNo := strings.TrimSpace(metadata["order_no"]); orderNo != "" {
		return orderNo, nil
	}
	if paymentIntent == "" && chargeID != "" {
		var charge stripeCharge
		if err := p.api(ctx, http.MethodGet, "/v1/charges/"+url.PathEscape(chargeID), nil, "", &charge); err != nil {
			return "", fmt.Errorf("stripe charge lookup: %w", err)
		}
		if orderNo := strings.TrimSpace(charge.Metadata["order_no"]); orderNo != "" {
			return orderNo, nil
		}
		paymentIntent = charge.PaymentIntent
	}
	if paymentIntent == "" {
		return "", nil
	}
	var list struct {
		Data []stripeSession `json:"data"`
	}
	if err := p.api(ctx, http.MethodGet, "/v1/checkout/sessions?limit=1&payment_intent="+url.QueryEscape(paymentIntent), nil, "", &list); err != nil {
		return "", fmt.Errorf("stripe checkout session lookup: %w", err)
	}
	if len(list.Data) == 0 {
		return "", nil
	}
	return list.Data[0].orderNo(), nil
}

// stripeError is a Stripe answer other than 200 OK.
type stripeError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"` // e.g. resource_missing
	Message string `json:"message"`
}

func (e *stripeError) Error() string { return fmt.Sprintf("HTTP %d %s", e.Status, e.Message) }

// stripeMissing reports whether err is Stripe saying the object does not exist under this account.
func stripeMissing(err error) bool {
	e, ok := errors.AsType[*stripeError](err)
	return ok && e.Status == http.StatusNotFound && e.Code == "resource_missing"
}

// api sends a Stripe API call, with form as the body when not nil and an Idempotency-Key header when
// idempotencyKey is set, and decodes a 200 answer into out; any other answer comes back as a *stripeError.
func (p *StripeProvider) api(ctx context.Context, method, path string, form url.Values, idempotencyKey string, out any) error {
	if strings.TrimSpace(p.SecretKey) == "" {
		return errors.New("stripe secret key is not configured")
	}
	var reqBody io.Reader
	if form != nil {
		reqBody = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, p.apiBase()+path, reqBody)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.SecretKey)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	status, body, err := doQuery(req)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		var ans struct {
			Error stripeError `json:"error"`
		}
		_ = json.Unmarshal(body, &ans)
		ans.Error.Status = status
		return &ans.Error
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode answer: %w", err)
	}
	return nil
}

// QueryOrder retrieves the order's Checkout Session; sessionID is the session id saved at checkout. A
// session this account does not have answers unpaid with trade status NOT_FOUND.
func (p *StripeProvider) QueryOrder(ctx context.Context, orderNo, sessionID string) (*NotifyResult, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("stripe order has no checkout session id")
	}
	var session stripeSession
	if err := p.api(ctx, http.MethodGet, "/v1/checkout/sessions/"+url.PathEscape(sessionID), nil, "", &session); err != nil {
		if stripeMissing(err) {
			return &NotifyResult{OrderNo: orderNo, Currency: "USD", TradeStatus: "NOT_FOUND"}, nil
		}
		return nil, fmt.Errorf("stripe order query failed: %w", err)
	}
	res, err := session.result(session.PaymentStatus == "paid")
	if err != nil {
		return nil, err
	}
	if res.OrderNo != orderNo {
		return nil, fmt.Errorf("stripe checkout session belongs to order %q", res.OrderNo)
	}
	return res, nil
}

// CloseOrder expires the order's Checkout Session. Stripe expires only open sessions, so on a refusal
// the session is looked up: paid means the payment is in, expired means it was closed already.
func (p *StripeProvider) CloseOrder(ctx context.Context, orderNo, sessionID string) (*NotifyResult, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, nil // checkout never created a session, so nothing can be paid
	}
	path := "/v1/checkout/sessions/" + url.PathEscape(sessionID)
	var session stripeSession
	closeErr := p.api(ctx, http.MethodPost, path+"/expire", nil, "", &session)
	if closeErr == nil || stripeMissing(closeErr) {
		return nil, nil
	}
	if err := p.api(ctx, http.MethodGet, path, nil, "", &session); err != nil {
		return nil, fmt.Errorf("stripe order close failed: %w, then the session lookup failed: %w", closeErr, err)
	}
	switch {
	case session.PaymentStatus == "paid":
		res, err := session.result(true)
		if err != nil {
			return nil, err
		}
		if res.OrderNo != orderNo {
			return nil, fmt.Errorf("stripe checkout session belongs to order %q", res.OrderNo)
		}
		return res, nil
	case session.Status == "expired":
		return nil, nil
	}
	return nil, fmt.Errorf("stripe order close failed: %w (session %s, payment %s)", closeErr, session.Status, session.PaymentStatus)
}

// errNoPaymentIntent is a Stripe order without a PaymentIntent to refund: its session never took a payment.
var errNoPaymentIntent = errors.New("stripe order has no payment intent to refund")

// paymentIntent returns the PaymentIntent a refund of the order applies to: the one of its Checkout
// Session. An Owner's manual mark-paid may have saved a pi_ id as the trade number instead.
func (p *StripeProvider) paymentIntent(ctx context.Context, req RefundRequest) (string, error) {
	id := strings.TrimSpace(req.ProviderTradeNo)
	switch {
	case strings.HasPrefix(id, "pi_"):
		return id, nil
	case !strings.HasPrefix(id, "cs_"):
		return "", errNoPaymentIntent
	}
	var session stripeSession
	if err := p.api(ctx, http.MethodGet, "/v1/checkout/sessions/"+url.PathEscape(id), nil, "", &session); err != nil {
		if stripeMissing(err) {
			return "", errNoPaymentIntent
		}
		return "", err
	}
	if session.PaymentIntent == "" {
		return "", errNoPaymentIntent
	}
	return session.PaymentIntent, nil
}

// stripeRefund is the part of a Stripe Refund that tells its outcome.
type stripeRefund struct {
	ID            string            `json:"id"`
	Amount        int64             `json:"amount"`
	Status        string            `json:"status"` // pending | requires_action | succeeded | failed | canceled
	FailureReason string            `json:"failure_reason"`
	Metadata      map[string]string `json:"metadata"`
}

func (r *stripeRefund) result(req RefundRequest) *RefundResult {
	res := &RefundResult{
		OrderNo: req.OrderNo, RefundNo: req.RefundNo, ProviderRefundID: r.ID,
		AmountCents: r.Amount, GatewayStatus: r.Status, Status: RefundPending,
	}
	switch r.Status {
	case "succeeded":
		res.Status = RefundSucceeded
	case "failed", "canceled":
		res.Status, res.FailureReason = RefundFailed, strings.TrimSpace(r.Status+" "+r.FailureReason)
	}
	return res
}

// Refund creates a refund of the order's PaymentIntent. req.RefundNo goes both into the Idempotency-Key,
// which Stripe keeps for 24 hours, and into metadata[refund_no], by which QueryRefund finds the refund
// when its id was never seen.
func (p *StripeProvider) Refund(ctx context.Context, req RefundRequest) (*RefundResult, error) {
	failed := func(code, reason string) *RefundResult {
		return &RefundResult{OrderNo: req.OrderNo, RefundNo: req.RefundNo, Status: RefundFailed, GatewayStatus: code, FailureReason: reason}
	}
	pi, err := p.paymentIntent(ctx, req)
	switch {
	case errors.Is(err, errNoPaymentIntent):
		return failed("", err.Error()), nil
	case err != nil:
		return nil, fmt.Errorf("stripe refund: %w", err)
	}
	form := url.Values{
		"payment_intent": {pi}, "amount": {strconv.FormatInt(req.AmountCents, 10)},
		"metadata[order_no]": {req.OrderNo}, "metadata[refund_no]": {req.RefundNo},
	}
	if req.Reason != "" {
		form.Set("metadata[reason]", req.Reason)
	}
	var r stripeRefund
	err = p.api(ctx, http.MethodPost, "/v1/refunds", form, "refund-"+req.RefundNo, &r)
	// A 4xx is Stripe refusing the refund, except 408 (timeout), 409 (same key in flight) and 429 (rate limited).
	if e, ok := errors.AsType[*stripeError](err); ok && e.Status < 500 &&
		e.Status != http.StatusRequestTimeout && e.Status != http.StatusConflict && e.Status != http.StatusTooManyRequests {
		return failed(e.Code, e.Error()), nil
	}
	if err != nil {
		return nil, fmt.Errorf("stripe refund: %w", err)
	}
	return r.result(req), nil
}

// QueryRefund retrieves the refund by its id, or else finds it among the PaymentIntent's refunds by
// metadata[refund_no].
func (p *StripeProvider) QueryRefund(ctx context.Context, req RefundRequest) (*RefundResult, error) {
	var r stripeRefund
	if req.ProviderRefundID != "" {
		if err := p.api(ctx, http.MethodGet, "/v1/refunds/"+url.PathEscape(req.ProviderRefundID), nil, "", &r); err != nil {
			return nil, fmt.Errorf("stripe refund query: %w", err)
		}
		return r.result(req), nil
	}
	notFound := &RefundResult{OrderNo: req.OrderNo, RefundNo: req.RefundNo, Status: RefundNotFound}
	pi, err := p.paymentIntent(ctx, req)
	switch {
	case errors.Is(err, errNoPaymentIntent):
		return notFound, nil
	case err != nil:
		return nil, fmt.Errorf("stripe refund query: %w", err)
	}
	var list struct {
		Data    []stripeRefund `json:"data"`
		HasMore bool           `json:"has_more"`
	}
	if err := p.api(ctx, http.MethodGet, "/v1/refunds?limit=100&payment_intent="+url.QueryEscape(pi), nil, "", &list); err != nil {
		return nil, fmt.Errorf("stripe refund query: %w", err)
	}
	for _, r := range list.Data {
		if r.Metadata["refund_no"] == req.RefundNo {
			return r.result(req), nil
		}
	}
	if list.HasMore {
		return nil, errors.New("stripe refund query: the payment has more than 100 refunds")
	}
	return notFound, nil
}

// stripeSession is the part of a Checkout Session that settles an order.
type stripeSession struct {
	ID                string            `json:"id"`
	PaymentIntent     string            `json:"payment_intent"`
	ClientReferenceID string            `json:"client_reference_id"`
	Status            string            `json:"status"` // open | complete | expired
	PaymentStatus     string            `json:"payment_status"`
	AmountTotal       int64             `json:"amount_total"`
	Currency          string            `json:"currency"`
	Metadata          map[string]string `json:"metadata"`
}

func (s *stripeSession) orderNo() string {
	if orderNo := strings.TrimSpace(s.Metadata["order_no"]); orderNo != "" {
		return orderNo
	}
	return strings.TrimSpace(s.ClientReferenceID)
}

// result turns the session into a NotifyResult; paid says whether it settles the order.
func (s *stripeSession) result(paid bool) (*NotifyResult, error) {
	orderNo := s.orderNo()
	if orderNo == "" {
		return nil, errors.New("missing order_no in stripe checkout session")
	}
	currency := strings.ToUpper(strings.TrimSpace(s.Currency))
	var paidCents int64
	if paid {
		if s.AmountTotal <= 0 {
			return nil, errors.New("missing or non-positive amount_total in stripe checkout session")
		}
		if currency == "" {
			return nil, errors.New("missing currency in stripe checkout session")
		}
		paidCents = s.AmountTotal
	}
	return &NotifyResult{
		OrderNo:         orderNo,
		ProviderTradeNo: s.ID,
		Paid:            paid,
		PaidAmountCents: paidCents,
		Currency:        currency,
		VerifyAmount:    paid,
		TradeStatus:     s.PaymentStatus,
	}, nil
}
