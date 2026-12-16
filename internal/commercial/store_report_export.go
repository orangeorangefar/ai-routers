// 职责: 按日期范围分批读出毛利报表的逐笔明细（用量结算、仍有效的按次与估算扣费、套餐销售与退款、订单退款、注销放弃的余额、发放的赠送额度），供 CSV 流式导出。
// 关联文件:
//   internal/commercial/store_reports.go
//   internal/commercial/handlers_reports.go
// 注意事项:
//   每批按 id 键集分页，读完一批、关闭结果集后才交给调用方写响应：SQLite 只有一个连接，边读边写会在慢客户端上一直占着它。
//   各行的收入、上游成本、充值退款、放弃余额与赠送列求和与看板 totals 一致；上游成本未知时导出为空，不是 0。
//   新列只加在末尾，已有列的位置不变。

package commercial

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const exportBatch = 500

// exportHeader names the columns of exportRow.csv; amounts are USD.
var exportHeader = []string{
	"time", "day", "type", "user_id", "model", "request_id", "usage_retail_usd", "plan_paid_usd",
	"wallet_paid_usd", "plan_sales_usd", "revenue_usd", "upstream_cost_usd", "ref", "topup_refund_usd", "forfeited_usd", "bonus_usd",
}

// exportRow is one money event of a report: usage settled or charged, a plan sold or refunded, an order refunded, a
// balance forfeited, or free credit granted.
type exportRow struct {
	at                                           time.Time
	kind, model, ref                             string
	userID, requestID                            int64
	usageRetail, planPaid, walletPaid, planSales int64
	topupRefund, forfeited, bonus                int64
	upstream                                     sql.NullInt64 // not valid when unknown
}

func (e exportRow) csv(zone *time.Location) []string {
	at := e.at.In(zone)
	upstream, requestID := "", ""
	if e.upstream.Valid {
		upstream = usd(e.upstream.Int64)
	}
	if e.requestID != 0 {
		requestID = strconv.FormatInt(e.requestID, 10)
	}
	return []string{
		at.Format(time.RFC3339), at.Format(time.DateOnly), e.kind, strconv.FormatInt(e.userID, 10),
		csvText(e.model), requestID, usd(e.usageRetail), usd(e.planPaid), usd(e.walletPaid), usd(e.planSales),
		usd(e.walletPaid + e.planSales), upstream, csvText(e.ref), usd(e.topupRefund), usd(e.forfeited), usd(e.bonus),
	}
}

// usd formats micro-USD as an exact decimal number of dollars.
func usd(m int64) string { return strings.Replace(microUSD(m), "$", "", 1) }

// csvText keeps a spreadsheet from running text as a formula (CWE-1236), as the console's own CSV exports do.
func csvText(s string) string {
	if t := strings.TrimLeft(s, " \t\r\n"); t != s || strings.IndexAny(t, "=+-@") == 0 {
		return "'" + s
	}
	return s
}

// exportSource is a table, aliased t, whose rows in a range export.
type exportSource struct {
	from, where, userWhere, cols string
	scan                         func(rows *sql.Rows, id *int64) (exportRow, error)
}

