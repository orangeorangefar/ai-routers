// 职责: 测试套餐日额度按 quota_timezone 的零点重置：开通与结算重置都写入该时区下一个零点对应的 UTC 时刻，跨夏令时也按当地零点。
// 关联文件:
//   internal/commercial/billing_limits.go
//   internal/commercial/store_plans.go
//   internal/commercial/store_settlement.go

package commercial

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	require.NoError(t, err)
	return loc
}

func TestNextQuotaReset_IsTheNextLocalMidnightInUTC(t *testing.T) {
	at := time.Date(2026, 12, 13, 16, 30, 0, 0, time.UTC) // 00:30 on the 14th in Shanghai
	require.Equal(t, time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC), nextQuotaReset(nil, at), "Asia/Shanghai by default")
	require.Equal(t, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), nextQuotaReset(time.UTC, at))
	require.Equal(t, time.UTC, nextQuotaReset(nil, at).Location())

	// New York springs forward on 8 March 2026: that day has 23 hours, and the next one starts at 04:00 UTC.
	ny := mustZone(t, "America/New_York")
	require.Equal(t, time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC), nextQuotaReset(ny, time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC)))
	require.Equal(t, time.Date(2026, 3, 9, 4, 0, 0, 0, time.UTC), nextQuotaReset(ny, time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC)))
	require.Equal(t, 23*time.Hour, untilNextQuotaDay(&RuntimeSettings{QuotaTimezone: "America/New_York"}, time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC)))
}

func TestPlanDailyQuota_ResetsAtMidnightInTheQuotaTimezone(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	la := mustZone(t, "America/Los_Angeles")
	plan, err := store.CreatePlan(ctx, Plan{Slug: "daily", PriceMicro: 1_000_000, DurationDays: 30, DailyQuotaMicro: 100_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 7, 1_000_000)

	before := time.Now().UTC()
	sub, _, err := store.SubscribeFromWallet(ctx, 7, plan.ID, &RuntimeSettings{QuotaTimezone: "America/Los_Angeles"})
	require.NoError(t, err)
	require.Contains(t, []time.Time{nextQuotaReset(la, before), nextQuotaReset(la, time.Now())}, sub.DailyResetAt)
	stored, err := store.GetActiveSubscription(ctx, 7, nil)
	require.NoError(t, err)
	require.True(t, stored.DailyResetAt.Equal(sub.DailyResetAt), "stored as the same instant")

	// The plan's day ran out of quota, and its reset time passed.
	_, err = store.db.Exec(store.rebind(`UPDATE commercial_user_subscriptions SET daily_used_micro = 100000, daily_reset_at = ? WHERE id = ?`),
		time.Now().UTC().Add(-time.Minute), sub.ID)
	require.NoError(t, err)
	stored, err = store.GetActiveSubscription(ctx, 7, nil)
	require.NoError(t, err)
	require.Zero(t, stored.DailyUsedMicro, "a passed reset frees the day's quota before any charge writes it")

	before = time.Now().UTC()
	st, err := store.SettleUsage(ctx, UsageSettlement{UsageLogID: 1, UserID: 7, ModelID: "m", RetailChargeMicro: 30_000, QuotaZone: la})
	require.NoError(t, err)
	require.EqualValues(t, 30_000, st.SubDeductedMicro)
	stored, err = store.GetActiveSubscription(ctx, 7, nil)
	require.NoError(t, err)
	require.EqualValues(t, 30_000, stored.DailyUsedMicro)
	require.Contains(t, []time.Time{nextQuotaReset(la, before), nextQuotaReset(la, time.Now())}, stored.DailyResetAt.UTC())
	local := stored.DailyResetAt.In(la)
	require.Equal(t, [3]int{0, 0, 0}, [3]int{local.Hour(), local.Minute(), local.Second()}, "midnight in Los Angeles")
}

// The service passes its quota time zone to subscriptions it starts and to the charges it settles.
func TestPlanDailyQuota_ServiceUsesTheQuotaTimezoneSetting(t *testing.T) {
	svc, store := newEstimateService(t, time.Hour)
	ctx := t.Context()
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.QuotaTimezone = "Europe/London" })
	plan, err := store.CreatePlan(ctx, Plan{Slug: "london", PriceMicro: 1_000_000, DurationDays: 30, DailyQuotaMicro: 100_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 8, 1_000_000)
	before := time.Now().UTC()
	sub, _, err := svc.SubscribePlanFromWallet(ctx, 8, plan.ID)
	require.NoError(t, err)
	london := mustZone(t, "Europe/London")
	require.Contains(t, []time.Time{nextQuotaReset(london, before), nextQuotaReset(london, time.Now())}, sub.DailyResetAt)
}
