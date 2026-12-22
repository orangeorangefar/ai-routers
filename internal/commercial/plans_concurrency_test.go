// 职责: 并发跑同一用户的套餐订单核销、钱包购买、按量结算、按次扣费和估算结算，检查只留一个有效订阅、余额与账变一致、不死锁。
// 关联文件:
//   internal/commercial/store_subscriptions.go
//   internal/commercial/store_orders.go
//   internal/commercial/store_settlement.go
//   internal/commercial/store_charges.go
// 注意事项:
//   SQLite 下商业连接池只有一个连接，这些测试串行执行；设置 AXONHUB_COMMERCIAL_TEST_PG_DSN 或 _MYSQL_DSN 后才真正并发。

package commercial

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// runConcurrently starts every fn at once and returns their errors in order.
func runConcurrently(fns ...func() error) []error {
	start := make(chan struct{})
	errs := make([]error, len(fns))
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Go(func() {
			<-start
			errs[i] = fn()
		})
	}
	close(start)
	wg.Wait()
	return errs
}

func activeSubscriptionCount(t *testing.T, store *Store, userID int) int {
	t.Helper()
	var n int
	require.NoError(t, store.db.QueryRow(store.rebind(`SELECT COUNT(*) FROM commercial_user_subscriptions WHERE user_id = ? AND status = ?`),
		userID, SubStatusActive).Scan(&n))
	return n
}

// requireLedgerAddsUp checks that userID's balance is what its ledger entries add up to.
func requireLedgerAddsUp(t *testing.T, store *Store, userID int) {
	t.Helper()
	var sum int64
	require.NoError(t, store.db.QueryRow(store.rebind(`SELECT COALESCE(SUM(delta_micro), 0) FROM commercial_ledger_entries WHERE user_id = ?`),
		userID).Scan(&sum))
	require.Equal(t, sum, walletBalance(t, store, userID), "user %d", userID)
}

// pendingPlanOrder files an unpaid order of userID for plan and returns its number.
func pendingPlanOrder(t *testing.T, store *Store, userID int, plan *Plan, orderNo string) string {
	t.Helper()
	_, err := store.CreateOrder(t.Context(), Order{
		OrderNo: orderNo, UserID: userID, OrderType: OrderTypePlan, PlanID: &plan.ID, Provider: "easypay", PayChannel: "alipay",
		AmountMicro: plan.PriceMicro, Currency: "USD", Status: OrderStatusPending,
	})
	require.NoError(t, err)
	return orderNo
}

