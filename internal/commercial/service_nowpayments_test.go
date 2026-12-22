// 职责: 端到端测试 NOWPayments 配置校验、密钥加密脱敏、凭证连通性测试、订单创建、IPN 回调核销、幂等重放、失败与取消订单流程。
// 关联文件:
//   internal/commercial/payment/nowpayments.go
//   internal/commercial/service_orders.go
//   internal/commercial/service_payment_config.go
//   internal/commercial/store_order_polls.go

package commercial

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/commercial/payment"
)

func TestNowPaymentsSettingsValidationAndSecretEncryption(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	cfg := DefaultConfig()
	cfg.SecretKey = strings.Repeat("ab", 32)
	svc := NewService(cfg, store, nil, nil, nil, nil, nil, "")

	base, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	valid := *base
	valid.Payment.NowPaymentsEnabled = true
	valid.Payment.NowPaymentsAPIKey = "np_api_secret_value"
	valid.Payment.NowPaymentsIPNSecret = "np_ipn_secret_value"
	valid.Payment.NowPaymentsBaseURL = " https://api-sandbox.nowpayments.io "

	code, body := putSettings(t, svc, valid)
	require.Equal(t, http.StatusOK, code, body)

	saved, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, "https://api-sandbox.nowpayments.io", saved.Payment.NowPaymentsBaseURL)
	require.Equal(t, "np_api_secret_value", saved.Payment.NowPaymentsAPIKey)
	require.Equal(t, "np_ipn_secret_value", saved.Payment.NowPaymentsIPNSecret)

	// Secrets must be masked in Admin GET and encrypted in raw DB row.
	masked, err := svc.GetMaskedSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, secretMaskPlaceholder, masked.Payment.NowPaymentsAPIKey)
	require.Equal(t, secretMaskPlaceholder, masked.Payment.NowPaymentsIPNSecret)

	rawStored, err := store.LoadRuntimeSettings(ctx)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(rawStored.Payment.NowPaymentsAPIKey, secretBoxPrefix))
	require.True(t, strings.HasPrefix(rawStored.Payment.NowPaymentsIPNSecret, secretBoxPrefix))

	// Invalid settings are refused with exact field paths.
	for _, tc := range []struct {
		field string
		edit  func(p *PaymentProviderSettings)
	}{
		{"payment.nowpayments_api_key", func(p *PaymentProviderSettings) { p.NowPaymentsAPIKey = "" }},
		{"payment.nowpayments_ipn_secret", func(p *PaymentProviderSettings) { p.NowPaymentsIPNSecret = "" }},
		{"payment.nowpayments_base_url", func(p *PaymentProviderSettings) { p.NowPaymentsBaseURL = "http://api.nowpayments.io" }},
		{"payment.nowpayments_base_url", func(p *PaymentProviderSettings) { p.NowPaymentsBaseURL = "ftp://api.nowpayments.io" }},
	} {
		in := valid
		tc.edit(&in.Payment)
		code, body := putSettings(t, svc, in)
		require.Equal(t, http.StatusBadRequest, code, tc.field)
		require.Equal(t, tc.field, body["field"])
	}
}

