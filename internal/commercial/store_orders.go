// 职责: 实现支付订单的创建与查询、超时订单置为 expired、未付订单置为 cancelled，以及未付→paid 的幂等核销（入账或开通套餐，并发放邀请返佣）。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/store_plans.go
//   internal/commercial/service_orders.go
//   internal/commercial/models.go
// 注意事项:
//   CompleteOrderPaid 以 UPDATE … WHERE status IN ('pending','expired','cancelled') 的影响行数判定首次核销，重复回调返回 alreadyPaid。
//   过期和取消只表示不再发起新支付：渠道确认已付的过期或已取消订单照常入账；套餐已被删除时改为把实付金额充进钱包。
//   核销事务内查询套餐必须用 getPlanQuery(ctx, tx, …)，不能走 s.db，否则 SQLite 单连接会死锁。

package commercial

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrAlreadyPaid    = errors.New("order already paid or not pending")
	ErrOrderExpired   = errors.New("order has expired")
	ErrOrderCancelled = errors.New("order has been cancelled")
)

func (s *Store) CreateOrder(ctx context.Context, o Order) (*Order, error) {
	now := time.Now().UTC()
	o.CreatedAt = now
	o.UpdatedAt = now
	if o.ExpiresAt.IsZero() {
		o.ExpiresAt = now.Add(30 * time.Minute)
	}
	if s.dialect == "postgres" {
		err := s.db.QueryRowContext(ctx, s.rebind(`
			INSERT INTO commercial_orders
			(order_no, user_id, order_type, plan_id, provider, pay_channel, amount_micro, pay_amount_cny_cents,
			 currency, status, provider_trade_no, pay_url, qr_code, paid_at, expires_at, metadata_json, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id
		`), o.OrderNo, o.UserID, o.OrderType, o.PlanID, o.Provider, o.PayChannel, o.AmountMicro, o.PayAmountCNYCent,
			o.Currency, o.Status, o.ProviderTradeNo, o.PayURL, o.QRCode, o.PaidAt, o.ExpiresAt, "{}", now, now).Scan(&o.ID)
		if err != nil {
			return nil, err
		}
	} else {
		res, err := s.db.ExecContext(ctx, s.rebind(`
			INSERT INTO commercial_orders
			(order_no, user_id, order_type, plan_id, provider, pay_channel, amount_micro, pay_amount_cny_cents,
			 currency, status, provider_trade_no, pay_url, qr_code, paid_at, expires_at, metadata_json, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`), o.OrderNo, o.UserID, o.OrderType, o.PlanID, o.Provider, o.PayChannel, o.AmountMicro, o.PayAmountCNYCent,
			o.Currency, o.Status, o.ProviderTradeNo, o.PayURL, o.QRCode, o.PaidAt, o.ExpiresAt, "{}", now, now)
		if err != nil {
			return nil, err
		}
		o.ID, _ = res.LastInsertId()
	}
	return &o, nil
}

// ExpireOrders marks pending orders past expires_at as expired and returns how many it marked. One
// idempotent UPDATE, safe to run on every replica at once; a late payment still settles the order.
func (s *Store) ExpireOrders(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_orders SET status = ?, updated_at = ?
		WHERE status = ? AND expires_at < ?
	`), OrderStatusExpired, now, OrderStatusPending, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CancelOrder marks the order cancelled if it is still unpaid (pending or expired).
func (s *Store) CancelOrder(ctx context.Context, orderNo string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_orders SET status = ?, updated_at = ?
		WHERE order_no = ? AND status IN (?, ?)
	`), OrderStatusCancelled, now, orderNo, OrderStatusPending, OrderStatusExpired)
	return err
}

func (s *Store) UpdateOrderCheckout(ctx context.Context, orderNo, payURL, qrCode, providerTradeNo string) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_orders SET pay_url = ?, qr_code = ?, provider_trade_no = ?, updated_at = ?
		WHERE order_no = ?
	`), payURL, qrCode, providerTradeNo, time.Now().UTC(), orderNo)
	return err
}

func (s *Store) GetOrderByNo(ctx context.Context, orderNo string) (*Order, error) {
	var o Order
	var planID sql.NullInt64
	var paidAt sql.NullTime
	err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT id, order_no, user_id, order_type, plan_id, provider, pay_channel, amount_micro, pay_amount_cny_cents,
		       currency, status, provider_trade_no, pay_url, qr_code, paid_at, expires_at, created_at, updated_at
		FROM commercial_orders WHERE order_no = ?
	`), orderNo).Scan(
		&o.ID, &o.OrderNo, &o.UserID, &o.OrderType, &planID, &o.Provider, &o.PayChannel,
		&o.AmountMicro, &o.PayAmountCNYCent, &o.Currency, &o.Status, &o.ProviderTradeNo,
		&o.PayURL, &o.QRCode, &paidAt, &o.ExpiresAt, &o.CreatedAt, &o.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if planID.Valid {
		v := planID.Int64
		o.PlanID = &v
	}
	if paidAt.Valid {
		t := paidAt.Time
		o.PaidAt = &t
	}
	return &o, nil
}

