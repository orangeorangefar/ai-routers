// 职责: 汇总商业后台毛利看板：按 quota_timezone 的日期范围统计钱包用量收入、套餐销售、已知与未知上游成本、估算扣费与毛利，
//   按日与按模型聚合，另给出当前用户数、钱包余额与有效订阅数。
// 关联文件:
//   internal/commercial/handlers_reports.go
//   internal/commercial/store_report_export.go
//   internal/commercial/models.go
//   internal/commercial/billing_limits.go
// 遵循的 Rules:
//   .agents/rules/database-indexes.md
// 注意事项:
//   收入 = 钱包实付的用量（结算与仍有效的按次/估算扣费）加套餐销售；套餐额度支付的用量不再按零售价计入收入。
//   钱包不区分充值和赠送的额度，所以发放的赠送额度（欢迎金、兑换码、邀请返佣减冲回、管理员加款）在发放当天记为费用 bonus，从毛利里扣除；
//   兑换码一律按赠送计，线下售卖兑换码的收入不在看板里。按模型的毛利不分摊赠送。
//   套餐销售 = 购买与续费的实付（记在购买当天）减退款：按比例退回钱包的和开通了套餐的订单经渠道退的（wallet_deducted_micro = 0），都记在退款当天。
//   退回钱包额度的订单退款（充值，以及付款时转入钱包的套餐订单）不是收入，单列 topup_refunds；注销放弃的余额单列 forfeited，也不是收入。
//   失败的退款已经撤销，不计；已付订单数和金额按付款时间计，之后退款的订单仍算。
//   毛利 = 收入 - 已知上游成本 - 赠送；兜底价、无用量的按次扣费与估算的上游成本未知，单独计数。
//   按日分桶在 Go 里算出各天零点的 UTC 时刻，SQL 只做时刻比较（二分 CASE），不用方言日期函数，也不依赖数据库会话时区。

package commercial

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxReportDays = 366

// reportRange is the quota-time-zone days a report covers: bounds[i] is the instant, in UTC, day i starts, and the
// last bound ends the last day.
type reportRange struct {
	zone   *time.Location
	bounds []time.Time
}

// newReportRange covers the days from to to, YYYY-MM-DD in zone and both included. An empty to is today at now, an
// empty from covers the requested number of days ending with to, 30 when days is 0.
func newReportRange(zone *time.Location, from, to string, days int, now time.Time) (reportRange, error) {
	last := now.In(zone)
	if to != "" {
		t, err := time.ParseInLocation(time.DateOnly, to, zone)
		if err != nil {
			return reportRange{}, errors.New("to must be a date like 2026-12-31")
		}
		last = t
	}
	if days <= 0 {
		days = 30
	}
	ly, lm, ld := last.Date()
	first := time.Date(ly, lm, ld-days+1, 0, 0, 0, 0, zone)
	if from != "" {
		t, err := time.ParseInLocation(time.DateOnly, from, zone)
		if err != nil {
			return reportRange{}, errors.New("from must be a date like 2026-12-01")
		}
		first = t
	}
	fy, fm, fd := first.Date()
	days = int(time.Date(ly, lm, ld, 0, 0, 0, 0, time.UTC).Sub(time.Date(fy, fm, fd, 0, 0, 0, 0, time.UTC))/(24*time.Hour)) + 1
	switch {
	case days < 1:
		return reportRange{}, errors.New("from must not be after to")
	case days > maxReportDays:
		return reportRange{}, fmt.Errorf("a report covers at most %d days", maxReportDays)
	}
	r := reportRange{zone: zone, bounds: make([]time.Time, days+1)}
	for i := range r.bounds {
		r.bounds[i] = time.Date(fy, fm, fd+i, 0, 0, 0, 0, zone).UTC()
	}
	return r, nil
}

func (r reportRange) days() int        { return len(r.bounds) - 1 }
func (r reportRange) start() time.Time { return r.bounds[0] }
func (r reportRange) end() time.Time   { return r.bounds[len(r.bounds)-1] }
func (r reportRange) day(i int) string { return r.bounds[i].In(r.zone).Format(time.DateOnly) }

