// 职责: 测试套餐续费与换套餐规则：同套餐续费顺延一个周期并累加周期额度、日额度不变；持有其他套餐时钱包购买和下单都返回 409，
//   付款时才发现冲突的订单转入钱包；到期时间会到 2038-01-19 时拒绝购买、已付订单转入钱包；管理员取消订阅默认不退款，
//   可选按剩余整天数折算退款并记审计。
// 关联文件:
//   internal/commercial/store_subscriptions.go
//   internal/commercial/handlers_plans.go
//   internal/commercial/service_orders.go
//   internal/commercial/store_orders.go

package commercial

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

// userRouter serves the commercial admin routes to a signed-in tenant.
func userRouter(svc *Service, userID int) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewHandlers(svc).RegisterAdminRoutes(router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: userID}))
		c.Next()
	}))
	return router
}

func planLedger(t *testing.T, store *Store, userID int, entryType string) []LedgerEntry {
	t.Helper()
	entries, _, err := store.ListLedger(t.Context(), userID, entryType, 20, 0)
	require.NoError(t, err)
	return lo.Reverse(entries) // oldest first
}

type switchBlocked struct {
	Code        string `json:"code"`
	CurrentPlan struct {
		PlanID int64  `json:"plan_id"`
		Slug   string `json:"slug"`
	} `json:"current_plan"`
	ExpiresAt time.Time `json:"expires_at"`
}

func TestPlanPurchase_ReturnsStoredTimestamps(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "clock", PriceMicro: 1_000_000, DurationDays: 10, DailyQuotaMicro: 1, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 1, 2_000_000)

	// Force sub-microsecond precision even on clocks that only tick in microseconds.
	now := time.Now().UTC().Truncate(time.Second).Add(123_456_789 * time.Nanosecond)
	tx, err := store.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	bought, err := store.subscribeTx(ctx, tx, 1, plan, plan.PriceMicro, nil, now)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	stored, err := store.GetActiveSubscription(ctx, 1, nil)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.Equal(t, bought.ID, stored.ID)
	require.True(t, bought.ExpiresAt.Equal(stored.ExpiresAt), "returned %v, persisted %v", bought.ExpiresAt, stored.ExpiresAt)
	require.True(t, bought.StartedAt.Equal(stored.StartedAt))
	require.Equal(t, 10*24*time.Hour, stored.ExpiresAt.Sub(stored.StartedAt))
}