var exportSources = []exportSource{
	{
		"commercial_usage_settlements t", "", "t.user_id = ?", `t.created_at, t.user_id, t.model_id, t.request_id, t.usage_log_id,
		t.retail_charge_micro, t.sub_deducted_micro, t.wallet_deducted_micro, t.upstream_cost_micro, t.upstream_cost_unknown`,
		func(rows *sql.Rows, id *int64) (exportRow, error) {
			e := exportRow{kind: "usage"}
			var usageLogID, upstream int64
			var unknown bool
			err := rows.Scan(id, &e.at, &e.userID, &e.model, &e.requestID, &usageLogID,
				&e.usageRetail, &e.planPaid, &e.walletPaid, &upstream, &unknown)
			e.ref = fmt.Sprintf("usage:%d", usageLogID)
			e.upstream = sql.NullInt64{Int64: upstream, Valid: !unknown}
			return e, err
		},
	},
	// The upstream cost of a per-call request whose usage settled is on its settlement.
	{
		"commercial_request_charges c", standingCharge + " AND ", "c.user_id = ?", fmt.Sprintf(`c.created_at, c.user_id, c.model_id, c.request_id,
		c.kind, c.retail_charge_micro, c.sub_deducted_micro, c.wallet_deducted_micro, CASE WHEN %s THEN 1 ELSE 0 END`, chargeCostUnknown),
		func(rows *sql.Rows, id *int64) (exportRow, error) {
			var e exportRow
			var unknown int
			err := rows.Scan(id, &e.at, &e.userID, &e.model, &e.requestID, &e.kind, &e.usageRetail, &e.planPaid, &e.walletPaid, &unknown)
			e.ref = fmt.Sprintf("charge:%d", *id)
			e.upstream.Valid = unknown == 0
			return e, err
		},
	},
	{
		"commercial_ledger_entries t", fmt.Sprintf(`t.entry_type IN (%s, %s, %s, %s) AND (t.entry_type <> %s OR t.delta_micro > 0) AND `,
			lit(LedgerTypePlanPurchase), lit(LedgerTypePlanRefund), lit(LedgerTypeAccountClosure), bonusLedgerTypes, lit(LedgerTypeAdminAdjust)),
		"t.user_id = ?",
		`t.created_at, t.user_id, t.entry_type, t.retail_charge_micro, t.delta_micro, t.ref_id`,
		func(rows *sql.Rows, id *int64) (exportRow, error) {
			e := exportRow{upstream: sql.NullInt64{Valid: true}}
			var retail, delta int64
			err := rows.Scan(id, &e.at, &e.userID, &e.kind, &retail, &delta, &e.ref)
			switch e.kind {
			case LedgerTypePlanPurchase:
				e.planSales = retail
			case LedgerTypePlanRefund:
				e.planSales = -delta
			case LedgerTypeAccountClosure:
				e.forfeited = -delta
			default:
				e.bonus = delta
			}
			return e, err
		},
	},
	// As in the report: a refund that deducted no wallet takes back plan sales, the rest refunds credits.
	{
		"commercial_refunds t", fmt.Sprintf(`t.status <> %s AND `, lit(RefundStatusFailed)),
		`EXISTS (SELECT 1 FROM commercial_orders o WHERE o.order_no = t.order_no AND o.user_id = ?)`,
		`t.created_at, COALESCE((SELECT o.user_id FROM commercial_orders o WHERE o.order_no = t.order_no), 0),
		t.amount_micro, t.wallet_deducted_micro, t.refund_no`,
		func(rows *sql.Rows, id *int64) (exportRow, error) {
			e := exportRow{kind: LedgerTypeRefund, upstream: sql.NullInt64{Valid: true}}
			var amount, walletDeducted int64
			err := rows.Scan(id, &e.at, &e.userID, &amount, &walletDeducted, &e.ref)
			if walletDeducted == 0 {
				e.planSales = -amount
			} else {
				e.topupRefund = amount
			}
			return e, err
		},
	},
}

// exportReport calls emit with every money event of r, a source at a time, each in id order.
// When userID is non-nil, only events belonging to that user are returned.
func (s *Store) exportReport(ctx context.Context, r reportRange, userID *int, emit func(exportRow) error) error {
	for _, src := range exportSources {
		if err := s.exportSource(ctx, r, userID, src, emit); err != nil {
			return fmt.Errorf("export %s: %w", src.from, err)
		}
	}
	return nil
}

func (s *Store) exportSource(ctx context.Context, r reportRange, userID *int, src exportSource, emit func(exportRow) error) error {
	t := src.from[strings.LastIndexByte(src.from, ' ')+1:]
	inRange := fmt.Sprintf(`%s%[2]s.created_at >= ? AND %[2]s.created_at < ?`, src.where, t)
	baseArgs := []any{r.start(), r.end()}
	if userID != nil && src.userWhere != "" {
		inRange = fmt.Sprintf(`%s AND %s`, inRange, src.userWhere)
		baseArgs = append(baseArgs, *userID)
	}
	// Bound the ids first, so batches walk the primary key over the range only.
	var lo, hi sql.NullInt64
	if err := s.db.QueryRowContext(ctx, s.rebind(fmt.Sprintf(`SELECT MIN(%[1]s.id), MAX(%[1]s.id) FROM %s WHERE %s`, t, src.from, inRange)),
		baseArgs...).Scan(&lo, &hi); err != nil || !lo.Valid {
		return err
	}
	q := s.rebind(fmt.Sprintf(`SELECT %[1]s.id, %s FROM %s WHERE %s AND %[1]s.id > ? AND %[1]s.id <= ? ORDER BY %[1]s.id LIMIT %[5]d`,
		t, src.cols, src.from, inRange, exportBatch))
	for last := lo.Int64 - 1; ; {
		batch, err := s.exportBatch(ctx, q, src, baseArgs, &last, hi.Int64)
		if err != nil {
			return err
		}
		for _, e := range batch {
			if err := emit(e); err != nil {
				return err
			}
		}
		if len(batch) < exportBatch {
			return nil
		}
	}
}

// exportBatch reads the batch of rows after *last and moves *last to its final id.
func (s *Store) exportBatch(ctx context.Context, q string, src exportSource, baseArgs []any, last *int64, hi int64) ([]exportRow, error) {
	args := make([]any, 0, len(baseArgs)+2)
	args = append(args, baseArgs...)
	args = append(args, *last, hi)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	batch := make([]exportRow, 0, exportBatch)
	for rows.Next() {
		e, err := src.scan(rows, last)
		if err != nil {
			return nil, err
		}
		batch = append(batch, e)
	}
	return batch, rows.Err()
}
