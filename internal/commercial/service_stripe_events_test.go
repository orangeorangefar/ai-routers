// 职责: 经公开回调路由测试 Stripe 事件：异步付款成功入账、失败置 failed、同一事件 ID 只处理一次、不处理的事件回 200；charge.refunded 同步待定退款、渠道多退时告警；拒付只记事件并告警、不扣款。
// 关联文件:
//   internal/commercial/service_webhook_events.go
//   internal/commercial/service_orders.go
//   internal/commercial/store_webhook_events.go
//   internal/commercial/payment/stripe.go

package commercial

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/commercial/payment"
)

const stripeTestWebhookSecret = "whsec_test_events"

// stripeSessionObject is the Checkout Session of a test order: cs_<order>, paying PaymentIntent pi_<order>.
func stripeSessionObject(orderNo, paymentStatus string, cents int64) string {
	return fmt.Sprintf(`{"id":"cs_%s","payment_intent":"pi_%s","payment_status":%q,"amount_total":%d,"currency":"usd","metadata":{"order_no":%q}}`,
		orderNo, orderNo, paymentStatus, cents, orderNo)
}

// fakeStripe answers the Stripe calls about the test orders' Checkout Sessions. Creating a refund gets no
// answer; the refunds of a PaymentIntent are what refunds holds.
type fakeStripe struct {
	mu      sync.Mutex
	refunds map[string]string // PaymentIntent → its refunds, as JSON list items
}

func (f *fakeStripe) setRefunds(paymentIntent, items string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refunds[paymentIntent] = items
}

