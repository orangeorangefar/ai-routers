// 职责: 测试毛利报表：收入只算钱包实付与套餐销售，发放的赠送额度从毛利扣除，已知与未知上游成本分列，按 quota_timezone 分日，
//   套餐订单退款在退款当天冲减套餐销售、充值退款与注销放弃的余额单列不计收入，以及逐笔明细 CSV 流式导出。
// 关联文件:
//   internal/commercial/store_reports.go
//   internal/commercial/store_report_export.go
//   internal/commercial/handlers_reports.go

package commercial

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// lastDays is the report of the days days that end today in the default quota time zone.
func lastDays(t *testing.T, days int) reportRange {
	t.Helper()
	r, err := newReportRange(quotaLocation(nil), "", "", days, time.Now())
	require.NoError(t, err)
	return r
}

// backdate moves the settlement of usageLogID to at.
func backdate(t *testing.T, store *Store, usageLogID int, at time.Time) {
	t.Helper()
	_, err := store.db.ExecContext(t.Context(), store.rebind(`UPDATE commercial_usage_settlements SET created_at = ? WHERE usage_log_id = ?`),
		at.UTC(), usageLogID)
	require.NoError(t, err)
}

// chargeUnsettled charges user 2 a per-call request that never reports usage and an estimate no usage replaces.
func chargeUnsettled(t *testing.T, store *Store, perCallRequestID, estimateRequestID int) {
	t.Helper()
	ctx := t.Context()
	_, _, err := store.ChargeRequest(ctx, RequestCharge{
		Key: fmt.Sprintf("req:%d", perCallRequestID), Kind: chargeKindPerCall,
		RequestID: perCallRequestID, UserID: 2, ModelID: "img", Units: 1, RetailChargeMicro: 70_000,
	})
	require.NoError(t, err)
	id, _, err := store.InsertPendingEstimate(ctx, RequestCharge{
		Key:       fmt.Sprintf("req:%d", estimateRequestID),
		RequestID: estimateRequestID, UserID: 2, ModelID: "m", RetailChargeMicro: 90_000,
	}, time.Now())
	require.NoError(t, err)
	_, charged, err := store.ChargeDueEstimate(ctx, id, "", nil)
	require.NoError(t, err)
	require.True(t, charged)
}

func TestProfitOverview_RevenueIsWhatWalletsPaidPlusPlansSold(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "r", NameEn: "R", PriceMicro: 10_000_000, DurationDays: 30, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 1, 20_000_000)
	fund(t, store, 2, 20_000_000)
	_, _, err = store.SubscribeFromWallet(ctx, 1, plan.ID, nil)
	require.NoError(t, err)

	settle(t, store, 1, 1, "m", 600_000, 800_000, 0) // the plan pays
	settle(t, store, 2, 2, "m", 300_000, 400_000, 0) // the wallet pays
	_, err = store.SettleUsage(ctx, UsageSettlement{
		UsageLogID: 3, RequestID: 3, UserID: 2, ModelID: "n",
		RetailChargeMicro: 50_000, UpstreamCostUnknown: true,
	}) // the fallback rate
	require.NoError(t, err)
	chargeUnsettled(t, store, 4, 5)
	_, refund, _, err := store.CancelSubscription(ctx, 1, true)
	require.NoError(t, err)
	require.Positive(t, refund)

	ov, err := store.GetProfitOverview(ctx, lastDays(t, 1))
	require.NoError(t, err)
	got := ov.Totals
	require.Equal(t, int64(400_000+50_000+70_000+90_000), got.WalletRevenueMicro)
	require.Equal(t, 10_000_000-refund, got.PlanSalesMicro)
	require.Equal(t, got.WalletRevenueMicro+got.PlanSalesMicro, got.RevenueMicro)
	require.Equal(t, int64(900_000), got.UpstreamCostMicro, "the fallback, per-call and estimated requests cost unknown")
	require.Equal(t, got.RevenueMicro-900_000, got.ProfitMicro)
	require.Equal(t, int64(800_000), got.PlanQuotaUsedMicro)
	require.Equal(t, int64(800_000+400_000+50_000+70_000+90_000), got.UsageRetailMicro)
	require.Equal(t, int64(5), got.Requests)
	require.Equal(t, int64(3), got.UnknownCostRequests)
	require.Equal(t, int64(50_000+70_000+90_000), got.UnknownCostRetailMicro)
	require.Equal(t, int64(1), got.EstimatedCharges)
	require.Equal(t, int64(90_000), got.EstimatedRetailMicro)
	require.Zero(t, got.TopupMicro, "an admin credit is no paid order")
	require.Len(t, ov.DailySeries, 1)
	require.Equal(t, got, ov.DailySeries[0].ReportFigures)
	require.InDelta(t, float64(got.ProfitMicro)/float64(got.RevenueMicro)*100, ov.GrossMarginPercent, 0.01)

	// The earlier names carry the corrected figures.
	require.Equal(t, got.RevenueMicro, ov.TotalRetailMicro)
	require.Equal(t, got.UpstreamCostMicro, ov.TotalUpstreamMicro)
	require.Equal(t, got.ProfitMicro, ov.GrossProfitMicro)
	require.Equal(t, got.RevenueMicro, ov.DailySeries[0].RetailChargeMicro)

	// Plan sales belong to no model: a model earns what wallets paid for it.
	var ids []string
	for _, m := range ov.TopModels {
		ids = append(ids, m.ModelID)
	}
	require.Equal(t, []string{"m", "img", "n"}, ids, "the most used at retail prices first")
	m := ov.TopModels[0]
	require.Equal(t, ModelProfitSummary{
		ModelID: "m", Requests: 3, UpstreamCostMicro: 900_000, WalletRevenueMicro: 490_000, ProfitMicro: 490_000 - 900_000,
		UsageRetailMicro: 1_290_000, PlanQuotaUsedMicro: 800_000, UnknownCostRequests: 1, RetailChargeMicro: 490_000,
	}, m)
}

