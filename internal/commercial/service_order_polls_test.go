// 职责: 测试查单补单：轮询按退避节奏查单、多副本逐单认领只查一次、查到已付按回调同一路径入账并告警，以及管理员手动同步订单状态接口。
// 关联文件:
//   internal/commercial/service_order_jobs.go
//   internal/commercial/store_order_polls.go
//   internal/commercial/handlers_orders.go

package commercial

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeAlipay answers alipay.trade.query: orders in paid report TRADE_SUCCESS with that total_amount,
// closed ones TRADE_CLOSED, the rest WAIT_BUYER_PAY; with fail set every call fails. alipay.trade.close
// closes an unpaid order and refuses a paid one. hits counts the queries per order, closes the closes.
type fakeAlipay struct {
	mu     sync.Mutex
	paid   map[string]string
	closed map[string]bool
	fail   bool
	hits   map[string]int
	closes map[string]int
}

func newFakeAlipay(t *testing.T) (*fakeAlipay, *httptest.Server) {
	t.Helper()
	f := &fakeAlipay{paid: map[string]string{}, closed: map[string]bool{}, hits: map[string]int{}, closes: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		var biz struct {
			OutTradeNo string `json:"out_trade_no"`
		}
		_ = json.Unmarshal([]byte(r.PostForm.Get("biz_content")), &biz)
		f.mu.Lock()
		defer f.mu.Unlock()
		amount, paid := f.paid[biz.OutTradeNo]
		if r.PostForm.Get("method") == "alipay.trade.close" {
			f.closes[biz.OutTradeNo]++
			switch {
			case f.fail:
				_, _ = w.Write([]byte(`{"alipay_trade_close_response":{"code":"20000","sub_code":"ACQ.SYSTEM_ERROR","sub_msg":"busy"}}`))
			case paid || f.closed[biz.OutTradeNo]:
				_, _ = w.Write([]byte(`{"alipay_trade_close_response":{"code":"40004","sub_code":"ACQ.TRADE_STATUS_ERROR","sub_msg":"bad trade status"}}`))
			default:
				f.closed[biz.OutTradeNo] = true
				_, _ = fmt.Fprintf(w, `{"alipay_trade_close_response":{"code":"10000","out_trade_no":%q}}`, biz.OutTradeNo)
			}
			return
		}
		f.hits[biz.OutTradeNo]++
		switch {
		case f.fail:
			_, _ = w.Write([]byte(`{"alipay_trade_query_response":{"code":"40002","sub_code":"isv.invalid-signature","sub_msg":"bad sign"}}`))
		case paid:
			_, _ = fmt.Fprintf(w, `{"alipay_trade_query_response":{"code":"10000","trade_no":"ALI-%s","out_trade_no":%q,"trade_status":"TRADE_SUCCESS","total_amount":%q}}`, biz.OutTradeNo, biz.OutTradeNo, amount)
		case f.closed[biz.OutTradeNo]:
			_, _ = fmt.Fprintf(w, `{"alipay_trade_query_response":{"code":"10000","out_trade_no":%q,"trade_status":"TRADE_CLOSED","total_amount":"1.00"}}`, biz.OutTradeNo)
		default:
			_, _ = fmt.Fprintf(w, `{"alipay_trade_query_response":{"code":"10000","out_trade_no":%q,"trade_status":"WAIT_BUYER_PAY","total_amount":"1.00"}}`, biz.OutTradeNo)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAlipay) set(fn func(f *fakeAlipay)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeAlipay) hitsFor(orderNo string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[orderNo]
}

func (f *fakeAlipay) closesFor(orderNo string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closes[orderNo]
}

// newAlipayService returns a service with official Alipay enabled against gatewayURL, alerts going to alertURL.
func newAlipayService(t *testing.T, store *Store, gatewayURL, alertURL string) *Service {
	t.Helper()
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	privPEM, _, _ := testRSAKeyPEM(t)
	_, alipayPubPEM, _ := testRSAKeyPEM(t) // Alipay's own key pair, not the app's
	rs, err := svc.GetSettings(context.Background())
	require.NoError(t, err)
	in := *rs
	in.AlertWebhookURL = alertURL
	in.Payment.AlipayEnabled = true
	in.Payment.AlipayAppID = "2026000"
	in.Payment.AlipayPrivateKey = privPEM
	in.Payment.AlipayPublicKey = alipayPubPEM
	in.Payment.AlipayGatewayURL = gatewayURL
	_, err = svc.UpdateSettings(context.Background(), in)
	require.NoError(t, err)
	return svc
}

// setOrderTime overwrites a timestamp column of an order, to move it through the poll schedule.
func setOrderTime(t *testing.T, store *Store, orderNo, column string, at time.Time) {
	t.Helper()
	_, err := store.db.ExecContext(context.Background(), store.rebind("UPDATE commercial_orders SET "+column+" = ? WHERE order_no = ?"), at.UTC(), orderNo)
	require.NoError(t, err)
}

func yuan(fen int64) string { return fmt.Sprintf("%d.%02d", fen/100, fen%100) }

func TestPollOrdersSettlesMissedPayment(t *testing.T) {
	ctx := context.Background()
	alerts, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	gw, srv := newFakeAlipay(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, alerts.URL)
	ord, err := svc.CreateOrder(ctx, 61, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	stale, err := svc.CreateOrder(ctx, 61, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	setOrderTime(t, store, stale.OrderNo, "created_at", time.Now().Add(-3*time.Hour))

	svc.runOrderJobs(ctx)
	require.Zero(t, gw.hitsFor(ord.OrderNo), "the first poll waits a minute")

	setOrderTime(t, store, ord.OrderNo, "created_at", time.Now().Add(-90*time.Second))
	svc.runOrderJobs(ctx)
	svc.runOrderJobs(ctx)
	require.Equal(t, 1, gw.hitsFor(ord.OrderNo), "the second poll waits two more minutes")
	events := listPaymentEvents(t, ownerRouter(svc), ord.OrderNo)
	require.Len(t, events, 1)
	require.Equal(t, paymentEventQuery, events[0].EventType)
	require.Equal(t, paymentResultUnpaid, events[0].Result)
	d := eventDetail(t, events[0])
	require.Equal(t, "poll", d["trigger"])
	require.Equal(t, float64(1), d["attempt"])
	require.Equal(t, "WAIT_BUYER_PAY", d["trade_status"])

	// The buyer pays but the callback never comes: the next poll finds the money.
	gw.set(func(f *fakeAlipay) { f.paid[ord.OrderNo] = yuan(ord.PayAmountCNYCent) })
	setOrderTime(t, store, ord.OrderNo, "next_poll_at", time.Now().UTC().Truncate(time.Second).Add(-2*time.Second))
	svc.runOrderJobs(ctx)
	got, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, got.Status)
	require.Equal(t, "ALI-"+ord.OrderNo, got.ProviderTradeNo)
	w, err := store.GetWallet(ctx, 61)
	require.NoError(t, err)
	require.Equal(t, int64(10_000_000), w.BalanceMicro)
	events = listPaymentEvents(t, ownerRouter(svc), ord.OrderNo)
	require.Equal(t, paymentResultCredited, events[0].Result)
	require.Equal(t, float64(2), eventDetail(t, events[0])["attempt"])
	var alert alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &alert))
	require.Equal(t, "payment_callback_missed", alert.Kind)
	require.Equal(t, "alipay", alert.Key)

	// Paid orders and orders past the two-hour window are left alone.
	setOrderTime(t, store, ord.OrderNo, "next_poll_at", time.Now().UTC().Truncate(time.Second).Add(-2*time.Second))
	svc.runOrderJobs(ctx)
	require.Equal(t, 2, gw.hitsFor(ord.OrderNo))
	require.Zero(t, gw.hitsFor(stale.OrderNo))
}

func TestPollOrdersAlertWhenQueryFails(t *testing.T) {
	ctx := context.Background()
	alerts, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	gw, srv := newFakeAlipay(t)
	gw.set(func(f *fakeAlipay) { f.fail = true })
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, alerts.URL)
	ord, err := svc.CreateOrder(ctx, 62, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	setOrderTime(t, store, ord.OrderNo, "created_at", time.Now().Add(-90*time.Second))

	svc.runOrderJobs(ctx)
	var alert alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &alert))
	require.Equal(t, "payment_query_failed", alert.Kind)
	require.Equal(t, "alipay", alert.Key)
	events := listPaymentEvents(t, ownerRouter(svc), ord.OrderNo)
	require.Len(t, events, 1)
	require.Equal(t, paymentResultError, events[0].Result)
	require.False(t, events[0].Verified)
	require.Contains(t, eventDetail(t, events[0])["error"], "isv.invalid-signature")
}

