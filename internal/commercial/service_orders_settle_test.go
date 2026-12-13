// 职责: 测试回调核销的边界：渠道关闭后已发出的订单凭已保存的密钥照常入账，新下单仍被拒绝。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/store_orders.go

package commercial

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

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