func TestPlanPurchase_RenewsTheSamePlanAndRefusesSwitching(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	router := userRouter(svc, 20)
	p, err := store.CreatePlan(ctx, Plan{Slug: "p", PriceMicro: 2_000_000, DurationDays: 30, DailyQuotaMicro: 1_000_000, MonthlyQuotaMicro: 3_000_000, Enabled: true})
	require.NoError(t, err)
	q, err := store.CreatePlan(ctx, Plan{Slug: "q", PriceMicro: 1_000_000, DurationDays: 7, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 20, 10_000_000)
	subscribe := func(plan *Plan) *httptest.ResponseRecorder {
		return serveJSON(router, http.MethodPost, fmt.Sprintf("/admin/commercial/plans/%d/subscribe", plan.ID), "")
	}

	w := subscribe(p)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), `"renewed"`)
	first, err := store.GetActiveSubscription(ctx, 20, nil)
	require.NoError(t, err)
	subPaid, _ := settle(t, store, 1, 20, "m", 0, 500_000, 0)
	require.EqualValues(t, 500_000, subPaid)

	// The operator changes the plan; buying it again renews on the plan as sold now, the daily quota as bought.
	p.DurationDays, p.DailyQuotaMicro, p.MonthlyQuotaMicro = 10, 100_000, 10_000_000
	_, err = store.UpdatePlan(ctx, *p)
	require.NoError(t, err)
	_, err = store.UpdatePlan(ctx, *p)
	require.NoError(t, err, "saving it unchanged within the second: MySQL reports no changed row")
	w = subscribe(p)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Subscription UserSubscription `json:"subscription"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.True(t, body.Subscription.Renewed)

	renewed, err := store.GetActiveSubscription(ctx, 20, nil)
	require.NoError(t, err)
	require.Equal(t, first.ID, renewed.ID, "one subscription, extended")
	require.True(t, renewed.ExpiresAt.Equal(first.ExpiresAt.Add(10*24*time.Hour)))
	require.True(t, renewed.StartedAt.Equal(first.StartedAt))
	require.EqualValues(t, 13_000_000, renewed.PeriodQuotaMicro)
	require.EqualValues(t, 4_000_000, renewed.PaidMicro)
	require.EqualValues(t, 1_000_000, renewed.DailyQuotaMicro, "the daily quota stays as bought")
	require.EqualValues(t, 500_000, renewed.PeriodUsedMicro)
	require.EqualValues(t, 6_000_000, walletBalance(t, store, 20))
	purchases := planLedger(t, store, 20, LedgerTypePlanPurchase)
	require.Len(t, purchases, 2)
	require.Contains(t, purchases[1].Note, "Renewed plan p (+10d")
	require.EqualValues(t, -2_000_000, purchases[1].DeltaMicro)

	// Another plan is refused while p lasts, and nothing is charged.
	w = subscribe(q)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	var blocked switchBlocked
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &blocked))
	require.Equal(t, "plan_switch_blocked", blocked.Code)
	require.Equal(t, p.ID, blocked.CurrentPlan.PlanID)
	require.Equal(t, "p", blocked.CurrentPlan.Slug)
	require.True(t, blocked.ExpiresAt.Equal(renewed.ExpiresAt))
	require.EqualValues(t, 6_000_000, walletBalance(t, store, 20))
	still, err := store.GetActiveSubscription(ctx, 20, nil)
	require.NoError(t, err)
	require.Equal(t, renewed.ID, still.ID)

	// Once p ends, q starts a subscription of its own.
	_, err = store.db.Exec(store.rebind(`UPDATE commercial_user_subscriptions SET expires_at = ? WHERE id = ?`), time.Now().UTC().Add(-time.Minute), renewed.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, subscribe(q).Code)
	next, err := store.GetActiveSubscription(ctx, 20, nil)
	require.NoError(t, err)
	require.NotEqual(t, renewed.ID, next.ID)
	require.Equal(t, q.ID, next.PlanID)
	var status string
	require.NoError(t, store.db.QueryRow(store.rebind(`SELECT status FROM commercial_user_subscriptions WHERE id = ?`), renewed.ID).Scan(&status))
	require.Equal(t, SubStatusExpired, status)
}

func TestPlanOrders_RenewOrGoToTheWalletWhenSwitchingIsBlocked(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	cfg := DefaultConfig()
	cfg.EnableSandboxPayment = true
	svc := NewService(cfg, store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.Payment.SandboxEnabled = true })
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	p, err := store.CreatePlan(ctx, Plan{Slug: "p", PriceMicro: 2_000_000, DurationDays: 30, MonthlyQuotaMicro: 3_000_000, Enabled: true})
	require.NoError(t, err)
	q, err := store.CreatePlan(ctx, Plan{Slug: "q", PriceMicro: 1_000_000, DurationDays: 7, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	order := func(router *gin.Engine, plan *Plan) *httptest.ResponseRecorder {
		return serveJSON(router, http.MethodPost, "/admin/commercial/orders",
			fmt.Sprintf(`{"order_type":"plan","plan_id":%d,"provider":"sandbox"}`, plan.ID))
	}

	// User 21 holds p: ordering q is refused up front; ordering p renews it once paid.
	router := userRouter(svc, 21)
	fund(t, store, 21, 2_000_000)
	_, _, err = svc.SubscribePlanFromWallet(ctx, 21, p.ID)
	require.NoError(t, err)
	held, err := store.GetActiveSubscription(ctx, 21, nil)
	require.NoError(t, err)
	w := order(router, q)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"code":"plan_switch_blocked"`)
	w = order(router, p)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var ord Order
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ord))
	_, _, err = store.CompleteOrderPaid(ctx, ord.OrderNo, "TX-RENEW", rs)
	require.NoError(t, err)
	renewed, err := store.GetActiveSubscription(ctx, 21, nil)
	require.NoError(t, err)
	require.Equal(t, held.ID, renewed.ID)
	require.True(t, renewed.ExpiresAt.Equal(held.ExpiresAt.Add(30*24*time.Hour)))
	require.EqualValues(t, 4_000_000, renewed.PaidMicro)
	require.EqualValues(t, 6_000_000, renewed.PeriodQuotaMicro)
	purchases := planLedger(t, store, 21, LedgerTypePlanPurchase)
	require.Contains(t, purchases[len(purchases)-1].Note, "renewed plan p")

	// User 22 ordered q, then bought p from the wallet before paying: the payment goes to the wallet.
	router = userRouter(svc, 22)
	w = order(router, q)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ord))
	fund(t, store, 22, 2_000_000)
	_, _, err = svc.SubscribePlanFromWallet(ctx, 22, p.ID)
	require.NoError(t, err)
	paid, _, err := store.CompleteOrderPaid(ctx, ord.OrderNo, "TX-BLOCKED", rs)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, paid.Status)
	require.EqualValues(t, 1_000_000, walletBalance(t, store, 22))
	sub, err := store.GetActiveSubscription(ctx, 22, nil)
	require.NoError(t, err)
	require.Equal(t, p.ID, sub.PlanID, "the plan held stays")
	topups := planLedger(t, store, 22, LedgerTypeTopup)
	require.EqualValues(t, 1_000_000, topups[len(topups)-1].DeltaMicro)
	require.Contains(t, topups[len(topups)-1].Note, "credited to the wallet: plan p is active until")
}

