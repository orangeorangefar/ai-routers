// 职责: 测试管理端退款：部分与全额退款扣钱包、返佣按比例回滚与差额、退款单号幂等、余额不足与 force、渠道拒绝时整笔撤销、无答复转后台查询与重发、易支付不支持时线下登记与人工定夺、套餐退款成功后才结束订阅。
// 关联文件:
//   internal/commercial/service_refunds.go
//   internal/commercial/store_refunds.go
//   internal/commercial/handlers_refunds.go
//   internal/commercial/payment/refund.go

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

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// refundCall posts a refund of orderNo through the Owner's API.
func refundCall(t *testing.T, router *gin.Engine, orderNo, body string) (int, map[string]any) {
	t.Helper()
	return paymentsCall(t, router, http.MethodPost, "/admin/commercial/manage/orders/"+orderNo+"/refunds", body)
}

// paidTestOrder creates the order and settles it as a gateway callback would.
func paidTestOrder(t *testing.T, store *Store, rs *RuntimeSettings, o Order) *Order {
	t.Helper()
	ord := createTestOrder(t, store, o)
	_, already, err := store.CompleteOrderPaid(context.Background(), ord.OrderNo, "T-"+ord.OrderNo, rs)
	require.NoError(t, err)
	require.False(t, already)
	ord, err = store.GetOrderByNo(context.Background(), ord.OrderNo)
	require.NoError(t, err)
	return ord
}

func walletBalance(t *testing.T, store *Store, userID int) int64 {
	t.Helper()
	w, err := store.GetWallet(context.Background(), userID)
	require.NoError(t, err)
	return w.BalanceMicro
}

func refundOf(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	r, ok := body["refund"].(map[string]any)
	require.True(t, ok, "no refund in %v", body)
	return r
}

