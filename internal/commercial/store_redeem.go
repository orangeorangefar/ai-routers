// 职责: 实现兑换码批量生成、列表与删除，以及校验、计次、防重复领取并入账的原子兑换。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/store_wallet.go
//   internal/commercial/handlers_redeem.go
// 注意事项:
//   同一用户重复领取由 commercial_redeem_claims 的 UNIQUE(redeem_code_id, user_id) 兜底。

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
	ErrRedeemUnavailable    = errors.New("redeem code invalid, expired, or exhausted")
	ErrRedeemAlreadyClaimed = errors.New("redeem code already claimed by this user")
)

func (s *Store) BatchCreateRedeemCodes(ctx context.Context, count int, prefix string, valueMicro int64, maxUses int, expiresAt *time.Time, batchLabel string, createdBy int) ([]RedeemCode, error) {
	if count <= 0 || count > 500 {
		return nil, fmt.Errorf("count must be between 1 and 500")
	}
	if valueMicro <= 0 {
		return nil, fmt.Errorf("value must be positive")
	}
	if maxUses <= 0 {
		maxUses = 1
	}
	prefix = strings.ToUpper(strings.TrimSpace(prefix))
	if prefix == "" {
		prefix = "RDM-"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	created := make([]RedeemCode, 0, count)
	for i := 0; i < count; i++ {
		code := generateCode(prefix, 6)
		rc := RedeemCode{
			Code:       code,
			ValueMicro: valueMicro,
			MaxUses:    maxUses,
			UsedCount:  0,
			ExpiresAt:  expiresAt,
			Enabled:    true,
			BatchLabel: batchLabel,
			CreatedBy:  createdBy,
			CreatedAt:  now,
		}
		if s.dialect == "postgres" {
			err := tx.QueryRowContext(ctx, s.rebind(`
				INSERT INTO commercial_redeem_codes
				(code, value_micro, max_uses, used_count, expires_at, enabled, batch_label, created_by, created_at)
				VALUES (?, ?, ?, 0, ?, TRUE, ?, ?, ?) RETURNING id
			`), rc.Code, rc.ValueMicro, rc.MaxUses, rc.ExpiresAt, rc.BatchLabel, rc.CreatedBy, now).Scan(&rc.ID)
			if err != nil {
				return nil, err
			}
		} else {
			res, err := tx.ExecContext(ctx, s.rebind(`
				INSERT INTO commercial_redeem_codes
				(code, value_micro, max_uses, used_count, expires_at, enabled, batch_label, created_by, created_at)
				VALUES (?, ?, ?, 0, ?, TRUE, ?, ?, ?)
			`), rc.Code, rc.ValueMicro, rc.MaxUses, rc.ExpiresAt, rc.BatchLabel, rc.CreatedBy, now)
			if err != nil {
				return nil, err
			}
			rc.ID, _ = res.LastInsertId()
		}
		created = append(created, rc)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

func (s *Store) ListRedeemCodes(ctx context.Context, limit, offset int) ([]RedeemCode, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM commercial_redeem_codes`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT id, code, value_micro, max_uses, used_count, expires_at, enabled, batch_label, created_by, created_at
		FROM commercial_redeem_codes ORDER BY id DESC LIMIT ? OFFSET ?
	`), limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []RedeemCode
	for rows.Next() {
		var rc RedeemCode
		var exp sql.NullTime
		if err := rows.Scan(&rc.ID, &rc.Code, &rc.ValueMicro, &rc.MaxUses, &rc.UsedCount, &exp, &rc.Enabled, &rc.BatchLabel, &rc.CreatedBy, &rc.CreatedAt); err != nil {
			return nil, 0, err
		}
		if exp.Valid {
			t := exp.Time
			rc.ExpiresAt = &t
		}
		list = append(list, rc)
	}
	return list, total, rows.Err()
}

func (s *Store) DeleteRedeemCode(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM commercial_redeem_codes WHERE id = ?`), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ClaimRedeemCode atomically validates, increments used_count, records claim uniqueness, and credits user wallet.
func (s *Store) ClaimRedeemCode(ctx context.Context, userID int, rawCode string) (int64, *Wallet, error) {
	code := strings.ToUpper(strings.TrimSpace(rawCode))
	if code == "" {
		return 0, nil, ErrRedeemUnavailable
	}
	if _, err := s.EnsureWallet(ctx, userID, 0, nil); err != nil {
		return 0, nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var rc RedeemCode
	var exp sql.NullTime
	err = tx.QueryRowContext(ctx, s.rebind(`
		SELECT id, code, value_micro, max_uses, used_count, expires_at, enabled
		FROM commercial_redeem_codes WHERE code = ?
	`), code).Scan(&rc.ID, &rc.Code, &rc.ValueMicro, &rc.MaxUses, &rc.UsedCount, &exp, &rc.Enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, ErrRedeemUnavailable
	}
	if err != nil {
		return 0, nil, err
	}
	now := time.Now().UTC()
	if !rc.Enabled || (exp.Valid && !exp.Time.After(now)) {
		return 0, nil, ErrRedeemUnavailable
	}

	// Check if user already claimed this code.
	var already int
	if err := tx.QueryRowContext(ctx, s.rebind(`
		SELECT COUNT(*) FROM commercial_redeem_claims WHERE redeem_code_id = ? AND user_id = ?
	`), rc.ID, userID).Scan(&already); err != nil {
		return 0, nil, err
	}
	if already > 0 {
		return 0, nil, ErrRedeemAlreadyClaimed
	}

	res, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_redeem_codes
		SET used_count = used_count + 1
		WHERE id = ? AND enabled = TRUE AND used_count < max_uses
		  AND (expires_at IS NULL OR expires_at > ?)
	`), rc.ID, now)
	if err != nil {
		return 0, nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 0, nil, ErrRedeemUnavailable
	}

	if _, err := tx.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_redeem_claims (redeem_code_id, user_id, claimed_at) VALUES (?, ?, ?)
	`), rc.ID, userID, now); err != nil {
		return 0, nil, ErrRedeemAlreadyClaimed
	}

	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_wallets
		SET balance_micro = balance_micro + ?,
		    total_bonus_micro = total_bonus_micro + ?,
		    updated_at = ?
		WHERE user_id = ?
	`), rc.ValueMicro, rc.ValueMicro, now, userID); err != nil {
		return 0, nil, err
	}

	w, err := s.getWalletTx(ctx, tx, userID)
	if err != nil {
		return 0, nil, err
	}

	if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID:            userID,
		EntryType:         LedgerTypeRedeem,
		DeltaMicro:        rc.ValueMicro,
		BalanceAfterMicro: w.BalanceMicro,
		Currency:          "USD",
		RefID:             rc.Code,
		Note:              fmt.Sprintf("Redeemed code %s", rc.Code),
		CreatedAt:         now,
	}); err != nil {
		return 0, nil, err
	}

	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return rc.ValueMicro, w, nil
}