func TestPlanPurchase_RefusesAnExpiryMySQLCannotHold(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	cfg := DefaultConfig()
	cfg.EnableSandboxPayment = true
	svc := NewService(cfg, store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.Payment.SandboxEnabled = true })
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	p, err := store.CreatePlan(ctx, Plan{Slug: "p", PriceMicro: 1_000_000, DurationDays: 30, Enabled: true})
	require.NoError(t, err)
	router := userRouter(svc, 23)
	fund(t, store, 23, 5_000_000)
	sub, _, err := svc.SubscribePlanFromWallet(ctx, 23, p.ID)
	require.NoError(t, err)
	w := serveJSON(router, http.MethodPost, "/admin/commercial/orders", fmt.Sprintf(`{"order_type":"plan","plan_id":%d,"provider":"sandbox"}`, p.ID))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var ord Order
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ord))

	// Another 30 days would reach 2038-01-19.
	held := mysqlTimestampLimit.AddDate(0, 0, -10)
	_, err = store.db.Exec(store.rebind(`UPDATE commercial_user_subscriptions SET expires_at = ? WHERE id = ?`), held, sub.ID)
	require.NoError(t, err)
	plans, err := svc.PurchasablePlans(ctx, 23)
	require.NoError(t, err)
	require.False(t, plans[0].CanRenew)
	require.Nil(t, plans[0].RenewExpiresAt)

	w = serveJSON(router, http.MethodPost, fmt.Sprintf("/admin/commercial/plans/%d/subscribe", p.ID), "")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"code":"plan_expiry_too_late"`)
	require.EqualValues(t, 4_000_000, walletBalance(t, store, 23), "nothing charged")
	w = serveJSON(router, http.MethodPost, "/admin/commercial/orders", fmt.Sprintf(`{"order_type":"plan","plan_id":%d,"provider":"sandbox"}`, p.ID))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"code":"plan_expiry_too_late"`)

	// An order placed before is paid all the same: the payment goes to the wallet.
	paid, _, err := store.CompleteOrderPaid(ctx, ord.OrderNo, "TX-LATE", rs)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, paid.Status)
	require.Nil(t, paid.SubscriptionID)
	require.EqualValues(t, 5_000_000, walletBalance(t, store, 23))
	still, err := store.GetActiveSubscription(ctx, 23, nil)
	require.NoError(t, err)
	require.True(t, still.ExpiresAt.Equal(held))
}