func TestClaimOrderPollBacksOffAndClaimsOnce(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	createTestOrder(t, store, Order{OrderNo: "ORD-POLL", UserID: 63, Provider: "alipay", PayURL: "https://openapi.alipay.com/gateway.do?x=1", AmountMicro: 1_000_000, Currency: "CNY"})
	createTestOrder(t, store, Order{OrderNo: "ORD-NOURL", UserID: 63, Provider: "alipay", AmountMicro: 1_000_000, Currency: "CNY"})
	createTestOrder(t, store, Order{OrderNo: "ORD-SBX", UserID: 63, Provider: "sandbox", PayURL: "https://x/?sandbox_order=1", AmountMicro: 1_000_000, Currency: "CNY"})
	// Truncate to whole seconds so MySQL TIMESTAMP (0 fractional digits) does not round created_at past now-1m.
	created := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	for _, no := range []string{"ORD-POLL", "ORD-NOURL", "ORD-SBX"} {
		setOrderTime(t, store, no, "created_at", created)
	}

	now := created.Add(time.Minute)
	due, err := store.DueOrderPolls(ctx, now, 10)
	require.NoError(t, err)
	require.Equal(t, []orderPoll{{OrderNo: "ORD-POLL"}}, due, "orders without a payment link and sandbox orders are never polled")

	for i, wait := range []time.Duration{2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
		ok, err := store.ClaimOrderPoll(ctx, "ORD-POLL", i, now)
		require.NoError(t, err)
		require.True(t, ok)
		ok, err = store.ClaimOrderPoll(ctx, "ORD-POLL", i, now)
		require.NoError(t, err)
		require.False(t, ok, "another replica that saw the same attempt loses the claim")

		due, err = store.DueOrderPolls(ctx, now.Add(wait-time.Second), 10)
		require.NoError(t, err)
		require.Empty(t, due, "poll %d is not due before %s", i+2, wait)
		now = now.Add(wait)
		due, err = store.DueOrderPolls(ctx, now, 10)
		require.NoError(t, err)
		require.Equal(t, []orderPoll{{OrderNo: "ORD-POLL", Attempts: i + 1}}, due)
	}

	due, err = store.DueOrderPolls(ctx, created.Add(orderPollWindow+time.Minute), 10)
	require.NoError(t, err)
	require.Empty(t, due, "polling stops two hours after the order was placed")
}

