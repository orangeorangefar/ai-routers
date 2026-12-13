// 职责: 测试套餐订单核销与退款的衔接：开通和续费都把订阅记进订单，付款后才发现换套餐冲突的订单转入钱包且不记订阅；
//   全额退款时前者结束订阅，后者从钱包扣回且不动现有套餐。
// 关联文件:
//   internal/commercial/store_orders.go
//   internal/commercial/store_subscriptions.go
//   internal/commercial/store_refunds.go

package commercial

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPlanOrderRefund_FollowsWhatSettlementGave(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	const user = 31
	planA, err := store.CreatePlan(ctx, Plan{Slug: "mg-a", NameZh: "A", NameEn: "A", PriceMicro: 10_000_000, DurationDays: 30, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	planB, err := store.CreatePlan(ctx, Plan{Slug: "mg-b", NameZh: "B", NameEn: "B", PriceMicro: 20_000_000, DurationDays: 30, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	planOrder := func(no string, plan *Plan) *Order {
		return paidTestOrder(t, store, nil, Order{
			OrderNo: no, UserID: user, OrderType: OrderTypePlan, PlanID: &plan.ID, Provider: "sandbox",
			AmountMicro: plan.PriceMicro, PayAmountCNYCent: 7200, Currency: "CNY",
		})
	}
	subStatus := func(id int64) string {
		var status string
		require.NoError(t, store.db.QueryRowContext(ctx, `SELECT status FROM commercial_user_subscriptions WHERE id = ?`, id).Scan(&status))
		return status
	}
	refundAll := func(no string) {
		_, replay, err := store.BeginRefund(ctx, refundStart{OrderNo: no, RefundNo: "RF-" + no, Reason: "test", Offline: true})
		require.NoError(t, err)
		require.False(t, replay)
	}

	first := planOrder("ORD-MG-1", planA)
	sub, err := store.GetActiveSubscription(ctx, user, nil)
	require.NoError(t, err)
	require.NotNil(t, sub)
	require.Equal(t, &sub.ID, first.SubscriptionID, "a new subscription is recorded on its order")

	renewal := planOrder("ORD-MG-2", planA)
	renewed, err := store.GetActiveSubscription(ctx, user, nil)
	require.NoError(t, err)
	require.Equal(t, sub.ID, renewed.ID, "the same plan renews in place")
	require.True(t, renewed.ExpiresAt.After(sub.ExpiresAt))
	require.Equal(t, &sub.ID, renewal.SubscriptionID, "a renewal records the subscription it extended")

	// Ordered before plan A was bought, paid after: plan A stays, the payment goes to the wallet.
	switched := planOrder("ORD-MG-3", planB)
	require.Nil(t, switched.SubscriptionID, "a payment credited to the wallet records no subscription")
	require.EqualValues(t, planB.PriceMicro, walletBalance(t, store, user))

	refundAll(switched.OrderNo)
	require.Zero(t, walletBalance(t, store, user), "its refund takes the credits back")
	require.Equal(t, SubStatusActive, subStatus(sub.ID), "and leaves the active plan alone")

	refundAll(renewal.OrderNo)
	require.Equal(t, SubStatusCancelled, subStatus(sub.ID), "a full refund ends the plan, as an Owner cancellation does")
	gone, err := store.GetActiveSubscription(ctx, user, nil)
	require.NoError(t, err)
	require.Nil(t, gone)
}