func TestProfitOverview_FreeCreditIsAnExpense(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	credit := func(entryType string, micro int64) {
		_, err := store.AdjustWallet(ctx, 1, micro, entryType, "bonus", "test", false, micro > 0)
		require.NoError(t, err)
	}
	credit(LedgerTypeWelcomeBonus, 1_000_000)
	credit(LedgerTypeRedeem, 300_000)
	credit(LedgerTypeInviteRebate, 200_000)
	credit(LedgerTypeRebateReversal, -50_000)
	credit(LedgerTypeAdminAdjust, 500_000)
	credit(LedgerTypeAdminAdjust, -200_000) // a debit takes no free credit back
	fund(t, store, 1, 2_000_000)            // paid credit
	settle(t, store, 1, 1, "m", 300_000, 400_000, 0)

	ov, err := store.GetProfitOverview(ctx, lastDays(t, 1))
	require.NoError(t, err)
	got := ov.Totals
	require.Equal(t, int64(400_000), got.RevenueMicro, "the wallet paid, whatever credit it held")
	require.Equal(t, int64(1_000_000+300_000+200_000-50_000+500_000), got.BonusMicro)
	require.Equal(t, got.RevenueMicro-got.UpstreamCostMicro-got.BonusMicro, got.ProfitMicro)
	require.Equal(t, got, ov.DailySeries[0].ReportFigures)
	require.Equal(t, got.ProfitMicro, ov.GrossProfitMicro)
}