// dayBucket is a SQL expression for the index of the day of r that col falls on, a binary search of nested CASEs
// over the day bounds, with its arguments in order. Rows must already lie within r.
func (r reportRange) dayBucket(col string) (string, []any) {
	var args []any
	var build func(lo, hi int) string // days lo to hi-1
	build = func(lo, hi int) string {
		if hi-lo == 1 {
			return strconv.Itoa(lo)
		}
		mid := (lo + hi) / 2
		args = append(args, r.bounds[mid])
		return "CASE WHEN " + col + " < ? THEN " + build(lo, mid) + " ELSE " + build(mid, hi) + " END"
	}
	return build(0, r.days()), args
}

// lit quotes a constant for SQL.
func lit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// standingCharge selects request charges that stand as charged: per call, or estimates no usage replaced.
var standingCharge = fmt.Sprintf(`c.status = %s AND (c.kind = %s OR c.usage_log_id = 0)`,
	lit(chargeStatusCharged), lit(chargeKindPerCall))

// chargeCostUnknown selects request charges whose upstream cost no settlement records: estimates, and per-call
// charges whose request reported no usage.
var chargeCostUnknown = fmt.Sprintf(`(c.kind = %s OR c.request_id = 0 OR NOT EXISTS (
	SELECT 1 FROM commercial_usage_settlements s WHERE s.request_id = c.request_id))`, lit(chargeKindEstimate))

// bonusLedgerTypes lists the ledger entries that grant free credit, for SQL; of admin adjustments only credits count.
var bonusLedgerTypes = strings.Join([]string{
	lit(LedgerTypeWelcomeBonus), lit(LedgerTypeRedeem), lit(LedgerTypeInviteRebate),
	lit(LedgerTypeRebateReversal), lit(LedgerTypeAdminAdjust),
}, ", ")