func TestAdminCancelSubscription_OptionalProratedRefundIsAudited(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	router := ownerRouter(svc)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "c", PriceMicro: 30_000_000, DurationDays: 30, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	// buy gives user 23 the plan, bought 10.5 days ago: 19 whole days of 30 are left.
	buy := func() *UserSubscription {
		fund(t, store, 23, 30_000_000)
		sub, _, err := store.SubscribeFromWallet(ctx, 23, plan.ID, nil)
		require.NoError(t, err)
		now := time.Now().UTC()
		_, err = store.db.Exec(store.rebind(`UPDATE commercial_user_subscriptions SET started_at = ?, expires_at = ? WHERE id = ?`),
			now.Add(-252*time.Hour), now.Add(468*time.Hour), sub.ID)
		require.NoError(t, err)
		return sub
	}
	const path = "/admin/commercial/manage/wallets/23/subscription"
	sub := buy()

	w := serveJSON(router, http.MethodGet, path, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var preview struct {
		Subscription *UserSubscription `json:"subscription"`
		Refund       int64             `json:"prorated_refund_micro"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &preview))
	require.Equal(t, sub.ID, preview.Subscription.ID)
	require.EqualValues(t, 19_000_000, preview.Refund)

	w = serveJSON(router, http.MethodPost, path+"/cancel", "")
	require.Equal(t, http.StatusOK, w.Code, "no refund by default: %s", w.Body.String())
	require.Contains(t, w.Body.String(), `"refund_micro":0`)
	require.Zero(t, walletBalance(t, store, 23))
	active, err := store.GetActiveSubscription(ctx, 23, nil)
	require.NoError(t, err)
	require.Nil(t, active)
	require.Equal(t, http.StatusNotFound, serveJSON(router, http.MethodPost, path+"/cancel", "").Code)
	w = serveJSON(router, http.MethodGet, path, "")
	require.JSONEq(t, `{"subscription":null,"prorated_refund_micro":0}`, w.Body.String())

	sub = buy()
	w = serveJSON(router, http.MethodPost, path+"/cancel", `{"prorated_refund":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.EqualValues(t, 19_000_000, walletBalance(t, store, 23))
	refunds := planLedger(t, store, 23, LedgerTypePlanRefund)
	require.Len(t, refunds, 1)
	require.EqualValues(t, 19_000_000, refunds[0].DeltaMicro)
	require.Equal(t, fmt.Sprintf("sub:%d", sub.ID), refunds[0].RefID)
	require.Equal(t, http.StatusBadRequest, serveJSON(router, http.MethodPost, path+"/cancel", `{"prorated_refund":"yes"}`).Code)

	audits, _, err := store.ListAuditLogs(ctx, "subscription.cancel", 10, 0)
	require.NoError(t, err)
	require.Len(t, audits, 2)
	require.Equal(t, "23", audits[0].TargetID)
	require.True(t, strings.Contains(string(audits[0].Detail), `"refund_micro":19000000`), string(audits[0].Detail))
	require.True(t, strings.Contains(string(audits[1].Detail), `"prorated_refund":false`), string(audits[1].Detail))
}

func TestProratedRefund_CountsWholeDaysLeft(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	sub := &UserSubscription{StartedAt: now.Add(-24 * time.Hour), ExpiresAt: now.Add(59 * 24 * time.Hour), PaidMicro: 6_000_000}
	require.EqualValues(t, 5_900_000, sub.proratedRefund(now), "59 of 60 days")
	require.EqualValues(t, 5_800_000, sub.proratedRefund(now.Add(time.Hour)), "58 whole days")
	require.Zero(t, sub.proratedRefund(sub.ExpiresAt.Add(-time.Hour)))
	require.Zero(t, (&UserSubscription{StartedAt: now, ExpiresAt: now, PaidMicro: 1}).proratedRefund(now))
}

func TestRenewal_APlanSoldWithoutAPeriodCapLiftsIt(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	p, err := store.CreatePlan(ctx, Plan{Slug: "p", PriceMicro: 1_000_000, DurationDays: 30, DailyQuotaMicro: 100_000, MonthlyQuotaMicro: 3_000_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 30, 10_000_000)
	_, _, err = store.SubscribeFromWallet(ctx, 30, p.ID, nil)
	require.NoError(t, err)

	p.MonthlyQuotaMicro = 0
	_, err = store.UpdatePlan(ctx, *p)
	require.NoError(t, err)
	renewed, _, err := store.SubscribeFromWallet(ctx, 30, p.ID, nil)
	require.NoError(t, err)
	require.True(t, renewed.Renewed)
	require.Zero(t, renewed.PeriodQuotaMicro, "the renewal bought a period without a cap")
	require.EqualValues(t, 100_000, renewed.DailyQuotaMicro)
	got, err := store.GetActiveSubscription(ctx, 30, nil)
	require.NoError(t, err)
	require.Zero(t, got.PeriodQuotaMicro)
	require.EqualValues(t, 100_000, got.remainingAt(time.Now().UTC()))
}
