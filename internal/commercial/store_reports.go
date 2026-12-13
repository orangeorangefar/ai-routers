// 职责: 汇总商业后台毛利看板：用户、订阅、订单与结算总量，以及按日和按模型的 SQL 聚合。
// 关联文件:
//   internal/commercial/handlers_reports.go
//   internal/commercial/models.go

package commercial

import (
	"context"
	"fmt"
	"math"
	"time"
)

func (s *Store) dateBucketExpr(col string) string {
	switch s.dialect {
	case "postgres":
		return fmt.Sprintf("to_char(%s AT TIME ZONE 'UTC', 'YYYY-MM-DD')", col)
	case "mysql":
		return fmt.Sprintf("DATE_FORMAT(%s, '%%Y-%%m-%%d')", col)
	default:
		return fmt.Sprintf("substr(%s, 1, 10)", col)
	}
}

func (s *Store) GetProfitOverview(ctx context.Context, days int) (*ProfitOverview, error) {
	if days <= 0 || days > 90 {
		days = 14
	}
	now := time.Now().UTC()
	since := now.AddDate(0, 0, -(days - 1)).Truncate(24 * time.Hour)

	ov := &ProfitOverview{
		DailySeries: make([]DailyProfitPoint, 0, days),
		TopModels:   make([]ModelProfitSummary, 0),
	}

	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(balance_micro), 0) FROM commercial_wallets`).Scan(&ov.TotalUsers, &ov.TotalWalletBalMicro)
	_ = s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_user_subscriptions WHERE status = ? AND expires_at > ?`), SubStatusActive, now).Scan(&ov.ActiveSubscriptions)
	_ = s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*), COALESCE(SUM(amount_micro), 0) FROM commercial_orders WHERE status = ?`), OrderStatusPaid).Scan(&ov.PaidOrdersCount, &ov.TotalTopupMicro)
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(upstream_cost_micro), 0), COALESCE(SUM(retail_charge_micro), 0), COALESCE(SUM(profit_micro), 0) FROM commercial_usage_settlements`).Scan(
		&ov.TotalUpstreamMicro, &ov.TotalRetailMicro, &ov.GrossProfitMicro,
	)
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(rebate_amount_micro), 0) FROM commercial_rebates`).Scan(&ov.TotalRebatesMicro)

	if ov.TotalRetailMicro > 0 {
		ov.GrossMarginPercent = math.Round((float64(ov.GrossProfitMicro)/float64(ov.TotalRetailMicro))*10000) / 100
	}

	// Pre-populate continuous daily buckets and fill them via SQL GROUP BY aggregation.
	dayIndex := make(map[string]*DailyProfitPoint, days)
	for i := 0; i < days; i++ {
		d := since.AddDate(0, 0, i).Format("2006-01-02")
		pt := DailyProfitPoint{Date: d}
		ov.DailySeries = append(ov.DailySeries, pt)
	}
	for i := range ov.DailySeries {
		dayIndex[ov.DailySeries[i].Date] = &ov.DailySeries[i]
	}

	usageDayExpr := s.dateBucketExpr("created_at")
	rows, err := s.db.QueryContext(ctx, s.rebind(fmt.Sprintf(`
		SELECT %s, COUNT(*), COALESCE(SUM(upstream_cost_micro), 0), COALESCE(SUM(retail_charge_micro), 0), COALESCE(SUM(profit_micro), 0)
		FROM commercial_usage_settlements
		WHERE created_at >= ?
		GROUP BY %s
	`, usageDayExpr, usageDayExpr)), since)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var day string
			var reqs, up, ret, prof int64
			if rows.Scan(&day, &reqs, &up, &ret, &prof) == nil {
				if pt, ok := dayIndex[day]; ok {
					pt.Requests += reqs
					pt.UpstreamCostMicro += up
					pt.RetailChargeMicro += ret
					pt.ProfitMicro += prof
				}
			}
		}
	}

	orderDayExpr := s.dateBucketExpr("paid_at")
	orderRows, err := s.db.QueryContext(ctx, s.rebind(fmt.Sprintf(`
		SELECT %s, COALESCE(SUM(amount_micro), 0)
		FROM commercial_orders
		WHERE status = ? AND paid_at IS NOT NULL AND paid_at >= ?
		GROUP BY %s
	`, orderDayExpr, orderDayExpr)), OrderStatusPaid, since)
	if err == nil {
		defer orderRows.Close()
		for orderRows.Next() {
			var day string
			var amt int64
			if orderRows.Scan(&day, &amt) == nil {
				if pt, ok := dayIndex[day]; ok {
					pt.TopupMicro += amt
				}
			}
		}
	}

	modelRows, err := s.db.QueryContext(ctx, `
		SELECT model_id, COUNT(*), COALESCE(SUM(prompt_tokens + completion_tokens), 0),
		       COALESCE(SUM(upstream_cost_micro), 0), COALESCE(SUM(retail_charge_micro), 0), COALESCE(SUM(profit_micro), 0)
		FROM commercial_usage_settlements
		GROUP BY model_id
		ORDER BY SUM(retail_charge_micro) DESC
		LIMIT 15
	`)
	if err == nil {
		defer modelRows.Close()
		for modelRows.Next() {
			var m ModelProfitSummary
			if modelRows.Scan(&m.ModelID, &m.Requests, &m.TotalTokens, &m.UpstreamCostMicro, &m.RetailChargeMicro, &m.ProfitMicro) == nil {
				ov.TopModels = append(ov.TopModels, m)
			}
		}
	}

	return ov, nil
}
