// 职责: 测试核销边界：渠道关闭后和订单过期后的付款照常入账（套餐已删则充进钱包），过期任务、沙箱拒付过期单与下单传过期时间。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/store_orders.go
//   internal/commercial/service_order_jobs.go

package commercial

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// testRSAKeyPEM returns a fresh RSA key pair as PKCS#8 and PKIX PEM.
func testRSAKeyPEM(t *testing.T) (privPEM, pubPEM string, priv *rsa.PrivateKey) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	require.NoError(t, err)
	pub, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub})), priv
}

func TestCallbackSettlesAfterChannelSwitchedOff(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := newEasyPayService(t, store, "")
	_, err := store.EnsureWallet(ctx, 41, 0, nil)
	require.NoError(t, err)

	placed, err := svc.CreateOrder(ctx, 41, CreateOrderInput{AmountUSD: 20, Provider: "easypay", PayChannel: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	require.Equal(t, int64(14400), placed.PayAmountCNYCent)

	// The operator switches EasyPay off while the user is still paying.
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	off := *rs
	off.Payment.EasyPayEnabled = false
	_, err = svc.UpdateSettings(ctx, off)
	require.NoError(t, err)

	_, err = svc.CreateOrder(ctx, 41, CreateOrderInput{AmountUSD: 20, Provider: "easypay"}, "https://gw.example.com", "1.2.3.4")
	require.ErrorIs(t, err, ErrProviderDisabled, "new orders still need the channel switched on")

	res, err := svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback(testEasyPayKey, placed.OrderNo, "144.00", "TRADE_SUCCESS"), nil)
	require.NoError(t, err)
	require.True(t, res.Paid)
	paid, err := store.GetOrderByNo(ctx, placed.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, paid.Status)
	w, err := store.GetWallet(ctx, 41)
	require.NoError(t, err)
	require.Equal(t, int64(20_000_000), w.BalanceMicro)

	// Without the verification key nothing can be verified, switched on or not.
	other := createTestOrder(t, store, Order{
		OrderNo: "ORD-NOKEY-1", UserID: 41, Provider: "easypay", PayChannel: "alipay",
		AmountMicro: 20_000_000, PayAmountCNYCent: 14400, Currency: "CNY",
	})
	nokey := off
	nokey.Payment.EasyPayKey = ""
	_, err = svc.UpdateSettings(ctx, nokey)
	require.NoError(t, err)
	_, err = svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback(testEasyPayKey, other.OrderNo, "144.00", "TRADE_SUCCESS"), nil)
	require.ErrorContains(t, err, "secret key not configured")
	pending, err := store.GetOrderByNo(ctx, other.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, pending.Status)
}

func TestLatePaymentSettlesExpiredOrder(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := newEasyPayService(t, store, "")
	abandoned := createTestOrder(t, store, Order{
		OrderNo: "ORD-LATE-1", UserID: 51, Provider: "easypay", PayChannel: "alipay",
		AmountMicro: 20_000_000, PayAmountCNYCent: 14400, Currency: "CNY",
		ExpiresAt: time.Now().UTC().Add(-48 * time.Hour),
	})
	fresh := createTestOrder(t, store, Order{
		OrderNo: "ORD-LATE-2", UserID: 51, Provider: "easypay", PayChannel: "alipay",
		AmountMicro: 20_000_000, PayAmountCNYCent: 14400, Currency: "CNY",
	})

	svc.runOrderJobs(ctx)
	got, err := store.GetOrderByNo(ctx, abandoned.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusExpired, got.Status)
	got, err = store.GetOrderByNo(ctx, fresh.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, got.Status)

	// The user pays the abandoned order two days later: the money lands.
	for range 2 {
		_, err = svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback(testEasyPayKey, abandoned.OrderNo, "144.00", "TRADE_SUCCESS"), nil)
		require.NoError(t, err)
	}
	got, err = store.GetOrderByNo(ctx, abandoned.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, got.Status)
	w, err := store.GetWallet(ctx, 51)
	require.NoError(t, err)
	require.Equal(t, int64(20_000_000), w.BalanceMicro, "credited once")

	n, err := store.ExpireOrders(ctx, time.Now().UTC())
	require.NoError(t, err)
	require.Zero(t, n, "paid and unexpired orders stay as they are")
}

func TestLatePaymentForDeletedPlanCreditsWallet(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := newEasyPayService(t, store, "")
	plan, err := store.CreatePlan(ctx, Plan{Slug: "gone", NameZh: "删", NameEn: "Gone", PriceMicro: 9_000_000, DurationDays: 30, Enabled: true})
	require.NoError(t, err)
	ord := createTestOrder(t, store, Order{
		OrderNo: "ORD-PLAN-LATE", UserID: 52, OrderType: OrderTypePlan, PlanID: &plan.ID, Provider: "easypay", PayChannel: "alipay",
		AmountMicro: 9_000_000, PayAmountCNYCent: 6480, Currency: "CNY", ExpiresAt: time.Now().UTC().Add(-time.Hour),
	})

	_, err = store.ExpireOrders(ctx, time.Now().UTC())
	require.NoError(t, err)
	require.NoError(t, store.DeletePlan(ctx, plan.ID), "an expired order no longer pins its plan")

	_, err = svc.HandlePaymentWebhook(ctx, "easypay", easyPayCallback(testEasyPayKey, ord.OrderNo, "64.80", "TRADE_SUCCESS"), nil)
	require.NoError(t, err)
	got, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, got.Status)
	w, err := store.GetWallet(ctx, 52)
	require.NoError(t, err)
	require.Equal(t, int64(9_000_000), w.BalanceMicro)
	sub, err := store.GetActiveSubscription(ctx, 52, nil)
	require.NoError(t, err)
	require.Nil(t, sub)
}

func TestSandboxPayStillRefusesExpiredOrders(t *testing.T) {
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
	ord := createTestOrder(t, store, Order{
		OrderNo: "ORD-SBX-OLD", UserID: 53, Provider: "sandbox", PayChannel: "sandbox",
		AmountMicro: 1_000_000, Currency: "CNY", ExpiresAt: time.Now().UTC().Add(-time.Minute),
	})

	_, _, err = svc.CompleteSandboxOrder(ctx, 53, false, ord.OrderNo)
	require.ErrorIs(t, err, ErrOrderExpired)
	_, err = store.ExpireOrders(ctx, time.Now().UTC())
	require.NoError(t, err)
	_, _, err = svc.CompleteSandboxOrder(ctx, 53, false, ord.OrderNo)
	require.ErrorIs(t, err, ErrOrderExpired)
}

func TestCreateOrderSendsExpiryToGateway(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	privPEM, _, _ := testRSAKeyPEM(t)
	_, alipayPubPEM, _ := testRSAKeyPEM(t) // Alipay's own key pair, not the app's
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.Payment.AlipayEnabled = true
	in.Payment.AlipayAppID = "2026000"
	in.Payment.AlipayPrivateKey = privPEM
	in.Payment.AlipayPublicKey = alipayPubPEM
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)

	ord, err := svc.CreateOrder(ctx, 54, CreateOrderInput{AmountUSD: 10, Provider: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(30*time.Minute), ord.ExpiresAt, time.Minute)
	u, err := url.Parse(ord.PayURL)
	require.NoError(t, err)
	var biz map[string]any
	require.NoError(t, json.Unmarshal([]byte(u.Query().Get("biz_content")), &biz))
	require.Equal(t, ord.ExpiresAt.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05"), biz["time_expire"])
}