func (s *Store) ListOrders(ctx context.Context, userID *int, status string, limit, offset int) ([]Order, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	clauses := []string{}
	args := []any{}
	if userID != nil {
		clauses = append(clauses, "user_id = ?")
		args = append(args, *userID)
	}
	if strings.TrimSpace(status) != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, status)
	}
	where := ""
	if len(clauses) > 0 {
		where = "WHERE " + strings.Join(clauses, " AND ")
	}

	var total int64
	if err := s.db.QueryRowContext(ctx, s.rebind("SELECT COUNT(*) FROM commercial_orders "+where), args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT id, order_no, user_id, order_type, plan_id, provider, pay_channel, amount_micro, pay_amount_cny_cents,
		       currency, status, provider_trade_no, pay_url, qr_code, paid_at, expires_at, created_at, updated_at
		FROM commercial_orders `+where+` ORDER BY id DESC LIMIT ? OFFSET ?
	`), qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []Order
	for rows.Next() {
		var o Order
		var planID sql.NullInt64
		var paidAt sql.NullTime
		if err := rows.Scan(
			&o.ID, &o.OrderNo, &o.UserID, &o.OrderType, &planID, &o.Provider, &o.PayChannel,
			&o.AmountMicro, &o.PayAmountCNYCent, &o.Currency, &o.Status, &o.ProviderTradeNo,
			&o.PayURL, &o.QRCode, &paidAt, &o.ExpiresAt, &o.CreatedAt, &o.UpdatedAt,
		); err != nil {
			return nil, 0, err
		}
		if planID.Valid {
			v := planID.Int64
			o.PlanID = &v
		}
		if paidAt.Valid {
			t := paidAt.Time
			o.PaidAt = &t
		}
		list = append(list, o)
	}
	return list, total, rows.Err()
}

// CompleteOrderPaid transitions an unpaid (pending, expired or cancelled) order to paid idempotently inside a single transaction,
// credits wallet or activates subscription plan, and pays out referral rebate if configured.
// Returns (order, alreadyPaid, error).
func (s *Store) CompleteOrderPaid(ctx context.Context, orderNo, providerTradeNo string, rs *RuntimeSettings) (*Order, bool, error) {
	order, err := s.GetOrderByNo(ctx, orderNo)
	if err != nil {
		return nil, false, err
	}
	if order.Status == OrderStatusPaid {
		return order, true, nil
	}
	// Expiry and cancellation only stop new payments being started: once the gateway confirms the money, it lands.
	if order.Status != OrderStatusPending && order.Status != OrderStatusExpired && order.Status != OrderStatusCancelled {
		return nil, false, ErrAlreadyPaid
	}

	// Ensure user wallet exists before entering write tx.
	if _, err := s.EnsureWallet(ctx, order.UserID, 0, nil); err != nil {
		return nil, false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_orders
		SET status = ?, provider_trade_no = CASE WHEN ? <> '' THEN ? ELSE provider_trade_no END,
		    paid_at = ?, updated_at = ?
		WHERE order_no = ? AND status IN (?, ?, ?)
	`), OrderStatusPaid, providerTradeNo, providerTradeNo, now, now, orderNo, OrderStatusPending, OrderStatusExpired, OrderStatusCancelled)
	if err != nil {
		return nil, false, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		// Another settlement beat us to it, or the order stopped being unpaid meanwhile.
		_ = tx.Rollback()
		latest, getErr := s.GetOrderByNo(ctx, orderNo)
		if getErr != nil {
			return nil, false, getErr
		}
		if latest.Status != OrderStatusPaid {
			return nil, false, ErrAlreadyPaid
		}
		return latest, true, nil
	}

	var plan *Plan
	if order.OrderType == OrderTypePlan && order.PlanID != nil {
		// Query plan through tx (not s.db) to avoid SQLite MaxOpenConns(1) pool deadlock.
		plan, err = s.getPlanQuery(ctx, tx, *order.PlanID)
		if errors.Is(err, ErrNotFound) {
			plan, err = nil, nil // deleted after the order expired: the late payment goes to the wallet instead
		}
		if err != nil {
			return nil, false, err
		}
	}

	if plan != nil {
		sub, err := s.activateSubscriptionTx(ctx, tx, order.UserID, plan, now)
		if err != nil {
			return nil, false, err
		}
		// Record topup total for revenue tracking without adding extra spendable wallet balance.
		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE commercial_wallets SET total_recharged_micro = total_recharged_micro + ?, updated_at = ?
			WHERE user_id = ?
		`), order.AmountMicro, now, order.UserID); err != nil {
			return nil, false, err
		}
		w, err := s.getWalletTx(ctx, tx, order.UserID)
		if err != nil {
			return nil, false, err
		}
		if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
			UserID:            order.UserID,
			EntryType:         LedgerTypePlanPurchase,
			DeltaMicro:        0,
			BalanceAfterMicro: w.BalanceMicro,
			RetailChargeMicro: order.AmountMicro,
			Currency:          order.Currency,
			RefID:             order.OrderNo,
			Note:              fmt.Sprintf("Paid order %s activated plan %s (sub #%d)", order.OrderNo, plan.Slug, sub.ID),
			CreatedAt:         now,
		}); err != nil {
			return nil, false, err
		}
	} else {
		note := fmt.Sprintf("Top-up via %s (%s)", order.Provider, order.PayChannel)
		if order.OrderType == OrderTypePlan {
			note = fmt.Sprintf("Paid plan order %s credited to wallet: the plan no longer exists", order.OrderNo)
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE commercial_wallets
			SET balance_micro = balance_micro + ?,
			    total_recharged_micro = total_recharged_micro + ?,
			    updated_at = ?
			WHERE user_id = ?
		`), order.AmountMicro, order.AmountMicro, now, order.UserID); err != nil {
			return nil, false, err
		}
		w, err := s.getWalletTx(ctx, tx, order.UserID)
		if err != nil {
			return nil, false, err
		}
		if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
			UserID:            order.UserID,
			EntryType:         LedgerTypeTopup,
			DeltaMicro:        order.AmountMicro,
			BalanceAfterMicro: w.BalanceMicro,
			Currency:          order.Currency,
			RefID:             order.OrderNo,
			Note:              note,
			CreatedAt:         now,
		}); err != nil {
			return nil, false, err
		}
	}

	// Referral recharge rebate (if enabled and user has an inviter).
	if rs != nil && rs.InviteRebateEnabled && order.AmountMicro > 0 {
		w, err := s.getWalletTx(ctx, tx, order.UserID)
		if err == nil && w.InvitedByUserID != nil && *w.InvitedByUserID != order.UserID {
			inviterID := *w.InvitedByUserID
			var rebateMicro int64
			mode := rs.InviteRebateMode
			if mode == "fixed" {
				rebateMicro = rs.InviteRebateFixed
			} else {
				mode = "percent"
				rebateMicro = ApplyMultiplier(order.AmountMicro, rs.InviteRebatePercent/100.0)
			}
			if rebateMicro > 0 {
				if _, err := s.getWalletTx(ctx, tx, inviterID); err == nil {
					if _, err := tx.ExecContext(ctx, s.rebind(`
						INSERT INTO commercial_rebates
						(inviter_user_id, invitee_user_id, order_id, order_amount_micro, rebate_amount_micro, rebate_mode, created_at)
						VALUES (?, ?, ?, ?, ?, ?, ?)
					`), inviterID, order.UserID, order.ID, order.AmountMicro, rebateMicro, mode, now); err == nil {
						if _, err := tx.ExecContext(ctx, s.rebind(`
							UPDATE commercial_wallets
							SET balance_micro = balance_micro + ?,
							    total_bonus_micro = total_bonus_micro + ?,
							    updated_at = ?
							WHERE user_id = ?
						`), rebateMicro, rebateMicro, now, inviterID); err != nil {
							return nil, false, err
						}
						inviterWallet, err := s.getWalletTx(ctx, tx, inviterID)
						if err != nil {
							return nil, false, err
						}
						if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
							UserID:            inviterID,
							EntryType:         LedgerTypeInviteRebate,
							DeltaMicro:        rebateMicro,
							BalanceAfterMicro: inviterWallet.BalanceMicro,
							Currency:          "USD",
							RefID:             order.OrderNo,
							Note:              fmt.Sprintf("Referral rebate from user #%d order %s", order.UserID, order.OrderNo),
							CreatedAt:         now,
						}); err != nil {
							return nil, false, err
						}
					}
				}
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	latest, err := s.GetOrderByNo(ctx, orderNo)
	return latest, false, err
}
