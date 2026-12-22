// 职责: 测试每日消费上限与每用户 RPM：quota_timezone 决定“今天”，结算、按次和估算扣费计入当日消费、被取代的估算扣回，
//   上限余量和余额一样约束预扣、超出返回 429，RPM 超限返回 429、限流器故障返回 503，以及 Owner 设置与清除单个用户的上限。
// 关联文件:
//   internal/commercial/billing_limits.go
//   internal/commercial/billing.go
//   internal/commercial/handlers_billing.go

package commercial

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

// admit runs one chat request (reserve: estimateRetail) as userID through the billing middleware; the handler writes
// nothing, so nothing is charged.
func admit(svc *Service, userID int) *httptest.ResponseRecorder {
	router := gin.New()
	router.POST("/v1/chat/completions", asUser(userID), BillingMiddleware(svc), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	w := httptest.NewRecorder()
	router.ServeHTTP(w, chatRequest(estimateBody))
	return w
}

func TestQuotaDay_FollowsTheQuotaTimezone(t *testing.T) {
	at := time.Date(2026, 12, 13, 16, 30, 0, 0, time.UTC)
	shanghai, utc := &RuntimeSettings{}, &RuntimeSettings{QuotaTimezone: "UTC"}
	require.Equal(t, "2026-12-14", quotaDay(shanghai, at), "Asia/Shanghai by default")
	require.Equal(t, "2026-12-13", quotaDay(utc, at))
	require.Equal(t, 23*time.Hour+30*time.Minute, untilNextQuotaDay(shanghai, at))
	require.Equal(t, 7*time.Hour+30*time.Minute, untilNextQuotaDay(utc, at))
}

func TestUpdateSettings_ValidatesLimits(t *testing.T) {
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 1, IsOwner: true})
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	for name, bad := range map[string]func(*RuntimeSettings){
		"unknown zone":   func(r *RuntimeSettings) { r.QuotaTimezone = "Mars/Olympus" },
		"server zone":    func(r *RuntimeSettings) { r.QuotaTimezone = "Local" },
		"negative cap":   func(r *RuntimeSettings) { r.DefaultDailySpendCapMicro = -1 },
		"negative limit": func(r *RuntimeSettings) { r.DefaultRPMPerUser = -1 },
	} {
		in := *rs
		bad(&in)
		_, err := svc.UpdateSettings(ctx, in)
		require.ErrorIs(t, err, ErrInvalidInput, name)
	}
	in := *rs
	in.QuotaTimezone = " America/New_York "
	saved, err := svc.UpdateSettings(ctx, in)
	require.NoError(t, err)
	require.Equal(t, "America/New_York", saved.QuotaTimezone)
}

