// 职责: 测试各渠道查单（易支付 api.php、支付宝 alipay.trade.query、微信按商户订单号、Stripe Checkout Session），以及查单只走 https、不跟随重定向、错误不带易支付密钥。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/payment/easypay.go
//   internal/commercial/payment/alipay.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/stripe.go

package payment

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// queryCase is one gateway answer and what QueryOrder should make of it.
type queryCase struct {
	orderNo, tradeNo string // what QueryOrder is asked about
	paid             bool
	cents            int64
	status           string // NotifyResult.TradeStatus
	err              string // when set, QueryOrder must fail with this
}

func runQueryCases(t *testing.T, p Provider, cases []queryCase) {
	t.Helper()
	for _, tc := range cases {
		res, err := p.QueryOrder(context.Background(), tc.orderNo, tc.tradeNo)
		if tc.err != "" {
			require.ErrorContains(t, err, tc.err, tc.orderNo+tc.tradeNo)
			continue
		}
		require.NoError(t, err, tc.orderNo+tc.tradeNo)
		require.Equal(t, tc.orderNo, res.OrderNo)
		require.Equal(t, tc.paid, res.Paid, tc.orderNo+tc.tradeNo)
		require.Equal(t, tc.paid, res.VerifyAmount, "a paid answer must be amount-checked")
		require.Equal(t, tc.cents, res.PaidAmountCents, tc.orderNo+tc.tradeNo)
		require.Equal(t, tc.status, res.TradeStatus, tc.orderNo+tc.tradeNo)
	}
}