// Two payments of one user settling at once must not both start a subscription: settling locks the payer's wallet
// before it looks for the active plan.
func TestPlanOrders_ConcurrentPaymentsKeepOneSubscription(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	p, err := store.CreatePlan(ctx, Plan{Slug: "p", PriceMicro: 2_000_000, DurationDays: 30, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	q, err := store.CreatePlan(ctx, Plan{Slug: "q", PriceMicro: 1_000_000, DurationDays: 7, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)

	// User 31 pays eight orders for p at once; user 32 pays four for p and four for q.
	const orders = 8
	var settle []func() error
	for i := range orders {
		for user, plan := range map[int]*Plan{31: p, 32: []*Plan{p, q}[i%2]} {
			no := pendingPlanOrder(t, store, user, plan, fmt.Sprintf("ORD-%d-%d", user, i))
			settle = append(settle, func() error {
				_, _, err := store.CompleteOrderPaid(ctx, no, "TX-"+no, nil)
				return err
			})
		}
	}
	for _, err := range runConcurrently(settle...) {
		require.NoError(t, err)
	}

	// One subscription, renewed by every other order.
	require.Equal(t, 1, activeSubscriptionCount(t, store, 31))
	sub, err := store.GetActiveSubscription(ctx, 31, nil)
	require.NoError(t, err)
	require.EqualValues(t, orders*p.PriceMicro, sub.PaidMicro)
	require.Equal(t, orders*30*24*time.Hour, sub.ExpiresAt.Sub(sub.StartedAt))
	var renewing int
	require.NoError(t, store.db.QueryRow(store.rebind(`SELECT COUNT(*) FROM commercial_orders WHERE user_id = ? AND subscription_id = ?`),
		31, sub.ID).Scan(&renewing))
	require.Equal(t, orders, renewing)

	// The plan settled first holds; the orders for the other one went to the wallet.
	require.Equal(t, 1, activeSubscriptionCount(t, store, 32))
	sub, err = store.GetActiveSubscription(ctx, 32, nil)
	require.NoError(t, err)
	held, other := p, q
	if sub.PlanID == q.ID {
		held, other = q, p
	}
	require.EqualValues(t, orders/2*held.PriceMicro, sub.PaidMicro)
	require.EqualValues(t, orders/2*other.PriceMicro, walletBalance(t, store, 32))
	requireLedgerAddsUp(t, store, 32)
}

// Every path that charges or changes a plan locks the wallet row before the subscription row. A path taking them the
// other way round deadlocks against the rest on PostgreSQL and MySQL, which abort one of the transactions.
func TestPlanAndUsagePaths_LockTheWalletBeforeTheSubscription(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "lock-order", PriceMicro: 1_000_000, DurationDays: 30, DailyQuotaMicro: 1_000_000_000, Enabled: true})
	require.NoError(t, err)
	const inviter, user = 40, 41
	inviterID := inviter
	_, err = store.EnsureWallet(ctx, inviter, 0, nil)
	require.NoError(t, err)
	_, err = store.EnsureWallet(ctx, user, 0, &inviterID)
	require.NoError(t, err)
	fund(t, store, user, 100_000_000)
	_, _, err = store.SubscribeFromWallet(ctx, user, plan.ID, nil)
	require.NoError(t, err)
	day := quotaDay(nil, time.Now())

	// Estimates the plan paid, whose usage then arrives: settling it gives the plan its quota back first.
	const n = 8
	for i := range n {
		id, inserted, err := store.InsertPendingEstimate(ctx, RequestCharge{
			Key: requestChargeKey(100+i, ""), RequestID: 100 + i, UserID: user, ModelID: "m", RetailChargeMicro: 10_000,
		}, time.Now())
		require.NoError(t, err)
		require.True(t, inserted)
		c, charged, err := store.ChargeDueEstimate(ctx, id, day, nil)
		require.NoError(t, err)
		require.True(t, charged)
		require.Positive(t, c.SubDeductedMicro)
		require.Zero(t, c.WalletDeductedMicro)
	}

	rs := &RuntimeSettings{InviteRebateEnabled: true, InviteRebateMode: "percent", InviteRebatePercent: 10}
	var paths []func() error
	for i := range n {
		no := pendingPlanOrder(t, store, user, plan, fmt.Sprintf("ORD-LOCK-%d", i))
		paths = append(
			paths,
			func() error { // late usage of an estimate
				_, err := store.SettleUsage(ctx, UsageSettlement{
					UsageLogID: 1000 + i, RequestID: 100 + i, UserID: user,
					ModelID: "m", RequestModel: "m", RetailChargeMicro: 12_000, SpendDay: day,
				})
				return err
			},
			func() error {
				_, err := store.SettleUsage(ctx, UsageSettlement{
					UsageLogID: 2000 + i, RequestID: 200 + i, UserID: user,
					ModelID: "m", RequestModel: "m", RetailChargeMicro: 10_000, SpendDay: day,
				})
				return err
			},
			func() error {
				_, _, err := store.ChargeRequest(ctx, RequestCharge{
					Key: requestChargeKey(300+i, ""), Kind: chargeKindPerCall,
					RequestID: 300 + i, UserID: user, ModelID: "m", RetailChargeMicro: 5_000, SpendDay: day,
				})
				return err
			},
			func() error {
				_, _, err := store.CompleteOrderPaid(ctx, no, "TX-"+no, rs)
				return err
			},
			func() error {
				_, _, err := store.SubscribeFromWallet(ctx, user, plan.ID, nil)
				return err
			},
			func() error { // the inviter's own usage, while the payments above pay it rebates
				_, err := store.SettleUsage(ctx, UsageSettlement{
					UsageLogID: 4000 + i, UserID: inviter,
					ModelID: "m", RequestModel: "m", RetailChargeMicro: 1_000, SpendDay: day,
				})
				return err
			},
		)
	}
	for _, err := range runConcurrently(paths...) {
		require.NoError(t, err)
	}

	require.Equal(t, 1, activeSubscriptionCount(t, store, user))
	sub, err := store.GetActiveSubscription(ctx, user, nil)
	require.NoError(t, err)
	require.EqualValues(t, (1+2*n)*plan.PriceMicro, sub.PaidMicro)
	// The plan paid all usage: n estimates replaced by their actual cost, n settlements and n per-call charges.
	require.EqualValues(t, n*(12_000+10_000+5_000), sub.DailyUsedMicro)
	requireLedgerAddsUp(t, store, user)
	requireLedgerAddsUp(t, store, inviter)
}
