// 职责: 测试 Stripe Webhook 事件解析：付款完成与异步付款成败、过期、charge.refunded 与 charge.dispute.created 经 PaymentIntent/Charge 反查订单号、不处理的事件类型忽略，以及反查失败时报错让 Stripe 重发。
// 关联文件:
//   internal/commercial/payment/stripe.go
//   internal/commercial/payment/provider.go

package payment

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testStripeWebhookSecret = "whsec_test_events"

// verifyStripeEvent signs a Stripe event the way Stripe does and has p verify it.
func verifyStripeEvent(p *StripeProvider, id, eventType, object string) (*NotifyResult, error) {
	body := fmt.Appendf(nil, `{"id":%q,"object":"event","type":%q,"data":{"object":%s}}`, id, eventType, object)
	ts := time.Now().Unix()
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", ts, ComputeStripeSignature(ts, body, testStripeWebhookSecret)))
	return p.VerifyNotify(req, body)
}

func TestStripeWebhookEvents(t *testing.T) {
	var lookups atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		assert.Equal(t, "Bearer sk_test_events", r.Header.Get("Authorization"))
		switch r.URL.Path + "?" + r.URL.RawQuery {
		case "/v1/checkout/sessions?limit=1&payment_intent=pi_ours":
			_, _ = w.Write([]byte(`{"data":[{"id":"cs_9","client_reference_id":"ORD-ST-9","metadata":{"order_no":"ORD-ST-9"}}]}`))
		case "/v1/checkout/sessions?limit=1&payment_intent=pi_other":
			_, _ = w.Write([]byte(`{"data":[]}`))
		case "/v1/charges/ch_old?":
			_, _ = w.Write([]byte(`{"id":"ch_old","payment_intent":"pi_ours","metadata":{}}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"down"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	p := &StripeProvider{SecretKey: "sk_test_events", WebhookSecret: testStripeWebhookSecret, APIBaseURL: srv.URL}
	verify := func(id, eventType, object string) *NotifyResult {
		t.Helper()
		res, err := verifyStripeEvent(p, id, eventType, object)
		require.NoError(t, err, eventType)
		require.Equal(t, id, res.EventID)
		require.Equal(t, eventType, res.EventType)
		require.JSONEq(t, `{"received":true}`, res.AckBody)
		return res
	}
	session := func(status string) string {
		return fmt.Sprintf(`{"id":"cs_1","payment_intent":"pi_1","payment_status":%q,"amount_total":1000,"currency":"usd","metadata":{"order_no":"ORD-ST-1"}}`, status)
	}

	res := verify("evt_1", "checkout.session.completed", session("paid"))
	require.True(t, res.Paid)
	require.Equal(t, "", res.Kind)
	require.Equal(t, int64(1000), res.PaidAmountCents)
	res = verify("evt_2", "checkout.session.completed", session("unpaid"))
	require.False(t, res.Paid, "a bank debit completes before it is paid")
	res = verify("evt_3", "checkout.session.async_payment_succeeded", session("paid"))
	require.True(t, res.Paid)
	require.Equal(t, "ORD-ST-1", res.OrderNo)
	res = verify("evt_4", "checkout.session.async_payment_failed", session("unpaid"))
	require.Equal(t, NotifyPaymentFailed, res.Kind)
	require.False(t, res.Paid)
	require.Equal(t, "ORD-ST-1", res.OrderNo)
	require.Equal(t, "cs_1", res.ProviderTradeNo)
	res = verify("evt_5", "checkout.session.expired", session("unpaid"))
	require.Equal(t, "", res.Kind)
	require.False(t, res.Paid)
	require.Zero(t, lookups.Load(), "session events name their order")

	res = verify("evt_6", "charge.refunded", `{"id":"ch_1","payment_intent":"pi_x","amount_refunded":400,"currency":"usd","metadata":{"order_no":"ORD-ST-1"}}`)
	require.Equal(t, NotifyChargeRefunded, res.Kind)
	require.Equal(t, "ORD-ST-1", res.OrderNo)
	require.Equal(t, int64(400), res.RefundedCents)
	require.Equal(t, "ch_1", res.ProviderTradeNo)
	require.Zero(t, lookups.Load(), "the charge's metadata names the order")
	res = verify("evt_7", "charge.refunded", `{"id":"ch_9","payment_intent":"pi_ours","amount_refunded":1000,"currency":"usd","metadata":{}}`)
	require.Equal(t, "ORD-ST-9", res.OrderNo, "found through the Checkout Session of the PaymentIntent")
	res = verify("evt_8", "charge.refunded", `{"id":"ch_2","payment_intent":"pi_other","amount_refunded":1000,"currency":"usd"}`)
	require.Equal(t, NotifyChargeRefunded, res.Kind)
	require.Equal(t, "", res.OrderNo, "a payment no checkout of this site made")

	res = verify("evt_9", "charge.dispute.created",
		`{"id":"dp_1","charge":"ch_9","payment_intent":"pi_ours","amount":1000,"currency":"usd","reason":"fraudulent","status":"needs_response","metadata":{}}`)
	require.Equal(t, NotifyDispute, res.Kind)
	require.Equal(t, "ORD-ST-9", res.OrderNo)
	require.Equal(t, &Dispute{ID: "dp_1", ChargeID: "ch_9", AmountCents: 1000, Currency: "USD", Reason: "fraudulent", Status: "needs_response"}, res.Dispute)
	res = verify("evt_10", "charge.dispute.created", `{"id":"dp_2","charge":"ch_old","amount":500,"currency":"usd","reason":"general","status":"needs_response"}`)
	require.Equal(t, "ORD-ST-9", res.OrderNo, "older API versions leave out the PaymentIntent: found through the charge")

	before := lookups.Load()
	res = verify("evt_11", "customer.created", `{"id":"cus_1"}`)
	require.Equal(t, NotifyIgnored, res.Kind)
	require.Equal(t, before, lookups.Load())

	_, err := verifyStripeEvent(p, "evt_12", "charge.refunded", `{"id":"ch_3","payment_intent":"pi_broken","amount_refunded":1}`)
	require.ErrorContains(t, err, "stripe checkout session lookup", "Stripe sends the event again later")
}