func TestRefundTakesBackCreditsAndRebateShare(t *testing.T) {
	ctx := context.Background()
	store := rebateFixture(t) // user 1 invited user 2
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	router := ownerRouter(svc)
	rs := &RuntimeSettings{InviteRebateEnabled: true, InviteRebateMode: "percent", InviteRebatePercent: 10}
	ord := paidTestOrder(t, store, rs, Order{
		OrderNo: "ORD-RF-1", UserID: 2, Provider: "sandbox", PayChannel: "sandbox", AmountMicro: 10_000_000, PayAmountCNYCent: 7201, Currency: "CNY",
	})
	require.EqualValues(t, 10_000_000, walletBalance(t, store, 2))
	require.EqualValues(t, 1_000_000, walletBalance(t, store, 1), "10% rebate")

	code, body := refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-PART-1","amount_micro":4000000,"reason":"partial"}`)
	require.Equal(t, http.StatusOK, code, body)
	r := refundOf(t, body)
	require.Equal(t, "succeeded", r["status"])
	require.Equal(t, "refunded", body["result"])
	require.EqualValues(t, 2880, r["amount_cny_cents"], "40% of 7201 fen, rounded down")
	require.EqualValues(t, 4_000_000, r["wallet_deducted_micro"])
	require.EqualValues(t, 400_000, r["rebate_reversed_micro"], "40% of the rebate")
	require.EqualValues(t, 0, r["rebate_shortfall_micro"])
	require.Equal(t, OrderStatusPartiallyRefunded, body["order"].(map[string]any)["status"])
	require.EqualValues(t, 4_000_000, body["order"].(map[string]any)["refunded_micro"])
	require.EqualValues(t, 6_000_000, walletBalance(t, store, 2))
	require.EqualValues(t, 600_000, walletBalance(t, store, 1))
	_, total, records, err := store.GetInviteStats(ctx, 1)
	require.NoError(t, err)
	require.EqualValues(t, 600_000, total, "the inviter's total is net of what the refund took back")
	require.Len(t, records, 1)
	require.EqualValues(t, 1_000_000, records[0].RebateAmountMicro)
	require.EqualValues(t, 400_000, records[0].ReversedMicro)

	code, body = refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-PART-1","amount_micro":4000000,"reason":"partial"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, true, body["replayed"], "the same refund_no refunds once")
	require.EqualValues(t, 6_000_000, walletBalance(t, store, 2))
	code, body = refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-PART-1","amount_micro":1000000,"reason":"partial"}`)
	require.Equal(t, http.StatusConflict, code, body)
	require.Equal(t, "refund_no_conflict", body["code"])

	// The inviter spent most of the rebate: only what is left comes back.
	_, err = store.AdjustWallet(ctx, 1, -500_000, LedgerTypeUsage, "", "spent", false, false)
	require.NoError(t, err)
	code, body = refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-REST-1","reason":"the rest"}`)
	require.Equal(t, http.StatusOK, code, body)
	r = refundOf(t, body)
	require.EqualValues(t, 6_000_000, r["amount_micro"], "no amount refunds the rest")
	require.EqualValues(t, 7201-2880, r["amount_cny_cents"], "the parts add up to what was paid")
	require.EqualValues(t, 100_000, r["rebate_reversed_micro"])
	require.EqualValues(t, 500_000, r["rebate_shortfall_micro"])
	require.Equal(t, OrderStatusRefunded, body["order"].(map[string]any)["status"])
	require.EqualValues(t, 0, walletBalance(t, store, 2))
	require.EqualValues(t, 0, walletBalance(t, store, 1), "never below zero for a rebate")
	_, total, records, err = store.GetInviteStats(ctx, 1)
	require.NoError(t, err)
	require.EqualValues(t, 500_000, records[0].ReversedMicro, "the shortfall the inviter had spent is not taken back")
	require.EqualValues(t, 500_000, total)

	code, body = refundCall(t, router, ord.OrderNo, `{"reason":"again"}`)
	require.Equal(t, http.StatusConflict, code, body)
	require.Equal(t, "order_not_refundable", body["code"])

	// A late callback for the refunded order does not credit it again.
	_, already, err := store.CompleteOrderPaid(ctx, ord.OrderNo, "T-"+ord.OrderNo, rs)
	require.NoError(t, err)
	require.True(t, already)
	require.EqualValues(t, 0, walletBalance(t, store, 2))

	code, body = paymentsCall(t, router, http.MethodGet, "/admin/commercial/manage/orders/"+ord.OrderNo+"/refunds", "")
	require.Equal(t, http.StatusOK, code, body)
	require.Len(t, body["items"], 2)

	ledger, _, err := store.ListLedger(ctx, 1, LedgerTypeRebateReversal, 10, 0)
	require.NoError(t, err)
	require.Len(t, ledger, 2)
	for _, entry := range ledger {
		require.Empty(t, entry.RefID)
		require.NotContains(t, entry.Note, ord.OrderNo)
		require.NotContains(t, entry.Note, "user #")
	}
	rebateLedger, _, err := store.ListLedger(ctx, 1, LedgerTypeInviteRebate, 10, 0)
	require.NoError(t, err)
	require.Len(t, rebateLedger, 1)
	require.Empty(t, rebateLedger[0].RefID)
	require.NotContains(t, rebateLedger[0].Note, ord.OrderNo)
	require.NotContains(t, rebateLedger[0].Note, "user #")
	var events []PaymentEvent
	for _, e := range listPaymentEvents(t, router, ord.OrderNo) {
		if e.EventType == paymentEventRefund {
			events = append(events, e)
		}
	}
	require.Len(t, events, 2)
	require.Equal(t, paymentResultRefunded, events[0].Result)
	require.EqualValues(t, 500_000, eventDetail(t, events[0])["rebate_shortfall_micro"], "the shortfall is in the event")
	logs, _, err := store.ListAuditLogs(ctx, "refund.create", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 5, "every refund attempt is audited")
	logs, _, err = store.ListAuditLogs(ctx, "refund.list", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 1)
}