func TestProfitOverview_SplitsDaysAtQuotaTimezoneMidnight(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	fund(t, store, 9, 20_000_000)
	la := mustZone(t, "America/Los_Angeles")
	// 2026-03-08 has 23 hours in Los Angeles: clocks go forward at 2:00.
	for id, at := range map[int]string{
		1: "2026-03-07T07:59:59Z", // 03-06 23:59:59 PST, before the range
		2: "2026-03-08T07:59:59Z", // 03-07 23:59:59 PST
		3: "2026-03-08T08:00:00Z", // 03-08 00:00 PST
		4: "2026-03-09T06:59:59Z", // 03-08 23:59:59 PDT
		5: "2026-03-09T07:00:00Z", // 03-09 00:00 PDT
		6: "2026-03-10T07:00:00Z", // 03-10 00:00 PDT, after the range
	} {
		settle(t, store, id, 9, "m", 1, 100, 0)
		ts, err := time.Parse(time.RFC3339, at)
		require.NoError(t, err)
		backdate(t, store, id, ts)
	}
	requestsByDay := func(r reportRange) map[string]int64 {
		ov, err := store.GetProfitOverview(ctx, r)
		require.NoError(t, err)
		require.Equal(t, "America/Los_Angeles", ov.QuotaTimezone)
		require.Len(t, ov.DailySeries, r.days())
		got := map[string]int64{}
		for _, pt := range ov.DailySeries {
			if pt.Requests > 0 {
				got[pt.Date] = pt.Requests
			}
		}
		return got
	}

	r, err := newReportRange(la, "2026-03-07", "2026-03-09", 0, time.Now())
	require.NoError(t, err)
	require.Equal(t, map[string]int64{"2026-03-07": 1, "2026-03-08": 2, "2026-03-09": 1}, requestsByDay(r))

	day, err := newReportRange(la, "2026-03-08", "2026-03-08", 0, time.Now())
	require.NoError(t, err)
	require.Equal(t, map[string]int64{"2026-03-08": 2}, requestsByDay(day))

	year, err := newReportRange(la, "2026-01-01", "2026-12-31", 0, time.Now())
	require.NoError(t, err)
	require.Equal(t, map[string]int64{"2026-03-06": 1, "2026-03-07": 1, "2026-03-08": 2, "2026-03-09": 1, "2026-03-10": 1},
		requestsByDay(year))
}

func TestNewReportRange_DefaultsAndLimits(t *testing.T) {
	sh := mustZone(t, "Asia/Shanghai")
	now := time.Date(2026, 12, 12, 17, 0, 0, 0, time.UTC) // 2026-12-13 01:00 in Shanghai

	r, err := newReportRange(sh, "", "", 0, now)
	require.NoError(t, err)
	require.Equal(t, 30, r.days())
	require.Equal(t, "2026-11-14", r.day(0))
	require.Equal(t, "2026-12-13", r.day(29))
	require.Equal(t, time.Date(2026, 11, 13, 16, 0, 0, 0, time.UTC), r.start())
	require.Equal(t, time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC), r.end())

	r, err = newReportRange(sh, "", "2026-12-31", 7, now)
	require.NoError(t, err)
	require.Equal(t, []string{"2026-12-25", "2026-12-31"}, []string{r.day(0), r.day(r.days() - 1)})

	r, err = newReportRange(sh, "2024-01-01", "2024-12-31", 0, now)
	require.NoError(t, err)
	require.Equal(t, maxReportDays, r.days())

	for name, fromTo := range map[string][2]string{
		"from after to": {"2026-12-02", "2026-12-01"},
		"over 366 days": {"2025-01-01", "2026-01-02"},
		"bad from":      {"12/01/2026", ""},
		"bad to":        {"", "tomorrow"},
	} {
		_, err := newReportRange(sh, fromTo[0], fromTo[1], 0, now)
		require.Error(t, err, name)
	}
	_, err = newReportRange(sh, "", "", maxReportDays+1, now)
	require.Error(t, err)
}

func TestAdminOverview_ReadsTheRangeFromTheQuery(t *testing.T) {
	router := ownerRouter(NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, ""))

	w := serveJSON(router, http.MethodGet, "/admin/commercial/manage/overview?days=14", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var ov ProfitOverview
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ov))
	require.Len(t, ov.DailySeries, 14)
	require.Equal(t, quotaDay(nil, time.Now()), ov.To)

	w = serveJSON(router, http.MethodGet, "/admin/commercial/manage/overview?from=2026-11-01&to=2026-11-30", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ov))
	require.Equal(t, []string{"2026-11-01", "2026-11-30"}, []string{ov.From, ov.To})
	require.Len(t, ov.DailySeries, 30)

	for _, q := range []string{"days=abc", "days=0", "days=367", "from=2026-13-01", "from=2026-12-02&to=2026-12-01"} {
		w := serveJSON(router, http.MethodGet, "/admin/commercial/manage/overview?"+q, "")
		require.Equal(t, http.StatusBadRequest, w.Code, q)
		w = serveJSON(router, http.MethodGet, "/admin/commercial/manage/reports/export?"+q, "")
		require.Equal(t, http.StatusBadRequest, w.Code, q)
	}
}

