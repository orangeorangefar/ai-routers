// 职责: 实现 NOWPayments 加密货币托管收银台（POST /v1/invoice）下单、IPN 回调规范 JSON 排序 HMAC-SHA512 验签与状态解析，以及商户可用币种接口凭证测试。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/service_orders.go
//   internal/commercial/service_payment_config.go
//   internal/commercial/service_webhook_events.go
// 注意事项:
//   IPN 验签必须对原始 JSON 递归按 key 字母序重排并禁用 HTML 转义（&<> 不转义），保留 json.Number 原值，再以 ipn_secret 计算 HMAC-SHA512（X-Nowpayments-Sig）。
//   仅 payment_status="finished" 且币种与金额核验通过时才标记 Paid=true；waiting/confirming/confirmed/sending/partially_paid/expired/refunded 一律不入账。
//   发票下单返回的是 invoice_id，用户选币后才生成 payment_id，因此不提供按订单号查单（QueryOrder/CloseOrder/Refund 返回不支持哨兵错误），凭证测试走 GET /v1/merchant/coins。

package payment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const defaultNowPaymentsAPIBase = "https://api.nowpayments.io"

type NowPaymentsProvider struct {
	APIKey     string
	IPNSecret  string
	APIBaseURL string
	HTTPClient *http.Client
}

func (p *NowPaymentsProvider) Name() string { return "nowpayments" }

func (p *NowPaymentsProvider) apiBase() string {
	if base := strings.TrimRight(strings.TrimSpace(p.APIBaseURL), "/"); base != "" {
		return base
	}
	return defaultNowPaymentsAPIBase
}

func (p *NowPaymentsProvider) doRequest(req *http.Request) (int, []byte, error) {
	if p.HTTPClient == nil {
		return doQuery(req)
	}
	if host := req.URL.Hostname(); req.URL.Scheme != "https" && host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return 0, nil, fmt.Errorf("needs an https gateway URL, not %s://%s", req.URL.Scheme, host)
	}
	resp, err := p.HTTPClient.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, fmt.Errorf("read answer: %w", err)
	}
	return resp.StatusCode, body, nil
}

// flexString unmarshals a JSON string, number, or null into a string because NOWPayments returns
// invoice/payment IDs as numbers on some endpoints and strings on others.
type flexString string

func (f *flexString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	var num json.Number
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&num); err != nil {
		return err
	}
	*f = flexString(num.String())
	return nil
}

