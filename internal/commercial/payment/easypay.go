// 职责: 实现易支付 (EasyPay) 聚合支付协议下单、MD5 排序签名与异步回调验签。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/service_orders.go

package payment

import (
	"context"
	"crypto/md5" //nolint:gosec // EasyPay standard protocol requires MD5 signing.
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

type EasyPayProvider struct {
	BaseURL string
	PID     string
	Key     string
}

func (p *EasyPayProvider) Name() string { return "easypay" }

// SignEasyPay computes the standard EasyPay MD5 signature over sorted non-empty params excluding sign & sign_type.
func SignEasyPay(params map[string]string, secretKey string) string {
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if k == "sign" || k == "sign_type" || strings.TrimSpace(v) == "" {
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
	b.WriteString(secretKey)

	sum := md5.Sum([]byte(b.String())) //nolint:gosec // EasyPay protocol requirement.
	return hex.EncodeToString(sum[:])
}

func (p *EasyPayProvider) CreateCheckout(_ context.Context, req CheckoutRequest) (*CheckoutResult, error) {
	if strings.TrimSpace(p.BaseURL) == "" || strings.TrimSpace(p.PID) == "" || strings.TrimSpace(p.Key) == "" {
		return nil, errors.New("easypay is not configured")
	}
	// The EasyPay protocol has no expiry parameter, so req.ExpiresAt is not sent.
	payType := req.PayChannel
	if payType != "alipay" && payType != "wxpay" {
		payType = "alipay"
	}

	params := map[string]string{
		"pid":          p.PID,
		"type":         payType,
		"out_trade_no": req.OrderNo,
		"notify_url":   req.NotifyURL,
		"return_url":   req.ReturnURL,
		"name":         req.Subject,
		"money":        fmt.Sprintf("%.2f", float64(req.AmountCNYCents)/100.0),
	}
	sign := SignEasyPay(params, p.Key)

	values := url.Values{}
	for k, v := range params {
		values.Set(k, v)
	}
	values.Set("sign", sign)
	values.Set("sign_type", "MD5")

	base := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	endpoint := base + "/submit.php"
	if strings.HasSuffix(base, ".php") {
		endpoint = base
	}

	return &CheckoutResult{
		PayURL: endpoint + "?" + values.Encode(),
	}, nil
}

func (p *EasyPayProvider) VerifyNotify(r *http.Request, body []byte) (*NotifyResult, error) {
	if strings.TrimSpace(p.Key) == "" {
		return nil, errors.New("easypay secret key not configured")
	}
	params := make(map[string]string)
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			params[k] = vals[0]
		}
	}
	if len(body) > 0 && strings.Contains(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		if parsed, err := url.ParseQuery(string(body)); err == nil {
			for k, vals := range parsed {
				if len(vals) > 0 {
					params[k] = vals[0]
				}
			}
		}
	}

	providedSign := strings.ToLower(strings.TrimSpace(params["sign"]))
	if providedSign == "" {
		return nil, errors.New("missing easypay sign")
	}
	expected := SignEasyPay(params, p.Key)
	if subtle.ConstantTimeCompare([]byte(providedSign), []byte(expected)) != 1 {
		return nil, errors.New("invalid easypay signature")
	}

	orderNo := strings.TrimSpace(params["out_trade_no"])
	if orderNo == "" {
		return nil, errors.New("missing out_trade_no")
	}

	if expectedPID := strings.TrimSpace(p.PID); expectedPID != "" {
		if gotPID := strings.TrimSpace(params["pid"]); gotPID != expectedPID {
			return nil, fmt.Errorf("easypay pid mismatch: expected %s, got %s", expectedPID, gotPID)
		}
	}

	paid := params["trade_status"] == "TRADE_SUCCESS"
	var paidCents int64
	if paid {
		cents, err := ParseDecimalToCents(params["money"])
		if err != nil || cents <= 0 {
			return nil, fmt.Errorf("invalid easypay money %q", params["money"])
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
		TradeStatus:     params["trade_status"],
		AckBody:         "success",
		AckContentType:  "text/plain; charset=utf-8",
	}, nil
}
