// 职责: 测试支付事件日志：回调的验签失败、金额不符、核销、重复与未付都写事件并按需告警，伪造回调写入有上限，沙箱付款也记一条（充值按整分入账），管理端可按订单号查询。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/store_payment_events.go
//   internal/commercial/handlers_orders.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/commercial/payment"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

const testEasyPayKey = "secret_ep_key"

// easyPayCallback builds an EasyPay GET notification for orderNo signed with key.
func easyPayCallback(key, orderNo, money, status string) *http.Request {
	params := map[string]string{
		"pid": "10088", "trade_no": "EP-" + orderNo, "out_trade_no": orderNo, "money": money, "trade_status": status,
	}
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	q.Set("sign", payment.SignEasyPay(params, key))
	q.Set("sign_type", "MD5")
	return httptest.NewRequest(http.MethodGet, "/commercial/payments/webhook/easypay?"+q.Encode(), nil)
}

// newEasyPayService returns a service with EasyPay configured and enabled, alerts going to alertURL.
func newEasyPayService(t *testing.T, store *Store, alertURL string) *Service {
	t.Helper()
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	rs, err := svc.GetSettings(context.Background())
	require.NoError(t, err)
	in := *rs
	in.AlertWebhookURL = alertURL
	in.Payment.EasyPayEnabled = true
	in.Payment.EasyPayAlipay = true
	in.Payment.EasyPayWechat = true
	in.Payment.EasyPayBaseURL = "https://pay.example.com"
	in.Payment.EasyPayPID = "10088"
	in.Payment.EasyPayKey = testEasyPayKey
	_, err = svc.UpdateSettings(context.Background(), in)
	require.NoError(t, err)
	return svc
}

func createTestOrder(t *testing.T, store *Store, o Order) *Order {
	t.Helper()
	_, err := store.EnsureWallet(context.Background(), o.UserID, 0, nil)
	require.NoError(t, err)
	if o.OrderType == "" {
		o.OrderType = OrderTypeTopup
	}
	if o.Status == "" {
		o.Status = OrderStatusPending
	}
	ord, err := store.CreateOrder(context.Background(), o)
	require.NoError(t, err)
	return ord
}

func ownerRouter(svc *Service) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	admin := router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 1, IsOwner: true}))
		c.Next()
	})
	NewHandlers(svc).RegisterAdminRoutes(admin)
	return router
}

