// 职责: 按邀请码反查邀请人，并统计邀请人数、扣掉退款扣回后的返佣总额与最近的返佣记录。
// 关联文件:
//   internal/commercial/store_orders.go
//   internal/commercial/store_refunds.go
//   internal/commercial/service_register.go
//   internal/commercial/handlers_invites.go
// 注意事项:
//   扣回只算没失败的退款：退款失败时扣回的返佣已经还给邀请人；余额不够没扣到的差额 (rebate_shortfall_micro) 留在邀请人手里，不算扣回。

package commercial

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

func (s *Store) FindUserIDByInviteCode(ctx context.Context, inviteCode string) (int, error) {
	code := strings.ToUpper(strings.TrimSpace(inviteCode))
	if code == "" {
		return 0, ErrNotFound
	}
	var uid int
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT user_id FROM commercial_wallets WHERE invite_code = ?`), code).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return uid, err
}

func (s *Store) GetInviteStats(ctx context.Context, userID int) (int64, int64, []RebateRecord, error) {
	invited, totalRebate, _, records, err := s.GetInviteStatsPage(ctx, userID, 50, 0)
	return invited, totalRebate, records, err
}

func (s *Store) GetInviteStatsPage(ctx context.Context, userID, limit, offset int) (int64, int64, int64, []RebateRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var (
		invitedCount     int64
		totalRebateMicro int64
		recordsTotal     int64
		records          []RebateRecord
	)
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_wallets WHERE invited_by_user_id = ?`), userID).Scan(&invitedCount); err != nil {
		return 0, 0, 0, nil, err
	}
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*), COALESCE(SUM(rebate_amount_micro), 0) FROM commercial_rebates WHERE inviter_user_id = ?`), userID).Scan(&recordsTotal, &totalRebateMicro); err != nil {
		return 0, 0, 0, nil, err
	}
	// What refunds took back from this inviter: the total and each record are net of it.
	var reversed int64
	if err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT COALESCE(SUM(rf.rebate_reversed_micro), 0)
		FROM commercial_rebates rb
		JOIN commercial_orders o ON o.id = rb.order_id
		JOIN commercial_refunds rf ON rf.order_no = o.order_no
		WHERE rb.inviter_user_id = ? AND rf.status <> ?
	`), userID, RefundStatusFailed).Scan(&reversed); err != nil {
		return 0, 0, 0, nil, err
	}
	totalRebateMicro -= reversed
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT rb.id, rb.inviter_user_id, rb.invitee_user_id, rb.order_id, rb.order_amount_micro, rb.rebate_amount_micro, rb.rebate_mode,
			rb.created_at, COALESCE((
				SELECT SUM(rf.rebate_reversed_micro) FROM commercial_refunds rf
				JOIN commercial_orders o ON o.order_no = rf.order_no
				WHERE o.id = rb.order_id AND rf.status <> ?
			), 0)
		FROM commercial_rebates rb WHERE rb.inviter_user_id = ? ORDER BY rb.id DESC LIMIT ? OFFSET ?
	`), RefundStatusFailed, userID, limit, offset)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r RebateRecord
		if scanErr := rows.Scan(&r.ID, &r.InviterUserID, &r.InviteeUserID, &r.OrderID, &r.OrderAmountMicro, &r.RebateAmountMicro, &r.RebateMode,
			&r.CreatedAt, &r.ReversedMicro); scanErr != nil {
			return 0, 0, 0, nil, scanErr
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return 0, 0, 0, nil, err
	}
	return invitedCount, totalRebateMicro, recordsTotal, records, nil
}
