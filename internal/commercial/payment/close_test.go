// 职责: 测试各渠道关单：支付宝 alipay.trade.close、微信 …/close、Stripe 让 Checkout Session 过期；渠道拒绝时查单分清已付和早已关闭，易支付不支持关单。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/payment/alipay.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/stripe.go
//   internal/commercial/payment/easypay.go

package payment

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closeCase is one order to close and what CloseOrder should make of the gateway's answers.
type closeCase struct {
	orderNo, tradeNo string
	paidCents        int64  // > 0: CloseOrder must hand back the paid answer
	err              string // when set, CloseOrder must fail with this
}

func runCloseCases(t *testing.T, p Provider, cases []closeCase) {
	t.Helper()
	for _, tc := range cases {
		res, err := p.CloseOrder(context.Background(), tc.orderNo, tc.tradeNo)
		switch {
		case tc.err != "":
			require.ErrorContains(t, err, tc.err, tc.orderNo+tc.tradeNo)
		case tc.paidCents > 0:
			require.NoError(t, err, tc.orderNo+tc.tradeNo)
			require.NotNil(t, res, tc.orderNo+tc.tradeNo)
			require.True(t, res.Paid)
			require.True(t, res.VerifyAmount, "a paid answer must be amount-checked")
			require.Equal(t, tc.orderNo, res.OrderNo)
			require.Equal(t, tc.paidCents, res.PaidAmountCents)
		default:
			require.NoError(t, err, tc.orderNo+tc.tradeNo)
			require.Nil(t, res, "%s%s is closed", tc.orderNo, tc.tradeNo)
		}
	}
}