func TestEasyPayQueryOrder(t *testing.T) {
	answers := map[string]string{
		"ORD-PAID":  `{"code":1,"msg":"succ","trade_no":"EP1","out_trade_no":"ORD-PAID","pid":"10088","money":"144.00","status":"1"}`,
		"ORD-WAIT":  `{"code":"1","trade_no":"EP2","out_trade_no":"ORD-WAIT","pid":10088,"money":144,"status":0}`,
		"ORD-NONE":  `{"code":-1,"msg":"订单号不存在"}`,
		"ORD-OTHER": `{"code":1,"out_trade_no":"ORD-X","pid":"10088","money":"1.00","status":"1"}`,
		"ORD-PID":   `{"code":1,"out_trade_no":"ORD-PID","pid":"999","money":"1.00","status":"1"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api.php" || q.Get("act") != "order" || q.Get("pid") != "10088" || q.Get("key") != "ep-secret" {
			_, _ = w.Write([]byte(`{"code":-3,"msg":"KEY校验失败"}`))
			return
		}
		_, _ = w.Write([]byte(answers[q.Get("out_trade_no")]))
	}))
	t.Cleanup(srv.Close)

	// Configured as the submit.php URL, as CreateCheckout allows: the query goes to api.php next to it.
	p := &EasyPayProvider{BaseURL: srv.URL + "/submit.php", PID: "10088", Key: "ep-secret"}
	runQueryCases(t, p, []queryCase{
		{orderNo: "ORD-PAID", paid: true, cents: 14400, status: "status=1"},
		{orderNo: "ORD-WAIT", status: "status=0"},
		{orderNo: "ORD-NONE", status: "NOT_FOUND"},
		{orderNo: "ORD-OTHER", err: "answered for order"},
		{orderNo: "ORD-PID", err: "pid mismatch"},
	})
	runQueryCases(t, &EasyPayProvider{BaseURL: srv.URL, PID: "10088", Key: "wrong"}, []queryCase{
		{orderNo: "ORD-PAID", err: "code -3"},
	})
}

func TestAlipayQueryOrder(t *testing.T) {
	privPEM, pubPEM, _ := generateTestRSAKeypair(t)
	pub, err := ParseRSAPublicKey(pubPEM)
	require.NoError(t, err)
	answers := map[string]string{
		"ORD-ALI-PAID": `{"code":"10000","msg":"Success","trade_no":"2026121322001","out_trade_no":"ORD-ALI-PAID","trade_status":"TRADE_SUCCESS","total_amount":"99.00"}`,
		"ORD-ALI-WAIT": `{"code":"10000","msg":"Success","trade_no":"2026121322002","out_trade_no":"ORD-ALI-WAIT","trade_status":"WAIT_BUYER_PAY","total_amount":"99.00"}`,
		"ORD-ALI-NONE": `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_NOT_EXIST","sub_msg":"交易不存在"}`,
		"ORD-ALI-SIGN": `{"code":"40002","msg":"Invalid Arguments","sub_code":"isv.invalid-signature","sub_msg":"验签出错"}`,
		"ORD-ALI-ELSE": `{"code":"10000","msg":"Success","out_trade_no":"ORD-OTHER","trade_status":"TRADE_SUCCESS","total_amount":"99.00"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.NoError(t, r.ParseForm()) {
			return
		}
		params := map[string]string{}
		for k := range r.PostForm {
			params[k] = r.PostForm.Get(k)
		}
		assert.Equal(t, "alipay.trade.query", params["method"])
		assert.NoError(t, VerifyAlipayRSA2(BuildAlipaySignContent(params, false), params["sign"], pub), "request must be signed")
		var biz struct {
			OutTradeNo string `json:"out_trade_no"`
		}
		assert.NoError(t, json.Unmarshal([]byte(params["biz_content"]), &biz))
		_, _ = fmt.Fprintf(w, `{"alipay_trade_query_response":%s,"sign":"not-checked"}`, answers[biz.OutTradeNo])
	}))
	t.Cleanup(srv.Close)

	runQueryCases(t, &AlipayProvider{AppID: "20260001", PrivateKey: privPEM, GatewayURL: srv.URL}, []queryCase{
		{orderNo: "ORD-ALI-PAID", paid: true, cents: 9900, status: "TRADE_SUCCESS"},
		{orderNo: "ORD-ALI-WAIT", status: "WAIT_BUYER_PAY"},
		{orderNo: "ORD-ALI-NONE", status: "TRADE_NOT_EXIST"},
		{orderNo: "ORD-ALI-SIGN", err: "isv.invalid-signature"},
		{orderNo: "ORD-ALI-ELSE", err: "answered for order"},
	})
}

func TestWechatQueryOrder(t *testing.T) {
	privPEM, pubPEM, _ := generateTestRSAKeypair(t)
	pub, err := ParseRSAPublicKey(pubPEM)
	require.NoError(t, err)
	answers := map[string]struct {
		status int
		body   string
	}{
		"ORD-WX-PAID": {http.StatusOK, `{"appid":"wx123456","mchid":"1600000001","out_trade_no":"ORD-WX-PAID","transaction_id":"4200001","trade_state":"SUCCESS","amount":{"total":7200,"currency":"CNY"}}`},
		"ORD-WX-WAIT": {http.StatusOK, `{"appid":"wx123456","mchid":"1600000001","out_trade_no":"ORD-WX-WAIT","trade_state":"NOTPAY","amount":{"total":7200,"currency":"CNY"}}`},
		"ORD-WX-NONE": {http.StatusNotFound, `{"code":"ORDER_NOT_EXIST","message":"订单不存在"}`},
		"ORD-WX-MCH":  {http.StatusOK, `{"appid":"wx123456","mchid":"9999","out_trade_no":"ORD-WX-MCH","trade_state":"SUCCESS","amount":{"total":7200}}`},
		"ORD-WX-SIGN": {http.StatusUnauthorized, `{"code":"SIGN_ERROR","message":"签名错误"}`},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The merchant signature covers the path with its query string and an empty body.
		auth := r.Header.Get("Authorization")
		field := func(name string) string {
			if m := regexp.MustCompile(name + `="([^"]*)"`).FindStringSubmatch(auth); m != nil {
				return m[1]
			}
			return ""
		}
		sig, _ := base64.StdEncoding.DecodeString(field("signature"))
		h := sha256.Sum256(fmt.Appendf(nil, "GET\n%s\n%s\n%s\n\n", r.URL.RequestURI(), field("timestamp"), field("nonce_str")))
		assert.NoError(t, rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig), "request must be signed")
		assert.Equal(t, "1600000001", r.URL.Query().Get("mchid"))
		a := answers[strings.TrimPrefix(r.URL.Path, "/v3/pay/transactions/out-trade-no/")]
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
	t.Cleanup(srv.Close)

	runQueryCases(t, &WechatPayProvider{AppID: "wx123456", MchID: "1600000001", SerialNo: "S1", PrivateKey: privPEM, APIBaseURL: srv.URL}, []queryCase{
		{orderNo: "ORD-WX-PAID", paid: true, cents: 7200, status: "SUCCESS"},
		{orderNo: "ORD-WX-WAIT", status: "NOTPAY"},
		{orderNo: "ORD-WX-NONE", status: "ORDER_NOT_EXIST"},
		{orderNo: "ORD-WX-MCH", err: "mchid mismatch"},
		{orderNo: "ORD-WX-SIGN", err: "SIGN_ERROR"},
	})
}

