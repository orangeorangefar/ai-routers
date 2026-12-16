// 职责: 实现钱包的创建与查询、管理员调账，以及只追加的账变流水写入与分页查询。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/models.go
//   internal/commercial/handlers_wallet.go
// 注意事项:
//   每次余额变动都要在同一事务内调用 insertLedgerTx 记录 balance_after，流水只追加不修改。
//   EnsureWallet 只在首次建钱包时发放欢迎赠金，其余调用方一律传 0。
//   流水金额都是微美元，insertLedgerTx 一律记 currency=USD，忽略调用方传入的币种；
//   早期订单入账（充值、套餐购买）的流水按支付币种标成了 CNY，金额本来就是微美元，迁移 billing_0012 只改标签。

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
	ErrInsufficientBalance = errors.New("insufficient wallet balance")
	// ErrAdjustConflict: the adjustment number was already used for a different amount.
	ErrAdjustConflict = errors.New("adjustment number already used for a different amount")
)

// EnsureWallet returns an existing wallet for userID or atomically creates one with optional welcome credit & inviter.
func (s *Store) EnsureWallet(ctx context.Context, userID int, welcomeCreditMicro int64, invitedByUserID *int) (*Wallet, error) {
	w, err := s.GetWallet(ctx, userID)
	if err == nil {
		return w, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	if welcomeCreditMicro < 0 {
		welcomeCreditMicro = 0
	}

	var lastErr error
	for range 5 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}

		// Re-check inside transaction.
		if existing, err := s.getWalletTx(ctx, tx, userID); err == nil {
			_ = tx.Rollback()
			return existing, nil
		}

		now := time.Now().UTC()
		inviteCode := generateCode("AR", 6) // 48-bit invite code entropy

		_, err = tx.ExecContext(ctx, s.rebind(`
			INSERT INTO commercial_wallets
			(user_id, balance_micro, total_recharged_micro, total_consumed_micro, total_bonus_micro, invite_code, invited_by_user_id, created_at, updated_at)
			VALUES (?, ?, 0, 0, ?, ?, ?, ?, ?)
		`), userID, welcomeCreditMicro, welcomeCreditMicro, inviteCode, invitedByUserID, now, now)
		if err != nil {
			_ = tx.Rollback()
			// If another request created this user's wallet concurrently, return it immediately.
			if existing, getErr := s.GetWallet(ctx, userID); getErr == nil {
				return existing, nil
			}
			// Otherwise likely an invite_code collision; retry with a fresh code.
			lastErr = err
			continue
		}

		if welcomeCreditMicro > 0 {
			if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
				UserID:            userID,
				EntryType:         LedgerTypeWelcomeBonus,
				DeltaMicro:        welcomeCreditMicro,
				BalanceAfterMicro: welcomeCreditMicro,
				Currency:          "USD",
				RefID:             fmt.Sprintf("welcome:%d", userID),
				Note:              "Welcome trial credit",
				CreatedAt:         now,
			}); err != nil {
				_ = tx.Rollback()
				return nil, err
			}
		}

		if err := tx.Commit(); err != nil {
			lastErr = err
			continue
		}
		return s.GetWallet(ctx, userID)
	}
	return nil, fmt.Errorf("create wallet after retries: %w", lastErr)
}

func (s *Store) GetWallet(ctx context.Context, userID int) (*Wallet, error) {
	return s.getWalletQuery(ctx, s.db, userID)
}

func (s *Store) getWalletTx(ctx context.Context, tx *sql.Tx, userID int) (*Wallet, error) {
	return s.getWalletQuery(ctx, tx, userID)
}

