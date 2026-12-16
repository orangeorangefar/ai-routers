// 职责: 测试用户侧计费接口：按日期与按请求 ID 的扣费明细、当前订阅的快照与今日已用、可购买套餐的续费与切换字段。
// 关联文件:
//   internal/commercial/store_user_charges.go
//   internal/commercial/handlers_billing.go
//   internal/commercial/service_plans.go
//   internal/commercial/service_wallet.go

package commercial

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newUserBillingService(t *testing.T) (*Service, *Store) {
	t.Helper()
	store := newTestStore(t)
	return NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, ""), store
}

type chargesPage struct {
	Items         []UserCharge `json:"items"`
	Total         int64        `json:"total"`
	From          string       `json:"from"`
	To            string       `json:"to"`
	QuotaTimezone string       `json:"quota_timezone"`
}

func getCharges(t *testing.T, svc *Service, userID int, query string) chargesPage {
	t.Helper()
	w := serveJSON(userRouter(svc, userID), http.MethodGet, "/admin/commercial/charges"+query, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "upstream")
	var page chargesPage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	return page
}

func TestListMyCharges_ShowsWhatEachRequestChargedAndWhatPaid(t *testing.T) {
	ctx := t.Context()
	svc, store := newUserBillingService(t)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "c", NameEn: "C", PriceMicro: 1_000_000, DurationDays: 30, DailyQuotaMicro: 500_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 1, 20_000_000)
	fund(t, store, 2, 20_000_000)
	_, _, err = store.SubscribeFromWallet(ctx, 1, plan.ID, nil)
	require.NoError(t, err)

	settle(t, store, 1, 1, "m", 100_000, 300_000, 0) // the plan pays
	settle(t, store, 2, 1, "m", 100_000, 400_000, 0) // the plan's last 200_000, then the wallet
	_, _, err = store.ChargeRequest(ctx, RequestCharge{
		Key: "req:3", Kind: chargeKindPerCall, RequestID: 3, UserID: 1, ModelID: "img",
		Units: 1, RetailChargeMicro: 70_000,
	})
	require.NoError(t, err)
	_, err = store.SettleUsage(ctx, UsageSettlement{UsageLogID: 3, RequestID: 3, UserID: 1, ModelID: "img", UpstreamCostMicro: 5_000})
	require.NoError(t, err) // the per-call request's usage: its charge is the per-call row
	id, _, err := store.InsertPendingEstimate(ctx, RequestCharge{Key: "req:4", RequestID: 4, UserID: 1, ModelID: "m", RetailChargeMicro: 90_000}, time.Now())
	require.NoError(t, err)
	_, _, err = store.ChargeDueEstimate(ctx, id, "", nil)
	require.NoError(t, err)
	// Assign distinct whole-second timestamps so MySQL TIMESTAMP (0 fractional digits) preserves ordering across UNION ALL.
	baseAt := time.Now().UTC().Truncate(time.Second)
	backdate(t, store, 1, baseAt.Add(-4*time.Second))
	backdate(t, store, 2, baseAt.Add(-3*time.Second))
	_, err = store.db.ExecContext(ctx, store.rebind(`UPDATE commercial_request_charges SET created_at = ? WHERE charge_key = ?`), baseAt.Add(-2*time.Second), "req:3")
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, store.rebind(`UPDATE commercial_request_charges SET created_at = ? WHERE charge_key = ?`), baseAt.Add(-time.Second), "req:4")
	require.NoError(t, err)
	settle(t, store, 5, 2, "m", 1, 2, 0) // someone else's
	settle(t, store, 6, 1, "m", 1, 3, 0)
	longAgo := time.Now().AddDate(0, 0, -40)
	backdate(t, store, 6, longAgo)

	page := getCharges(t, svc, 1, "")
	require.Equal(t, int64(4), page.Total)
	require.Equal(t, quotaDay(nil, time.Now()), page.To)
	type row struct {
		Type, Model, PaidFrom      string
		RequestID, Retail, Plan, W int64
		Estimated                  bool
	}
	var got []row
	for _, c := range page.Items {
		got = append(got, row{c.Type, c.Model, c.PaidFrom, c.RequestID, c.RetailChargeMicro, c.PlanPaidMicro, c.WalletPaidMicro, c.Estimated})
	}
	require.Equal(t, []row{
		{"estimate", "m", "wallet", 4, 90_000, 0, 90_000, true},
		{"per_call", "img", "wallet", 3, 70_000, 0, 70_000, false},
		{"usage", "m", "plan+wallet", 2, 400_000, 200_000, 200_000, false},
		{"usage", "m", "plan", 1, 300_000, 300_000, 0, false},
	}, got, "newest first")

	first, second := getCharges(t, svc, 1, "?limit=2"), getCharges(t, svc, 1, "?limit=2&offset=2")
	require.Equal(t, int64(4), first.Total)
	require.Equal(t, page.Items, append(first.Items, second.Items...))

	day := quotaDay(nil, longAgo)
	old := getCharges(t, svc, 1, fmt.Sprintf("?from=%s&to=%s", day, day))
	require.Equal(t, int64(1), old.Total)
	require.Equal(t, int64(6), old.Items[0].RequestID)

	w := serveJSON(userRouter(svc, 1), http.MethodGet, "/admin/commercial/charges?from=yesterday", "")
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestListMyCharges_ByRequestIDsWhateverTheDayAndOnlyTheCallersOwn(t *testing.T) {
	ctx := t.Context()
	svc, store := newUserBillingService(t)
	fund(t, store, 1, 20_000_000)
	fund(t, store, 2, 20_000_000)

	settle(t, store, 1, 1, "m", 100_000, 300_000, 0)
	settle(t, store, 2, 1, "m", 100_000, 400_000, 0)
	backdate(t, store, 2, time.Now().AddDate(-2, 0, 0)) // older than any date range the list can ask for
	_, _, err := store.ChargeRequest(ctx, RequestCharge{
		Key: "req:3", Kind: chargeKindPerCall, RequestID: 3, UserID: 1, ModelID: "img",
		Units: 1, RetailChargeMicro: 70_000,
	})
	require.NoError(t, err)
	_, err = store.SettleUsage(ctx, UsageSettlement{UsageLogID: 3, RequestID: 3, UserID: 1, ModelID: "img", UpstreamCostMicro: 5_000})
	require.NoError(t, err)              // the per-call request's usage: its charge is the per-call row
	settle(t, store, 4, 2, "m", 1, 2, 0) // someone else's request

	type row struct {
		Type           string
		RequestID, Fee int64
	}
	rows := func(items []UserCharge) []row {
		out := []row{}
		for _, c := range items {
			out = append(out, row{c.Type, c.RequestID, c.RetailChargeMicro})
		}
		return out
	}
	want := []row{{"per_call", 3, 70_000}, {"usage", 2, 400_000}}

	page := getCharges(t, svc, 1, "?request_ids=2,3,4,99")
	require.Equal(t, want, rows(page.Items), "newest first, whatever the day, only the caller's")
	require.EqualValues(t, 2, page.Total)
	direct, err := store.ListUserChargesForRequests(ctx, 1, []int64{2, 3, 4, 99})
	require.NoError(t, err)
	require.Equal(t, want, rows(direct))
	none, err := store.ListUserChargesForRequests(ctx, 1, nil)
	require.NoError(t, err)
	require.Empty(t, none)

	require.Empty(t, getCharges(t, svc, 2, "?request_ids=1,2,3").Items, "another user's requests are not the caller's charges")
	require.Equal(t, []row{{"usage", 4, 2}}, rows(getCharges(t, svc, 2, "?request_ids=4").Items))

	atCap := strings.TrimSuffix(strings.Repeat("1,", maxChargeRequestIDs), ",")
	require.Equal(t, []row{{"usage", 1, 300_000}}, rows(getCharges(t, svc, 1, "?request_ids="+atCap).Items))
	for _, bad := range []string{"", " ", "1,,2", "x", "0", "-3", "1.5", atCap + ",1"} {
		w := serveJSON(userRouter(svc, 1), http.MethodGet, "/admin/commercial/charges?request_ids="+url.QueryEscape(bad), "")
		require.Equal(t, http.StatusBadRequest, w.Code, "request_ids=%q", bad)
	}
}

