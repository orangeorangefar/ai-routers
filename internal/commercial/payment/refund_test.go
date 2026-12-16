// 职责: 测试各渠道退款与退款查询（支付宝 alipay.trade.refund、微信 /v3/refund/domestic/refunds、Stripe /v1/refunds、易支付 act=refund）和微信退款通知的验签解密。
// 关联文件:
//   internal/commercial/payment/refund.go
//   internal/commercial/payment/alipay.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/stripe.go
//   internal/commercial/payment/easypay.go

package payment

import (
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// refundCase is one gateway answer and what Refund or QueryRefund should make of it.
type refundCase struct {
	name   string
	req    RefundRequest
	status string // RefundResult.Status
	id     string // RefundResult.ProviderRefundID
	err    string // when set, the call must fail with this
}

func runRefundCases(t *testing.T, call func(context.Context, RefundRequest) (*RefundResult, error), cases []refundCase) {
	t.Helper()
	for _, tc := range cases {
		res, err := call(context.Background(), tc.req)
		if tc.err != "" {
			require.ErrorContains(t, err, tc.err, tc.name)
			continue
		}
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.status, res.Status, tc.name)
		require.Equal(t, tc.req.RefundNo, res.RefundNo, tc.name)
		if tc.id != "" {
			require.Equal(t, tc.id, res.ProviderRefundID, tc.name)
		}
	}
}

func TestAlipayRefund(t *testing.T) {
	privPEM, pubPEM, _ := generateTestRSAKeypair(t)
	pub, err := ParseRSAPublicKey(pubPEM)
	require.NoError(t, err)
	// Answers by method and out_request_no.
	answers := map[string]string{
		"refund RF-OK":        `{"code":"10000","msg":"Success","trade_no":"2026","out_trade_no":"ORD-1","fund_change":"Y","refund_fee":"12.34"}`,
		"refund RF-AGAIN":     `{"code":"10000","msg":"Success","out_trade_no":"ORD-1","fund_change":"N"}`,
		"query RF-AGAIN":      `{"code":"10000","msg":"Success","out_request_no":"RF-AGAIN","refund_status":"REFUND_SUCCESS","refund_amount":"12.34"}`,
		"refund RF-SLOW":      `{"code":"10000","msg":"Success","out_trade_no":"ORD-1","fund_change":"N"}`,
		"query RF-SLOW":       `{"code":"10000","msg":"Success","out_request_no":"RF-SLOW"}`,
		"refund RF-BUSY":      `{"code":"20000","msg":"Service Currently Unavailable","sub_code":"aop.ACQ.SYSTEM_ERROR"}`,
		"refund RF-SYSERR":    `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.SYSTEM_ERROR","sub_msg":"系统错误"}`,
		"refund RF-TOOMUCH":   `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.REFUND_AMT_NOT_EQUAL_TOTAL","sub_msg":"退款金额超限"}`,
		"query RF-NONE":       `{"code":"10000","msg":"Success"}`,
		"query RF-NOTRADE":    `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_NOT_EXIST","sub_msg":"交易不存在"}`,
		"query RF-QUERYBROKE": `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.SYSTEM_ERROR"}`,
	}
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.NoError(t, r.ParseForm()) {
			return
		}
		params := map[string]string{}
		for k := range r.PostForm {
			params[k] = r.PostForm.Get(k)
		}
		assert.NoError(t, VerifyAlipayRSA2(BuildAlipaySignContent(params, false), params["sign"], pub), "request must be signed")
		var biz map[string]any
		assert.NoError(t, json.Unmarshal([]byte(params["biz_content"]), &biz))
		kind := map[string]string{"alipay.trade.refund": "refund", "alipay.trade.fastpay.refund.query": "query"}[params["method"]]
		if kind == "refund" {
			sent = biz
		}
		key := strings.ReplaceAll(params["method"], ".", "_") + "_response"
		_, _ = fmt.Fprintf(w, `{"%s":%s,"sign":"not-checked"}`, key, answers[kind+" "+biz["out_request_no"].(string)])
	}))
	t.Cleanup(srv.Close)
	p := &AlipayProvider{AppID: "20260001", PrivateKey: privPEM, GatewayURL: srv.URL}
	req := func(no string) RefundRequest {
		return RefundRequest{OrderNo: "ORD-1", RefundNo: no, AmountCents: 1234, TotalCents: 7200, Reason: "duplicate payment"}
	}

	runRefundCases(t, p.Refund, []refundCase{
		{name: "money moved", req: req("RF-OK"), status: RefundSucceeded},
		{name: "a repeat that moved no money is confirmed by the refund query", req: req("RF-AGAIN"), status: RefundSucceeded},
		{name: "no money moved and the query does not show it yet", req: req("RF-SLOW"), status: RefundPending},
		{name: "Alipay busy: unknown", req: req("RF-BUSY"), err: "20000"},
		{name: "Alipay system error: unknown", req: req("RF-SYSERR"), err: "ACQ.SYSTEM_ERROR"},
		{name: "refused", req: req("RF-TOOMUCH"), status: RefundFailed},
	})
	require.Equal(t, map[string]any{
		"out_trade_no": "ORD-1", "out_request_no": "RF-TOOMUCH", "refund_amount": "12.34", "refund_reason": "duplicate payment",
	}, sent, "the amount goes as yuan with two decimals")
	res, err := p.Refund(context.Background(), req("RF-TOOMUCH"))
	require.NoError(t, err)
	require.Contains(t, res.FailureReason, "ACQ.REFUND_AMT_NOT_EQUAL_TOTAL")

	runRefundCases(t, p.QueryRefund, []refundCase{
		{name: "refunded", req: req("RF-AGAIN"), status: RefundSucceeded},
		{name: "no refund_status: never got it, or it failed", req: req("RF-NONE"), status: RefundNotFound},
		{name: "no such trade", req: req("RF-NOTRADE"), status: RefundNotFound},
		{name: "query failed", req: req("RF-QUERYBROKE"), err: "ACQ.SYSTEM_ERROR"},
	})
}