func TestProfitReport_RefundsAndForfeitedBalances(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "p", NameEn: "P", PriceMicro: 10_000_000, DurationDays: 30, DailyQuotaMicro: 1_000_000, Enabled: true})
	require.NoError(t, err)
	refund := func(orderNo, refundNo string, amount int64, offline bool) {
		t.Helper()
		_, _, err := store.BeginRefund(ctx, refundStart{OrderNo: orderNo, RefundNo: refundNo, AmountMicro: amount, Offline: offline, CreatedBy: 1})
		require.NoError(t, err)
	}

	// A plan bought through the gateway two days ago, partly refunded today.
	planOrder := paidTestOrder(t, store, nil, Order{
		OrderNo: "ORD-RPT-PLAN", UserID: 1, OrderType: OrderTypePlan, PlanID: &plan.ID,
		Provider: "sandbox", AmountMicro: 10_000_000, Currency: "USD",
	})
	sold := time.Now().AddDate(0, 0, -2).UTC()
	for _, q := range []string{`UPDATE commercial_ledger_entries SET created_at = ? WHERE ref_id = ?`, `UPDATE commercial_orders SET paid_at = ? WHERE order_no = ?`} {
		_, err = store.db.ExecContext(ctx, store.rebind(q), sold, planOrder.OrderNo)
		require.NoError(t, err)
	}
	refund(planOrder.OrderNo, "RF-PLAN", 4_000_000, true)

	topup := paidTestOrder(t, store, nil, Order{OrderNo: "ORD-RPT-TOPUP", UserID: 2, Provider: "sandbox", AmountMicro: 10_000_000, Currency: "USD"})
	refund(topup.OrderNo, "RF-TOPUP", 3_000_000, true)
	refund(topup.OrderNo, "RF-FAILED", 1_000_000, false)
	_, failed, err := store.FailRefund(ctx, "RF-FAILED", "declined by the gateway")
	require.NoError(t, err)
	require.True(t, failed)

	fund(t, store, 3, 2_500_000)
	_, err = store.CloseWallet(ctx, 3, true)
	require.NoError(t, err)

	ov, err := store.GetProfitOverview(ctx, lastDays(t, 3))
	require.NoError(t, err)
	got := ov.Totals
	require.Equal(t, int64(10_000_000-4_000_000), got.PlanSalesMicro)
	require.Equal(t, int64(10_000_000), ov.DailySeries[0].PlanSalesMicro, "sold two days ago")
	require.Equal(t, int64(-4_000_000), ov.DailySeries[2].PlanSalesMicro, "taken back on the day refunded")
	require.Zero(t, got.WalletRevenueMicro, "refunding credits leaves usage revenue alone")
	require.Equal(t, got.PlanSalesMicro, got.RevenueMicro, "neither refunded credits nor forfeited balances are revenue")
	require.Equal(t, int64(3_000_000), got.TopupRefundsMicro, "the failed refund was undone")
	require.Equal(t, int64(2_500_000), got.ForfeitedMicro)
	require.Equal(t, int64(2), got.PaidOrders, "a refunded order was still paid")
	require.Equal(t, int64(20_000_000), got.TopupMicro)

	w := serveJSON(ownerRouter(NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")), http.MethodGet,
		"/admin/commercial/manage/reports/export?days=3", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body, _ := strings.CutPrefix(w.Body.String(), "\uFEFF")
	records, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	require.NoError(t, err)
	types := map[string]int{}
	var revenue, topupRefunds, forfeited int64
	for _, row := range records[1:] {
		types[row[2]]++
		revenue += micro(t, row[10])
		topupRefunds += micro(t, row[13])
		forfeited += micro(t, row[14])
	}
	require.Equal(t, map[string]int{LedgerTypePlanPurchase: 1, LedgerTypeRefund: 2, LedgerTypeAccountClosure: 1}, types, "the failed refund stays out")
	require.Equal(t, got.RevenueMicro, revenue, "the rows add up to the report")
	require.Equal(t, got.TopupRefundsMicro, topupRefunds)
	require.Equal(t, got.ForfeitedMicro, forfeited)
}

// micro parses a USD amount the export wrote back to micro-USD.
func micro(t *testing.T, usd string) int64 {
	t.Helper()
	m, err := strconv.ParseInt(strings.Replace(usd, ".", "", 1), 10, 64)
	require.NoError(t, err, usd)
	return m
}

func TestAdminReportExport_StreamsEveryMoneyEventOfTheRange(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	plan, err := store.CreatePlan(ctx, Plan{Slug: "x", NameEn: "X", PriceMicro: 10_000_000, DurationDays: 30, DailyQuotaMicro: 1_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 1, 20_000_000)
	fund(t, store, 2, 20_000_000)
	_, _, err = store.SubscribeFromWallet(ctx, 1, plan.ID, nil)
	require.NoError(t, err)

	const settled = 2*exportBatch + 10 // three batches
	for i := 1; i <= settled; i++ {
		settle(t, store, i, 1+i%2, "m", 3, 4, 0)
	}
	backdate(t, store, 1, time.Now().AddDate(0, 0, -40)) // before the 30 days exported
	_, err = store.SettleUsage(ctx, UsageSettlement{
		UsageLogID: settled + 1, RequestID: settled + 1, UserID: 2,
		ModelID: `=HYPERLINK("http://x")`, RetailChargeMicro: 50_000, UpstreamCostUnknown: true,
	})
	require.NoError(t, err)
	chargeUnsettled(t, store, settled+2, settled+3)
	_, _, _, err = store.CancelSubscription(ctx, 1, true)
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, 2, 700_000, LedgerTypeWelcomeBonus, "welcome", "", false, true)
	require.NoError(t, err)

	w := serveJSON(ownerRouter(NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")), http.MethodGet,
		"/admin/commercial/manage/reports/export", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "text/csv; charset=utf-8", w.Header().Get("Content-Type"))
	require.Contains(t, w.Header().Get("Content-Disposition"), "attachment; filename=")
	body, ok := strings.CutPrefix(w.Body.String(), "\uFEFF")
	require.True(t, ok, "starts with a UTF-8 BOM")
	records, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	require.NoError(t, err)
	require.Equal(t, exportHeader, records[0])

	types := map[string]int{}
	byRef := map[string][]string{}
	var revenue, upstream, bonus int64
	for _, row := range records[1:] {
		types[row[2]]++
		byRef[row[12]] = row
		revenue += micro(t, row[10])
		if row[11] != "" {
			upstream += micro(t, row[11])
		}
		bonus += micro(t, row[15])
	}
	require.Equal(t, map[string]int{"usage": settled, "per_call": 1, "estimate": 1, "plan_purchase": 1, "plan_refund": 1, "welcome_bonus": 1}, types)
	require.NotContains(t, byRef, "usage:1", "rows before the range stay out")

	// The rows add up to the report.
	ov, err := store.GetProfitOverview(ctx, lastDays(t, 30))
	require.NoError(t, err)
	require.Equal(t, ov.Totals.RevenueMicro, revenue)
	require.Equal(t, ov.Totals.UpstreamCostMicro, upstream)
	require.Equal(t, ov.Totals.BonusMicro, bonus)
	require.Equal(t, int64(700_000), bonus)

	fallback := byRef[fmt.Sprintf("usage:%d", settled+1)]
	require.Equal(t, `'=HYPERLINK("http://x")`, fallback[4], "a formula stays text")
	require.Equal(t, []string{"0.050000", "0.000000", "0.050000", ""}, []string{fallback[6], fallback[7], fallback[8], fallback[11]})
	require.Equal(t, "0.000000", byRef["usage:2"][8], "the plan paid user 1's usage")
	require.Equal(t, "0.000004", byRef["usage:2"][7])

	logs, _, err := store.ListAuditLogs(ctx, "report.export", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 1)
	var detail struct {
		Rows     int  `json:"rows"`
		Complete bool `json:"complete"`
	}
	require.NoError(t, json.Unmarshal(logs[0].Detail, &detail))
	require.Equal(t, len(records)-1, detail.Rows)
	require.True(t, detail.Complete)
}