func TestWalletDashboard_ShowsTheSubscriptionAsBoughtAndTodaysUse(t *testing.T) {
	ctx := t.Context()
	svc, store := newUserBillingService(t)
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.QuotaTimezone = "America/New_York" })
	plan, err := store.CreatePlan(ctx, Plan{
		Slug: "d", NameEn: "D", PriceMicro: 2_000_000, DurationDays: 30,
		DailyQuotaMicro: 500_000, MonthlyQuotaMicro: 5_000_000, AllowedModels: []string{"m"}, Enabled: true,
	})
	require.NoError(t, err)
	fund(t, store, 1, 20_000_000)
	bought, _, err := svc.SubscribePlanFromWallet(ctx, 1, plan.ID)
	require.NoError(t, err)
	settle(t, store, 1, 1, "m", 1, 300_000, 0)
	plan.PriceMicro, plan.DailyQuotaMicro, plan.DurationDays, plan.AllowedModels = 9_000_000, 1, 7, []string{"other"}
	_, err = store.UpdatePlan(ctx, *plan)
	require.NoError(t, err)

	dashboard := func() *UserSubscription {
		w := serveJSON(userRouter(svc, 1), http.MethodGet, "/admin/commercial/wallet", "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var dash struct {
			Subscription *UserSubscription `json:"subscription"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &dash))
		require.NotNil(t, dash.Subscription)
		return dash.Subscription
	}
	sub := dashboard()
	require.Equal(t, int64(2_000_000), sub.PriceMicro, "the terms bought, not the plan's edits")
	require.Equal(t, int64(500_000), sub.DailyQuotaMicro)
	require.Equal(t, 30, sub.PeriodDays)
	require.Equal(t, int64(5_000_000), sub.PeriodQuotaMicro)
	require.Equal(t, []string{"m"}, sub.AllowedModels)
	require.True(t, bought.ExpiresAt.Equal(sub.ExpiresAt))
	require.Equal(t, int64(300_000), sub.DailyUsedMicro, "used today")
	require.Equal(t, int64(300_000), sub.PeriodUsedMicro)

	// A day later, before any charge: nothing used today, and the next reset is the next New York midnight.
	_, err = store.db.ExecContext(ctx, store.rebind(`UPDATE commercial_user_subscriptions SET daily_reset_at = ? WHERE id = ?`),
		time.Now().UTC().Add(-time.Minute), sub.ID)
	require.NoError(t, err)
	before := time.Now()
	sub = dashboard()
	require.Zero(t, sub.DailyUsedMicro)
	ny := mustZone(t, "America/New_York")
	require.Contains(t, []time.Time{nextQuotaReset(ny, before), nextQuotaReset(ny, time.Now())}, sub.DailyResetAt.UTC())
	require.Equal(t, int64(300_000), sub.PeriodUsedMicro)
}

func TestPurchasablePlans_SayWhetherBuyingRenewsOrIsBlocked(t *testing.T) {
	ctx := t.Context()
	svc, store := newUserBillingService(t)
	var plans []*Plan
	for _, slug := range []string{"a", "b", "off"} {
		p, err := store.CreatePlan(ctx, Plan{
			Slug: slug, NameEn: slug, PriceMicro: 1_000_000, DurationDays: 10, DailyQuotaMicro: 1,
			Enabled: slug != "off",
		})
		require.NoError(t, err)
		plans = append(plans, p)
	}
	fund(t, store, 1, 20_000_000)
	list := func() map[string]PurchasablePlan {
		w := serveJSON(userRouter(svc, 1), http.MethodGet, "/admin/commercial/plans", "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var page struct {
			Items []PurchasablePlan `json:"items"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
		bySlug := map[string]PurchasablePlan{}
		for _, p := range page.Items {
			bySlug[p.Slug] = p
		}
		return bySlug
	}

	got := list()
	require.Len(t, got, 2, "enabled plans only")
	for _, p := range got {
		require.False(t, p.CanRenew)
		require.Nil(t, p.RenewExpiresAt)
		require.Nil(t, p.SwitchBlockedUntil)
	}

	sub, _, err := svc.SubscribePlanFromWallet(ctx, 1, plans[0].ID)
	require.NoError(t, err)
	got = list()
	require.True(t, got["a"].CanRenew)
	require.Nil(t, got["a"].SwitchBlockedUntil)
	require.True(t, got["a"].RenewExpiresAt.Equal(sub.ExpiresAt.Add(10*24*time.Hour)))
	require.False(t, got["b"].CanRenew)
	require.Nil(t, got["b"].RenewExpiresAt)
	require.True(t, got["b"].SwitchBlockedUntil.Equal(sub.ExpiresAt))

	// Buying does what the list said.
	renewed, _, err := svc.SubscribePlanFromWallet(ctx, 1, plans[0].ID)
	require.NoError(t, err)
	require.True(t, renewed.ExpiresAt.Equal(*got["a"].RenewExpiresAt))
	w := serveJSON(userRouter(svc, 1), http.MethodPost, fmt.Sprintf("/admin/commercial/plans/%d/subscribe", plans[1].ID), "")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	var blocked switchBlocked
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &blocked))
	require.True(t, blocked.ExpiresAt.Equal(renewed.ExpiresAt))
	require.True(t, list()["b"].SwitchBlockedUntil.Equal(renewed.ExpiresAt))
}
