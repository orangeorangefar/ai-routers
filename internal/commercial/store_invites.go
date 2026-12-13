// 职责: 按邀请码反查邀请人，并统计邀请人数、返佣总额与最近的返佣记录。
// 关联文件:
//   internal/commercial/store_orders.go
//   internal/commercial/service_register.go
//   internal/commercial/handlers_invites.go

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

func (s *Store) GetInviteStats(ctx context.Context, userID int) (invitedCount int64, totalRebateMicro int64, records []RebateRecord, err error) {
	if err = s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_wallets WHERE invited_by_user_id = ?`), userID).Scan(&invitedCount); err != nil {
		return
	}
	if err = s.db.QueryRowContext(ctx, s.rebind(`SELECT COALESCE(SUM(rebate_amount_micro), 0) FROM commercial_rebates WHERE inviter_user_id = ?`), userID).Scan(&totalRebateMicro); err != nil {
		return
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT id, inviter_user_id, invitee_user_id, order_id, order_amount_micro, rebate_amount_micro, rebate_mode, created_at
		FROM commercial_rebates WHERE inviter_user_id = ? ORDER BY id DESC LIMIT 50
	`), userID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var r RebateRecord
		if scanErr := rows.Scan(&r.ID, &r.InviterUserID, &r.InviteeUserID, &r.OrderID, &r.OrderAmountMicro, &r.RebateAmountMicro, &r.RebateMode, &r.CreatedAt); scanErr != nil {
			err = scanErr
			return
		}
		records = append(records, r)
	}
	err = rows.Err()
	return
}
