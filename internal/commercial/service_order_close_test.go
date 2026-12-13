// 职责: 测试取消订单（先向渠道关单，渠道说已付就核销，关单失败保持未付，易支付本地取消，已取消订单的迟到付款经回调或轮询照常入账）与 Owner 人工标记已付。
// 关联文件:
//   internal/commercial/service_order_close.go
//   internal/commercial/handlers_orders.go
//   internal/commercial/store_orders.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

// paymentsRouterAs mounts the admin routes with u as the logged-in user.
func paymentsRouterAs(svc *Service, u *ent.User) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	admin := router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), u))
		c.Next()
	})
	NewHandlers(svc).RegisterAdminRoutes(admin)
	return router
}

// paymentsCall sends a JSON request and returns the status and decoded body.
func paymentsCall(t *testing.T, router *gin.Engine, method, path, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	return w.Code, out
}

func TestCancelOrderClosesAtGatewayFirst(t *testing.T) {
	ctx := context.Background()
	gw, srv := newFakeAlipay(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, "")
	buyer := paymentsRouterAs(svc, &ent.User{ID: 71})
	ord, err := svc.CreateOrder(ctx, 71, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	cancelPath := "/admin/commercial/orders/" + ord.OrderNo + "/cancel"

	code, _ := paymentsCall(t, paymentsRouterAs(svc, &ent.User{ID: 72}), http.MethodPost, cancelPath, "")
	require.Equal(t, http.StatusForbidden, code, "only the buyer or an Owner may cancel")

	code, body := paymentsCall(t, buyer, http.MethodPost, cancelPath, "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, paymentResultCancelled, body["result"])
	require.Equal(t, OrderStatusCancelled, body["order"].(map[string]any)["status"])
	require.Equal(t, 1, gw.closesFor(ord.OrderNo))
	events := listPaymentEvents(t, ownerRouter(svc), ord.OrderNo)
	require.Len(t, events, 1)
	require.Equal(t, paymentEventClose, events[0].EventType)
	require.Equal(t, paymentResultCancelled, events[0].Result)
	require.True(t, events[0].Verified, "the gateway confirmed the close")
	require.Equal(t, float64(71), eventDetail(t, events[0])["actor_user_id"])
	logs, _, err := store.ListAuditLogs(ctx, "order.cancel", 10, 0)
	require.NoError(t, err)
	require.Empty(t, logs, "a buyer cancelling their own order is not an admin action")

	// Cancelling again changes nothing and does not bother the gateway.
	code, body = paymentsCall(t, buyer, http.MethodPost, cancelPath, "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, paymentResultCancelled, body["result"])
	require.Equal(t, 1, gw.closesFor(ord.OrderNo))

	// Alipay still takes payment on a page nobody had opened when it was closed. Money that arrives for a
	// cancelled order is credited, never dropped: polling goes on and finds it when the callback is lost.
	gw.set(func(f *fakeAlipay) { f.paid[ord.OrderNo] = yuan(ord.PayAmountCNYCent) })
	setOrderTime(t, store, ord.OrderNo, "created_at", time.Now().Add(-90*time.Second))
	svc.runOrderJobs(ctx)
	got, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, got.Status)
	w, err := store.GetWallet(ctx, 71)
	require.NoError(t, err)
	require.Equal(t, int64(10_000_000), w.BalanceMicro)

	code, _ = paymentsCall(t, buyer, http.MethodPost, cancelPath, "")
	require.Equal(t, http.StatusConflict, code, "a paid order cannot be cancelled")
}

func TestCancelOrderSettlesWhenGatewayHasThePayment(t *testing.T) {
	ctx := context.Background()
	gw, srv := newFakeAlipay(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, "")
	paidFirst, err := svc.CreateOrder(ctx, 73, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	gw.set(func(f *fakeAlipay) { f.paid[paidFirst.OrderNo] = yuan(paidFirst.PayAmountCNYCent) })

	code, body := paymentsCall(t, paymentsRouterAs(svc, &ent.User{ID: 73}), http.MethodPost, "/admin/commercial/orders/"+paidFirst.OrderNo+"/cancel", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, paymentResultCredited, body["result"], "the buyer paid before the close: settle instead")
	require.Equal(t, OrderStatusPaid, body["order"].(map[string]any)["status"])
	w, err := store.GetWallet(ctx, 73)
	require.NoError(t, err)
	require.Equal(t, int64(10_000_000), w.BalanceMicro)
	events := listPaymentEvents(t, ownerRouter(svc), paidFirst.OrderNo)
	require.Len(t, events, 1)
	require.Equal(t, paymentEventClose, events[0].EventType)
	require.Equal(t, paymentResultCredited, events[0].Result)
	require.Equal(t, "ALI-"+paidFirst.OrderNo, eventDetail(t, events[0])["trade_no"])

	// An Owner may cancel anyone's order; that is an admin action and is audited.
	other, err := svc.CreateOrder(ctx, 73, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	code, body = paymentsCall(t, ownerRouter(svc), http.MethodPost, "/admin/commercial/orders/"+other.OrderNo+"/cancel", "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, paymentResultCancelled, body["result"])
	logs, _, err := store.ListAuditLogs(ctx, "order.cancel", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 1)
	require.Equal(t, other.OrderNo, logs[0].TargetID)
	require.Equal(t, 1, logs[0].ActorUserID)
}

func TestCancelOrderKeepsOrderWhenGatewayRefuses(t *testing.T) {
	ctx := context.Background()
	gw, srv := newFakeAlipay(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, "")
	ord, err := svc.CreateOrder(ctx, 74, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	gw.set(func(f *fakeAlipay) { f.fail = true })

	code, body := paymentsCall(t, paymentsRouterAs(svc, &ent.User{ID: 74}), http.MethodPost, "/admin/commercial/orders/"+ord.OrderNo+"/cancel", "")
	require.Equal(t, http.StatusBadGateway, code)
	require.Equal(t, paymentResultError, body["result"])
	require.Contains(t, body["error"], "ACQ.SYSTEM_ERROR")
	got, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, got.Status, "the gateway may still take the payment, so the order stays open")
	events := listPaymentEvents(t, ownerRouter(svc), ord.OrderNo)
	require.Len(t, events, 1)
	require.Equal(t, paymentResultError, events[0].Result)
	require.False(t, events[0].Verified)
}

func TestCancelOrderWithoutGatewayClose(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := newEasyPayService(t, store, "")
	ord, err := svc.CreateOrder(ctx, 75, CreateOrderInput{AmountUSD: 20, Provider: "easypay", PayChannel: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)

	// EasyPay cannot close orders: the order is cancelled here only.
	cancelled, result, err := svc.CancelOrder(ctx, 75, false, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, paymentResultCancelled, result)
	require.Equal(t, OrderStatusCancelled, cancelled.Status)
	events := listPaymentEvents(t, ownerRouter(svc), ord.OrderNo)
	require.Len(t, events, 1)
	require.False(t, events[0].Verified)
	require.Equal(t, "cannot close", eventDetail(t, events[0])["gateway"])

	// Its payment page stayed open and the buyer paid anyway: the callback credits it.
	res, err := svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback(testEasyPayKey, ord.OrderNo, yuan(ord.PayAmountCNYCent), "TRADE_SUCCESS"), nil)
	require.NoError(t, err)
	require.True(t, res.Paid)
	got, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, got.Status)
	w, err := store.GetWallet(ctx, 75)
	require.NoError(t, err)
	require.Equal(t, int64(20_000_000), w.BalanceMicro)

	_, _, err = svc.CancelOrder(ctx, 75, false, "ORD-MISSING")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestSandboxPayRefusesCancelledOrders(t *testing.T) {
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
	ord, err := svc.CreateOrder(ctx, 76, CreateOrderInput{AmountUSD: 5, Provider: "sandbox"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)

	_, result, err := svc.CancelOrder(ctx, 76, false, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, paymentResultCancelled, result)
	code, _ := paymentsCall(t, paymentsRouterAs(svc, &ent.User{ID: 76}), http.MethodPost, "/admin/commercial/orders/"+ord.OrderNo+"/sandbox-pay", "")
	require.Equal(t, http.StatusGone, code, "sandbox-pay starts a payment, which a cancelled order no longer takes")
}

func TestAdminMarkOrderPaid(t *testing.T) {
	ctx := context.Background()
	_, srv := newFakeAlipay(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, "")
	router := ownerRouter(svc)
	ord, err := svc.CreateOrder(ctx, 77, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	path := "/admin/commercial/manage/orders/" + ord.OrderNo + "/mark-paid"

	for _, body := range []string{
		`{"provider_trade_no":"2026121322000777"}`,
		`{"note":"found in the Alipay merchant portal"}`,
		`{"provider_trade_no":"  ","note":"x"}`,
	} {
		code, _ := paymentsCall(t, router, http.MethodPost, path, body)
		require.Equal(t, http.StatusBadRequest, code, body)
	}

	const note = "Callback and query both failed; matched in the Alipay merchant portal"
	code, body := paymentsCall(t, router, http.MethodPost, path, `{"provider_trade_no":"2026121322000777","note":"`+note+`"}`)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, paymentResultCredited, body["result"])
	paid := body["order"].(map[string]any)
	require.Equal(t, OrderStatusPaid, paid["status"])
	require.Equal(t, "2026121322000777", paid["provider_trade_no"])
	w, err := store.GetWallet(ctx, 77)
	require.NoError(t, err)
	require.Equal(t, int64(10_000_000), w.BalanceMicro)

	events := listPaymentEvents(t, router, ord.OrderNo)
	require.Len(t, events, 1)
	require.Equal(t, paymentEventManual, events[0].EventType)
	require.False(t, events[0].Verified, "the Owner's word, not the gateway's")
	d := eventDetail(t, events[0])
	require.Equal(t, note, d["note"])
	require.Equal(t, float64(1), d["actor_user_id"])
	logs, _, err := store.ListAuditLogs(ctx, "order.mark_paid", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 1)
	require.Equal(t, ord.OrderNo, logs[0].TargetID)
	require.Contains(t, string(logs[0].Detail), "2026121322000777")

	code, body = paymentsCall(t, router, http.MethodPost, path, `{"provider_trade_no":"2026121322000777","note":"again"}`)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, paymentResultAlreadyPaid, body["result"])
	w, err = store.GetWallet(ctx, 77)
	require.NoError(t, err)
	require.Equal(t, int64(10_000_000), w.BalanceMicro, "marking twice credits once")

	// One gateway payment cannot settle a second order.
	second, err := svc.CreateOrder(ctx, 77, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	code, body = paymentsCall(t, router, http.MethodPost, "/admin/commercial/manage/orders/"+second.OrderNo+"/mark-paid",
		`{"provider_trade_no":" 2026121322000777 ","note":"pasted twice"}`)
	require.Equal(t, http.StatusConflict, code)
	require.Contains(t, body["error"], ord.OrderNo)
	got, err := store.GetOrderByNo(ctx, second.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, got.Status)
	require.Empty(t, listPaymentEvents(t, router, second.OrderNo))
	w, err = store.GetWallet(ctx, 77)
	require.NoError(t, err)
	require.Equal(t, int64(10_000_000), w.BalanceMicro)

	sbx := createTestOrder(t, store, Order{OrderNo: "ORD-SBX-MANUAL", UserID: 77, Provider: "sandbox", AmountMicro: 1_000_000, Currency: "CNY"})
	code, _ = paymentsCall(t, router, http.MethodPost, "/admin/commercial/manage/orders/"+sbx.OrderNo+"/mark-paid", `{"provider_trade_no":"X","note":"y"}`)
	require.Equal(t, http.StatusBadRequest, code)
	code, _ = paymentsCall(t, router, http.MethodPost, "/admin/commercial/manage/orders/ORD-MISSING/mark-paid", `{"provider_trade_no":"X","note":"y"}`)
	require.Equal(t, http.StatusNotFound, code)
}
