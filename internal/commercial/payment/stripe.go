// 职责: 实现 Stripe Checkout Session 下单、Stripe-Signature HMAC-SHA256 Webhook 验签，以及 Checkout Session 查单与过期关单。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/service_orders.go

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
	form.Set("success_url", req.ReturnURL)
	form.Set("cancel_url", req.ReturnURL)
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
	for _, part := range strings.Split(header, ",") {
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
		Type string `json:"type"`
		Data struct {
			Object stripeSession `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &evt); err != nil {
		return nil, fmt.Errorf("parse stripe webhook event: %w", err)
	}
	return evt.Data.Object.result(evt.Type == "checkout.session.completed" && evt.Data.Object.PaymentStatus == "paid")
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

// api sends a Stripe API call without parameters and decodes a 200 answer into out; any other answer
// comes back as a *stripeError.
func (p *StripeProvider) api(ctx context.Context, method, path string, out any) error {
	if strings.TrimSpace(p.SecretKey) == "" {
		return errors.New("stripe secret key is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, method, p.apiBase()+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.SecretKey)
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
	if err := p.api(ctx, http.MethodGet, "/v1/checkout/sessions/"+url.PathEscape(sessionID), &session); err != nil {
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
	closeErr := p.api(ctx, http.MethodPost, path+"/expire", &session)
	if closeErr == nil || stripeMissing(closeErr) {
		return nil, nil
	}
	if err := p.api(ctx, http.MethodGet, path, &session); err != nil {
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

// stripeSession is the part of a Checkout Session that settles an order.
type stripeSession struct {
	ID                string            `json:"id"`
	ClientReferenceID string            `json:"client_reference_id"`
	Status            string            `json:"status"` // open | complete | expired
	PaymentStatus     string            `json:"payment_status"`
	AmountTotal       int64             `json:"amount_total"`
	Currency          string            `json:"currency"`
	Metadata          map[string]string `json:"metadata"`
}

// result turns the session into a NotifyResult; paid says whether it settles the order.
func (s *stripeSession) result(paid bool) (*NotifyResult, error) {
	orderNo := strings.TrimSpace(s.Metadata["order_no"])
	if orderNo == "" {
		orderNo = strings.TrimSpace(s.ClientReferenceID)
	}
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
		AckBody:         `{"received":true}`,
		AckContentType:  "application/json",
	}, nil
}