func TestAdminSyncOrder(t *testing.T) {
	ctx := context.Background()
	gw, srv := newFakeAlipay(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, "")
	router := ownerRouter(svc)
	callSync := func(orderNo string) (int, map[string]any) {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/commercial/manage/orders/"+orderNo+"/sync", nil))
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		return w.Code, body
	}

	code, _ := callSync("ORD-MISSING")
	require.Equal(t, http.StatusNotFound, code)

	ord, err := svc.CreateOrder(ctx, 64, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	code, body := callSync(ord.OrderNo)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, paymentResultUnpaid, body["result"])
	require.Equal(t, "WAIT_BUYER_PAY", body["trade_status"])

	gw.set(func(f *fakeAlipay) { f.paid[ord.OrderNo] = "0.01" })
	code, body = callSync(ord.OrderNo)
	require.Equal(t, http.StatusConflict, code, "an amount that does not match is never credited")
	require.Equal(t, paymentResultRejected, body["result"])

	gw.set(func(f *fakeAlipay) { f.paid[ord.OrderNo] = yuan(ord.PayAmountCNYCent) })
	for _, want := range []string{paymentResultCredited, paymentResultAlreadyPaid} {
		code, body = callSync(ord.OrderNo)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, want, body["result"])
		require.Equal(t, OrderStatusPaid, body["order"].(map[string]any)["status"])
	}
	w, err := store.GetWallet(ctx, 64)
	require.NoError(t, err)
	require.Equal(t, int64(10_000_000), w.BalanceMicro)
	events := listPaymentEvents(t, router, ord.OrderNo)
	require.Len(t, events, 4)
	d := eventDetail(t, events[0])
	require.Equal(t, "admin", d["trigger"])
	require.Equal(t, float64(1), d["actor_user_id"])
	logs, _, err := store.ListAuditLogs(ctx, "order.sync", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 4)
	require.Equal(t, ord.OrderNo, logs[0].TargetID)

	gw.set(func(f *fakeAlipay) { f.fail = true })
	other, err := svc.CreateOrder(ctx, 64, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	code, body = callSync(other.OrderNo)
	require.Equal(t, http.StatusBadGateway, code)
	require.Equal(t, paymentResultError, body["result"])

	sbx := createTestOrder(t, store, Order{OrderNo: "ORD-SBX-SYNC", UserID: 64, Provider: "sandbox", AmountMicro: 1_000_000, Currency: "CNY"})
	code, _ = callSync(sbx.OrderNo)
	require.Equal(t, http.StatusBadRequest, code)
}