// assertWechatSigned checks the merchant signature WeChat Pay verifies on every API request.
func assertWechatSigned(t *testing.T, pub *rsa.PublicKey, r *http.Request, body []byte) {
	t.Helper()
	auth := r.Header.Get("Authorization")
	field := func(name string) string {
		if m := regexp.MustCompile(name + `="([^"]*)"`).FindStringSubmatch(auth); m != nil {
			return m[1]
		}
		return ""
	}
	sig, _ := base64.StdEncoding.DecodeString(field("signature"))
	h := sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%s\n%s\n%s\n", r.Method, r.URL.RequestURI(), field("timestamp"), field("nonce_str"), body))
	assert.NoError(t, rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig), "request must be signed")
}

func TestWechatRefund(t *testing.T) {
	privPEM, pubPEM, _ := generateTestRSAKeypair(t)
	pub, err := ParseRSAPublicKey(pubPEM)
	require.NoError(t, err)
	answers := map[string]struct {
		status int
		body   string
	}{
		"RF-OK":      {http.StatusOK, `{"refund_id":"50300001","out_refund_no":"RF-OK","out_trade_no":"ORD-1","status":"SUCCESS","amount":{"refund":1234}}`},
		"RF-BANK":    {http.StatusOK, `{"refund_id":"50300002","out_refund_no":"RF-BANK","out_trade_no":"ORD-1","status":"PROCESSING","amount":{"refund":1234}}`},
		"RF-LOST":    {http.StatusOK, `{"refund_id":"50300003","out_refund_no":"RF-LOST","out_trade_no":"ORD-1","status":"ABNORMAL"}`},
		"RF-CLOSED":  {http.StatusOK, `{"refund_id":"50300004","out_refund_no":"RF-CLOSED","out_trade_no":"ORD-1","status":"CLOSED"}`},
		"RF-NOFUNDS": {http.StatusForbidden, `{"code":"NOT_ENOUGH","message":"基本账户余额不足"}`},
		"RF-BUSY":    {http.StatusInternalServerError, `{"code":"SYSTEM_ERROR","message":"系统繁忙"}`},
		"RF-LIMIT":   {http.StatusTooManyRequests, `{"code":"FREQUENCY_LIMITED","message":"频率限制"}`},
		"RF-OTHER":   {http.StatusOK, `{"refund_id":"1","out_refund_no":"RF-X","status":"SUCCESS"}`},
		"RF-GONE":    {http.StatusNotFound, `{"code":"RESOURCE_NOT_EXISTS","message":"退款单不存在"}`},
	}
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		assertWechatSigned(t, pub, r, body)
		no := strings.TrimPrefix(r.URL.Path, "/v3/refund/domestic/refunds/")
		if r.Method == http.MethodPost {
			assert.Equal(t, "/v3/refund/domestic/refunds", r.URL.Path)
			sent = nil
			assert.NoError(t, json.Unmarshal(body, &sent))
			no, _ = sent["out_refund_no"].(string)
		}
		a := answers[no]
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
	t.Cleanup(srv.Close)
	p := &WechatPayProvider{AppID: "wx123456", MchID: "1600000001", SerialNo: "S1", PrivateKey: privPEM, APIBaseURL: srv.URL}
	req := func(no string) RefundRequest {
		return RefundRequest{
			OrderNo: "ORD-1", RefundNo: no, AmountCents: 1234, TotalCents: 7200, Reason: "重复支付",
			NotifyURL: "https://gw.example.com/commercial/payments/webhook/wechat",
		}
	}

	runRefundCases(t, p.Refund, []refundCase{
		{name: "refunded", req: req("RF-OK"), status: RefundSucceeded, id: "50300001"},
		{name: "to a bank card: later", req: req("RF-BANK"), status: RefundPending, id: "50300002"},
		{name: "the bank sent it back: pending until the merchant acts", req: req("RF-LOST"), status: RefundPending},
		{name: "closed", req: req("RF-CLOSED"), status: RefundFailed},
		{name: "refused", req: req("RF-NOFUNDS"), status: RefundFailed},
		{name: "server error: unknown", req: req("RF-BUSY"), err: "SYSTEM_ERROR"},
		{name: "rate limited: unknown", req: req("RF-LIMIT"), err: "FREQUENCY_LIMITED"},
		{name: "an answer about another refund", req: req("RF-OTHER"), err: "answered for refund"},
	})
	require.Equal(t, map[string]any{
		"out_trade_no": "ORD-1", "out_refund_no": "RF-OTHER", "reason": "重复支付",
		"notify_url": "https://gw.example.com/commercial/payments/webhook/wechat",
		"amount":     map[string]any{"refund": float64(1234), "total": float64(7200), "currency": "CNY"},
	}, sent)
	res, err := p.Refund(context.Background(), req("RF-LOST"))
	require.NoError(t, err)
	require.True(t, res.Abnormal)
	res, err = p.Refund(context.Background(), req("RF-NOFUNDS"))
	require.NoError(t, err)
	require.Equal(t, "NOT_ENOUGH 基本账户余额不足", res.FailureReason)

	runRefundCases(t, p.QueryRefund, []refundCase{
		{name: "refunded", req: req("RF-OK"), status: RefundSucceeded, id: "50300001"},
		{name: "processing", req: req("RF-BANK"), status: RefundPending},
		{name: "never got it", req: req("RF-GONE"), status: RefundNotFound},
		{name: "query failed", req: req("RF-BUSY"), err: "SYSTEM_ERROR"},
	})
}