func TestStripeQueryOrder(t *testing.T) {
	sessions := map[string]string{
		"cs_paid":  `{"id":"cs_paid","client_reference_id":"ORD-ST-1","payment_status":"paid","status":"complete","amount_total":1000,"currency":"usd","metadata":{"order_no":"ORD-ST-1"}}`,
		"cs_open":  `{"id":"cs_open","payment_status":"unpaid","status":"expired","amount_total":1000,"currency":"usd","metadata":{"order_no":"ORD-ST-1"}}`,
		"cs_other": `{"id":"cs_other","payment_status":"paid","amount_total":1000,"currency":"usd","metadata":{"order_no":"ORD-ST-9"}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer sk_test_1", r.Header.Get("Authorization"))
		id := strings.TrimPrefix(r.URL.Path, "/v1/checkout/sessions/")
		body, ok := sessions[id]
		switch {
		case id == "cs_unknown":
			w.WriteHeader(http.StatusNotFound)
			body = `{"error":{"code":"resource_missing","message":"No such checkout.session: 'cs_unknown'"}}`
		case !ok:
			w.WriteHeader(http.StatusNotFound)
			body = `{"error":{"message":"No such checkout.session"}}`
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	runQueryCases(t, &StripeProvider{SecretKey: "sk_test_1", APIBaseURL: srv.URL}, []queryCase{
		{orderNo: "ORD-ST-1", tradeNo: "cs_paid", paid: true, cents: 1000, status: "paid"},
		{orderNo: "ORD-ST-1", tradeNo: "cs_open", status: "unpaid"},
		{orderNo: "ORD-ST-1", tradeNo: "cs_other", err: "belongs to order"},
		{orderNo: "ORD-ST-1", tradeNo: "cs_gone", err: "No such checkout.session"},
		{orderNo: "ORD-ST-1", tradeNo: "cs_unknown", status: "NOT_FOUND"}, // never made under this account
		{orderNo: "ORD-ST-1", err: "no checkout session id"},
	})
}

func TestQueryStaysOnTLSAndHidesTheKey(t *testing.T) {
	ctx := context.Background()
	// Answers are trusted on TLS alone: plain http to a real host is refused before anything is sent.
	_, err := (&EasyPayProvider{BaseURL: "http://pay.example.com", PID: "1", Key: "ep-secret"}).QueryOrder(ctx, "ORD-1", "")
	require.ErrorContains(t, err, "needs an https gateway URL")
	require.NotContains(t, err.Error(), "ep-secret")

	// A network failure must not quote the URL, which carries EasyPay's key.
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	_, err = (&EasyPayProvider{BaseURL: dead.URL, PID: "1", Key: "ep-secret"}).QueryOrder(ctx, "ORD-1", "")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "ep-secret")

	// Redirects are not followed, not even to a plain http host.
	redirect := httptest.NewServer(http.RedirectHandler("http://pay.example.com/api.php", http.StatusFound))
	t.Cleanup(redirect.Close)
	_, err = (&EasyPayProvider{BaseURL: redirect.URL, PID: "1", Key: "ep-secret"}).QueryOrder(ctx, "ORD-1", "")
	require.ErrorContains(t, err, "HTTP 302")

	_, err = (&SandboxProvider{}).QueryOrder(ctx, "ORD-1", "")
	require.ErrorIs(t, err, ErrQueryNotSupported)
}
