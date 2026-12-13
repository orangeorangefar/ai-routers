// 职责: 实现支付宝官方开放平台 RSA2 (SHA256WithRSA) 电脑网站下单与异步回调验签。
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
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const defaultAlipayGateway = "https://openapi.alipay.com/gateway.do"

type AlipayProvider struct {
	AppID      string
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

func (p *AlipayProvider) CreateCheckout(_ context.Context, req CheckoutRequest) (*CheckoutResult, error) {
	if strings.TrimSpace(p.AppID) == "" || strings.TrimSpace(p.PrivateKey) == "" {
		return nil, errors.New("alipay official is not configured")
	}
	priv, err := ParseRSAPrivateKey(p.PrivateKey)
	if err != nil {
		return nil, err
	}

	biz := map[string]any{
		"out_trade_no": req.OrderNo,
		"product_code": "FAST_INSTANT_TRADE_PAY",
		"total_amount": fmt.Sprintf("%.2f", float64(req.AmountCNYCents)/100.0),
		"subject":      req.Subject,
	}
	if !req.ExpiresAt.IsZero() {
		biz["time_expire"] = req.ExpiresAt.In(chinaTZ).Format("2006-01-02 15:04:05")
	}
	bizContent, _ := json.Marshal(biz)

	params := map[string]string{
		"app_id":      p.AppID,
		"method":      "alipay.trade.page.pay",
		"format":      "JSON",
		"charset":     "utf-8",
		"sign_type":   "RSA2",
		"timestamp":   time.Now().In(chinaTZ).Format("2006-01-02 15:04:05"),
		"version":     "1.0",
		"notify_url":  req.NotifyURL,
		"return_url":  req.ReturnURL,
		"biz_content": string(bizContent),
	}

	signContent := BuildAlipaySignContent(params, false)
	sig, err := SignAlipayRSA2(signContent, priv)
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

	gateway := strings.TrimSpace(p.GatewayURL)
	if gateway == "" {
		gateway = defaultAlipayGateway
	}

	return &CheckoutResult{
		PayURL: gateway + "?" + values.Encode(),
	}, nil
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