func TestNowPaymentsCheckoutWebhookAndChannelTest(t *testing.T) {
	ctx := t.Context()
	gin.SetMode(gin.TestMode)
	const (
		apiKey    = "np_test_key_123"
		ipnSecret = "np_test_ipn_456"
	)

	var invoiceCount int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != apiKey {
			http.Error(w, `{"code":"INVALID_API_KEY","message":"Invalid api key"}`, http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/v1/merchant/coins":
			_, _ = io.WriteString(w, `{"selectedCurrencies":["usdttrc20","usdc"]}`)
		case "/v1/invoice":
			invoiceCount++
			_, _ = io.WriteString(w, `{"id":990011,"invoice_url":"https://nowpayments.io/payment/?iid=990011"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "https://api.example.com")
	base, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *base
	in.Payment.NowPaymentsEnabled = true
	in.Payment.NowPaymentsAPIKey = apiKey
	in.Payment.NowPaymentsIPNSecret = ipnSecret
	in.Payment.NowPaymentsBaseURL = api.URL
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)

	// Enabled channel list includes NOWPayments with USD currency.
	channels, err := svc.ListEnabledPaymentChannels(ctx)
	require.NoError(t, err)
	require.Len(t, channels, 1)
	require.Equal(t, "nowpayments", channels[0].Provider)
	require.Equal(t, "crypto", channels[0].PayChannel)
	require.Equal(t, "USD", channels[0].Currency)

	// Admin channel test succeeds via /v1/merchant/coins.
	adminRouter := ownerRouter(svc)
	code, body := paymentsCall(t, adminRouter, http.MethodPost, "/admin/commercial/manage/payment-channels/nowpayments/test", "")
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, true, body["ok"])
	require.Equal(t, "OK (2 coins)", body["trade_status"])

	// Create top-up order ($10.00).
	ord, err := svc.CreateOrder(ctx, 701, CreateOrderInput{
		OrderType: OrderTypeTopup,
		AmountUSD: 10,
		Provider:  "nowpayments",
	}, "https://api.example.com", "127.0.0.1")
	require.NoError(t, err)
	require.Equal(t, 1, invoiceCount)
	require.Equal(t, "USD", ord.Currency)
	require.Equal(t, "crypto", ord.PayChannel)
	require.Equal(t, "990011", ord.ProviderTradeNo)
	require.Equal(t, "https://nowpayments.io/payment/?iid=990011", ord.PayURL)
	require.Equal(t, "redirect", ord.paymentInstruction().Type)

	// NOWPayments orders are excluded from DueOrderPolls (no noisy ErrQueryNotSupported warns).
	due, err := store.DueOrderPolls(ctx, time.Now().UTC().Add(2*time.Minute), 10)
	require.NoError(t, err)
	require.Empty(t, due)

	publicRouter := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(publicRouter.Group(""))
	postIPN := func(payload map[string]any, sigOverride string) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		sig := sigOverride
		if sig == "" {
			sig, err = payment.ComputeNowPaymentsSignature(raw, ipnSecret)
			require.NoError(t, err)
		}
		req := httptest.NewRequest(http.MethodPost, "/commercial/payments/webhook/nowpayments", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Nowpayments-Sig", sig)
		rec := httptest.NewRecorder()
		publicRouter.ServeHTTP(rec, req)
		return rec
	}

	// Bad signature is rejected and filed under the claimed order number.
	rec := postIPN(map[string]any{"order_id": ord.OrderNo, "payment_id": 1001, "payment_status": "finished", "price_amount": 10, "price_currency": "usd"}, "deadbeef")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.EqualValues(t, 0, walletBalance(t, store, 701))

	// Intermediate and partial statuses return 200 ok without crediting.
	for _, st := range []string{"waiting", "confirming", "partially_paid"} {
		rec = postIPN(map[string]any{
			"order_id": ord.OrderNo, "payment_id": 1001, "payment_status": st,
			"price_amount": 10, "price_currency": "usd", "actually_paid": 5,
		}, "")
		require.Equal(t, http.StatusOK, rec.Code, st)
		require.Equal(t, "ok", rec.Body.String())
		require.EqualValues(t, 0, walletBalance(t, store, 701), st)
	}

	// Mismatched USD amount or currency is rejected even on finished status.
	rec = postIPN(map[string]any{
		"order_id": ord.OrderNo, "payment_id": 1002, "payment_status": "finished",
		"price_amount": 9.99, "price_currency": "usd", "actually_paid": 9.99,
	}, "")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.EqualValues(t, 0, walletBalance(t, store, 701))

	rec = postIPN(map[string]any{
		"order_id": ord.OrderNo, "payment_id": 1003, "payment_status": "finished",
		"price_amount": 10, "price_currency": "eur", "actually_paid": 10,
	}, "")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.EqualValues(t, 0, walletBalance(t, store, 701))

	// Disable the channel after checkout: late finished IPN must still settle!
	in.Payment.NowPaymentsEnabled = false
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)

	finishedPayload := map[string]any{
		"order_id": ord.OrderNo, "payment_id": 1004, "invoice_id": 990011, "payment_status": "finished",
		"price_amount": 10.0, "price_currency": "usd", "pay_amount": 10.01, "actually_paid": 10.01, "pay_currency": "usdttrc20",
	}
	rec = postIPN(finishedPayload, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "ok", rec.Body.String())
	require.EqualValues(t, 10_000_000, walletBalance(t, store, 701))

	settled, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, settled.Status)
	require.Equal(t, "1004", settled.ProviderTradeNo)

	// Duplicate finished IPN is idempotent.
	rec = postIPN(finishedPayload, "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.EqualValues(t, 10_000_000, walletBalance(t, store, 701))

	// Failed IPN marks a pending order failed.
	in.Payment.NowPaymentsEnabled = true
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)
	ordFail, err := svc.CreateOrder(ctx, 702, CreateOrderInput{OrderType: OrderTypeTopup, AmountUSD: 5, Provider: "nowpayments"}, "https://api.example.com", "127.0.0.1")
	require.NoError(t, err)
	rec = postIPN(map[string]any{"order_id": ordFail.OrderNo, "payment_id": 2001, "payment_status": "failed", "price_amount": 5, "price_currency": "usd"}, "")
	require.Equal(t, http.StatusOK, rec.Code)
	failedOrd, err := store.GetOrderByNo(ctx, ordFail.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusFailed, failedOrd.Status)

	// Cancelling an unpaid NOWPayments order succeeds cleanly (ErrCloseNotSupported handled).
	ordCancel, err := svc.CreateOrder(ctx, 702, CreateOrderInput{OrderType: OrderTypeTopup, AmountUSD: 5, Provider: "nowpayments"}, "https://api.example.com", "127.0.0.1")
	require.NoError(t, err)
	cancelled, result, err := svc.CancelOrder(ctx, 702, false, ordCancel.OrderNo)
	require.NoError(t, err)
	require.Equal(t, paymentResultCancelled, result)
	require.Equal(t, OrderStatusCancelled, cancelled.Status)
}