func TestDailySpend_CountsChargesAndTakesBackReplacedEstimates(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	const day = "2026-12-13"
	fund(t, store, 81, 1_000_000)
	usage := func(day string) dailyUsage {
		t.Helper()
		u, err := store.dailyUsage(ctx, 81, day)
		require.NoError(t, err)
		return u
	}

	_, err := store.SettleUsage(ctx, UsageSettlement{UsageLogID: 1, RequestID: 1, UserID: 81, ModelID: "m", RetailChargeMicro: 10_000, SpendDay: day})
	require.NoError(t, err)
	_, _, err = store.ChargeRequest(ctx, RequestCharge{Key: "req:2", Kind: chargeKindPerCall, RequestID: 2, UserID: 81, ModelID: "img", Units: 1, RetailChargeMicro: 5_000, SpendDay: day})
	require.NoError(t, err)
	require.EqualValues(t, 15_000, usage(day).spentMicro)

	id, _, err := store.InsertPendingEstimate(ctx, RequestCharge{Key: "req:3", RequestID: 3, UserID: 81, ModelID: "m", RetailChargeMicro: 8_000}, time.Now())
	require.NoError(t, err)
	require.EqualValues(t, 8_000, usage(day).pendingMicro)
	_, charged, err := store.ChargeDueEstimate(ctx, id, day, nil)
	require.NoError(t, err)
	require.True(t, charged)
	require.Equal(t, dailyUsage{spentMicro: 23_000}, usage(day))
	_, err = store.SettleUsage(ctx, UsageSettlement{UsageLogID: 3, RequestID: 3, UserID: 81, ModelID: "m", RetailChargeMicro: 2_000, SpendDay: day})
	require.NoError(t, err)
	require.EqualValues(t, 17_000, usage(day).spentMicro, "the estimate is taken back, the actual cost counted")

	_, err = store.SettleUsage(ctx, UsageSettlement{UsageLogID: 4, RequestID: 4, UserID: 81, ModelID: "m", RetailChargeMicro: 1_000})
	require.NoError(t, err)
	require.EqualValues(t, 17_000, usage(day).spentMicro, "no day: not counted")
	require.Zero(t, usage("2026-12-14").spentMicro)

	tx, err := store.db.Begin()
	require.NoError(t, err)
	require.NoError(t, store.addDailySpendTx(ctx, tx, 81, day, -100_000, time.Now().UTC()))
	require.NoError(t, store.addDailySpendTx(ctx, tx, 81, "2026-12-14", -5_000, time.Now().UTC()))
	require.NoError(t, tx.Commit())
	require.Zero(t, usage(day).spentMicro, "never below zero")
	require.Zero(t, usage("2026-12-14").spentMicro)
}