func (p *NowPaymentsProvider) CreateCheckout(ctx context.Context, req CheckoutRequest) (*CheckoutResult, error) {
	apiKey := strings.TrimSpace(p.APIKey)
	if apiKey == "" {
		return nil, errors.New("nowpayments api key is not configured")
	}
	if req.AmountUSDCents <= 0 {
		return nil, errors.New("nowpayments amount must be positive")
	}

	cancelURL := req.ReturnURL
	if cancelURL != "" {
		if strings.Contains(cancelURL, "?") {
			cancelURL += "&cancelled=1"
		} else {
			cancelURL += "?cancelled=1"
		}
	}

	bodyObj := struct {
		PriceAmount      json.Number `json:"price_amount"`
		PriceCurrency    string      `json:"price_currency"`
		OrderID          string      `json:"order_id"`
		OrderDescription string      `json:"order_description,omitempty"`
		IPNCallbackURL   string      `json:"ipn_callback_url,omitempty"`
		SuccessURL       string      `json:"success_url,omitempty"`
		CancelURL        string      `json:"cancel_url,omitempty"`
	}{
		PriceAmount:      json.Number(fmt.Sprintf("%d.%02d", req.AmountUSDCents/100, req.AmountUSDCents%100)),
		PriceCurrency:    "usd",
		OrderID:          req.OrderNo,
		OrderDescription: req.Subject,
		IPNCallbackURL:   req.NotifyURL,
		SuccessURL:       req.ReturnURL,
		CancelURL:        cancelURL,
	}
	reqBytes, err := json.Marshal(bodyObj)
	if err != nil {
		return nil, fmt.Errorf("encode nowpayments invoice request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiBase()+"/v1/invoice", bytes.NewReader(reqBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Api-Key", apiKey)

	status, respBody, err := p.doRequest(httpReq)
	if err != nil {
		return nil, fmt.Errorf("nowpayments create invoice: %w", err)
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("nowpayments api status %d: %s", status, string(respBody))
	}

	var parsed struct {
		ID         flexString `json:"id"`
		InvoiceURL string     `json:"invoice_url"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("decode nowpayments invoice: %w", err)
	}
	invoiceURL := strings.TrimSpace(parsed.InvoiceURL)
	u, err := url.Parse(invoiceURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("nowpayments invoice response missing valid invoice_url")
	}
	return &CheckoutResult{
		PayURL:          invoiceURL,
		ProviderTradeNo: strings.TrimSpace(string(parsed.ID)),
	}, nil
}

// TestCredentials checks the saved NOWPayments API key against GET /v1/merchant/coins.
func (p *NowPaymentsProvider) TestCredentials(ctx context.Context) (string, error) {
	apiKey := strings.TrimSpace(p.APIKey)
	if apiKey == "" {
		return "", errors.New("nowpayments api key is not configured")
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, p.apiBase()+"/v1/merchant/coins", nil)
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("X-Api-Key", apiKey)

	status, respBody, err := p.doRequest(httpReq)
	if err != nil {
		return "", fmt.Errorf("nowpayments test credentials: %w", err)
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("nowpayments api status %d: %s", status, string(respBody))
	}
	var parsed struct {
		SelectedCurrencies []string `json:"selectedCurrencies"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", fmt.Errorf("decode nowpayments merchant coins: %w", err)
	}
	if len(parsed.SelectedCurrencies) > 0 {
		return fmt.Sprintf("OK (%d coins)", len(parsed.SelectedCurrencies)), nil
	}
	return "OK", nil
}

// canonicalizeNowPaymentsJSON parses a JSON object preserving number literals and re-encodes it with
// recursively sorted keys, compact formatting, and HTML escaping disabled (matching JS JSON.stringify).
func canonicalizeNowPaymentsJSON(payload []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, fmt.Errorf("parse nowpayments ipn json: %w", err)
	}
	if obj == nil {
		return nil, errors.New("nowpayments ipn payload must be a json object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("nowpayments ipn payload contains trailing data")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return nil, fmt.Errorf("canonicalize nowpayments ipn json: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ComputeNowPaymentsSignature builds the lowercase hex HMAC-SHA512 signature NOWPayments sends in x-nowpayments-sig.
func ComputeNowPaymentsSignature(payload []byte, secret string) (string, error) {
	macBytes, err := computeNowPaymentsMAC(payload, secret)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(macBytes), nil
}

func computeNowPaymentsMAC(payload []byte, secret string) ([]byte, error) {
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("nowpayments ipn secret is not configured")
	}
	canonical, err := canonicalizeNowPaymentsJSON(payload)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha512.New, []byte(secret))
	mac.Write(canonical)
	return mac.Sum(nil), nil
}

// VerifyNowPaymentsSignature validates the x-nowpayments-sig HMAC-SHA512 header against the raw IPN body.
func VerifyNowPaymentsSignature(header string, payload []byte, secret string) error {
	sig := strings.TrimSpace(header)
	if sig == "" {
		return errors.New("missing x-nowpayments-sig header")
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return errors.New("malformed x-nowpayments-sig header")
	}
	want, err := computeNowPaymentsMAC(payload, secret)
	if err != nil {
		return err
	}
	if !hmac.Equal(got, want) {
		return errors.New("nowpayments webhook signature mismatch")
	}
	return nil
}

func (p *NowPaymentsProvider) VerifyNotify(r *http.Request, body []byte) (*NotifyResult, error) {
	if err := VerifyNowPaymentsSignature(r.Header.Get("X-Nowpayments-Sig"), body, p.IPNSecret); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var payload struct {
		PaymentID     flexString  `json:"payment_id"`
		InvoiceID     flexString  `json:"invoice_id"`
		OrderID       string      `json:"order_id"`
		PaymentStatus string      `json:"payment_status"`
		PriceAmount   json.Number `json:"price_amount"`
		PriceCurrency string      `json:"price_currency"`
		ActuallyPaid  json.Number `json:"actually_paid"`
	}
	if err := dec.Decode(&payload); err != nil {
		return nil, fmt.Errorf("parse nowpayments ipn payload: %w", err)
	}

	orderNo := strings.TrimSpace(payload.OrderID)
	if orderNo == "" {
		return nil, errors.New("nowpayments ipn missing order_id")
	}
	status := strings.ToLower(strings.TrimSpace(payload.PaymentStatus))
	tradeNo := strings.TrimSpace(string(payload.PaymentID))
	if tradeNo == "" {
		tradeNo = strings.TrimSpace(string(payload.InvoiceID))
	}
	eventID := ""
	if tradeNo != "" && status != "" {
		eventID = "np:" + tradeNo + ":" + status
	}
	eventType := "payment"
	if status != "" {
		eventType = "payment." + status
	}

	res := &NotifyResult{
		OrderNo:         orderNo,
		ProviderTradeNo: tradeNo,
		TradeStatus:     status,
		EventID:         eventID,
		EventType:       eventType,
		AckBody:         "ok",
		AckContentType:  "text/plain; charset=utf-8",
	}

	switch status {
	case "finished":
		cents, err := parseFlexibleDecimalToCents(payload.PriceAmount.String())
		if err != nil || cents <= 0 {
			return nil, fmt.Errorf("nowpayments finished ipn has invalid price_amount %q", payload.PriceAmount.String())
		}
		if rawPaid := strings.TrimSpace(payload.ActuallyPaid.String()); rawPaid != "" {
			paidVal, err := strconv.ParseFloat(rawPaid, 64)
			if err != nil || math.IsNaN(paidVal) || math.IsInf(paidVal, 0) || paidVal <= 0 {
				return nil, fmt.Errorf("nowpayments finished ipn has invalid actually_paid %q", rawPaid)
			}
		}
		res.Paid = true
		res.VerifyAmount = true
		res.PaidAmountCents = cents
		res.Currency = strings.ToUpper(strings.TrimSpace(payload.PriceCurrency))
	case "failed":
		res.Kind = NotifyPaymentFailed
	}

	return res, nil
}

// parseFlexibleDecimalToCents parses a positive decimal amount into cents, trimming exact trailing zeros
// beyond 2 decimal places (e.g. "10.5000" -> 1050) while rejecting non-zero sub-cent digits.
func parseFlexibleDecimalToCents(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if intPart, frac, ok := strings.Cut(s, "."); ok && len(frac) > 2 {
		trimmed := strings.TrimRight(frac, "0")
		if len(trimmed) > 2 {
			return 0, fmt.Errorf("amount has non-zero sub-cent digits: %q", raw)
		}
		if trimmed == "" {
			s = intPart
		} else {
			s = intPart + "." + trimmed
		}
	}
	return ParseDecimalToCents(s)
}

func (p *NowPaymentsProvider) QueryOrder(context.Context, string, string) (*NotifyResult, error) {
	return nil, ErrQueryNotSupported
}

func (p *NowPaymentsProvider) CloseOrder(context.Context, string, string) (*NotifyResult, error) {
	return nil, ErrCloseNotSupported
}

func (p *NowPaymentsProvider) Refund(context.Context, RefundRequest) (*RefundResult, error) {
	return nil, ErrRefundNotSupported
}

func (p *NowPaymentsProvider) QueryRefund(context.Context, RefundRequest) (*RefundResult, error) {
	return nil, ErrQueryNotSupported
}
