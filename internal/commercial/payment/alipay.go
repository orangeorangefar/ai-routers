// 职责: 实现支付宝官方开放平台 RSA2 (SHA256WithRSA) 电脑网站与手机网站下单、异步回调验签、alipay.trade.query 查单、alipay.trade.close 关单，以及 alipay.trade.refund 退款与 alipay.trade.fastpay.refund.query 退款查询。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/service_orders.go

package payment

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const defaultAlipayGateway = "https://openapi.alipay.com/gateway.do"

type AlipayProvider struct {
	AppID      string
	SellerID   string
	PrivateKey string
	PublicKey  string
	GatewayURL string
}

func (p *AlipayProvider) Name() string { return "alipay" }

// BuildAlipaySignContent builds the canonical sorted k=v&... string for RSA2 signing/verifying.
func BuildAlipaySignContent(params map[string]string, excludeSignType bool) string {
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if k == "sign" || strings.TrimSpace(v) == "" {
			continue
		}
		if excludeSignType && k == "sign_type" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
	}
	return b.String()
}

// SignAlipayRSA2 signs content with SHA256WithRSA and returns standard base64.
func SignAlipayRSA2(content string, priv *rsa.PrivateKey) (string, error) {
	hash := sha256.Sum256([]byte(content))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, hash[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// VerifyAlipayRSA2 verifies a base64 SHA256WithRSA signature against content using Alipay's public key.
func VerifyAlipayRSA2(content, sigB64 string, pub *rsa.PublicKey) error {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil {
		return fmt.Errorf("decode alipay signature: %w", err)
	}
	hash := sha256.Sum256([]byte(content))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, hash[:], sig)
}

func (p *AlipayProvider) gateway() string {
	if g := strings.TrimSpace(p.GatewayURL); g != "" {
		return g
	}
	return defaultAlipayGateway
}

// signedParams returns the request parameters of an Alipay API call, signed with the app's private key.
func (p *AlipayProvider) signedParams(method string, biz map[string]any, extra map[string]string) (url.Values, error) {
	priv, err := ParseRSAPrivateKey(p.PrivateKey)
	if err != nil {
		return nil, err
	}
	bizContent, _ := json.Marshal(biz)
	params := map[string]string{
		"app_id":      p.AppID,
		"method":      method,
		"format":      "JSON",
		"charset":     "utf-8",
		"sign_type":   "RSA2",
		"timestamp":   time.Now().In(chinaTZ).Format("2006-01-02 15:04:05"),
		"version":     "1.0",
		"biz_content": string(bizContent),
	}
	maps.Copy(params, extra)

	sig, err := SignAlipayRSA2(BuildAlipaySignContent(params, false), priv)
	if err != nil {
		return nil, fmt.Errorf("sign alipay request: %w", err)
	}
	values := url.Values{}
	for k, v := range params {
		if strings.TrimSpace(v) != "" {
			values.Set(k, v)
		}
	}
	values.Set("sign", sig)
	return values, nil
}

func (p *AlipayProvider) CreateCheckout(_ context.Context, req CheckoutRequest) (*CheckoutResult, error) {
	if strings.TrimSpace(p.AppID) == "" || strings.TrimSpace(p.PrivateKey) == "" {
		return nil, errors.New("alipay official is not configured")
	}

	method, biz := "alipay.trade.page.pay", map[string]any{
		"out_trade_no": req.OrderNo,
		"product_code": "FAST_INSTANT_TRADE_PAY",
		"total_amount": yuan(req.AmountCNYCents),
		"subject":      req.Subject,
	}
	if req.Mobile {
		method, biz["product_code"], biz["quit_url"] = "alipay.trade.wap.pay", "QUICK_WAP_WAY", req.ReturnURL
	}
	if !req.ExpiresAt.IsZero() {
		biz["time_expire"] = req.ExpiresAt.In(chinaTZ).Format("2006-01-02 15:04:05")
	}
	values, err := p.signedParams(method, biz, map[string]string{"notify_url": req.NotifyURL, "return_url": req.ReturnURL})
	if err != nil {
		return nil, err
	}
	return &CheckoutResult{
		PayURL: p.gateway() + "?" + values.Encode(),
	}, nil
}

// alipayAnswer is the common part of an Alipay API answer plus the fields the query, refund and refund
// query answers add.
type alipayAnswer struct {
	Code         string `json:"code"`
	SubCode      string `json:"sub_code"`
	SubMsg       string `json:"sub_msg"`
	TradeNo      string `json:"trade_no"`
	OutTradeNo   string `json:"out_trade_no"`
	TradeStatus  string `json:"trade_status"`
	TotalAmount  string `json:"total_amount"`
	FundChange   string `json:"fund_change"`   // alipay.trade.refund: Y when this call moved money
	RefundStatus string `json:"refund_status"` // alipay.trade.fastpay.refund.query: REFUND_SUCCESS, or left out
	RefundAmount string `json:"refund_amount"`
}

// call sends a signed Alipay API request with the biz fields and decodes the "<method>_response" object
// of the answer. Answers are trusted on TLS; their signature is not checked.
func (p *AlipayProvider) call(ctx context.Context, method string, biz map[string]any) (*alipayAnswer, error) {
	if strings.TrimSpace(p.AppID) == "" || strings.TrimSpace(p.PrivateKey) == "" {
		return nil, errors.New("official Alipay is not configured")
	}
	values, err := p.signedParams(method, biz, nil)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.gateway(), strings.NewReader(values.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=utf-8")
	status, body, err := doQuery(req)
	if err != nil {
		return nil, err
	}
	var envelope map[string]json.RawMessage
	var r alipayAnswer
	if status != http.StatusOK || json.Unmarshal(body, &envelope) != nil ||
		json.Unmarshal(envelope[strings.ReplaceAll(method, ".", "_")+"_response"], &r) != nil {
		return nil, fmt.Errorf("unexpected answer (HTTP %d)", status)
	}
	return &r, nil
}

// QueryOrder calls alipay.trade.query.
func (p *AlipayProvider) QueryOrder(ctx context.Context, orderNo, _ string) (*NotifyResult, error) {
	r, err := p.call(ctx, "alipay.trade.query", map[string]any{"out_trade_no": orderNo})
	if err != nil {
		return nil, fmt.Errorf("alipay order query: %w", err)
	}
	switch {
	case r.SubCode == "ACQ.TRADE_NOT_EXIST": // the buyer never opened the payment
		return &NotifyResult{OrderNo: orderNo, Currency: "CNY", TradeStatus: "TRADE_NOT_EXIST"}, nil
	case r.Code != "10000":
		return nil, fmt.Errorf("alipay order query failed: %s %s %s", r.Code, r.SubCode, r.SubMsg)
	case r.OutTradeNo != orderNo:
		return nil, fmt.Errorf("alipay order query answered for order %q", r.OutTradeNo)
	}

	paid := r.TradeStatus == "TRADE_SUCCESS" || r.TradeStatus == "TRADE_FINISHED"
	res := &NotifyResult{
		OrderNo:         orderNo,
		ProviderTradeNo: r.TradeNo,
		Paid:            paid,
		Currency:        "CNY",
		VerifyAmount:    paid,
		TradeStatus:     r.TradeStatus,
	}
	if paid {
		cents, err := ParseDecimalToCents(r.TotalAmount)
		if err != nil || cents <= 0 {
			return nil, fmt.Errorf("invalid alipay total_amount %q", r.TotalAmount)
		}
		res.PaidAmountCents = cents
	}
	return res, nil
}

// CloseOrder calls alipay.trade.close. Alipay opens a page-pay trade only when the buyer visits the
// payment page, so an unvisited one has nothing to close, though its page stays payable until time_expire.
func (p *AlipayProvider) CloseOrder(ctx context.Context, orderNo, _ string) (*NotifyResult, error) {
	r, err := p.call(ctx, "alipay.trade.close", map[string]any{"out_trade_no": orderNo})
	if err != nil {
		return nil, fmt.Errorf("alipay order close: %w", err)
	}
	switch {
	case r.Code == "10000", r.SubCode == "ACQ.TRADE_NOT_EXIST":
		return nil, nil
	case r.SubCode != "ACQ.TRADE_STATUS_ERROR":
		return nil, fmt.Errorf("alipay order close failed: %s %s %s", r.Code, r.SubCode, r.SubMsg)
	}
	// Only a trade waiting for payment can be closed: this one is paid, or closed already.
	res, err := p.QueryOrder(ctx, orderNo, "")
	switch {
	case err != nil:
		return nil, fmt.Errorf("alipay order close failed: %s, then %w", r.SubCode, err)
	case res.Paid:
		return res, nil
	case res.TradeStatus == "TRADE_CLOSED":
		return nil, nil
	}
	return nil, fmt.Errorf("alipay order close failed: %s with trade status %s", r.SubCode, res.TradeStatus)
}

// Refund calls alipay.trade.refund with out_request_no = req.RefundNo, which Alipay keeps idempotent per
// trade. Alipay answers at once; when the answer says no money moved (fund_change N: a repeat of a refund
// made before, or one still in progress) the refund query settles it.
func (p *AlipayProvider) Refund(ctx context.Context, req RefundRequest) (*RefundResult, error) {
	biz := map[string]any{
		"out_trade_no": req.OrderNo, "out_request_no": req.RefundNo,
		"refund_amount": yuan(req.AmountCents), "refund_reason": req.Reason,
	}
	r, err := p.call(ctx, "alipay.trade.refund", biz)
	if err != nil {
		return nil, fmt.Errorf("alipay refund: %w", err)
	}
	res := &RefundResult{OrderNo: req.OrderNo, RefundNo: req.RefundNo, GatewayStatus: strings.TrimSpace(r.Code + " " + r.SubCode)}
	switch {
	case r.Code == "10000" && r.FundChange == "Y":
		res.Status, res.AmountCents = RefundSucceeded, req.AmountCents
		return res, nil
	case r.Code == "10000":
		if q, err := p.QueryRefund(ctx, req); err == nil && q.Status == RefundSucceeded {
			return q, nil
		}
		res.Status, res.GatewayStatus = RefundPending, "fund_change="+r.FundChange // the poller asks again
		return res, nil
	case r.Code == "20000", r.SubCode == "ACQ.SYSTEM_ERROR":
		// Alipay asks to retry with the same out_request_no: the outcome is not known yet.
		return nil, fmt.Errorf("alipay refund failed: %s %s %s", r.Code, r.SubCode, r.SubMsg)
	}
	res.Status, res.FailureReason = RefundFailed, strings.TrimSpace(r.SubCode+" "+r.SubMsg)
	return res, nil
}

// QueryRefund calls alipay.trade.fastpay.refund.query. Alipay leaves refund_status out for a refund it
// never got or that failed; both come back RefundNotFound, as sending the same out_request_no again then
// either makes the refund or says why not.
func (p *AlipayProvider) QueryRefund(ctx context.Context, req RefundRequest) (*RefundResult, error) {
	r, err := p.call(ctx, "alipay.trade.fastpay.refund.query", map[string]any{"out_trade_no": req.OrderNo, "out_request_no": req.RefundNo})
	if err != nil {
		return nil, fmt.Errorf("alipay refund query: %w", err)
	}
	res := &RefundResult{OrderNo: req.OrderNo, RefundNo: req.RefundNo, GatewayStatus: r.RefundStatus}
	switch {
	case r.Code == "10000" && r.RefundStatus == "REFUND_SUCCESS":
		res.Status = RefundSucceeded
		res.AmountCents, _ = ParseDecimalToCents(r.RefundAmount)
	case r.Code == "10000", r.SubCode == "ACQ.TRADE_NOT_EXIST":
		res.Status, res.GatewayStatus = RefundNotFound, strings.TrimSpace(r.Code+" "+r.SubCode)
	default:
		return nil, fmt.Errorf("alipay refund query failed: %s %s %s", r.Code, r.SubCode, r.SubMsg)
	}
	return res, nil
}

func (p *AlipayProvider) VerifyNotify(r *http.Request, body []byte) (*NotifyResult, error) {
	if strings.TrimSpace(p.PublicKey) == "" {
		return nil, errors.New("alipay public key is not configured")
	}
	pub, err := ParseRSAPublicKey(p.PublicKey)
	if err != nil {
		return nil, err
	}

	parsed, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, fmt.Errorf("parse alipay notify form: %w", err)
	}
	params := make(map[string]string, len(parsed))
	for k, vals := range parsed {
		if len(vals) > 0 {
			params[k] = vals[0]
		}
	}
	for k, vals := range r.URL.Query() {
		if _, ok := params[k]; !ok && len(vals) > 0 {
			params[k] = vals[0]
		}
	}

	sig := params["sign"]
	if sig == "" {
		return nil, errors.New("missing alipay sign")
	}
	// Alipay async notifications exclude both sign and sign_type from verification content.
	content := BuildAlipaySignContent(params, true)
	if err := VerifyAlipayRSA2(content, sig, pub); err != nil {
		return nil, fmt.Errorf("invalid alipay RSA2 signature: %w", err)
	}

	orderNo := strings.TrimSpace(params["out_trade_no"])
	if orderNo == "" {
		return nil, errors.New("missing out_trade_no")
	}
	if expectedAppID := strings.TrimSpace(p.AppID); expectedAppID != "" {
		if gotAppID := strings.TrimSpace(params["app_id"]); gotAppID != expectedAppID {
			return nil, fmt.Errorf("alipay app_id mismatch: expected %s, got %s", expectedAppID, gotAppID)
		}
	}
	if expectedSellerID := strings.TrimSpace(p.SellerID); expectedSellerID != "" {
		if gotSellerID := strings.TrimSpace(params["seller_id"]); gotSellerID != expectedSellerID {
			return nil, fmt.Errorf("alipay seller_id mismatch: expected %s, got %s", expectedSellerID, gotSellerID)
		}
	}

	status := params["trade_status"]
	paid := status == "TRADE_SUCCESS" || status == "TRADE_FINISHED"
	var paidCents int64
	if paid {
		cents, err := ParseDecimalToCents(params["total_amount"])
		if err != nil || cents <= 0 {
			return nil, fmt.Errorf("invalid alipay total_amount %q", params["total_amount"])
		}
		paidCents = cents
	}

	return &NotifyResult{
		OrderNo:         orderNo,
		ProviderTradeNo: strings.TrimSpace(params["trade_no"]),
		Paid:            paid,
		PaidAmountCents: paidCents,
		Currency:        "CNY",
		VerifyAmount:    paid,
		TradeStatus:     status,
		AckBody:         "success",
		AckContentType:  "text/plain; charset=utf-8",
	}, nil
}