func TestRefundNeedsTheBalanceUnlessForced(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	router := ownerRouter(svc)
	ord := paidTestOrder(t, store, nil, Order{OrderNo: "ORD-RF-2", UserID: 3, Provider: "sandbox", AmountMicro: 10_000_000, PayAmountCNYCent: 7200, Currency: "CNY"})
	_, err := store.AdjustWallet(ctx, 3, -7_000_000, LedgerTypeUsage, "", "spent", false, false)
	require.NoError(t, err)

	code, body := refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-BAL-1","reason":"chargeback risk"}`)
	require.Equal(t, http.StatusConflict, code, body)
	require.Equal(t, "insufficient_balance", body["code"])
	again, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, again.Status, "nothing was booked")
	require.Zero(t, again.RefundedMicro)
	require.EqualValues(t, 3_000_000, walletBalance(t, store, 3))

	code, body = refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-BAL-2","reason":"chargeback risk","force":true}`)
	require.Equal(t, http.StatusOK, code, body)
	require.EqualValues(t, -7_000_000, walletBalance(t, store, 3), "force takes the balance below zero")
	logs, _, err := store.ListAuditLogs(ctx, "refund.create", 10, 0)
	require.NoError(t, err)
	var detail map[string]any
	require.NoError(t, json.Unmarshal(logs[0].Detail, &detail))
	require.Equal(t, true, detail["force"])

	for _, tc := range []struct{ body, why string }{
		{`{"reason":""}`, "reason is required"},
		{`{"reason":"` + fmt.Sprintf("%081d", 0) + `"}`, "reason is limited to 80 characters"},
		{`{"refund_no":"bad no!","reason":"r"}`, "refund_no has a safe alphabet"},
		{`{"reason":"r","amount_micro":-1}`, "no negative amounts"},
		{`{"reason":"r","provider_refund_id":"X1"}`, "provider_refund_id needs offline"},
	} {
		code, body = refundCall(t, router, ord.OrderNo, tc.body)
		require.Equal(t, http.StatusBadRequest, code, tc.why)
		require.Equal(t, "invalid_input", body["code"], tc.why)
	}
	code, _ = refundCall(t, router, "ORD-NONE", `{"reason":"r"}`)
	require.Equal(t, http.StatusNotFound, code)
}

// fakeAlipayRefunds answers alipay.trade.refund and alipay.trade.fastpay.refund.query from canned answers
// by out_request_no, and counts the calls.
type fakeAlipayRefunds struct {
	mu      sync.Mutex
	refund  map[string]string // answer body; "" means HTTP 500
	query   map[string]string
	refunds map[string]int
	queries map[string]int
}