func TestBillingMiddleware_DailySpendCap(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, store := newEstimateService(t, time.Hour)
	ctx := context.Background()
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.DefaultDailySpendCapMicro = 40_000 })
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	today := quotaDay(rs, time.Now())
	spend := func(userID, usageLogID int, micro int64) {
		t.Helper()
		_, err := store.SettleUsage(ctx, UsageSettlement{UsageLogID: usageLogID, UserID: userID, ModelID: "m", RetailChargeMicro: micro, SpendDay: today})
		require.NoError(t, err)
	}
	rejected := func(w *httptest.ResponseRecorder) {
		t.Helper()
		require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"daily_spend_cap_exceeded"`)
	}
	for _, uid := range []int{91, 92, 94} {
		fund(t, store, uid, 1_000_000)
	}

	require.Equal(t, http.StatusNoContent, admit(svc, 91).Code)
	spend(91, 1, 20_000)
	w := admit(svc, 91)
	rejected(w)
	require.Empty(t, w.Header().Get("Retry-After"), "a smaller request may still fit")
	spend(91, 2, 20_000)
	w = admit(svc, 91)
	rejected(w)
	retryAfter, err := strconv.Atoi(w.Header().Get("Retry-After"))
	require.NoError(t, err)
	require.Positive(t, retryAfter, "used up until the next day")

	require.NoError(t, store.SetDailySpendCap(ctx, 91, lo.ToPtr[int64](100_000)))
	require.Equal(t, http.StatusNoContent, admit(svc, 91).Code, "the user's own cap overrides the default")
	require.NoError(t, store.SetDailySpendCap(ctx, 91, lo.ToPtr[int64](0)))
	spend(91, 3, 500_000)
	require.Equal(t, http.StatusNoContent, admit(svc, 91).Code, "0 lifts the cap for the user")

	_, _, err = store.InsertPendingEstimate(ctx, RequestCharge{Key: "corr:x", UserID: 92, ModelID: "m", RetailChargeMicro: 15_000}, time.Now().Add(time.Hour))
	require.NoError(t, err)
	rejected(admit(svc, 92))

	fund(t, store, 93, 10_000)
	w = admit(svc, 93)
	require.Equal(t, http.StatusPaymentRequired, w.Code, "the balance binds first")
	require.NotContains(t, w.Body.String(), "daily_spend_cap_exceeded")

	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.DefaultDailySpendCapMicro = 0 })
	spend(94, 4, 900_000)
	require.Equal(t, http.StatusNoContent, admit(svc, 94).Code, "no cap by default")
}

func TestBillingMiddleware_RPMPerUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, store := newEstimateService(t, time.Hour)
	fund(t, store, 95, 1_000_000)
	fund(t, store, 96, 1_000_000)
	require.Equal(t, http.StatusNoContent, admit(svc, 95).Code)
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.DefaultRPMPerUser = 2 })

	for range 2 {
		require.Equal(t, http.StatusNoContent, admit(svc, 95).Code)
	}
	w := admit(svc, 95)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Contains(t, w.Body.String(), `"rate_limit_exceeded"`)
	require.NotEmpty(t, w.Header().Get("Retry-After"))
	require.Equal(t, http.StatusNoContent, admit(svc, 96).Code, "counted per user")

	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	svc.SetRateLimiter(NewRedisRateLimiter(client))
	mr.Close()
	require.Equal(t, http.StatusServiceUnavailable, admit(svc, 96).Code, "fails closed without the limiter")
}

func TestDailySpendCapAdminRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := newReconcileEnv(t)
	tenant := e.user("tenant@x", false)
	router := gin.New()
	NewHandlers(e.svc).RegisterAdminRoutes(router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 1, IsOwner: true}))
		c.Next()
	}))
	do := func(method, path, body string, want int) DailySpendCap {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/admin/commercial/manage"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		var dc DailySpendCap
		if want == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &dc))
		}
		return dc
	}
	path := fmt.Sprintf("/wallets/%d/daily-spend-cap", tenant.ID)

	got := do(http.MethodGet, path, "", http.StatusOK)
	require.Nil(t, got.DailySpendCapMicro)
	require.Zero(t, got.EffectiveDailySpendCapMicro, "unlimited by default")
	require.Equal(t, "Asia/Shanghai", got.QuotaTimezone)

	updateSettings(t, e.svc, func(rs *RuntimeSettings) { rs.DefaultDailySpendCapMicro = 50_000; rs.QuotaTimezone = "UTC" })
	got = do(http.MethodPut, path, `{"daily_spend_cap_micro":20000}`, http.StatusOK)
	require.EqualValues(t, 20_000, lo.FromPtr(got.DailySpendCapMicro))
	require.EqualValues(t, 20_000, got.EffectiveDailySpendCapMicro)
	require.EqualValues(t, 50_000, got.DefaultDailySpendCapMicro)
	require.Equal(t, time.Now().UTC().Format(time.DateOnly), got.Day)

	do(http.MethodPut, path, `{}`, http.StatusBadRequest)
	do(http.MethodPut, path, `{"daily_spend_cap_micro":-1}`, http.StatusBadRequest)
	do(http.MethodPut, path, fmt.Sprintf(`{"daily_spend_cap_micro":%d}`, maxDailySpendCapMicro+1), http.StatusBadRequest)
	do(http.MethodPut, "/wallets/abc/daily-spend-cap", `{"daily_spend_cap_micro":1}`, http.StatusBadRequest)
	do(http.MethodGet, "/wallets/99999/daily-spend-cap", "", http.StatusNotFound)

	got = do(http.MethodDelete, path, "", http.StatusOK)
	require.Nil(t, got.DailySpendCapMicro)
	require.EqualValues(t, 50_000, got.EffectiveDailySpendCapMicro, "back to the default")

	audits, _, err := e.store.ListAuditLogs(context.Background(), "", 20, 0)
	require.NoError(t, err)
	audits = lo.Filter(audits, func(a AuditLog, _ int) bool { return strings.HasPrefix(a.Action, "wallet.") })
	require.Equal(t, []string{"wallet.clear_daily_spend_cap", "wallet.set_daily_spend_cap"}, lo.Map(audits, func(a AuditLog, _ int) string { return a.Action }))
	require.JSONEq(t, `{"daily_spend_cap_micro":null,"previous_daily_spend_cap_micro":20000}`, string(audits[0].Detail))
	require.JSONEq(t, `{"daily_spend_cap_micro":20000,"previous_daily_spend_cap_micro":null}`, string(audits[1].Detail))
}
