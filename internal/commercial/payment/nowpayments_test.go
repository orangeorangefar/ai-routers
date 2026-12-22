// 职责: 测试 NOWPayments 发票下单、规范 JSON 排序 HMAC-SHA512 IPN 验签、各支付状态处理、凭证测试与不支持接口的哨兵错误。
// 关联文件:
//   internal/commercial/payment/nowpayments.go
//   internal/commercial/payment/provider.go

package payment

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNowPaymentsCreateCheckout(t *testing.T) {
	var gotKey string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v1/invoice", r.URL.Path)
		gotKey = r.Header.Get("X-Api-Key")
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		require.NoError(t, dec.Decode(&gotBody))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":4522625843,"invoice_url":"https://nowpayments.io/payment/?iid=4522625843"}`)
	}))
	defer srv.Close()

	p := &NowPaymentsProvider{APIKey: "np_live_key", APIBaseURL: srv.URL}
	res, err := p.CreateCheckout(t.Context(), CheckoutRequest{
		OrderNo:        "ORD-NP-1",
		Subject:        "AI Routers API Credits ($19.99)",
		AmountUSDCents: 1999,
		Currency:       "USD",
		NotifyURL:      "https://api.example.com/commercial/payments/webhook/nowpayments",
		ReturnURL:      "https://api.example.com/billing?order=ORD-NP-1",
	})
	require.NoError(t, err)
	require.Equal(t, "np_live_key", gotKey)
	require.Equal(t, json.Number("19.99"), gotBody["price_amount"])
	require.Equal(t, "usd", gotBody["price_currency"])
	require.Equal(t, "ORD-NP-1", gotBody["order_id"])
	require.Equal(t, "https://api.example.com/commercial/payments/webhook/nowpayments", gotBody["ipn_callback_url"])
	require.Equal(t, "https://api.example.com/billing?order=ORD-NP-1", gotBody["success_url"])
	require.Equal(t, "https://api.example.com/billing?order=ORD-NP-1&cancelled=1", gotBody["cancel_url"])
	require.Equal(t, "4522625843", res.ProviderTradeNo)
	require.Equal(t, "https://nowpayments.io/payment/?iid=4522625843", res.PayURL)

	// String id response also works.
	srvStr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"inv_abc_99","invoice_url":"https://nowpayments.io/payment/?iid=inv_abc_99"}`)
	}))
	defer srvStr.Close()
	p.APIBaseURL = srvStr.URL
	res, err = p.CreateCheckout(t.Context(), CheckoutRequest{OrderNo: "ORD-NP-2", AmountUSDCents: 50})
	require.NoError(t, err)
	require.Equal(t, "inv_abc_99", res.ProviderTradeNo)

	// Non-HTTPS remote URL is rejected before hitting the network.
	p.APIBaseURL = "http://api.nowpayments.io"
	_, err = p.CreateCheckout(t.Context(), CheckoutRequest{OrderNo: "ORD-NP-3", AmountUSDCents: 100})
	require.Error(t, err)
	require.Contains(t, err.Error(), "https")
}

func TestNowPaymentsSignatureCanonicalization(t *testing.T) {
	const secret = "np_ipn_secret_123"
	// Unsorted keys, nested object, HTML-sensitive chars (&, <, >), and decimal numbers.
	raw1 := []byte(`{"z_note":"A & B <tag>","payment_id":5745459419,"fee":{"withdrawalFee":0,"currency":"usdttrc20","depositFee":0.1},"order_id":"ORD-1","price_amount":10.5}`)
	raw2 := []byte(`{"fee":{"currency":"usdttrc20","depositFee":0.1,"withdrawalFee":0},"order_id":"ORD-1","payment_id":5745459419,"price_amount":10.5,"z_note":"A & B <tag>"}`)

	sig1, err := ComputeNowPaymentsSignature(raw1, secret)
	require.NoError(t, err)
	sig2, err := ComputeNowPaymentsSignature(raw2, secret)
	require.NoError(t, err)
	require.Equal(t, sig1, sig2, "key order must not affect canonical HMAC-SHA512")

	require.NoError(t, VerifyNowPaymentsSignature(sig1, raw1, secret))
	require.NoError(t, VerifyNowPaymentsSignature(strings.ToUpper(sig1), raw1, secret))
	require.Error(t, VerifyNowPaymentsSignature(sig1, raw1, "wrong_secret"))
	require.Error(t, VerifyNowPaymentsSignature("deadbeef", raw1, secret))
	require.Error(t, VerifyNowPaymentsSignature("", raw1, secret))
	require.Error(t, VerifyNowPaymentsSignature(sig1, append(raw1, []byte("{}")...), secret))
	require.Error(t, VerifyNowPaymentsSignature(sig1, []byte(`[1,2,3]`), secret))
}

func TestNowPaymentsVerifyNotify(t *testing.T) {
	const secret = "np_ipn_secret_456"
	p := &NowPaymentsProvider{IPNSecret: secret}

	signedReq := func(body string) (*http.Request, []byte) {
		raw := []byte(body)
		sig, err := ComputeNowPaymentsSignature(raw, secret)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/commercial/payments/webhook/nowpayments", strings.NewReader(body))
		req.Header.Set("X-Nowpayments-Sig", sig)
		return req, raw
	}

	// Finished payment credits with exact USD cents.
	req, raw := signedReq(`{"payment_id":5745459419,"invoice_id":4522625843,"order_id":"ORD-NP-FIN","payment_status":"finished","price_amount":10.5000,"price_currency":"usd","pay_amount":10.52,"actually_paid":10.52,"pay_currency":"usdttrc20"}`)
	res, err := p.VerifyNotify(req, raw)
	require.NoError(t, err)
	require.True(t, res.Paid)
	require.True(t, res.VerifyAmount)
	require.EqualValues(t, 1050, res.PaidAmountCents)
	require.Equal(t, "USD", res.Currency)
	require.Equal(t, "ORD-NP-FIN", res.OrderNo)
	require.Equal(t, "5745459419", res.ProviderTradeNo)
	require.Equal(t, "np:5745459419:finished", res.EventID)
	require.Equal(t, "payment.finished", res.EventType)
	require.Equal(t, "ok", res.AckBody)

	// Non-final and partial statuses must NEVER credit.
	for _, st := range []string{"waiting", "confirming", "confirmed", "sending", "partially_paid", "expired", "refunded"} {
		req, raw = signedReq(`{"payment_id":"5745459420","order_id":"ORD-NP-WAIT","payment_status":"` + st + `","price_amount":10,"price_currency":"usd","actually_paid":5}`)
		res, err = p.VerifyNotify(req, raw)
		require.NoError(t, err, st)
		require.False(t, res.Paid, st)
		require.Empty(t, res.Kind, st)
		require.Equal(t, st, res.TradeStatus)
		require.Equal(t, "np:5745459420:"+st, res.EventID)
	}

	// Failed payment maps to NotifyPaymentFailed.
	req, raw = signedReq(`{"payment_id":5745459421,"order_id":"ORD-NP-FAIL","payment_status":"failed","price_amount":10,"price_currency":"usd"}`)
	res, err = p.VerifyNotify(req, raw)
	require.NoError(t, err)
	require.False(t, res.Paid)
	require.Equal(t, NotifyPaymentFailed, res.Kind)

	// Malformed finished amounts or zero actually_paid are rejected.
	for _, bad := range []string{
		`{"payment_id":1,"order_id":"ORD-BAD","payment_status":"finished","price_amount":10.005,"price_currency":"usd","actually_paid":10}`,
		`{"payment_id":1,"order_id":"ORD-BAD","payment_status":"finished","price_amount":0,"price_currency":"usd","actually_paid":10}`,
		`{"payment_id":1,"order_id":"ORD-BAD","payment_status":"finished","price_amount":10,"price_currency":"usd","actually_paid":0}`,
		`{"payment_id":1,"order_id":"","payment_status":"finished","price_amount":10,"price_currency":"usd","actually_paid":10}`,
	} {
		req, raw = signedReq(bad)
		_, err = p.VerifyNotify(req, raw)
		require.Error(t, err, bad)
	}
}

func TestNowPaymentsTestCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/v1/merchant/coins", r.URL.Path)
		if r.Header.Get("X-Api-Key") != "good_key" {
			http.Error(w, `{"status":false,"statusCode":403,"code":"INVALID_API_KEY","message":"Invalid api key"}`, http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `{"selectedCurrencies":["usdttrc20","usdcsol","btc"]}`)
	}))
	defer srv.Close()

	p := &NowPaymentsProvider{APIKey: "good_key", APIBaseURL: srv.URL}
	status, err := p.TestCredentials(t.Context())
	require.NoError(t, err)
	require.Equal(t, "OK (3 coins)", status)

	p.APIKey = "bad_key"
	_, err = p.TestCredentials(t.Context())
	require.Error(t, err)
	require.Contains(t, err.Error(), "403")
}

func TestNowPaymentsUnsupportedOperations(t *testing.T) {
	p := &NowPaymentsProvider{APIKey: "k", IPNSecret: "s"}
	_, err := p.QueryOrder(t.Context(), "ORD-1", "123")
	require.ErrorIs(t, err, ErrQueryNotSupported)
	_, err = p.CloseOrder(t.Context(), "ORD-1", "123")
	require.ErrorIs(t, err, ErrCloseNotSupported)
	_, err = p.Refund(t.Context(), RefundRequest{RefundNo: "RF-1"})
	require.ErrorIs(t, err, ErrRefundNotSupported)
	_, err = p.QueryRefund(t.Context(), RefundRequest{RefundNo: "RF-1"})
	require.ErrorIs(t, err, ErrQueryNotSupported)
}