func TestAlipayCloseOrder(t *testing.T) {
	privPEM, pubPEM, _ := generateTestRSAKeypair(t)
	pub, err := ParseRSAPublicKey(pubPEM)
	require.NoError(t, err)
	closeAnswers := map[string]string{
		"ORD-OPEN":   `{"code":"10000","msg":"Success","out_trade_no":"ORD-OPEN"}`,
		"ORD-NEW":    `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_NOT_EXIST","sub_msg":"交易不存在"}`,
		"ORD-PAID":   `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_STATUS_ERROR","sub_msg":"交易状态不合法"}`,
		"ORD-CLOSED": `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_STATUS_ERROR","sub_msg":"交易状态不合法"}`,
		"ORD-BUSY":   `{"code":"20000","msg":"Service Currently Unavailable","sub_code":"ACQ.SYSTEM_ERROR","sub_msg":"系统繁忙"}`,
	}
	queryAnswers := map[string]string{
		"ORD-PAID":   `{"code":"10000","trade_no":"2026121322009","out_trade_no":"ORD-PAID","trade_status":"TRADE_SUCCESS","total_amount":"99.00"}`,
		"ORD-CLOSED": `{"code":"10000","out_trade_no":"ORD-CLOSED","trade_status":"TRADE_CLOSED","total_amount":"99.00"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.NoError(t, r.ParseForm()) {
			return
		}
		params := map[string]string{}
		for k := range r.PostForm {
			params[k] = r.PostForm.Get(k)
		}
		assert.NoError(t, VerifyAlipayRSA2(BuildAlipaySignContent(params, false), params["sign"], pub), "request must be signed")
		var biz struct {
			OutTradeNo string `json:"out_trade_no"`
		}
		assert.NoError(t, json.Unmarshal([]byte(params["biz_content"]), &biz))
		switch params["method"] {
		case "alipay.trade.close":
			_, _ = fmt.Fprintf(w, `{"alipay_trade_close_response":%s,"sign":"not-checked"}`, closeAnswers[biz.OutTradeNo])
		case "alipay.trade.query":
			_, _ = fmt.Fprintf(w, `{"alipay_trade_query_response":%s,"sign":"not-checked"}`, queryAnswers[biz.OutTradeNo])
		default:
			t.Errorf("unexpected method %q", params["method"])
		}
	}))
	t.Cleanup(srv.Close)

	runCloseCases(t, &AlipayProvider{AppID: "20260001", PrivateKey: privPEM, GatewayURL: srv.URL}, []closeCase{
		{orderNo: "ORD-OPEN"},
		{orderNo: "ORD-NEW"}, // the buyer never opened the page: nothing to close
		{orderNo: "ORD-PAID", paidCents: 9900},
		{orderNo: "ORD-CLOSED"},
		{orderNo: "ORD-BUSY", err: "ACQ.SYSTEM_ERROR"},
	})
}

func TestWechatCloseOrder(t *testing.T) {
	privPEM, pubPEM, _ := generateTestRSAKeypair(t)
	pub, err := ParseRSAPublicKey(pubPEM)
	require.NoError(t, err)
	type answer struct {
		status int
		body   string
	}
	closeAnswers := map[string]answer{
		"ORD-WX-OPEN":   {http.StatusNoContent, ""},
		"ORD-WX-PAID":   {http.StatusBadRequest, `{"code":"ORDERPAID","message":"订单已支付"}`},
		"ORD-WX-CLOSED": {http.StatusBadRequest, `{"code":"ORDER_CLOSED","message":"订单已关闭"}`},
		"ORD-WX-BUSY":   {http.StatusInternalServerError, `{"code":"SYSTEM_ERROR","message":"系统错误"}`},
	}
	queryAnswers := map[string]answer{
		"ORD-WX-PAID":   {http.StatusOK, `{"appid":"wx123456","mchid":"1600000001","out_trade_no":"ORD-WX-PAID","transaction_id":"4200002","trade_state":"SUCCESS","amount":{"total":7200,"currency":"CNY"}}`},
		"ORD-WX-CLOSED": {http.StatusOK, `{"appid":"wx123456","mchid":"1600000001","out_trade_no":"ORD-WX-CLOSED","trade_state":"CLOSED","amount":{"total":7200}}`},
		"ORD-WX-BUSY":   {http.StatusOK, `{"appid":"wx123456","mchid":"1600000001","out_trade_no":"ORD-WX-BUSY","trade_state":"NOTPAY","amount":{"total":7200}}`},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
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

		path := strings.TrimPrefix(r.URL.Path, "/v3/pay/transactions/out-trade-no/")
		a := queryAnswers[path]
		if orderNo, ok := strings.CutSuffix(path, "/close"); ok {
			assert.Equal(t, http.MethodPost, r.Method)
			assert.JSONEq(t, `{"mchid":"1600000001"}`, string(body))
			a = closeAnswers[orderNo]
		}
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
	t.Cleanup(srv.Close)

	runCloseCases(t, &WechatPayProvider{AppID: "wx123456", MchID: "1600000001", SerialNo: "S1", PrivateKey: privPEM, APIBaseURL: srv.URL}, []closeCase{
		{orderNo: "ORD-WX-OPEN"},
		{orderNo: "ORD-WX-PAID", paidCents: 7200},
		{orderNo: "ORD-WX-CLOSED"},
		{orderNo: "ORD-WX-BUSY", err: "SYSTEM_ERROR"},
	})
}

func TestStripeCloseOrder(t *testing.T) {
	sessions := map[string]string{
		"cs_paid":    `{"id":"cs_paid","status":"complete","payment_status":"paid","amount_total":1000,"currency":"usd","metadata":{"order_no":"ORD-ST-1"}}`,
		"cs_expired": `{"id":"cs_expired","status":"expired","payment_status":"unpaid","metadata":{"order_no":"ORD-ST-1"}}`,
		"cs_async":   `{"id":"cs_async","status":"complete","payment_status":"unpaid","metadata":{"order_no":"ORD-ST-1"}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer sk_test_1", r.Header.Get("Authorization"))
		id := strings.TrimPrefix(r.URL.Path, "/v1/checkout/sessions/")
		if id, ok := strings.CutSuffix(id, "/expire"); ok {
			assert.Equal(t, http.MethodPost, r.Method)
			switch id {
			case "cs_open":
				_, _ = w.Write([]byte(`{"id":"cs_open","status":"expired","payment_status":"unpaid"}`))
				return
			case "cs_unknown":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"resource_missing","message":"No such checkout.session"}}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Only Checkout Sessions with a status in [\"open\"] can be expired."}}`))
			return
		}
		_, _ = w.Write([]byte(sessions[id]))
	}))
	t.Cleanup(srv.Close)

	runCloseCases(t, &StripeProvider{SecretKey: "sk_test_1", APIBaseURL: srv.URL}, []closeCase{
		{orderNo: "ORD-ST-1", tradeNo: "cs_open"},
		{orderNo: "ORD-ST-1", tradeNo: "cs_paid", paidCents: 1000},
		{orderNo: "ORD-ST-1", tradeNo: "cs_expired"},
		{orderNo: "ORD-ST-1", tradeNo: "cs_unknown"}, // this account has no such session to pay
		// Complete but unpaid: an asynchronous payment method may still pay it, so it cannot be closed.
		{orderNo: "ORD-ST-1", tradeNo: "cs_async", err: "can be expired"},
		// Checkout never made a session, so nothing can be paid.
		{orderNo: "ORD-ST-1"},
	})
}

func TestCloseOrderWithoutGatewaySupport(t *testing.T) {
	ctx := context.Background()
	_, err := (&EasyPayProvider{BaseURL: "https://pay.example.com", PID: "1", Key: "k"}).CloseOrder(ctx, "ORD-1", "")
	require.ErrorIs(t, err, ErrCloseNotSupported)
	res, err := (&SandboxProvider{}).CloseOrder(ctx, "ORD-1", "")
	require.NoError(t, err)
	require.Nil(t, res)
}