func newFakeAlipayRefunds(t *testing.T) (*fakeAlipayRefunds, *httptest.Server) {
	t.Helper()
	f := &fakeAlipayRefunds{refund: map[string]string{}, query: map[string]string{}, refunds: map[string]int{}, queries: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		var biz struct {
			OutRequestNo string `json:"out_request_no"`
		}
		_ = json.Unmarshal([]byte(r.PostForm.Get("biz_content")), &biz)
		f.mu.Lock()
		defer f.mu.Unlock()
		answers, counts, key := f.refund, f.refunds, "alipay_trade_refund_response"
		if r.PostForm.Get("method") == "alipay.trade.fastpay.refund.query" {
			answers, counts, key = f.query, f.queries, "alipay_trade_fastpay_refund_query_response"
		}
		counts[biz.OutRequestNo]++
		answer := answers[biz.OutRequestNo]
		if answer == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprintf(w, `{"%s":%s}`, key, answer)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAlipayRefunds) set(fn func(f *fakeAlipayRefunds)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeAlipayRefunds) counts(refundNo string) (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refunds[refundNo], f.queries[refundNo]
}

const (
	aliRefunded = `{"code":"10000","msg":"Success","fund_change":"Y"}`
	aliNoChange = `{"code":"10000","msg":"Success","fund_change":"N"}`
	aliNotFound = `{"code":"10000","msg":"Success"}`
	aliDone     = `{"code":"10000","msg":"Success","refund_status":"REFUND_SUCCESS","refund_amount":"72.00"}`
	aliRefused  = `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_STATUS_ERROR","sub_msg":"交易状态不合法"}`
)

// setRefundPollDue makes a refund's next query due now.
func setRefundPollDue(t *testing.T, store *Store, refundNo string) {
	t.Helper()
	_, err := store.db.ExecContext(context.Background(), store.rebind(`UPDATE commercial_refunds SET next_poll_at = ? WHERE refund_no = ?`),
		time.Now().UTC().Truncate(time.Second).Add(-2*time.Second), refundNo)
	require.NoError(t, err)
}

func TestRefundRefusedByGatewayIsUndone(t *testing.T) {
	ctx := context.Background()
	gw, srv := newFakeAlipayRefunds(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, "")
	router := ownerRouter(svc)
	ord := paidTestOrder(t, store, nil, Order{OrderNo: "ORD-RF-3", UserID: 4, Provider: "alipay", AmountMicro: 10_000_000, PayAmountCNYCent: 7200, Currency: "CNY"})
	gw.set(func(f *fakeAlipayRefunds) { f.refund["RF-ALI-NO"], f.refund["RF-ALI-OK"] = aliRefused, aliRefunded })

	code, body := refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-ALI-NO","reason":"r"}`)
	require.Equal(t, http.StatusBadGateway, code, body)
	require.Equal(t, "refund_failed", body["code"])
	r := refundOf(t, body)
	require.Equal(t, RefundStatusFailed, r["status"])
	require.Contains(t, r["failure_reason"], "ACQ.TRADE_STATUS_ERROR")
	require.Equal(t, OrderStatusPaid, body["order"].(map[string]any)["status"], "the order is paid again")
	require.EqualValues(t, 0, body["order"].(map[string]any)["refunded_micro"])
	require.EqualValues(t, 10_000_000, walletBalance(t, store, 4), "the deduction is restored")
	ledger, _, err := store.ListLedger(ctx, 4, LedgerTypeRefund, 10, 0)
	require.NoError(t, err)
	require.Len(t, ledger, 2, "deducted, then restored")

	code, body = refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-ALI-OK","reason":"r"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, RefundStatusSucceeded, refundOf(t, body)["status"])
	require.EqualValues(t, 7200, refundOf(t, body)["amount_cny_cents"], "a failed refund does not count toward the amounts")
	require.EqualValues(t, 0, walletBalance(t, store, 4))
}

func TestRefundWithoutAnswerIsQueriedAndResent(t *testing.T) {
	ctx := context.Background()
	alerts, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	gw, srv := newFakeAlipayRefunds(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, alerts.URL)
	router := ownerRouter(svc)
	lost := paidTestOrder(t, store, nil, Order{OrderNo: "ORD-RF-4", UserID: 5, Provider: "alipay", AmountMicro: 10_000_000, PayAmountCNYCent: 7200, Currency: "CNY"})
	slow := paidTestOrder(t, store, nil, Order{OrderNo: "ORD-RF-5", UserID: 5, Provider: "alipay", AmountMicro: 10_000_000, PayAmountCNYCent: 7200, Currency: "CNY"})

	// No answer: the refund stays booked and pending, and an alert goes out.
	code, body := refundCall(t, router, lost.OrderNo, `{"refund_no":"RF-ALI-LOST","reason":"r"}`)
	require.Equal(t, http.StatusAccepted, code, body)
	require.Equal(t, "refund_unknown", body["code"])
	require.Equal(t, RefundStatusPending, refundOf(t, body)["status"])
	require.EqualValues(t, 10_000_000, walletBalance(t, store, 5))
	var alert alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &alert))
	require.Equal(t, "payment_refund_failed", alert.Kind)
	require.Equal(t, "alipay", alert.Key)

	// Accepted with no money moved and not visible to the query yet: pending.
	gw.set(func(f *fakeAlipayRefunds) { f.refund["RF-ALI-SLOW"], f.query["RF-ALI-SLOW"] = aliNoChange, aliNotFound })
	code, body = refundCall(t, router, slow.OrderNo, `{"refund_no":"RF-ALI-SLOW","reason":"r"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, paymentResultRefundPending, body["result"])

	// Not due yet: the poller leaves both alone.
	svc.pollRefunds(ctx)
	sent, queried := gw.counts("RF-ALI-LOST")
	require.Equal(t, 1, sent)
	require.Zero(t, queried)

	// The query does not know the lost refund, so it is sent again under the same number; the slow one shows up.
	gw.set(func(f *fakeAlipayRefunds) {
		f.query["RF-ALI-LOST"], f.refund["RF-ALI-LOST"] = aliNotFound, aliRefunded
		f.query["RF-ALI-SLOW"] = aliDone
	})
	setRefundPollDue(t, store, "RF-ALI-LOST")
	setRefundPollDue(t, store, "RF-ALI-SLOW")
	svc.pollRefunds(ctx)
	sent, queried = gw.counts("RF-ALI-LOST")
	require.Equal(t, 2, sent)
	require.Equal(t, 1, queried)
	for _, no := range []string{"RF-ALI-LOST", "RF-ALI-SLOW"} {
		r, err := store.GetRefund(ctx, no)
		require.NoError(t, err)
		require.Equal(t, RefundStatusSucceeded, r.Status, no)
	}
	events := listPaymentEvents(t, router, lost.OrderNo)
	require.Equal(t, paymentEventRefund, events[0].EventType)
	require.Equal(t, true, eventDetail(t, events[0])["resent"])
	require.Equal(t, paymentEventRefundQuery, listPaymentEvents(t, router, slow.OrderNo)[0].EventType)

	// A succeeded refund is no longer polled.
	setRefundPollDue(t, store, "RF-ALI-SLOW")
	svc.pollRefunds(ctx)
	_, queried = gw.counts("RF-ALI-SLOW")
	require.Equal(t, 2, queried)
}

func TestEasyPayRefundFallsBackToOfflineAndResolve(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	status, calls := http.StatusNotFound, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	store := newTestStore(t)
	svc := newEasyPayService(t, store, "")
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.Payment.EasyPayBaseURL = srv.URL
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)
	router := ownerRouter(svc)
	ord := paidTestOrder(t, store, nil, Order{OrderNo: "ORD-RF-6", UserID: 6, Provider: "easypay", AmountMicro: 10_000_000, PayAmountCNYCent: 7200, Currency: "CNY"})

	code, body := refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-EP-API","reason":"r"}`)
	require.Equal(t, http.StatusBadGateway, code, body)
	require.Equal(t, "refund_not_supported", body["code"])
	require.Contains(t, body["error"], "线下退款后人工登记")
	require.Equal(t, RefundStatusFailed, refundOf(t, body)["status"])
	require.EqualValues(t, 10_000_000, walletBalance(t, store, 6))

	code, body = refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-EP-OFF","reason":"refunded in the portal","amount_micro":2000000,"offline":true,"provider_refund_id":"EP-RF-9"}`)
	require.Equal(t, http.StatusOK, code, body)
	r := refundOf(t, body)
	require.Equal(t, RefundStatusSucceeded, r["status"])
	require.Equal(t, true, r["offline"])
	require.Equal(t, "EP-RF-9", r["provider_refund_id"])
	require.EqualValues(t, 8_000_000, walletBalance(t, store, 6))
	mu.Lock()
	require.Equal(t, 1, calls, "an offline refund does not call the gateway")
	status = http.StatusBadGateway
	mu.Unlock()

	// No answer from EasyPay: the refund waits for an Owner, as it cannot be queried nor safely resent.
	code, body = refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-EP-LOST","reason":"r"}`)
	require.Equal(t, http.StatusAccepted, code, body)
	require.EqualValues(t, 0, walletBalance(t, store, 6))
	setRefundPollDue(t, store, "RF-EP-LOST")
	svc.pollRefunds(ctx)
	mu.Lock()
	require.Equal(t, 2, calls, "EasyPay refunds are never polled")
	mu.Unlock()
	code, body = paymentsCall(t, router, http.MethodPost, "/admin/commercial/manage/refunds/RF-EP-LOST/sync", "")
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Equal(t, "query_not_supported", body["code"])

	code, body = paymentsCall(t, router, http.MethodPost, "/admin/commercial/manage/refunds/RF-EP-LOST/resolve", `{"status":"failed"}`)
	require.Equal(t, http.StatusBadRequest, code, "a note is required")
	code, body = paymentsCall(t, router, http.MethodPost, "/admin/commercial/manage/refunds/RF-EP-LOST/resolve", `{"status":"failed","note":"not in the EasyPay portal"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, paymentResultRefundFailed, body["result"])
	require.EqualValues(t, 8_000_000, walletBalance(t, store, 6), "resolved as failed: undone")
	code, body = paymentsCall(t, router, http.MethodPost, "/admin/commercial/manage/refunds/RF-EP-LOST/resolve", `{"status":"succeeded","note":"x"}`)
	require.Equal(t, http.StatusConflict, code, body)
	require.Equal(t, "refund_not_pending", body["code"])
	logs, _, err := store.ListAuditLogs(ctx, "refund.resolve", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 1)
}

func TestPlanRefundEndsTheSubscriptionOnceRefunded(t *testing.T) {
	ctx := context.Background()
	gw, srv := newFakeAlipayRefunds(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, "")
	router := ownerRouter(svc)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "pro-rf", NameZh: "专业", NameEn: "Pro", PriceMicro: 10_000_000, DurationDays: 30, Enabled: true})
	require.NoError(t, err)
	ord := paidTestOrder(t, store, nil, Order{
		OrderNo: "ORD-RF-7", UserID: 7, OrderType: OrderTypePlan, PlanID: &plan.ID, Provider: "alipay",
		AmountMicro: 10_000_000, PayAmountCNYCent: 7200, Currency: "CNY",
	})
	sub, err := store.GetActiveSubscription(ctx, 7, nil)
	require.NoError(t, err)
	require.NotNil(t, sub)
	require.Equal(t, &sub.ID, ord.SubscriptionID, "settling records the subscription it started")
	active := func() bool {
		sub, err := store.GetActiveSubscription(ctx, 7, nil)
		require.NoError(t, err)
		return sub != nil
	}

	gw.set(func(f *fakeAlipayRefunds) {
		f.refund["RF-PLAN-1"] = aliRefunded
		f.refund["RF-PLAN-2"], f.query["RF-PLAN-2"] = aliNoChange, aliNotFound
	})
	code, body := refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-PLAN-1","amount_micro":3000000,"reason":"partial"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.EqualValues(t, 0, refundOf(t, body)["wallet_deducted_micro"], "a plan order never touched the balance")
	require.True(t, active(), "a partial refund keeps the plan")

	code, body = refundCall(t, router, ord.OrderNo, `{"refund_no":"RF-PLAN-2","reason":"the rest"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, paymentResultRefundPending, body["result"])
	require.True(t, active(), "the plan stays until the money is back")

	code, body = paymentsCall(t, router, http.MethodPost, "/admin/commercial/manage/refunds/RF-PLAN-2/resolve", `{"status":"succeeded","note":"seen in the Alipay portal"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.False(t, active(), "a full refund ends the plan")
	w, err := store.GetWallet(ctx, 7)
	require.NoError(t, err)
	require.Zero(t, w.BalanceMicro)
	require.Zero(t, w.TotalRechargedMicro, "refunds come off the recharged total")
}

func TestRefundCentsAddUpAcrossParts(t *testing.T) {
	require.EqualValues(t, 72_000_000, mulDiv(100_000_000_000, 72_000_000, 100_000_000_000), "no overflow at $100k in fen")
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	router := ownerRouter(svc)
	ord := paidTestOrder(t, store, nil, Order{OrderNo: "ORD-RF-8", UserID: 8, Provider: "sandbox", AmountMicro: 10_000_000, PayAmountCNYCent: 7201, Currency: "CNY"})
	var total float64
	for i, amount := range []string{"3333333", "3333333", "0"} {
		code, body := refundCall(t, router, ord.OrderNo, fmt.Sprintf(`{"refund_no":"RF-THIRD-%d","amount_micro":%s,"reason":"third"}`, i, amount))
		require.Equal(t, http.StatusOK, code, body)
		total += refundOf(t, body)["amount_cny_cents"].(float64)
	}
	require.EqualValues(t, 7201, total)
}