// GetProfitOverview reports the days of r.
func (s *Store) GetProfitOverview(ctx context.Context, r reportRange) (*ProfitOverview, error) {
	ov := &ProfitOverview{
		From: r.day(0), To: r.day(r.days() - 1), QuotaTimezone: r.zone.String(),
		DailySeries: make([]DailyProfitPoint, r.days()),
		TopModels:   []ModelProfitSummary{},
	}
	for i := range ov.DailySeries {
		ov.DailySeries[i].Date = r.day(i)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(balance_micro), 0) FROM commercial_wallets`).
		Scan(&ov.TotalUsers, &ov.TotalWalletBalMicro); err != nil {
		return nil, err
	}
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_user_subscriptions WHERE status = ? AND expires_at > ?`),
		SubStatusActive, time.Now().UTC()).Scan(&ov.ActiveSubscriptions); err != nil {
		return nil, err
	}

	sources := []struct {
		table, timeCol, where, sums string
		add                         func(f *ReportFigures, v []int64)
	}{
		{
			"commercial_usage_settlements", "created_at", "", `COUNT(*), COALESCE(SUM(wallet_deducted_micro), 0),
			COALESCE(SUM(CASE WHEN upstream_cost_unknown THEN 0 ELSE upstream_cost_micro END), 0),
			COALESCE(SUM(retail_charge_micro), 0), COALESCE(SUM(sub_deducted_micro), 0),
			COALESCE(SUM(CASE WHEN upstream_cost_unknown THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN upstream_cost_unknown THEN retail_charge_micro ELSE 0 END), 0)`,
			func(f *ReportFigures, v []int64) {
				f.Requests += v[0]
				f.WalletRevenueMicro += v[1]
				f.UpstreamCostMicro += v[2]
				f.UsageRetailMicro += v[3]
				f.PlanQuotaUsedMicro += v[4]
				f.UnknownCostRequests += v[5]
				f.UnknownCostRetailMicro += v[6]
			},
		},
		// A per-call request whose usage settled counts once, by its settlement.
		{
			"commercial_request_charges c", "c.created_at", standingCharge, fmt.Sprintf(`COALESCE(SUM(c.wallet_deducted_micro), 0),
			COALESCE(SUM(c.retail_charge_micro), 0), COALESCE(SUM(c.sub_deducted_micro), 0),
			COALESCE(SUM(CASE WHEN %[1]s THEN 1 ELSE 0 END), 0), COALESCE(SUM(CASE WHEN %[1]s THEN c.retail_charge_micro ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN c.kind = %[2]s THEN 1 ELSE 0 END), 0), COALESCE(SUM(CASE WHEN c.kind = %[2]s THEN c.retail_charge_micro ELSE 0 END), 0)`,
				chargeCostUnknown, lit(chargeKindEstimate)),
			func(f *ReportFigures, v []int64) {
				f.WalletRevenueMicro += v[0]
				f.UsageRetailMicro += v[1]
				f.PlanQuotaUsedMicro += v[2]
				f.Requests += v[3]
				f.UnknownCostRequests += v[3]
				f.UnknownCostRetailMicro += v[4]
				f.EstimatedCharges += v[5]
				f.EstimatedRetailMicro += v[6]
			},
		},
		{
			"commercial_ledger_entries", "created_at",
			fmt.Sprintf(`entry_type IN (%s, %s, %s, %s)`, lit(LedgerTypePlanPurchase), lit(LedgerTypePlanRefund), lit(LedgerTypeAccountClosure), bonusLedgerTypes),
			fmt.Sprintf(`COALESCE(SUM(CASE WHEN entry_type = %s THEN retail_charge_micro WHEN entry_type = %s THEN -delta_micro ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN entry_type = %s THEN -delta_micro ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN entry_type IN (%s) AND (entry_type <> %s OR delta_micro > 0) THEN delta_micro ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN entry_type = %s THEN delta_micro ELSE 0 END), 0)`,
				lit(LedgerTypePlanPurchase), lit(LedgerTypePlanRefund), lit(LedgerTypeAccountClosure), bonusLedgerTypes, lit(LedgerTypeAdminAdjust), lit(LedgerTypeRebateReversal)),
			func(f *ReportFigures, v []int64) {
				f.PlanSalesMicro += v[0]
				f.ForfeitedMicro += v[1]
				f.BonusMicro += v[2]
				f.RebatesMicro += v[3]
			},
		},
		// A refund of an order that started a plan deducted no wallet: it takes back plan sales. The rest gave back
		// credits bought, which were never revenue.
		{
			"commercial_refunds", "created_at", fmt.Sprintf(`status <> %s`, lit(RefundStatusFailed)),
			`COALESCE(SUM(CASE WHEN wallet_deducted_micro = 0 THEN amount_micro ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN wallet_deducted_micro = 0 THEN 0 ELSE amount_micro END), 0)`,
			func(f *ReportFigures, v []int64) { f.PlanSalesMicro -= v[0]; f.TopupRefundsMicro += v[1] },
		},
		{
			"commercial_orders", "paid_at", fmt.Sprintf(`status IN (%s, %s, %s)`, lit(OrderStatusPaid), lit(OrderStatusPartiallyRefunded), lit(OrderStatusRefunded)),
			`COUNT(*), COALESCE(SUM(amount_micro), 0)`,
			func(f *ReportFigures, v []int64) { f.PaidOrders += v[0]; f.TopupMicro += v[1] },
		},
		{
			"commercial_rebates", "created_at", "", `COALESCE(SUM(rebate_amount_micro), 0)`,
			func(f *ReportFigures, v []int64) { f.RebatesMicro += v[0] },
		},
	}
	for _, src := range sources {
		bucket, args := r.dayBucket(src.timeCol)
		where := fmt.Sprintf(`%[1]s >= ? AND %[1]s < ?`, src.timeCol)
		if src.where != "" {
			where = src.where + " AND " + where
		}
		q := fmt.Sprintf(`SELECT %s, %s FROM %s WHERE %s GROUP BY 1`, bucket, src.sums, src.table, where)
		if err := eachSum(ctx, s, q, append(args, r.start(), r.end()), func(day int, v []int64) {
			if day >= 0 && day < len(ov.DailySeries) {
				src.add(&ov.DailySeries[day].ReportFigures, v)
			}
		}); err != nil {
			return nil, fmt.Errorf("report %s: %w", src.table, err)
		}
	}
	for i := range ov.DailySeries {
		pt := &ov.DailySeries[i]
		pt.derive()
		pt.RetailChargeMicro = pt.RevenueMicro
		ov.Totals.add(pt.ReportFigures)
	}
	t := ov.Totals
	if t.RevenueMicro > 0 {
		ov.GrossMarginPercent = math.Round(float64(t.ProfitMicro)/float64(t.RevenueMicro)*10000) / 100
	}
	ov.PaidOrdersCount, ov.TotalTopupMicro, ov.TotalRebatesMicro = t.PaidOrders, t.TopupMicro, t.RebatesMicro
	ov.TotalUpstreamMicro, ov.TotalRetailMicro, ov.GrossProfitMicro = t.UpstreamCostMicro, t.RevenueMicro, t.ProfitMicro

	var err error
	ov.TopModels, err = s.topModels(ctx, r, 15)
	return ov, err
}

