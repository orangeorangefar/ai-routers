// 职责: 测试订阅的套餐快照：改价、改额度、改白名单、下架都不影响已购订阅；套餐按购买时的售价倍率消耗额度（准入同口径）；
//   迁移按套餐回填旧订阅且可重复执行，没有快照的行回退到套餐当前条款。
// 关联文件:
//   internal/commercial/store_subscriptions.go
//   internal/commercial/store_plans.go
//   internal/commercial/store_settlement.go
//   internal/commercial/billing.go

package commercial

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func settle(t *testing.T, store *Store, usageLogID, userID int, model string, upstream, retail, retailPPM int64) (sub, wallet int64) {
	t.Helper()
	st, err := store.SettleUsage(context.Background(), UsageSettlement{
		UsageLogID: usageLogID, RequestID: usageLogID, UserID: userID, ModelID: model, RequestModel: model,
		UpstreamCostMicro: upstream, RetailChargeMicro: retail, RetailMultiplierPPM: retailPPM,
	})
	require.NoError(t, err)
	return st.SubDeductedMicro, st.WalletDeductedMicro
}

func TestSubscriptionSnapshot_PlanEditsDoNotReachBuyers(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	plan, err := store.CreatePlan(ctx, Plan{
		Slug: "snap", NameZh: "快照", NameEn: "Snap", PriceMicro: 5_000_000, DurationDays: 30,
		DailyQuotaMicro: 1_000_000, MonthlyQuotaMicro: 3_000_000, AllowedModels: []string{"m-*"}, Enabled: true,
	})
	require.NoError(t, err)
	fund(t, store, 1, 15_000_000)
	_, _, err = store.SubscribeFromWallet(ctx, 1, plan.ID, &RuntimeSettings{SellPriceMultiplier: 1.2})
	require.NoError(t, err)

	plan.Slug, plan.NameEn, plan.PriceMicro, plan.DurationDays = "snap-v2", "Snap v2", 50_000_000, 7
	plan.DailyQuotaMicro, plan.MonthlyQuotaMicro, plan.AllowedModels, plan.Enabled = 100_000, 200_000, []string{"other"}, false
	_, err = store.UpdatePlan(ctx, *plan)
	require.NoError(t, err)

	sub, err := store.GetActiveSubscription(ctx, 1, nil)
	require.NoError(t, err)
	require.Equal(t, "snap", sub.PlanSlug)
	require.Equal(t, "Snap", sub.PlanNameEn)
	require.EqualValues(t, 5_000_000, sub.PriceMicro)
	require.EqualValues(t, 5_000_000, sub.PaidMicro)
	require.Equal(t, 30, sub.PeriodDays)
	require.EqualValues(t, 1_000_000, sub.DailyQuotaMicro)
	require.EqualValues(t, 3_000_000, sub.PeriodQuotaMicro)
	require.EqualValues(t, 3_000_000, sub.MonthlyQuotaMicro)
	require.Equal(t, []string{"m-*"}, sub.AllowedModels)
	require.EqualValues(t, 1_200_000, sub.SellMultiplierPPM)
	require.EqualValues(t, 1_000_000, SubscriptionRemainingMicro(sub))

	// Settlement reads the snapshot: the new whitelist and the new daily quota would refuse this charge.
	subPaid, walletPaid := settle(t, store, 1, 1, "m-1", 500_000, 600_000, 1_200_000)
	require.EqualValues(t, 600_000, subPaid)
	require.Zero(t, walletPaid)
	subPaid, walletPaid = settle(t, store, 2, 1, "m-1", 500_000, 600_000, 1_200_000)
	require.EqualValues(t, 400_000, subPaid, "the daily quota bought, $1, is spent")
	require.EqualValues(t, 200_000, walletPaid)
	subPaid, _ = settle(t, store, 3, 1, "other", 100, 120, 1_200_000)
	require.Zero(t, subPaid, "the whitelist bought does not cover the new one")
}