func listPaymentEvents(t *testing.T, router *gin.Engine, orderNo string) []PaymentEvent {
	t.Helper()
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/commercial/manage/payment-events?order_no="+url.QueryEscape(orderNo), nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp struct {
		Items []PaymentEvent `json:"items"`
		Total int64          `json:"total"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.EqualValues(t, len(resp.Items), resp.Total)
	return resp.Items
}

func eventDetail(t *testing.T, e PaymentEvent) map[string]any {
	t.Helper()
	var d map[string]any
	require.NoError(t, json.Unmarshal(e.Detail, &d))
	return d
}

func TestPaymentEvents_RecordEveryCallbackOutcome(t *testing.T) {
	ctx := context.Background()
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc := newEasyPayService(t, store, srv.URL)
	ord := createTestOrder(t, store, Order{
		OrderNo: "ORD-EVT-1", UserID: 31, Provider: "easypay", PayChannel: "alipay",
		AmountMicro: 20_000_000, PayAmountCNYCent: 14400, Currency: "CNY",
	})

	// 1. Forged signature: rejected before anything else, filed under the claimed order number.
	_, err := svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback("wrong-key", ord.OrderNo, "144.00", "TRADE_SUCCESS"), nil)
	require.ErrorContains(t, err, "invalid easypay signature")
	var alert alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &alert))
	require.Equal(t, "payment_callback_rejected", alert.Kind)
	require.Equal(t, "easypay", alert.Key)

	// 2. Validly signed but underpaid.
	_, err = svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback(testEasyPayKey, ord.OrderNo, "0.01", "TRADE_SUCCESS"), nil)
	require.ErrorIs(t, err, ErrPaymentMismatch)
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &alert))
	require.Equal(t, "payment_settle_failed", alert.Kind)
	require.Equal(t, "easypay", alert.Key)

	// 3. Not paid yet, 4. paid, 5. the gateway retries the paid notification.
	_, err = svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback(testEasyPayKey, ord.OrderNo, "144.00", "WAIT_BUYER_PAY"), nil)
	require.NoError(t, err)
	for range 2 {
		_, err = svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback(testEasyPayKey, ord.OrderNo, "144.00", "TRADE_SUCCESS"), nil)
		require.NoError(t, err)
	}

	events := listPaymentEvents(t, ownerRouter(svc), ord.OrderNo)
	require.Len(t, events, 5)
	type row struct {
		EventType, Result string
		Verified          bool
	}
	got := make([]row, 0, len(events))
	for _, e := range events {
		require.Equal(t, "easypay", e.Provider)
		require.Equal(t, ord.OrderNo, e.OrderNo)
		require.NotContains(t, string(e.Detail), testEasyPayKey)
		got = append(got, row{e.EventType, e.Result, e.Verified})
	}
	require.Equal(t, []row{ // newest first
		{paymentEventCallback, paymentResultAlreadyPaid, true},
		{paymentEventCallback, paymentResultCredited, true},
		{paymentEventCallback, paymentResultUnpaid, true},
		{paymentEventCallback, paymentResultRejected, true},
		{paymentEventCallback, paymentResultRejected, false},
	}, got)

	require.Contains(t, eventDetail(t, events[4])["error"], "invalid easypay signature")
	mismatch := eventDetail(t, events[3])
	require.EqualValues(t, 1, mismatch["paid_cents"])
	require.Contains(t, mismatch["error"], "amount mismatch")
	credited := eventDetail(t, events[1])
	require.Equal(t, "EP-"+ord.OrderNo, credited["trade_no"])
	require.Equal(t, "TRADE_SUCCESS", credited["trade_status"])
	require.EqualValues(t, 14400, credited["paid_cents"])
	require.Equal(t, "CNY", credited["currency"])

	w, err := store.GetWallet(ctx, 31)
	require.NoError(t, err)
	require.Equal(t, int64(20_000_000), w.BalanceMicro)

	// Without order_no the endpoint lists every order's events.
	require.Len(t, listPaymentEvents(t, ownerRouter(svc), ""), 5)
}

// Anyone can post forged callbacks: they must not grow the event table without bound.
func TestPaymentEvents_CapUnverifiedCallbacks(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := newEasyPayService(t, store, "")
	for range 70 {
		_, err := svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback("forged", "ORD-FLOOD", "1.00", "TRADE_SUCCESS"), nil)
		require.Error(t, err)
	}
	_, total, err := store.ListPaymentEvents(ctx, "ORD-FLOOD", 1, 0)
	require.NoError(t, err)
	require.EqualValues(t, 60, total)
}

func TestPaymentEvents_SandboxPayIsRecorded(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	cfg := DefaultConfig()
	cfg.EnableSandboxPayment = true
	svc := NewService(cfg, store, nil, nil, nil, nil, nil, "")
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.Payment.SandboxEnabled = true
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)

	ord, err := svc.CreateOrder(ctx, 8, CreateOrderInput{AmountUSD: 5.004999, Provider: "sandbox"}, "http://localhost:8090", "127.0.0.1")
	require.NoError(t, err)
	require.EqualValues(t, 5_000_000, ord.AmountMicro, "whole cents, as the gateway charges")
	_, _, err = svc.CompleteSandboxOrder(ctx, 8, false, ord.OrderNo)
	require.NoError(t, err)
	require.EqualValues(t, 5_000_000, walletBalance(t, store, 8))

	events, _, err := store.ListPaymentEvents(ctx, ord.OrderNo, 10, 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, paymentEventSandboxPay, events[0].EventType)
	require.Equal(t, paymentResultCredited, events[0].Result)
	require.EqualValues(t, 8, eventDetail(t, events[0])["actor_user_id"])
}
