// 职责: 列出用户自己的扣费明细：用量结算加仍有效的按次与估算扣费，按 quota_timezone 的日期范围分页，或按请求 ID 批量查。
// 关联文件:
//   internal/commercial/handlers_billing.go
//   internal/commercial/store_reports.go
//   internal/commercial/store_settlement.go
//   internal/commercial/store_charges.go
// 遵循的 Rules:
//   .agents/rules/database-indexes.md
// 注意事项:
//   面向租户：不返回上游成本、毛利和倍率。
//   按次计价的请求只列按次扣费那一行：它的结算行零售价为 0，只记上游成本。
//   按请求 ID 查询靠两张表 request_id 上的索引（idx_commercial_settlements_request、idx_commercial_request_charges_request）。

package commercial

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// UserCharge is what one request charged its user, and what paid for it.
type UserCharge struct {
	Type              string    `json:"type"` // usage: settled from reported usage; per_call; estimate: charged without usage
	ID                int64     `json:"id"`   // of the settlement or the request charge, by type
	CreatedAt         time.Time `json:"created_at"`
	Model             string    `json:"model"`
	RequestID         int64     `json:"request_id"`
	RetailChargeMicro int64     `json:"retail_charge_micro"`
	PlanPaidMicro     int64     `json:"plan_paid_micro"`
	WalletPaidMicro   int64     `json:"wallet_paid_micro"`
	PaidFrom          string    `json:"paid_from"` // plan, wallet, plan+wallet, or none
	Estimated         bool      `json:"estimated"`
}

// userChargesWhere selects a user's charges that match a condition, given once on settlements s and once on request
// charges c; its arguments are the user and the condition's, twice.
func userChargesWhere(onSettlement, onCharge string) string {
	return fmt.Sprintf(`
	SELECT 'usage' AS charge_type, s.id, s.created_at, s.model_id, s.request_id, s.retail_charge_micro,
		s.sub_deducted_micro, s.wallet_deducted_micro, 0 AS estimated
	FROM commercial_usage_settlements s
	WHERE s.user_id = ? AND %s AND NOT (s.request_id <> 0 AND EXISTS (
		SELECT 1 FROM commercial_request_charges p WHERE p.request_id = s.request_id AND p.kind = %s AND p.status = %s))
	UNION ALL
	SELECT c.kind, c.id, c.created_at, c.model_id, c.request_id, c.retail_charge_micro,
		c.sub_deducted_micro, c.wallet_deducted_micro, CASE WHEN c.kind = %s THEN 1 ELSE 0 END
	FROM commercial_request_charges c
	WHERE c.user_id = ? AND %s AND %s`,
		onSettlement, lit(chargeKindPerCall), lit(chargeStatusCharged), lit(chargeKindEstimate), standingCharge, onCharge)
}

// userCharges selects a user's charges in a range; its arguments are the user, start and end, twice.
var userCharges = userChargesWhere("s.created_at >= ? AND s.created_at < ?", "c.created_at >= ? AND c.created_at < ?")

// ListUserCharges pages userID's charges in r, newest first, and counts them all.
func (s *Store) ListUserCharges(ctx context.Context, userID int, r reportRange, limit, offset int) ([]UserCharge, int64, error) {
	args := []any{userID, r.start(), r.end(), userID, r.start(), r.end()}
	var total int64
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM (`+userCharges+`) x`), args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	items, err := s.queryUserCharges(ctx, userCharges, " LIMIT ? OFFSET ?", append(args, limit, offset))
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// ListUserChargesForRequests lists every charge userID has for requestIDs, whatever their day, newest first.
func (s *Store) ListUserChargesForRequests(ctx context.Context, userID int, requestIDs []int64) ([]UserCharge, error) {
	if len(requestIDs) == 0 {
		return []UserCharge{}, nil
	}
	in := "request_id IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(requestIDs)), ", ") + ")"
	args := make([]any, 0, 2*(len(requestIDs)+1))
	for range 2 {
		args = append(args, userID)
		for _, id := range requestIDs {
			args = append(args, id)
		}
	}
	return s.queryUserCharges(ctx, userChargesWhere("s."+in, "c."+in), "", args)
}

// queryUserCharges runs a userChargesWhere query newest first, with page (LIMIT and OFFSET, or nothing) after.
func (s *Store) queryUserCharges(ctx context.Context, charges, page string, args []any) ([]UserCharge, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT * FROM (`+charges+`) x
		ORDER BY created_at DESC, id DESC, charge_type`+page), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []UserCharge{}
	for rows.Next() {
		var c UserCharge
		var estimated int
		if err := rows.Scan(&c.Type, &c.ID, &c.CreatedAt, &c.Model, &c.RequestID, &c.RetailChargeMicro,
			&c.PlanPaidMicro, &c.WalletPaidMicro, &estimated); err != nil {
			return nil, err
		}
		c.Estimated = estimated != 0
		c.PaidFrom = paidFrom(c.PlanPaidMicro, c.WalletPaidMicro)
		items = append(items, c)
	}
	return items, rows.Err()
}

// paidFrom names what paid for a charge: plan, wallet, plan+wallet, or none.
func paidFrom(planMicro, walletMicro int64) string {
	switch {
	case planMicro > 0 && walletMicro > 0:
		return "plan+wallet"
	case planMicro > 0:
		return "plan"
	case walletMicro > 0:
		return "wallet"
	}
	return "none"
}

// migrateSettlementUserIndex indexes settlements by user and time: users page their own charges over a date range.
func migrateSettlementUserIndex(ctx context.Context, tx *sql.Tx, d dialect) error {
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_settlements_user_created", "commercial_usage_settlements", "user_id, created_at", false)
}