func (s *Store) getWalletQuery(ctx context.Context, qr queryRower, userID int) (*Wallet, error) {
	var (
		w         Wallet
		invitedBy sql.NullInt64
	)
	err := qr.QueryRowContext(ctx, s.rebind(`
		SELECT user_id, balance_micro, total_recharged_micro, total_consumed_micro, total_bonus_micro,
		       invite_code, invited_by_user_id, created_at, updated_at
		FROM commercial_wallets WHERE user_id = ?
	`), userID).Scan(
		&w.UserID, &w.BalanceMicro, &w.TotalRechargedMicro, &w.TotalConsumedMicro, &w.TotalBonusMicro,
		&w.InviteCode, &invitedBy, &w.CreatedAt, &w.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if invitedBy.Valid {
		v := int(invitedBy.Int64)
		w.InvitedByUserID = &v
	}
	w.AvailableMicro = w.BalanceMicro
	return &w, nil
}

// ListWalletsFiltered lists wallets paginated across the full database, optionally filtering by
// invite code substring, exact numeric user_id, or a pre-resolved list of matching user IDs (e.g. email match).
func (s *Store) ListWalletsFiltered(ctx context.Context, query string, matchedUserIDs []int, limit, offset int) ([]Wallet, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	q := strings.TrimSpace(query)
	where := ""
	args := []any{}
	if q != "" {
		orClauses := []string{"UPPER(invite_code) LIKE ?"}
		args = append(args, "%"+strings.ToUpper(q)+"%")
		if len(matchedUserIDs) > 0 {
			placeholders := make([]string, len(matchedUserIDs))
			for i, uid := range matchedUserIDs {
				placeholders[i] = "?"
				args = append(args, uid)
			}
			orClauses = append(orClauses, "user_id IN ("+strings.Join(placeholders, ",")+")")
		}
		where = "WHERE (" + strings.Join(orClauses, " OR ") + ")"
	}

	var total int64
	if err := s.db.QueryRowContext(ctx, s.rebind("SELECT COUNT(*) FROM commercial_wallets "+where), args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT user_id, balance_micro, total_recharged_micro, total_consumed_micro, total_bonus_micro,
		       invite_code, invited_by_user_id, created_at, updated_at
		FROM commercial_wallets `+where+` ORDER BY updated_at DESC LIMIT ? OFFSET ?
	`), qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []Wallet
	for rows.Next() {
		var w Wallet
		var invitedBy sql.NullInt64
		if err := rows.Scan(
			&w.UserID, &w.BalanceMicro, &w.TotalRechargedMicro, &w.TotalConsumedMicro, &w.TotalBonusMicro,
			&w.InviteCode, &invitedBy, &w.CreatedAt, &w.UpdatedAt,
		); err != nil {
			return nil, 0, err
		}
		if invitedBy.Valid {
			v := int(invitedBy.Int64)
			w.InvitedByUserID = &v
		}
		w.AvailableMicro = w.BalanceMicro
		list = append(list, w)
	}
	return list, total, rows.Err()
}

// AdjustWallet atomically applies deltaMicro (positive credit or negative debit) and appends an immutable ledger entry.
func (s *Store) AdjustWallet(ctx context.Context, userID int, deltaMicro int64, entryType, refID, note string, isTopup, isBonus bool) (*Wallet, error) {
	w, _, err := s.adjustWallet(ctx, userID, deltaMicro, entryType, refID, note, isTopup, isBonus, false)
	return w, err
}

// AdjustWalletOnce is AdjustWallet for a retried request: when userID's ledger already holds an entryType entry
// with refID, nothing is applied and the wallet comes back with replayed set; a different amount is ErrAdjustConflict.
func (s *Store) AdjustWalletOnce(ctx context.Context, userID int, deltaMicro int64, entryType, refID, note string, isBonus bool) (*Wallet, bool, error) {
	return s.adjustWallet(ctx, userID, deltaMicro, entryType, refID, note, false, isBonus, true)
}

func (s *Store) adjustWallet(ctx context.Context, userID int, deltaMicro int64, entryType, refID, note string, isTopup, isBonus, once bool) (*Wallet, bool, error) {
	if deltaMicro == 0 {
		return nil, false, fmt.Errorf("%w: wallet adjustment amount must be non-zero", ErrInvalidInput)
	}
	if _, err := s.EnsureWallet(ctx, userID, 0, nil); err != nil {
		return nil, false, err
	}

	var opts *sql.TxOptions
	if once {
		opts = s.readCommitted() // the ledger check must see what a retry that held the lock first committed
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if once {
		// Locked first, so a concurrent retry waits here and then sees this one's entry.
		if err := s.lockWalletTx(ctx, tx, userID); err != nil {
			return nil, false, err
		}
		var applied int64
		err := tx.QueryRowContext(ctx, s.rebind(`
			SELECT delta_micro FROM commercial_ledger_entries WHERE user_id = ? AND entry_type = ? AND ref_id = ?
		`), userID, entryType, refID).Scan(&applied)
		switch {
		case err == nil && applied != deltaMicro:
			return nil, false, ErrAdjustConflict
		case err == nil:
			w, err := s.getWalletTx(ctx, tx, userID)
			return w, true, err
		case !errors.Is(err, sql.ErrNoRows):
			return nil, false, err
		}
	}

	w, err := s.getWalletTx(ctx, tx, userID)
	if err != nil {
		return nil, false, err
	}

	newBal := w.BalanceMicro + deltaMicro
	if deltaMicro < 0 && newBal < 0 {
		return nil, false, ErrInsufficientBalance
	}

	now := time.Now().UTC()
	var addRecharge, addBonus, addConsumed int64
	if deltaMicro > 0 {
		if isTopup {
			addRecharge = deltaMicro
		}
		if isBonus {
			addBonus = deltaMicro
		}
	} else if deltaMicro < 0 && entryType == LedgerTypeUsage {
		addConsumed = -deltaMicro
	}

	query := `
		UPDATE commercial_wallets
		SET balance_micro = balance_micro + ?,
		    total_recharged_micro = total_recharged_micro + ?,
		    total_consumed_micro = total_consumed_micro + ?,
		    total_bonus_micro = total_bonus_micro + ?,
		    updated_at = ?
		WHERE user_id = ?`
	args := []any{deltaMicro, addRecharge, addConsumed, addBonus, now, userID}
	if deltaMicro < 0 {
		query += ` AND (balance_micro + ?) >= 0`
		args = append(args, deltaMicro)
	}
	res, err := tx.ExecContext(ctx, s.rebind(query), args...)
	if err != nil {
		return nil, false, err
	}
	affected, _ := res.RowsAffected()
	if affected != 1 {
		return nil, false, ErrInsufficientBalance
	}

	updatedWallet, err := s.getWalletTx(ctx, tx, userID)
	if err != nil {
		return nil, false, err
	}

	if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID:            userID,
		EntryType:         entryType,
		DeltaMicro:        deltaMicro,
		BalanceAfterMicro: updatedWallet.BalanceMicro,
		Currency:          "USD",
		RefID:             refID,
		Note:              note,
		CreatedAt:         now,
	}); err != nil {
		return nil, false, err
	}

	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return updatedWallet, false, nil
}

func (s *Store) insertLedgerTx(ctx context.Context, tx *sql.Tx, e LedgerEntry) error {
	// Wallet amounts are micro-USD whatever the payment currency, so the ledger currency is always USD.
	e.Currency = "USD"
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	_, err := tx.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_ledger_entries
		(user_id, entry_type, delta_micro, balance_after_micro, upstream_cost_micro, retail_charge_micro,
		 currency, ref_id, model_id, request_id, usage_log_id, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), e.UserID, e.EntryType, e.DeltaMicro, e.BalanceAfterMicro, e.UpstreamCostMicro, e.RetailChargeMicro,
		e.Currency, e.RefID, e.ModelID, e.RequestID, e.UsageLogID, e.Note, e.CreatedAt)
	return err
}

// migrateLedgerCurrencyUSD relabels ledger rows recorded before every row was USD: paid orders carried the
// payment currency (CNY), though their amounts were micro-USD already. Only the label changes.
func migrateLedgerCurrencyUSD(ctx context.Context, tx *sql.Tx, _ dialect) error {
	_, err := tx.ExecContext(ctx, `UPDATE commercial_ledger_entries SET currency = 'USD' WHERE currency <> 'USD'`)
	return err
}

func (s *Store) ListLedger(ctx context.Context, userID int, entryType string, limit, offset int) ([]LedgerEntry, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	where := "WHERE user_id = ?"
	args := []any{userID}
	if strings.TrimSpace(entryType) != "" {
		where += " AND entry_type = ?"
		args = append(args, entryType)
	}

	var total int64
	if err := s.db.QueryRowContext(ctx, s.rebind("SELECT COUNT(*) FROM commercial_ledger_entries "+where), args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT id, user_id, entry_type, delta_micro, balance_after_micro, upstream_cost_micro, retail_charge_micro,
		       currency, ref_id, model_id, request_id, usage_log_id, note, created_at
		FROM commercial_ledger_entries `+where+` ORDER BY id DESC LIMIT ? OFFSET ?
	`), qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var entries []LedgerEntry
	for rows.Next() {
		var e LedgerEntry
		if err := rows.Scan(
			&e.ID, &e.UserID, &e.EntryType, &e.DeltaMicro, &e.BalanceAfterMicro,
			&e.UpstreamCostMicro, &e.RetailChargeMicro, &e.Currency, &e.RefID,
			&e.ModelID, &e.RequestID, &e.UsageLogID, &e.Note, &e.CreatedAt,
		); err != nil {
			return nil, 0, err
		}
		entries = append(entries, e)
	}
	return entries, total, rows.Err()
}

// ExportLedger streams a user's ledger entries newest-first using keyset pagination, closing each batch's
// cursor before invoking emit so SQLite's single connection is never held across slow HTTP writes.
func (s *Store) ExportLedger(ctx context.Context, userID int, entryType string, emit func(LedgerEntry) error) error {
	var lastID int64
	entryType = strings.TrimSpace(entryType)
	for {
		batch, err := s.exportLedgerBatch(ctx, userID, entryType, lastID)
		if err != nil {
			return err
		}
		for _, e := range batch {
			lastID = e.ID
			if err := emit(e); err != nil {
				return err
			}
		}
		if len(batch) < exportBatch {
			return nil
		}
	}
}

func (s *Store) exportLedgerBatch(ctx context.Context, userID int, entryType string, beforeID int64) ([]LedgerEntry, error) {
	var (
		query string
		args  []any
	)
	switch {
	case entryType != "" && beforeID > 0:
		query = `SELECT id, user_id, entry_type, delta_micro, balance_after_micro, retail_charge_micro,
			currency, ref_id, model_id, request_id, usage_log_id, note, created_at
			FROM commercial_ledger_entries WHERE user_id = ? AND entry_type = ? AND id < ? ORDER BY id DESC LIMIT ?`
		args = []any{userID, entryType, beforeID, exportBatch}
	case entryType != "":
		query = `SELECT id, user_id, entry_type, delta_micro, balance_after_micro, retail_charge_micro,
			currency, ref_id, model_id, request_id, usage_log_id, note, created_at
			FROM commercial_ledger_entries WHERE user_id = ? AND entry_type = ? ORDER BY id DESC LIMIT ?`
		args = []any{userID, entryType, exportBatch}
	case beforeID > 0:
		query = `SELECT id, user_id, entry_type, delta_micro, balance_after_micro, retail_charge_micro,
			currency, ref_id, model_id, request_id, usage_log_id, note, created_at
			FROM commercial_ledger_entries WHERE user_id = ? AND id < ? ORDER BY id DESC LIMIT ?`
		args = []any{userID, beforeID, exportBatch}
	default:
		query = `SELECT id, user_id, entry_type, delta_micro, balance_after_micro, retail_charge_micro,
			currency, ref_id, model_id, request_id, usage_log_id, note, created_at
			FROM commercial_ledger_entries WHERE user_id = ? ORDER BY id DESC LIMIT ?`
		args = []any{userID, exportBatch}
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	batch := make([]LedgerEntry, 0, exportBatch)
	for rows.Next() {
		var e LedgerEntry
		if err := rows.Scan(
			&e.ID, &e.UserID, &e.EntryType, &e.DeltaMicro, &e.BalanceAfterMicro,
			&e.RetailChargeMicro, &e.Currency, &e.RefID, &e.ModelID, &e.RequestID,
			&e.UsageLogID, &e.Note, &e.CreatedAt,
		); err != nil {
			return nil, err
		}
		batch = append(batch, e)
	}
	return batch, rows.Err()
}