func TestSubscriptionSnapshot_PlanSpendsQuotaAtItsMultiplier(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "mult", PriceMicro: 1_000_000, DurationDays: 30, MonthlyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 2, 1_000_000)
	_, _, err = store.SubscribeFromWallet(ctx, 2, plan.ID, &RuntimeSettings{SellPriceMultiplier: 1.0})
	require.NoError(t, err)

	// The sell multiplier went up to 1.5 since: $0.20 upstream retails at $0.30, the plan spends $0.20 of quota.
	subPaid, walletPaid := settle(t, store, 1, 2, "m", 200_000, 300_000, 1_500_000)
	require.EqualValues(t, 200_000, subPaid)
	require.Zero(t, walletPaid)
	// A flat rate (fallback, per call, estimate) spends its face value.
	subPaid, _ = settle(t, store, 2, 2, "m", 0, 100_000, 0)
	require.EqualValues(t, 100_000, subPaid)
	// $0.70 of quota left pays for $1.05 of a $1.50 charge; the wallet pays the rest.
	subPaid, walletPaid = settle(t, store, 3, 2, "m", 1_000_000, 1_500_000, 1_500_000)
	require.EqualValues(t, 700_000, subPaid)
	require.EqualValues(t, 450_000, walletPaid)
	require.EqualValues(t, -450_000, walletBalance(t, store, 2))

	var spent int64
	require.NoError(t, store.db.QueryRow(`SELECT COALESCE(SUM(spent_micro), 0) FROM commercial_daily_spend WHERE user_id = 2`).Scan(&spent))
	require.Zero(t, spent, "these settlements carry no spend day")

	sub := &UserSubscription{SellMultiplierPPM: 1_000_000}
	require.EqualValues(t, 1_050_000, sub.retailCovered(700_000, 1_500_000))
	require.EqualValues(t, 700_000, sub.retailCovered(700_000, 1_000_000))
	require.EqualValues(t, 700_000, (&UserSubscription{}).retailCovered(700_000, 1_500_000), "no snapshot: the current multiplier")
	require.EqualValues(t, 700_000, (*UserSubscription)(nil).retailCovered(700_000, 1_500_000))
}

// Admission counts plan quota at the multiplier the plan spends it at, so a plan bought cheaper still admits what it pays for.
func TestBillingMiddleware_AdmitsWhatThePlanPaysAtItsMultiplier(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, store := newEstimateService(t, time.Hour)
	ctx := t.Context()
	plan, err := store.CreatePlan(ctx, Plan{Slug: "cheap", PriceMicro: 1_000_000, DurationDays: 30, MonthlyQuotaMicro: 30_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 3, 1_000_000)
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.SellPriceMultiplier = 1.0 })
	_, _, err = svc.SubscribePlanFromWallet(ctx, 3, plan.ID)
	require.NoError(t, err)
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.SellPriceMultiplier = 1.2 })

	// The request reserves $0.0312 at 1.2; $0.03 of quota bought at 1.0 pays for $0.036 of it.
	require.Equal(t, http.StatusNoContent, admit(svc, 3).Code)

	plan2, err := store.CreatePlan(ctx, Plan{Slug: "same", PriceMicro: 1_000_000, DurationDays: 30, MonthlyQuotaMicro: 30_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 4, 1_000_000)
	_, _, err = svc.SubscribePlanFromWallet(ctx, 4, plan2.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusPaymentRequired, admit(svc, 4).Code, "bought at 1.2, $0.03 of quota falls short")
}

