// 职责: 在订单核销事务内按上限发放邀请返佣（只返首单、单笔固定返佣封顶、每个被邀请人累计封顶），并校验这些返佣设置。
// 关联文件:
//   internal/commercial/store_orders.go
//   internal/commercial/store_invites.go
//   internal/commercial/models.go
//   internal/commercial/migrations.go
// 注意事项:
//   上限要读付款人之前的订单和返佣，必须在付款人钱包行已被本事务加锁之后读，同一付款人的并发核销才能看到彼此；
//   CompleteOrderPaid 为此在 PostgreSQL/MySQL 上用 READ COMMITTED 开事务。
//   rebate_first_order_only 是指针：旧设置 JSON 和旧前端都不带这个键，nil 按默认 true 处理，不能把 nil 当 false。
//   邀请人注销或被停用时不返佣：核销前由 Service.completeOrderPaid 查账户状态并记原因；事务内只按钱包的 CLOSED 邀请码兜住并发注销。

package commercial

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/samber/lo"
)

// rebateFirstOrderOnly reports whether only an invitee's first paid order earns a rebate (the default).
func (rs *RuntimeSettings) rebateFirstOrderOnly() bool {
	return lo.FromPtrOr(rs.RebateFirstOrderOnly, true)
}

// validateRebateSettings refuses negative rebate caps; 0 means no cap.
func validateRebateSettings(rs *RuntimeSettings) error {
	for _, f := range []struct {
		name  string
		value int64
	}{
		{"rebate_max_per_invitee_micro", rs.RebateMaxPerInviteeMicro},
		{"rebate_fixed_cap_micro", rs.RebateFixedCapMicro},
	} {
		if f.value < 0 {
			return &settingError{f.name, "must not be negative; 0 means no cap"}
		}
	}
	return nil
}

func migrateRebateInviteeIndex(ctx context.Context, tx *sql.Tx, d dialect) error {
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_rebates_invitee", "commercial_rebates", "invitee_user_id", false)
}

// payRebateTx pays the payer's inviter a rebate on a newly paid order, within the caps: with
// rebate_first_order_only only the payer's first paid order earns one; a fixed rebate never exceeds the
// order amount nor rebate_fixed_cap_micro; and the rebates earned through one invitee never add up to more
// than rebate_max_per_invitee_micro. The payer's wallet row must already be locked by tx.
func (s *Store) payRebateTx(ctx context.Context, tx *sql.Tx, order *Order, rs *RuntimeSettings, now time.Time) error {
	if rs == nil || !rs.InviteRebateEnabled || order.AmountMicro <= 0 {
		return nil
	}
	payer, err := s.getWalletTx(ctx, tx, order.UserID)
	if err != nil {
		return err
	}
	if payer.InvitedByUserID == nil || *payer.InvitedByUserID == order.UserID {
		return nil
	}
	inviterID := *payer.InvitedByUserID

	if rs.rebateFirstOrderOnly() {
		var earlier int
		// paid_at stays set on a refunded order, so refunding and paying again earns nothing more.
		if err := tx.QueryRowContext(ctx, s.rebind(`
			SELECT COUNT(*) FROM commercial_orders WHERE user_id = ? AND id <> ? AND paid_at IS NOT NULL
		`), order.UserID, order.ID).Scan(&earlier); err != nil {
			return err
		}
		if earlier > 0 {
			return nil
		}
	}
	mode, rebate := rs.InviteRebateMode, int64(0)
	if mode == "fixed" {
		rebate = min(rs.InviteRebateFixed, order.AmountMicro)
		if rs.RebateFixedCapMicro > 0 {
			rebate = min(rebate, rs.RebateFixedCapMicro)
		}
	} else {
		mode = "percent"
		rebate = ApplyMultiplier(order.AmountMicro, rs.InviteRebatePercent/100.0)
	}
	if rs.RebateMaxPerInviteeMicro > 0 {
		var earned int64
		if err := tx.QueryRowContext(ctx, s.rebind(`
			SELECT COALESCE(SUM(rebate_amount_micro), 0) FROM commercial_rebates WHERE invitee_user_id = ?
		`), order.UserID).Scan(&earned); err != nil {
			return err
		}
		rebate = min(rebate, rs.RebateMaxPerInviteeMicro-earned)
	}
	if rebate <= 0 {
		return nil
	}

	res, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_wallets
		SET balance_micro = balance_micro + ?, total_bonus_micro = total_bonus_micro + ?, updated_at = ?
		WHERE user_id = ? AND invite_code NOT LIKE ?
	`), rebate, rebate, now, inviterID, closedInviteCodePrefix+"%")
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err // no wallet, or the inviter deleted the account: nobody to pay
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_rebates
		(inviter_user_id, invitee_user_id, order_id, order_amount_micro, rebate_amount_micro, rebate_mode, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`), inviterID, order.UserID, order.ID, order.AmountMicro, rebate, mode, now); err != nil {
		return err
	}
	inviter, err := s.getWalletTx(ctx, tx, inviterID)
	if err != nil {
		return err
	}
	return s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID:            inviterID,
		EntryType:         LedgerTypeInviteRebate,
		DeltaMicro:        rebate,
		BalanceAfterMicro: inviter.BalanceMicro,
		Currency:          "USD",
		RefID:             order.OrderNo,
		Note:              fmt.Sprintf("Referral rebate from user #%d order %s", order.UserID, order.OrderNo),
		CreatedAt:         now,
	})
}