// sealWechatEvent encrypts plain into a callback envelope of eventType, as WeChat Pay sends it.
func sealWechatEvent(t *testing.T, apiV3Key, id, eventType string, plain []byte) []byte {
	t.Helper()
	nonce, aad := "abcdefghijkl", "refund"
	block, err := aes.NewCipher([]byte(apiV3Key))
	require.NoError(t, err)
	gcm, err := cipher.NewGCM(block)
	require.NoError(t, err)
	envelope, err := json.Marshal(map[string]any{
		"id": id, "event_type": eventType,
		"resource": map[string]any{
			"algorithm": "AEAD_AES_256_GCM", "associated_data": aad, "nonce": nonce,
			"ciphertext": base64.StdEncoding.EncodeToString(gcm.Seal(nil, []byte(nonce), plain, []byte(aad))),
		},
	})
	require.NoError(t, err)
	return envelope
}

func TestWechatRefundNotify(t *testing.T) {
	privPEM, pubPEM, priv := generateTestRSAKeypair(t)
	apiV3Key := "0123456789abcdef0123456789abcdef"
	p := &WechatPayProvider{AppID: "wx123456", MchID: "1600000001", SerialNo: "S1", APIv3Key: apiV3Key, PrivateKey: privPEM, PlatformPub: pubPEM}
	notify := func(eventType, plain string) (*NotifyResult, error) {
		envelope := sealWechatEvent(t, apiV3Key, "EV-1", eventType, []byte(plain))
		return p.VerifyNotify(signWechatReq(t, priv, time.Now().Unix(), envelope), envelope)
	}

	res, err := notify("REFUND.SUCCESS", `{"mchid":"1600000001","out_trade_no":"ORD-1","transaction_id":"4200001","out_refund_no":"RF-1","refund_id":"50300001","refund_status":"SUCCESS","amount":{"total":7200,"refund":1234}}`)
	require.NoError(t, err)
	require.Equal(t, NotifyRefund, res.Kind)
	require.Equal(t, "ORD-1", res.OrderNo)
	require.False(t, res.Paid, "a refund callback never settles an order")
	require.Equal(t, &RefundResult{
		OrderNo: "ORD-1", RefundNo: "RF-1", ProviderRefundID: "50300001", Status: RefundSucceeded, AmountCents: 1234, GatewayStatus: "SUCCESS",
	}, res.Refund)
	require.JSONEq(t, `{"code":"SUCCESS","message":"OK"}`, res.AckBody)

	res, err = notify("REFUND.ABNORMAL", `{"mchid":"1600000001","out_trade_no":"ORD-1","out_refund_no":"RF-1","refund_status":"ABNORMAL"}`)
	require.NoError(t, err)
	require.Equal(t, RefundPending, res.Refund.Status)
	require.True(t, res.Refund.Abnormal)

	res, err = notify("REFUND.CLOSED", `{"mchid":"1600000001","out_trade_no":"ORD-1","out_refund_no":"RF-1","refund_status":"CLOSED"}`)
	require.NoError(t, err)
	require.Equal(t, RefundFailed, res.Refund.Status)

	_, err = notify("REFUND.SUCCESS", `{"mchid":"9999","out_trade_no":"ORD-1","out_refund_no":"RF-1","refund_status":"SUCCESS"}`)
	require.ErrorContains(t, err, "mchid mismatch")
	_, err = notify("REFUND.SUCCESS", `{"mchid":"1600000001","out_trade_no":"ORD-1","refund_status":"SUCCESS"}`)
	require.ErrorContains(t, err, "out_refund_no")
}