// eachSum runs q and calls add with each row's leading key column and the sums after it.
func eachSum[K any](ctx context.Context, s *Store, q string, args []any, add func(key K, v []int64)) error {
	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	var key K
	v := make([]int64, len(cols)-1)
	dest := []any{&key}
	for i := range v {
		dest = append(dest, &v[i])
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		add(key, v)
	}
	return rows.Err()
}

// topModels sums the usage of r by model, settlements and the request charges that stand, the most used at retail
// prices first.
func (s *Store) topModels(ctx context.Context, r reportRange, limit int) ([]ModelProfitSummary, error) {
	byModel := map[string]*ModelProfitSummary{}
	for _, q := range []struct {
		sql  string
		scan func(m *ModelProfitSummary, v []int64)
	}{
		{
			`SELECT model_id, COUNT(*), COALESCE(SUM(prompt_tokens + completion_tokens), 0),
			COALESCE(SUM(CASE WHEN upstream_cost_unknown THEN 0 ELSE upstream_cost_micro END), 0),
			COALESCE(SUM(retail_charge_micro), 0), COALESCE(SUM(wallet_deducted_micro), 0), COALESCE(SUM(sub_deducted_micro), 0),
			COALESCE(SUM(CASE WHEN upstream_cost_unknown THEN 1 ELSE 0 END), 0)
		FROM commercial_usage_settlements WHERE created_at >= ? AND created_at < ? GROUP BY model_id`,
			func(m *ModelProfitSummary, v []int64) {
				m.Requests += v[0]
				m.TotalTokens += v[1]
				m.UpstreamCostMicro += v[2]
				m.UsageRetailMicro += v[3]
				m.WalletRevenueMicro += v[4]
				m.PlanQuotaUsedMicro += v[5]
				m.UnknownCostRequests += v[6]
			},
		},
		{
			fmt.Sprintf(`SELECT c.model_id, COALESCE(SUM(CASE WHEN %s THEN 1 ELSE 0 END), 0), COALESCE(SUM(c.prompt_tokens + c.completion_tokens), 0),
			COALESCE(SUM(c.retail_charge_micro), 0), COALESCE(SUM(c.wallet_deducted_micro), 0), COALESCE(SUM(c.sub_deducted_micro), 0)
		FROM commercial_request_charges c WHERE %s AND c.created_at >= ? AND c.created_at < ? GROUP BY c.model_id`, chargeCostUnknown, standingCharge),
			func(m *ModelProfitSummary, v []int64) {
				m.Requests += v[0]
				m.UnknownCostRequests += v[0]
				m.TotalTokens += v[1]
				m.UsageRetailMicro += v[2]
				m.WalletRevenueMicro += v[3]
				m.PlanQuotaUsedMicro += v[4]
			},
		},
	} {
		if err := eachSum(ctx, s, q.sql, []any{r.start(), r.end()}, func(model string, v []int64) {
			if byModel[model] == nil {
				byModel[model] = &ModelProfitSummary{ModelID: model}
			}
			q.scan(byModel[model], v)
		}); err != nil {
			return nil, err
		}
	}
	models := make([]ModelProfitSummary, 0, len(byModel))
	for _, m := range byModel {
		m.ProfitMicro = m.WalletRevenueMicro - m.UpstreamCostMicro
		m.RetailChargeMicro = m.WalletRevenueMicro
		models = append(models, *m)
	}
	slices.SortFunc(models, func(a, b ModelProfitSummary) int {
		return cmp.Or(cmp.Compare(b.UsageRetailMicro, a.UsageRetailMicro), cmp.Compare(a.ModelID, b.ModelID))
	})
	return models[:min(len(models), limit)], nil
}

// migrateLedgerTypeIndex indexes the ledger by entry type and time: reports sum plan sales over a date range.
func migrateLedgerTypeIndex(ctx context.Context, tx *sql.Tx, d dialect) error {
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_ledger_type_created", "commercial_ledger_entries", "entry_type, created_at", false)
}

// migrateRequestChargeCreatedIndex indexes request charges by time for reports over a date range.
func migrateRequestChargeCreatedIndex(ctx context.Context, tx *sql.Tx, d dialect) error {
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_request_charges_created", "commercial_request_charges", "created_at", false)
}
