// 职责: 实现易支付 (EasyPay) 聚合支付协议下单、MD5 排序签名、异步回调验签、api.php 查单与 act=refund 退款（协议没有关单和退款查询接口）。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/service_orders.go
// 注意事项:
//   退款接口没有退款单号，不幂等：结果未知的退款不能自动重发，只能由 Owner 到易支付后台核对后人工处理。

package payment

import (
	"context"
	"crypto/md5" //nolint:gosec // EasyPay standard protocol requires MD5 signing.
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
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
		"money":        yuan(req.AmountCNYCents),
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

// QueryOrder looks the order up with the merchant API: GET api.php?act=order. The protocol puts the
// merchant key in the URL, so no error here may quote it.
func (p *EasyPayProvider) QueryOrder(ctx context.Context, orderNo, _ string) (*NotifyResult, error) {
	if strings.TrimSpace(p.BaseURL) == "" || strings.TrimSpace(p.PID) == "" || strings.TrimSpace(p.Key) == "" {
		return nil, errors.New("easypay is not configured")
	}
	q := url.Values{"act": {"order"}, "pid": {p.PID}, "key": {p.Key}, "out_trade_no": {orderNo}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.apiURL()+"?"+q.Encode(), nil)
	if err != nil {
		return nil, errors.New("easypay order query: invalid base URL")
	}
	status, body, err := doQuery(req)
	if err != nil {
		return nil, fmt.Errorf("easypay order query: %w", err)
	}
	// Forks send code, pid, money and status as JSON numbers or strings; json.Number takes both.
	var ans struct {
		Code       json.Number `json:"code"`
		Msg        string      `json:"msg"`
		TradeNo    string      `json:"trade_no"`
		OutTradeNo string      `json:"out_trade_no"`
		PID        json.Number `json:"pid"`
		Money      json.Number `json:"money"`
		Status     json.Number `json:"status"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &ans) != nil {
		return nil, fmt.Errorf("easypay order query: unexpected answer (HTTP %d)", status)
	}
	switch {
	case ans.Code == "-1" && isEasyPayOrderNotFound(ans.Msg): // order not found (some forks also use -1 for auth errors)
		return &NotifyResult{OrderNo: orderNo, Currency: "CNY", TradeStatus: "NOT_FOUND"}, nil
	case ans.Code != "1":
		return nil, fmt.Errorf("easypay order query failed: code %s: %s", ans.Code, ans.Msg)
	case ans.OutTradeNo != orderNo:
		return nil, fmt.Errorf("easypay order query answered for order %q", ans.OutTradeNo)
	case ans.PID != "" && string(ans.PID) != strings.TrimSpace(p.PID):
		return nil, fmt.Errorf("easypay pid mismatch: expected %s, got %s", strings.TrimSpace(p.PID), ans.PID)
	}

	paid := ans.Status == "1"
	res := &NotifyResult{
		OrderNo:         orderNo,
		ProviderTradeNo: strings.TrimSpace(ans.TradeNo),
		Paid:            paid,
		Currency:        "CNY",
		VerifyAmount:    paid,
		TradeStatus:     "status=" + string(ans.Status),
	}
	if paid {
		cents, err := ParseDecimalToCents(string(ans.Money))
		if err != nil || cents <= 0 {
			return nil, fmt.Errorf("invalid easypay money %q", ans.Money)
		}
		res.PaidAmountCents = cents
	}
	return res, nil
}

// CloseOrder is not supported: the EasyPay protocol cannot close an order, whose page stays payable.
func (p *EasyPayProvider) CloseOrder(context.Context, string, string) (*NotifyResult, error) {
	return nil, ErrCloseNotSupported
}

// apiURL is the merchant API endpoint, api.php next to submit.php.
func (p *EasyPayProvider) apiURL() string {
	base := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	if strings.HasSuffix(base, ".php") { // configured as the submit.php URL itself
		if idx := strings.LastIndex(base, "/"); idx >= 0 {
			base = base[:idx]
		}
	}
	return base + "/api.php"
}

// Refund calls the merchant API api.php?act=refund (POST pid, key, out_trade_no, money). Many EasyPay
// deployments lack it: 404/405/501, code -5 (no such act), or code -1 with an unsupported message is
// ErrRefundNotSupported. A 408/429/5xx, malformed 200 (e.g. proxy/WAF HTML), or lost answer leaves
// the outcome unknown so the caller keeps the refund pending.
func (p *EasyPayProvider) Refund(ctx context.Context, req RefundRequest) (*RefundResult, error) {
	if strings.TrimSpace(p.BaseURL) == "" || strings.TrimSpace(p.PID) == "" || strings.TrimSpace(p.Key) == "" {
		return nil, errors.New("easypay is not configured")
	}
	form := url.Values{"pid": {p.PID}, "key": {p.Key}, "out_trade_no": {req.OrderNo}, "money": {yuan(req.AmountCents)}}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiURL()+"?act=refund", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errors.New("easypay refund: invalid base URL")
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, body, err := doQuery(httpReq)
	if err != nil {
		return nil, fmt.Errorf("easypay refund: %w", err)
	}
	if status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		return nil, fmt.Errorf("easypay refund: HTTP %d", status)
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented {
		return nil, ErrRefundNotSupported
	}
	var ans struct {
		Code json.Number `json:"code"`
		Msg  string      `json:"msg"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &ans) != nil || ans.Code == "" {
		return nil, fmt.Errorf("easypay refund: unexpected HTTP %d response", status)
	}
	if ans.Code == "-5" || (ans.Code == "-1" && isEasyPayRefundUnsupported(ans.Msg)) {
		return nil, ErrRefundNotSupported
	}
	res := &RefundResult{OrderNo: req.OrderNo, RefundNo: req.RefundNo, GatewayStatus: "code=" + string(ans.Code)}
	if ans.Code == "1" {
		res.Status, res.AmountCents = RefundSucceeded, req.AmountCents
	} else {
		res.Status, res.FailureReason = RefundFailed, fmt.Sprintf("code %s: %s", ans.Code, ans.Msg)
	}
	return res, nil
}

// QueryRefund is not supported: the EasyPay protocol has no refund query.
func (p *EasyPayProvider) QueryRefund(context.Context, RefundRequest) (*RefundResult, error) {
	return nil, ErrQueryNotSupported
}

func isEasyPayOrderNotFound(msg string) bool {
	m := strings.ToLower(strings.TrimSpace(msg))
	if m == "" {
		return false
	}
	for _, bad := range []string{"商户", "key", "pid", "签名", "sign", "密钥", "秘钥", "禁用", "封禁", "接口", "api", "act", "方法"} {
		if strings.Contains(m, bad) {
			return false
		}
	}
	for _, ok := range []string{"不存在", "未找到", "not found", "not exist", "no order"} {
		if strings.Contains(m, ok) {
			return true
		}
	}
	return false
}

func isEasyPayRefundUnsupported(msg string) bool {
	m := strings.ToLower(strings.TrimSpace(msg))
	for _, kw := range []string{"不支持退款", "未开启退款", "未开通", "接口不存在", "无此接口", "not support", "disabled", "no act"} {
		if strings.Contains(m, kw) {
			return true
		}
	}
	return false
}