func TestSubscriptionSnapshot_MigrationBackfillsOldSubscriptions(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	plan, err := store.CreatePlan(ctx, Plan{
		Slug: "legacy", NameEn: "Legacy", PriceMicro: 2_000_000, DurationDays: 30,
		DailyQuotaMicro: 500_000, AllowedModels: []string{"m"}, Enabled: true,
	})
	require.NoError(t, err)
	now := time.Now().UTC()
	// A subscription written before snapshots existed, or by an older release during a rolling deploy.
	_, err = store.db.Exec(store.rebind(`INSERT INTO commercial_user_subscriptions
		(user_id, plan_id, status, started_at, expires_at, daily_used_micro, daily_reset_at, period_used_micro, created_at, updated_at)
		VALUES (5, ?, 'active', ?, ?, 0, ?, 0, ?, ?)`), plan.ID, now, now.Add(24*time.Hour), now.Add(time.Hour), now, now)
	require.NoError(t, err)

	sub, err := store.GetActiveSubscription(ctx, 5, nil)
	require.NoError(t, err)
	require.EqualValues(t, 500_000, sub.DailyQuotaMicro, "no snapshot: the plan as it is")
	require.Equal(t, "legacy", sub.PlanSlug)
	subPaid, _ := settle(t, store, 1, 5, "m", 100_000, 100_000, 1_000_000)
	require.EqualValues(t, 100_000, subPaid)

	migrate := func() {
		tx, err := store.db.Begin()
		require.NoError(t, err)
		require.NoError(t, migrateSubscriptionPlanSnapshot(ctx, tx, store.dialect))
		require.NoError(t, tx.Commit())
	}
	migrate()
	plan.PriceMicro, plan.DailyQuotaMicro, plan.AllowedModels = 9_000_000, 1, []string{"x"}
	_, err = store.UpdatePlan(ctx, *plan)
	require.NoError(t, err)
	migrate() // re-entrant: a filled snapshot stays

	sub, err = store.GetActiveSubscription(ctx, 5, nil)
	require.NoError(t, err)
	require.EqualValues(t, 2_000_000, sub.PriceMicro)
	require.EqualValues(t, 2_000_000, sub.PaidMicro)
	require.EqualValues(t, 500_000, sub.DailyQuotaMicro)
	require.Equal(t, []string{"m"}, sub.AllowedModels)
	require.Zero(t, sub.SellMultiplierPPM, "the multiplier at purchase is unknown: quota spends at the current one")
	subPaid, _ = settle(t, store, 2, 5, "m", 100_000, 100_000, 1_200_000)
	require.EqualValues(t, 100_000, subPaid)
}

func TestSubscriptionSnapshot_PaidOrderKeepsWhatWasPaid(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "ord", PriceMicro: 9_900_000, DurationDays: 30, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	ord, err := store.CreateOrder(ctx, Order{
		OrderNo: "ORD-SNAP-1", UserID: 6, OrderType: OrderTypePlan, PlanID: &plan.ID, Provider: "sandbox", PayChannel: "sandbox",
		AmountMicro: plan.PriceMicro, Currency: "USD", Status: OrderStatusPending, ExpiresAt: time.Now().UTC().Add(30 * time.Minute),
	})
	require.NoError(t, err)
	plan.PriceMicro = 19_900_000 // repriced while the order waited for payment
	_, err = store.UpdatePlan(ctx, *plan)
	require.NoError(t, err)

	_, _, err = store.CompleteOrderPaid(ctx, ord.OrderNo, "TX-SNAP-1", &RuntimeSettings{SellPriceMultiplier: 1.3})
	require.NoError(t, err)
	sub, err := store.GetActiveSubscription(ctx, 6, nil)
	require.NoError(t, err)
	require.EqualValues(t, 9_900_000, sub.PaidMicro)
	require.EqualValues(t, 1_300_000, sub.SellMultiplierPPM)
}

func TestMulDiv(t *testing.T) {
	require.EqualValues(t, 7, mulDiv(10, 3, 4))
	require.EqualValues(t, 1_000_000_000_000_000_000, mulDiv(1_000_000_000_000, 1_000_000_000_000, 1_000_000), "a*b past int64")
	require.EqualValues(t, int64(9223372036854775807), mulDiv(1<<62, 1<<62, 1))
	require.Zero(t, mulDiv(5, 0, 3))
	require.Zero(t, mulDiv(5, 3, 0))
}