// newStripeService returns a service with Stripe enabled and its API at a fakeStripe.
func newStripeService(t *testing.T, store *Store, alertURL string) (*Service, *fakeStripe) {
	t.Helper()
	f := &fakeStripe{refunds: map[string]string{}}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		pi := r.URL.Query().Get("payment_intent")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/refunds":
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/checkout/sessions/cs_"):
			_, _ = io.WriteString(w, stripeSessionObject(strings.TrimPrefix(r.URL.Path, "/v1/checkout/sessions/cs_"), "paid", 1000))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/checkout/sessions" && strings.HasPrefix(pi, "pi_"):
			_, _ = fmt.Fprintf(w, `{"data":[%s]}`, stripeSessionObject(strings.TrimPrefix(pi, "pi_"), "paid", 1000))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/refunds":
			_, _ = fmt.Fprintf(w, `{"data":[%s],"has_more":false}`, f.refunds[pi])
		default:
			assert.Fail(t, "unexpected Stripe call", r.Method+" "+r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(api.Close)
	setGatewayAPIBase(t, "stripe", api.URL)

	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	rs, err := svc.GetSettings(context.Background())
	require.NoError(t, err)
	in := *rs
	in.AlertWebhookURL = alertURL
	in.Payment.StripeEnabled = true
	in.Payment.StripeSecretKey = "sk_test_events"
	in.Payment.StripeWebhookSecret = stripeTestWebhookSecret
	_, err = svc.UpdateSettings(context.Background(), in)
	require.NoError(t, err)
	return svc, f
}

// stripeCallback posts a Stripe event to the webhook, signed as Stripe signs it, and expects it taken.
func stripeCallback(t *testing.T, public *gin.Engine, id, eventType, object string) {
	t.Helper()
	body := fmt.Appendf(nil, `{"id":%q,"object":"event","type":%q,"data":{"object":%s}}`, id, eventType, object)
	ts := time.Now().Unix()
	req := httptest.NewRequest(http.MethodPost, "/commercial/payments/webhook/stripe", bytes.NewReader(body))
	req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", ts, payment.ComputeStripeSignature(ts, body, stripeTestWebhookSecret)))
	w := serve(public, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `{"received":true}`, w.Body.String())
}

// eventResults lists an order's payment events as type:result, newest first.
func eventResults(t *testing.T, admin *gin.Engine, orderNo string) string {
	t.Helper()
	var out []string
	for _, e := range listPaymentEvents(t, admin, orderNo) {
		out = append(out, e.EventType+":"+e.Result)
	}
	return strings.Join(out, ",")
}

func orderStatus(t *testing.T, store *Store, orderNo string) string {
	t.Helper()
	ord, err := store.GetOrderByNo(context.Background(), orderNo)
	require.NoError(t, err)
	return ord.Status
}

func TestStripeAsyncPaymentEvents(t *testing.T) {
	store := newTestStore(t)
	svc, _ := newStripeService(t, store, "")
	public, admin := publicRouter(svc), ownerRouter(svc)
	debit := createTestOrder(t, store, Order{OrderNo: "ORD-STA-1", UserID: 41, Provider: "stripe", AmountMicro: 10_000_000, Currency: "USD"})

	stripeCallback(t, public, "evt_a1", "checkout.session.completed", stripeSessionObject(debit.OrderNo, "unpaid", 1000))
	require.Equal(t, OrderStatusPending, orderStatus(t, store, debit.OrderNo), "a bank debit completes before it is paid")
	for range 2 { // Stripe sends an event again when it missed the answer
		stripeCallback(t, public, "evt_a2", "checkout.session.async_payment_succeeded", stripeSessionObject(debit.OrderNo, "paid", 1000))
	}
	require.Equal(t, OrderStatusPaid, orderStatus(t, store, debit.OrderNo))
	require.EqualValues(t, 10_000_000, walletBalance(t, store, 41))
	require.Equal(t, "callback:credited,callback:unpaid", eventResults(t, admin, debit.OrderNo), "the repeat is not applied again")
	require.Equal(t, "checkout.session.async_payment_succeeded", eventDetail(t, listPaymentEvents(t, admin, debit.OrderNo)[0])["gateway_event"])

	returned := createTestOrder(t, store, Order{OrderNo: "ORD-STA-2", UserID: 42, Provider: "stripe", AmountMicro: 10_000_000, Currency: "USD"})
	stripeCallback(t, public, "evt_b1", "checkout.session.async_payment_failed", stripeSessionObject(returned.OrderNo, "unpaid", 1000))
	require.Equal(t, OrderStatusFailed, orderStatus(t, store, returned.OrderNo))
	events := listPaymentEvents(t, admin, returned.OrderNo)
	require.Equal(t, "callback:failed", eventResults(t, admin, returned.OrderNo))
	require.Equal(t, OrderStatusFailed, eventDetail(t, events[0])["order_status"])
	require.EqualValues(t, 0, walletBalance(t, store, 42))

	// A failure notice never undoes a payment, and a payment that arrives after all still settles.
	stripeCallback(t, public, "evt_a3", "checkout.session.async_payment_failed", stripeSessionObject(debit.OrderNo, "unpaid", 1000))
	require.Equal(t, OrderStatusPaid, orderStatus(t, store, debit.OrderNo))
	stripeCallback(t, public, "evt_b2", "checkout.session.completed", stripeSessionObject(returned.OrderNo, "paid", 1000))
	require.Equal(t, OrderStatusPaid, orderStatus(t, store, returned.OrderNo))

	// A failure notice about another channel's order changes nothing.
	other := createTestOrder(t, store, Order{OrderNo: "ORD-STA-3", UserID: 43, Provider: "easypay", AmountMicro: 10_000_000, PayAmountCNYCent: 7200, Currency: "CNY"})
	stripeCallback(t, public, "evt_c1", "checkout.session.async_payment_failed", stripeSessionObject(other.OrderNo, "unpaid", 1000))
	require.Equal(t, OrderStatusPending, orderStatus(t, store, other.OrderNo))
	require.Equal(t, "callback:rejected", eventResults(t, admin, other.OrderNo))

	// Events this site does not act on are taken and left alone.
	stripeCallback(t, public, "evt_x1", "customer.created", `{"id":"cus_1"}`)
}

func TestStripeChargeRefundedSyncsRefunds(t *testing.T) {
	ctx := context.Background()
	alerts, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc, stripe := newStripeService(t, store, alerts.URL)
	public, admin := publicRouter(svc), ownerRouter(svc)
	alertOf := func() alertMessage {
		var msg alertMessage
		require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
		return msg
	}
	ord := createTestOrder(t, store, Order{OrderNo: "ORD-STR-1", UserID: 51, Provider: "stripe", AmountMicro: 10_000_000, Currency: "USD"})
	stripeCallback(t, public, "evt_p1", "checkout.session.completed", stripeSessionObject(ord.OrderNo, "paid", 1000))

	code, body := refundCall(t, admin, ord.OrderNo, `{"refund_no":"RF-ST-1","amount_micro":4000000,"reason":"r"}`)
	require.Equal(t, http.StatusAccepted, code, "Stripe's answer was lost: %v", body)
	require.Equal(t, "payment_refund_failed", alertOf().Kind)
	require.EqualValues(t, 6_000_000, walletBalance(t, store, 51))

	// Stripe did make it, and says so: the pending refund is looked up and completed.
	stripe.setRefunds("pi_"+ord.OrderNo, `{"id":"re_1","amount":400,"status":"succeeded","metadata":{"refund_no":"RF-ST-1"}}`)
	charge := func(refundedCents int) string {
		return fmt.Sprintf(`{"id":"ch_1","payment_intent":"pi_%s","amount_refunded":%d,"currency":"usd","metadata":{}}`, ord.OrderNo, refundedCents)
	}
	for range 2 {
		stripeCallback(t, public, "evt_r1", "charge.refunded", charge(400))
	}
	r, err := store.GetRefund(ctx, "RF-ST-1")
	require.NoError(t, err)
	require.Equal(t, RefundStatusSucceeded, r.Status)
	require.Equal(t, "re_1", r.ProviderRefundID)
	requireNoHit(t, hits)

	// The rest was refunded in the Stripe dashboard: nothing is taken here without an Owner.
	stripeCallback(t, public, "evt_r2", "charge.refunded", charge(1000))
	msg := alertOf()
	require.Equal(t, "payment_refund_unmatched", msg.Kind)
	require.Equal(t, "stripe", msg.Key)
	require.Equal(t, ord.OrderNo, msg.Payload["order_no"])
	require.EqualValues(t, 1000, msg.Payload["gateway_refunded_cents"])
	require.EqualValues(t, 400, msg.Payload["booked_refund_cents"])
	require.EqualValues(t, 6_000_000, walletBalance(t, store, 51))
	require.Equal(t, "callback:rejected,callback:refunded,refund_query:refunded,refund:error,callback:credited", eventResults(t, admin, ord.OrderNo))

	// A refund of a payment no checkout here made is not this site's business.
	stripeCallback(t, public, "evt_r3", "charge.refunded", `{"id":"ch_2","amount_refunded":500,"currency":"usd"}`)
	requireNoHit(t, hits)
}

func TestStripeDisputeOnlyAlerts(t *testing.T) {
	alerts, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc, _ := newStripeService(t, store, alerts.URL)
	public, admin := publicRouter(svc), ownerRouter(svc)
	ord := createTestOrder(t, store, Order{OrderNo: "ORD-STD-1", UserID: 61, Provider: "stripe", AmountMicro: 10_000_000, Currency: "USD"})
	stripeCallback(t, public, "evt_p1", "checkout.session.completed", stripeSessionObject(ord.OrderNo, "paid", 1000))

	dispute := fmt.Sprintf(`{"id":"dp_1","charge":"ch_1","payment_intent":"pi_%s","amount":1000,"currency":"usd","reason":"fraudulent","status":"needs_response"}`, ord.OrderNo)
	for range 2 {
		stripeCallback(t, public, "evt_d1", "charge.dispute.created", dispute)
	}
	var msg alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
	require.Equal(t, "payment_dispute", msg.Kind)
	require.Equal(t, "stripe", msg.Key)
	require.Equal(t, ord.OrderNo, msg.Payload["order_no"])
	require.Equal(t, "dp_1", msg.Payload["dispute_id"])
	require.Equal(t, "fraudulent", msg.Payload["reason"])
	require.EqualValues(t, 1000, msg.Payload["amount_cents"])
	requireNoHit(t, hits)

	require.Equal(t, "callback:dispute,callback:credited", eventResults(t, admin, ord.OrderNo), "filed once")
	require.Equal(t, OrderStatusPaid, orderStatus(t, store, ord.OrderNo), "the bank may still rule for the merchant")
	require.EqualValues(t, 10_000_000, walletBalance(t, store, 61))
}