func TestStripeRefund(t *testing.T) {
	var forms []url.Values
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer sk_test_1", r.Header.Get("Authorization"))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/checkout/sessions/cs_paid":
			_, _ = w.Write([]byte(`{"id":"cs_paid","payment_intent":"pi_1","payment_status":"paid"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/checkout/sessions/cs_nopay":
			_, _ = w.Write([]byte(`{"id":"cs_nopay","payment_intent":null,"payment_status":"unpaid"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/refunds":
			assert.NoError(t, r.ParseForm())
			forms, keys = append(forms, r.PostForm), append(keys, r.Header.Get("Idempotency-Key"))
			switch r.PostForm.Get("metadata[refund_no]") {
			case "RF-OK":
				_, _ = w.Write([]byte(`{"id":"re_1","amount":1000,"status":"succeeded","metadata":{"refund_no":"RF-OK"}}`))
			case "RF-SLOW":
				_, _ = w.Write([]byte(`{"id":"re_2","amount":500,"status":"pending"}`))
			case "RF-TOOMUCH":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"charge_already_refunded","message":"Charge has already been refunded."}}`))
			case "RF-INFLIGHT":
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"idempotency_key_in_use","message":"in use"}}`))
			default:
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/refunds/re_2":
			_, _ = w.Write([]byte(`{"id":"re_2","amount":500,"status":"failed","failure_reason":"expired_or_canceled_card"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/refunds":
			assert.Equal(t, "pi_1", r.URL.Query().Get("payment_intent"))
			_, _ = w.Write([]byte(`{"data":[{"id":"re_1","amount":1000,"status":"succeeded","metadata":{"refund_no":"RF-OK"}}],"has_more":false}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"resource_missing","message":"No such object"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	p := &StripeProvider{SecretKey: "sk_test_1", APIBaseURL: srv.URL}
	req := func(no, tradeNo string) RefundRequest {
		return RefundRequest{OrderNo: "ORD-ST-1", ProviderTradeNo: tradeNo, RefundNo: no, AmountCents: 1000, TotalCents: 1000, Reason: "requested"}
	}

	runRefundCases(t, p.Refund, []refundCase{
		{name: "the session's payment intent is refunded", req: req("RF-OK", "cs_paid"), status: RefundSucceeded, id: "re_1"},
		{name: "a pi_ trade number set by mark-paid", req: req("RF-SLOW", "pi_1"), status: RefundPending, id: "re_2"},
		{name: "refused", req: req("RF-TOOMUCH", "cs_paid"), status: RefundFailed},
		{name: "the same key is in flight: unknown", req: req("RF-INFLIGHT", "cs_paid"), err: "HTTP 409"},
		{name: "server error: unknown", req: req("RF-BOOM", "cs_paid"), err: "boom"},
		{name: "a session that took no payment", req: req("RF-X", "cs_nopay"), status: RefundFailed},
		{name: "a session this account does not have", req: req("RF-X", "cs_gone"), status: RefundFailed},
		{name: "a trade number that is neither", req: req("RF-X", "ch_1"), status: RefundFailed},
	})
	require.Equal(t, url.Values{
		"payment_intent": {"pi_1"}, "amount": {"1000"},
		"metadata[order_no]": {"ORD-ST-1"}, "metadata[refund_no]": {"RF-OK"}, "metadata[reason]": {"requested"},
	}, forms[0])
	require.Equal(t, "refund-RF-OK", keys[0], "the refund number is the idempotency key")

	slow := req("RF-SLOW", "pi_1")
	slow.ProviderRefundID = "re_2"
	res, err := p.QueryRefund(context.Background(), slow)
	require.NoError(t, err)
	require.Equal(t, RefundFailed, res.Status)
	require.Contains(t, res.FailureReason, "expired_or_canceled_card")
	runRefundCases(t, p.QueryRefund, []refundCase{
		{name: "found by metadata among the payment's refunds", req: req("RF-OK", "cs_paid"), status: RefundSucceeded, id: "re_1"},
		{name: "not among them", req: req("RF-NEW", "cs_paid"), status: RefundNotFound},
		{name: "no payment to have refunded", req: req("RF-NEW", "cs_nopay"), status: RefundNotFound},
	})
}

func TestEasyPayRefund(t *testing.T) {
	var answer struct {
		status int
		body   string
	}
	var form url.Values
	var rawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api.php", r.URL.Path)
		assert.NoError(t, r.ParseForm())
		form, rawQuery = r.PostForm, r.URL.RawQuery
		w.WriteHeader(answer.status)
		_, _ = w.Write([]byte(answer.body))
	}))
	t.Cleanup(srv.Close)
	p := &EasyPayProvider{BaseURL: srv.URL + "/submit.php", PID: "10088", Key: "ep-secret"}
	req := RefundRequest{OrderNo: "ORD-EP-1", RefundNo: "RF-EP-1", AmountCents: 1050, TotalCents: 7200}

	for _, tc := range []struct {
		name, body, status string
		code               int
		err                error
		errText            string
	}{
		{name: "refunded", code: http.StatusOK, body: `{"code":1,"msg":"退款成功"}`, status: RefundSucceeded},
		{name: "code as a string", code: http.StatusOK, body: `{"code":"1","msg":"succ"}`, status: RefundSucceeded},
		{name: "refused", code: http.StatusOK, body: `{"code":-1,"msg":"订单不存在"}`, status: RefundFailed},
		{name: "no such act", code: http.StatusOK, body: `{"code":-5,"msg":"No Act!"}`, err: ErrRefundNotSupported},
		{name: "no api.php", code: http.StatusNotFound, body: `not found`, err: ErrRefundNotSupported},
		{name: "a page, not the API: unknown", code: http.StatusOK, body: `<html>`, errText: "unexpected HTTP 200"},
		{name: "request timeout: unknown", code: http.StatusRequestTimeout, body: ``, errText: "HTTP 408"},
		{name: "server error: unknown", code: http.StatusBadGateway, body: ``, errText: "HTTP 502"},
	} {
		answer.status, answer.body = tc.code, tc.body
		res, err := p.Refund(context.Background(), req)
		switch {
		case tc.err != nil:
			require.ErrorIs(t, err, tc.err, tc.name)
		case tc.errText != "":
			require.ErrorContains(t, err, tc.errText, tc.name)
			require.NotErrorIs(t, err, ErrRefundNotSupported, tc.name)
		default:
			require.NoError(t, err, tc.name)
			require.Equal(t, tc.status, res.Status, tc.name)
		}
	}
	require.Equal(t, url.Values{"pid": {"10088"}, "key": {"ep-secret"}, "out_trade_no": {"ORD-EP-1"}, "money": {"10.50"}}, form)
	require.Equal(t, "act=refund", rawQuery, "the key goes in the body, not the URL")
	require.Contains(t, ErrRefundNotSupported.Error(), "线下退款后人工登记")

	_, err := p.QueryRefund(context.Background(), req)
	require.ErrorIs(t, err, ErrQueryNotSupported)

	res, err := (&SandboxProvider{}).Refund(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, RefundSucceeded, res.Status)

	require.False(t, isEasyPayOrderNotFound("接口不存在"))
	require.False(t, isEasyPayOrderNotFound("api act not found"))
	require.True(t, isEasyPayOrderNotFound("订单不存在"))
}
