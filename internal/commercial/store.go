// 职责: 实现跨数据库方言 (SQLite/PostgreSQL/MySQL) 的商业化账务存储、自动建表迁移与原子交易操作。
// 关联文件:
//   internal/commercial/models.go
//   internal/commercial/service.go
//   internal/commercial/billing.go
//   internal/server/db/ent.go
// 注意事项:
//   不侵入 AxonHub 的 Ent Schema 代码生成，独立维护 commercial_* 表以避免上游合并冲突。
//   所有余额扣减、订单核销与兑换码领取均在数据库事务与条件更新下完成，确保并发幂等。

package commercial

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

var (
	ErrNotFound             = errors.New("record not found")
	ErrInsufficientBalance  = errors.New("insufficient wallet balance")
	ErrAlreadyPaid          = errors.New("order already paid or not pending")
	ErrOrderExpired         = errors.New("order has expired")
	ErrRedeemUnavailable    = errors.New("redeem code invalid, expired, or exhausted")
	ErrRedeemAlreadyClaimed = errors.New("redeem code already claimed by this user")
	ErrPlanUnavailable      = errors.New("subscription plan not available")
	ErrPlanInUse            = errors.New("subscription plan has active subscribers or pending orders; disable it instead of deleting")
)

type Store struct {
	db      *sql.DB
	dialect string // "sqlite3" | "postgres" | "mysql"
}

// NewStore wraps an existing *sql.DB and runs idempotent DDL migrations for commercial_* tables.
func NewStore(ctx context.Context, db *sql.DB, dialectName string) (*Store, error) {
	s := &Store{
		db:      db,
		dialect: normalizeDialect(dialectName),
	}
	if err := s.Migrate(ctx); err != nil {
		return nil, fmt.Errorf("migrate commercial tables: %w", err)
	}
	return s, nil
}

func normalizeDialect(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "postgres", "postgresql", "pg", "pgx", "postgresdb":
		return "postgres"
	case "mysql", "tidb":
		return "mysql"
	default:
		return "sqlite3"
	}
}

// rebind converts '?' placeholders to '$1, $2, ...' for PostgreSQL.
func (s *Store) rebind(query string) string {
	if s.dialect != "postgres" {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	idx := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			fmt.Fprintf(&b, "$%d", idx)
			idx++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

func (s *Store) autoIncPK() string {
	switch s.dialect {
	case "postgres":
		return "BIGSERIAL PRIMARY KEY"
	case "mysql":
		return "BIGINT AUTO_INCREMENT PRIMARY KEY"
	default:
		return "INTEGER PRIMARY KEY AUTOINCREMENT"
	}
}

func (s *Store) textCol() string {
	if s.dialect == "mysql" {
		return "TEXT"
	}
	return "TEXT"
}

func (s *Store) varchar(n int) string {
	if s.dialect == "mysql" {
		return fmt.Sprintf("VARCHAR(%d)", n)
	}
	return "TEXT"
}

// Migrate creates all commercial_* tables and indexes idempotently across SQLite, PostgreSQL, and MySQL.
func (s *Store) Migrate(ctx context.Context) error {
	pk := s.autoIncPK()
	vc64 := s.varchar(64)
	vc128 := s.varchar(128)
	vc255 := s.varchar(255)
	txt := s.textCol()

	stmts := []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_settings (
			setting_key %s PRIMARY KEY,
			setting_value %s NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`, vc64, txt),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_wallets (
			user_id BIGINT PRIMARY KEY,
			balance_micro BIGINT NOT NULL DEFAULT 0,
			total_recharged_micro BIGINT NOT NULL DEFAULT 0,
			total_consumed_micro BIGINT NOT NULL DEFAULT 0,
			total_bonus_micro BIGINT NOT NULL DEFAULT 0,
			invite_code %s NOT NULL UNIQUE,
			invited_by_user_id BIGINT NULL,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`, vc64),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_ledger_entries (
			id %s,
			user_id BIGINT NOT NULL,
			entry_type %s NOT NULL,
			delta_micro BIGINT NOT NULL,
			balance_after_micro BIGINT NOT NULL,
			upstream_cost_micro BIGINT NOT NULL DEFAULT 0,
			retail_charge_micro BIGINT NOT NULL DEFAULT 0,
			currency %s NOT NULL DEFAULT 'USD',
			ref_id %s NOT NULL DEFAULT '',
			model_id %s NOT NULL DEFAULT '',
			request_id BIGINT NOT NULL DEFAULT 0,
			usage_log_id BIGINT NOT NULL DEFAULT 0,
			note %s NOT NULL,
			created_at TIMESTAMP NOT NULL
		)`, pk, vc64, vc64, vc128, vc128, txt),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_plans (
			id %s,
			slug %s NOT NULL UNIQUE,
			name_zh %s NOT NULL,
			name_en %s NOT NULL,
			desc_zh %s NOT NULL,
			desc_en %s NOT NULL,
			price_micro BIGINT NOT NULL,
			duration_days INTEGER NOT NULL,
			daily_quota_micro BIGINT NOT NULL DEFAULT 0,
			monthly_quota_micro BIGINT NOT NULL DEFAULT 0,
			allowed_models_json %s NOT NULL,
			sort_order INTEGER NOT NULL DEFAULT 0,
			enabled BOOLEAN NOT NULL DEFAULT TRUE,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`, pk, vc64, vc128, vc128, txt, txt, txt),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_user_subscriptions (
			id %s,
			user_id BIGINT NOT NULL,
			plan_id BIGINT NOT NULL,
			status %s NOT NULL,
			started_at TIMESTAMP NOT NULL,
			expires_at TIMESTAMP NOT NULL,
			daily_used_micro BIGINT NOT NULL DEFAULT 0,
			daily_reset_at TIMESTAMP NOT NULL,
			period_used_micro BIGINT NOT NULL DEFAULT 0,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`, pk, vc64),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_orders (
			id %s,
			order_no %s NOT NULL UNIQUE,
			user_id BIGINT NOT NULL,
			order_type %s NOT NULL,
			plan_id BIGINT NULL,
			provider %s NOT NULL,
			pay_channel %s NOT NULL,
			amount_micro BIGINT NOT NULL,
			pay_amount_cny_cents BIGINT NOT NULL DEFAULT 0,
			currency %s NOT NULL,
			status %s NOT NULL,
			provider_trade_no %s NOT NULL DEFAULT '',
			pay_url %s NOT NULL,
			qr_code %s NOT NULL,
			paid_at TIMESTAMP NULL,
			expires_at TIMESTAMP NOT NULL,
			metadata_json %s NOT NULL,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`, pk, vc64, vc64, vc64, vc64, vc64, vc64, vc128, txt, txt, txt),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_redeem_codes (
			id %s,
			code %s NOT NULL UNIQUE,
			value_micro BIGINT NOT NULL,
			max_uses INTEGER NOT NULL DEFAULT 1,
			used_count INTEGER NOT NULL DEFAULT 0,
			expires_at TIMESTAMP NULL,
			enabled BOOLEAN NOT NULL DEFAULT TRUE,
			batch_label %s NOT NULL DEFAULT '',
			created_by BIGINT NOT NULL DEFAULT 0,
			created_at TIMESTAMP NOT NULL
		)`, pk, vc64, vc128),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_redeem_claims (
			id %s,
			redeem_code_id BIGINT NOT NULL,
			user_id BIGINT NOT NULL,
			claimed_at TIMESTAMP NOT NULL,
			UNIQUE(redeem_code_id, user_id)
		)`, pk),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_rebates (
			id %s,
			inviter_user_id BIGINT NOT NULL,
			invitee_user_id BIGINT NOT NULL,
			order_id BIGINT NOT NULL UNIQUE,
			order_amount_micro BIGINT NOT NULL,
			rebate_amount_micro BIGINT NOT NULL,
			rebate_mode %s NOT NULL,
			created_at TIMESTAMP NOT NULL
		)`, pk, vc64),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_usage_settlements (
			id %s,
			usage_log_id BIGINT NOT NULL UNIQUE,
			request_id BIGINT NOT NULL DEFAULT 0,
			user_id BIGINT NOT NULL,
			project_id BIGINT NOT NULL DEFAULT 0,
			model_id %s NOT NULL DEFAULT '',
			channel_id BIGINT NOT NULL DEFAULT 0,
			prompt_tokens BIGINT NOT NULL DEFAULT 0,
			completion_tokens BIGINT NOT NULL DEFAULT 0,
			cached_tokens BIGINT NOT NULL DEFAULT 0,
			upstream_cost_micro BIGINT NOT NULL DEFAULT 0,
			retail_charge_micro BIGINT NOT NULL DEFAULT 0,
			sub_deducted_micro BIGINT NOT NULL DEFAULT 0,
			wallet_deducted_micro BIGINT NOT NULL DEFAULT 0,
			profit_micro BIGINT NOT NULL DEFAULT 0,
			created_at TIMESTAMP NOT NULL
		)`, pk, vc255),
	}

	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec ddl: %w", err)
		}
	}

	indexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_commercial_ledger_user_created ON commercial_ledger_entries(user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_commercial_subs_user_status ON commercial_user_subscriptions(user_id, status, expires_at)`,
		`CREATE INDEX IF NOT EXISTS idx_commercial_orders_user_created ON commercial_orders(user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_commercial_orders_status ON commercial_orders(status, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_commercial_rebates_inviter ON commercial_rebates(inviter_user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_commercial_settlements_created ON commercial_usage_settlements(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_commercial_settlements_model ON commercial_usage_settlements(model_id)`,
		`CREATE INDEX IF NOT EXISTS idx_commercial_wallets_inviter ON commercial_wallets(invited_by_user_id)`,
	}
	for _, idxStmt := range indexes {
		if s.dialect == "mysql" {
			// MySQL < 8.0.29 lacks CREATE INDEX IF NOT EXISTS; ignore duplicate-key errors.
			stmt := strings.Replace(idxStmt, "IF NOT EXISTS ", "", 1)
			_, _ = s.db.ExecContext(ctx, stmt)
			continue
		}
		if _, err := s.db.ExecContext(ctx, idxStmt); err != nil {
			return fmt.Errorf("create index: %w", err)
		}
	}

	return nil
}

// ---------- Settings ----------

const runtimeSettingsKey = "runtime_settings_v1"

func (s *Store) LoadRuntimeSettings(ctx context.Context) (*RuntimeSettings, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT setting_value FROM commercial_settings WHERE setting_key = ?`), runtimeSettingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rs RuntimeSettings
	if err := json.Unmarshal([]byte(raw), &rs); err != nil {
		return nil, err
	}
	return &rs, nil
}

func (s *Store) SaveRuntimeSettings(ctx context.Context, rs *RuntimeSettings) error {
	b, err := json.Marshal(rs)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	var query string
	switch s.dialect {
	case "mysql":
		query = `INSERT INTO commercial_settings (setting_key, setting_value, updated_at) VALUES (?, ?, ?)
			ON DUPLICATE KEY UPDATE setting_value = VALUES(setting_value), updated_at = VALUES(updated_at)`
	default:
		query = s.rebind(`INSERT INTO commercial_settings (setting_key, setting_value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(setting_key) DO UPDATE SET setting_value = excluded.setting_value, updated_at = excluded.updated_at`)
	}
	_, err = s.db.ExecContext(ctx, query, runtimeSettingsKey, string(b), now)
	return err
}

// ---------- Wallets ----------

func generateCode(prefix string, byteLen int) string {
	b := make([]byte, byteLen)
	_, _ = rand.Read(b)
	return prefix + strings.ToUpper(hex.EncodeToString(b))
}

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
	for attempt := 0; attempt < 5; attempt++ {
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

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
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

func (s *Store) ListWallets(ctx context.Context, limit, offset int) ([]Wallet, int64, error) {
	return s.ListWalletsFiltered(ctx, "", nil, limit, offset)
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
	if _, err := s.EnsureWallet(ctx, userID, 0, nil); err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	w, err := s.getWalletTx(ctx, tx, userID)
	if err != nil {
		return nil, err
	}

	newBal := w.BalanceMicro + deltaMicro
	if deltaMicro < 0 && newBal < 0 {
		return nil, ErrInsufficientBalance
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

	res, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_wallets
		SET balance_micro = balance_micro + ?,
		    total_recharged_micro = total_recharged_micro + ?,
		    total_consumed_micro = total_consumed_micro + ?,
		    total_bonus_micro = total_bonus_micro + ?,
		    updated_at = ?
		WHERE user_id = ? AND (balance_micro + ?) >= 0
	`), deltaMicro, addRecharge, addConsumed, addBonus, now, userID, deltaMicro)
	if err != nil {
		return nil, err
	}
	affected, _ := res.RowsAffected()
	if affected != 1 {
		return nil, ErrInsufficientBalance
	}

	updatedWallet, err := s.getWalletTx(ctx, tx, userID)
	if err != nil {
		return nil, err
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
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updatedWallet, nil
}

func (s *Store) insertLedgerTx(ctx context.Context, tx *sql.Tx, e LedgerEntry) error {
	if e.Currency == "" {
		e.Currency = "USD"
	}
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

// ---------- Plans & Subscriptions ----------

func (s *Store) SeedDefaultPlans(ctx context.Context) error {
	var count int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM commercial_plans`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	defaults := []Plan{
		{
			Slug:              "starter-monthly",
			NameZh:            "开发者入门包月",
			NameEn:            "Developer Starter",
			DescZh:            "适合个人开发者日常编程与轻量 Agent 调试，每日刷新额度并支持超出自动走钱包余额。",
			DescEn:            "Ideal for solo developers & daily coding workflows. Daily quota refresh with seamless pay-as-you-go spillover.",
			PriceMicro:        9_900_000,  // $9.90
			DurationDays:      30,
			DailyQuotaMicro:   600_000,    // $0.60/day
			MonthlyQuotaMicro: 15_000_000, // $15.00/month value
			AllowedModels:     []string{},
			SortOrder:         1,
			Enabled:           true,
		},
		{
			Slug:              "pro-coding-monthly",
			NameZh:            "专业编程主力包月",
			NameEn:            "Pro Coding Plan",
			DescZh:            "专为 Claude Code、Codex、Cursor 高频重度开发者打造，大额每日与月度额度，毫秒级自动故障切换。",
			DescEn:            "Built for heavy Claude Code, Codex & Cursor users with generous daily/monthly quotas and sub-100ms adaptive failover.",
			PriceMicro:        29_900_000, // $29.90
			DurationDays:      30,
			DailyQuotaMicro:   2_500_000,  // $2.50/day
			MonthlyQuotaMicro: 50_000_000, // $50.00/month value
			AllowedModels:     []string{},
			SortOrder:         2,
			Enabled:           true,
		},
		{
			Slug:              "team-scale-monthly",
			NameZh:            "团队旗舰高速包月",
			NameEn:            "Team Scale Plan",
			DescZh:            "面向小团队与高频自动化 Agent，提供充裕月度额度池与全模型覆盖，超出部分按量平滑计费。",
			DescEn:            "Designed for engineering teams and autonomous agents with high monthly credit pools across all enabled models.",
			PriceMicro:        99_000_000,  // $99.00
			DurationDays:      30,
			DailyQuotaMicro:   10_000_000,  // $10.00/day
			MonthlyQuotaMicro: 180_000_000, // $180.00/month value
			AllowedModels:     []string{},
			SortOrder:         3,
			Enabled:           true,
		},
	}

	for _, p := range defaults {
		if _, err := s.CreatePlan(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreatePlan(ctx context.Context, p Plan) (*Plan, error) {
	now := time.Now().UTC()
	allowedJSON, _ := json.Marshal(p.AllowedModels)
	if len(p.AllowedModels) == 0 {
		allowedJSON = []byte("[]")
	}

	if s.dialect == "postgres" {
		err := s.db.QueryRowContext(ctx, s.rebind(`
			INSERT INTO commercial_plans
			(slug, name_zh, name_en, desc_zh, desc_en, price_micro, duration_days, daily_quota_micro, monthly_quota_micro, allowed_models_json, sort_order, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id
		`), p.Slug, p.NameZh, p.NameEn, p.DescZh, p.DescEn, p.PriceMicro, p.DurationDays, p.DailyQuotaMicro, p.MonthlyQuotaMicro, string(allowedJSON), p.SortOrder, p.Enabled, now, now).Scan(&p.ID)
		if err != nil {
			return nil, err
		}
	} else {
		res, err := s.db.ExecContext(ctx, s.rebind(`
			INSERT INTO commercial_plans
			(slug, name_zh, name_en, desc_zh, desc_en, price_micro, duration_days, daily_quota_micro, monthly_quota_micro, allowed_models_json, sort_order, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`), p.Slug, p.NameZh, p.NameEn, p.DescZh, p.DescEn, p.PriceMicro, p.DurationDays, p.DailyQuotaMicro, p.MonthlyQuotaMicro, string(allowedJSON), p.SortOrder, p.Enabled, now, now)
		if err != nil {
			return nil, err
		}
		p.ID, _ = res.LastInsertId()
	}
	p.CreatedAt = now
	p.UpdatedAt = now
	return &p, nil
}

func (s *Store) UpdatePlan(ctx context.Context, p Plan) (*Plan, error) {
	now := time.Now().UTC()
	allowedJSON, _ := json.Marshal(p.AllowedModels)
	if len(p.AllowedModels) == 0 {
		allowedJSON = []byte("[]")
	}
	res, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_plans
		SET slug = ?, name_zh = ?, name_en = ?, desc_zh = ?, desc_en = ?,
		    price_micro = ?, duration_days = ?, daily_quota_micro = ?, monthly_quota_micro = ?,
		    allowed_models_json = ?, sort_order = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`), p.Slug, p.NameZh, p.NameEn, p.DescZh, p.DescEn, p.PriceMicro, p.DurationDays, p.DailyQuotaMicro, p.MonthlyQuotaMicro, string(allowedJSON), p.SortOrder, p.Enabled, now, p.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetPlan(ctx, p.ID)
}

func (s *Store) DeletePlan(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	var activeSubs int64
	if err := tx.QueryRowContext(ctx, s.rebind(`
		SELECT COUNT(*) FROM commercial_user_subscriptions
		WHERE plan_id = ? AND status = ? AND expires_at > ?
	`), id, SubStatusActive, now).Scan(&activeSubs); err != nil {
		return err
	}
	if activeSubs > 0 {
		return ErrPlanInUse
	}

	var pendingOrders int64
	if err := tx.QueryRowContext(ctx, s.rebind(`
		SELECT COUNT(*) FROM commercial_orders
		WHERE plan_id = ? AND status = ?
	`), id, OrderStatusPending).Scan(&pendingOrders); err != nil {
		return err
	}
	if pendingOrders > 0 {
		return ErrPlanInUse
	}

	res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM commercial_plans WHERE id = ?`), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (s *Store) GetPlan(ctx context.Context, id int64) (*Plan, error) {
	return s.getPlanQuery(ctx, s.db, id)
}

func (s *Store) getPlanQuery(ctx context.Context, qr queryRower, id int64) (*Plan, error) {
	var p Plan
	var allowedRaw string
	err := qr.QueryRowContext(ctx, s.rebind(`
		SELECT id, slug, name_zh, name_en, desc_zh, desc_en, price_micro, duration_days,
		       daily_quota_micro, monthly_quota_micro, allowed_models_json, sort_order, enabled, created_at, updated_at
		FROM commercial_plans WHERE id = ?
	`), id).Scan(
		&p.ID, &p.Slug, &p.NameZh, &p.NameEn, &p.DescZh, &p.DescEn,
		&p.PriceMicro, &p.DurationDays, &p.DailyQuotaMicro, &p.MonthlyQuotaMicro,
		&allowedRaw, &p.SortOrder, &p.Enabled, &p.CreatedAt, &p.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(allowedRaw), &p.AllowedModels)
	if p.AllowedModels == nil {
		p.AllowedModels = []string{}
	}
	return &p, nil
}

func (s *Store) ListPlans(ctx context.Context, onlyEnabled bool) ([]Plan, error) {
	q := `SELECT id, slug, name_zh, name_en, desc_zh, desc_en, price_micro, duration_days,
	             daily_quota_micro, monthly_quota_micro, allowed_models_json, sort_order, enabled, created_at, updated_at
	      FROM commercial_plans`
	if onlyEnabled {
		q += ` WHERE enabled = TRUE`
	}
	q += ` ORDER BY sort_order ASC, id ASC`

	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var plans []Plan
	for rows.Next() {
		var p Plan
		var allowedRaw string
		if err := rows.Scan(
			&p.ID, &p.Slug, &p.NameZh, &p.NameEn, &p.DescZh, &p.DescEn,
			&p.PriceMicro, &p.DurationDays, &p.DailyQuotaMicro, &p.MonthlyQuotaMicro,
			&allowedRaw, &p.SortOrder, &p.Enabled, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(allowedRaw), &p.AllowedModels)
		if p.AllowedModels == nil {
			p.AllowedModels = []string{}
		}
		plans = append(plans, p)
	}
	return plans, rows.Err()
}

func (s *Store) GetActiveSubscription(ctx context.Context, userID int) (*UserSubscription, error) {
	now := time.Now().UTC()
	var (
		sub        UserSubscription
		allowedRaw string
	)
	err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT s.id, s.user_id, s.plan_id, p.slug, p.name_zh, p.name_en,
		       p.daily_quota_micro, p.monthly_quota_micro, p.allowed_models_json,
		       s.status, s.started_at, s.expires_at, s.daily_used_micro, s.daily_reset_at, s.period_used_micro,
		       s.created_at, s.updated_at
		FROM commercial_user_subscriptions s
		JOIN commercial_plans p ON p.id = s.plan_id
		WHERE s.user_id = ? AND s.status = ? AND s.expires_at > ?
		ORDER BY s.expires_at DESC LIMIT 1
	`), userID, SubStatusActive, now).Scan(
		&sub.ID, &sub.UserID, &sub.PlanID, &sub.PlanSlug, &sub.PlanNameZh, &sub.PlanNameEn,
		&sub.DailyQuotaMicro, &sub.MonthlyQuotaMicro, &allowedRaw,
		&sub.Status, &sub.StartedAt, &sub.ExpiresAt, &sub.DailyUsedMicro, &sub.DailyResetAt, &sub.PeriodUsedMicro,
		&sub.CreatedAt, &sub.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(allowedRaw), &sub.AllowedModels)
	if sub.AllowedModels == nil {
		sub.AllowedModels = []string{}
	}
	// Reset daily usage virtually if past reset boundary.
	if !sub.DailyResetAt.After(now) {
		sub.DailyUsedMicro = 0
	}
	return &sub, nil
}

// SubscriptionRemainingMicro returns remaining usable subscription quota at the current moment.
func SubscriptionRemainingMicro(sub *UserSubscription) int64 {
	if sub == nil || sub.Status != SubStatusActive || !sub.ExpiresAt.After(time.Now().UTC()) {
		return 0
	}
	var rem int64 = math.MaxInt64
	hasCap := false
	if sub.MonthlyQuotaMicro > 0 {
		hasCap = true
		m := sub.MonthlyQuotaMicro - sub.PeriodUsedMicro
		if m < 0 {
			m = 0
		}
		if m < rem {
			rem = m
		}
	}
	if sub.DailyQuotaMicro > 0 {
		hasCap = true
		dailyUsed := sub.DailyUsedMicro
		if !sub.DailyResetAt.After(time.Now().UTC()) {
			dailyUsed = 0
		}
		d := sub.DailyQuotaMicro - dailyUsed
		if d < 0 {
			d = 0
		}
		if d < rem {
			rem = d
		}
	}
	if !hasCap {
		return 0
	}
	return rem
}

// SubscribeFromWallet atomically debits wallet balance and activates a subscription plan.
func (s *Store) SubscribeFromWallet(ctx context.Context, userID int, planID int64) (*UserSubscription, *Wallet, error) {
	if _, err := s.EnsureWallet(ctx, userID, 0, nil); err != nil {
		return nil, nil, err
	}

	plan, err := s.GetPlan(ctx, planID)
	if err != nil {
		return nil, nil, err
	}
	if !plan.Enabled {
		return nil, nil, ErrPlanUnavailable
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_wallets
		SET balance_micro = balance_micro - ?,
		    total_consumed_micro = total_consumed_micro + ?,
		    updated_at = ?
		WHERE user_id = ? AND balance_micro >= ?
	`), plan.PriceMicro, plan.PriceMicro, now, userID, plan.PriceMicro)
	if err != nil {
		return nil, nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, nil, ErrInsufficientBalance
	}

	wallet, err := s.getWalletTx(ctx, tx, userID)
	if err != nil {
		return nil, nil, err
	}

	sub, err := s.activateSubscriptionTx(ctx, tx, userID, plan, now)
	if err != nil {
		return nil, nil, err
	}

	if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID:            userID,
		EntryType:         LedgerTypePlanPurchase,
		DeltaMicro:        -plan.PriceMicro,
		BalanceAfterMicro: wallet.BalanceMicro,
		RetailChargeMicro: plan.PriceMicro,
		Currency:          "USD",
		RefID:             fmt.Sprintf("sub:%d", sub.ID),
		Note:              fmt.Sprintf("Subscribed to plan %s (%dd)", plan.Slug, plan.DurationDays),
		CreatedAt:         now,
	}); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return sub, wallet, nil
}

func (s *Store) activateSubscriptionTx(ctx context.Context, tx *sql.Tx, userID int, plan *Plan, now time.Time) (*UserSubscription, error) {
	// Mark existing active subscriptions superseded.
	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_user_subscriptions SET status = ?, updated_at = ?
		WHERE user_id = ? AND status = ?
	`), SubStatusExpired, now, userID, SubStatusActive); err != nil {
		return nil, err
	}

	duration := plan.DurationDays
	if duration <= 0 {
		duration = 30
	}
	expiresAt := now.Add(time.Duration(duration) * 24 * time.Hour)
	dailyResetAt := now.Truncate(24 * time.Hour).Add(24 * time.Hour)

	sub := UserSubscription{
		UserID:            userID,
		PlanID:            plan.ID,
		PlanSlug:          plan.Slug,
		PlanNameZh:        plan.NameZh,
		PlanNameEn:        plan.NameEn,
		DailyQuotaMicro:   plan.DailyQuotaMicro,
		MonthlyQuotaMicro: plan.MonthlyQuotaMicro,
		Status:            SubStatusActive,
		StartedAt:         now,
		ExpiresAt:         expiresAt,
		DailyUsedMicro:    0,
		DailyResetAt:      dailyResetAt,
		PeriodUsedMicro:   0,
		CreatedAt:         now,
		UpdatedAt:         now,
	}

	if s.dialect == "postgres" {
		err := tx.QueryRowContext(ctx, s.rebind(`
			INSERT INTO commercial_user_subscriptions
			(user_id, plan_id, status, started_at, expires_at, daily_used_micro, daily_reset_at, period_used_micro, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, 0, ?, ?) RETURNING id
		`), sub.UserID, sub.PlanID, sub.Status, sub.StartedAt, sub.ExpiresAt, sub.DailyResetAt, now, now).Scan(&sub.ID)
		if err != nil {
			return nil, err
		}
	} else {
		res, err := tx.ExecContext(ctx, s.rebind(`
			INSERT INTO commercial_user_subscriptions
			(user_id, plan_id, status, started_at, expires_at, daily_used_micro, daily_reset_at, period_used_micro, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, 0, ?, ?)
		`), sub.UserID, sub.PlanID, sub.Status, sub.StartedAt, sub.ExpiresAt, sub.DailyResetAt, now, now)
		if err != nil {
			return nil, err
		}
		sub.ID, _ = res.LastInsertId()
	}
	return &sub, nil
}

// ---------- Orders & Idempotent Fulfillment ----------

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

// CompleteOrderPaid transitions an order from pending -> paid idempotently inside a single transaction,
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
	if order.Status == OrderStatusExpired {
		return nil, false, ErrOrderExpired
	}
	if order.Status != OrderStatusPending {
		return nil, false, ErrAlreadyPaid
	}
	// Allow a 24-hour webhook delivery grace window past ExpiresAt so delayed gateway callbacks
	// after a user finishes payment are not lost, while rejecting stale/ancient expired orders.
	if !order.ExpiresAt.IsZero() && time.Now().UTC().After(order.ExpiresAt.Add(24*time.Hour)) {
		_, _ = s.db.ExecContext(ctx, s.rebind(`
			UPDATE commercial_orders SET status = ?, updated_at = ?
			WHERE order_no = ? AND status = ?
		`), OrderStatusExpired, time.Now().UTC(), orderNo, OrderStatusPending)
		return nil, false, ErrOrderExpired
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
		WHERE order_no = ? AND status = ?
	`), OrderStatusPaid, providerTradeNo, providerTradeNo, now, now, orderNo, OrderStatusPending)
	if err != nil {
		return nil, false, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		// Another webhook beat us to it.
		_ = tx.Rollback()
		latest, getErr := s.GetOrderByNo(ctx, orderNo)
		if getErr != nil {
			return nil, false, getErr
		}
		return latest, latest.Status == OrderStatusPaid, nil
	}

	if order.OrderType == OrderTypePlan && order.PlanID != nil {
		// Query plan through tx (not s.db) to avoid SQLite MaxOpenConns(1) pool deadlock.
		plan, err := s.getPlanQuery(ctx, tx, *order.PlanID)
		if err != nil {
			return nil, false, err
		}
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
			Note:              fmt.Sprintf("Top-up via %s (%s)", order.Provider, order.PayChannel),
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

// ---------- Redeem Codes ----------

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

// ---------- Usage Settlement & Profit Reconciliation ----------

// SettleUsage idempotently records per-request upstream cost & retail charge, deducting from active
// subscription quota first and spilling over any remainder to the user's wallet.
func (s *Store) SettleUsage(ctx context.Context, st UsageSettlement) (*UsageSettlement, error) {
	if st.UserID <= 0 {
		return nil, nil
	}
	if _, err := s.EnsureWallet(ctx, st.UserID, 0, nil); err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Idempotency check on usage_log_id.
	if st.UsageLogID > 0 {
		var exists int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_usage_settlements WHERE usage_log_id = ?`), st.UsageLogID).Scan(&exists); err != nil {
			return nil, err
		}
		if exists > 0 {
			return &st, nil
		}
	}

	now := time.Now().UTC()
	var subDeducted, walletDeducted int64
	remainingToCharge := st.RetailChargeMicro

	// 1. Deduct from active subscription quota first (only when model matches plan's AllowedModels).
	if remainingToCharge > 0 {
		var (
			subID            int64
			dailyQuota       int64
			monthlyQuota     int64
			dailyUsed        int64
			dailyResetAt     time.Time
			periodUsed       int64
			allowedModelsRaw string
		)
		subQuery := `
			SELECT s.id, p.daily_quota_micro, p.monthly_quota_micro, s.daily_used_micro, s.daily_reset_at, s.period_used_micro, p.allowed_models_json
			FROM commercial_user_subscriptions s
			JOIN commercial_plans p ON p.id = s.plan_id
			WHERE s.user_id = ? AND s.status = ? AND s.expires_at > ?
			ORDER BY s.expires_at DESC LIMIT 1`
		if s.dialect == "postgres" {
			subQuery += ` FOR UPDATE OF s`
		} else if s.dialect == "mysql" {
			subQuery += ` FOR UPDATE`
		}
		err := tx.QueryRowContext(ctx, s.rebind(subQuery), st.UserID, SubStatusActive, now).Scan(
			&subID, &dailyQuota, &monthlyQuota, &dailyUsed, &dailyResetAt, &periodUsed, &allowedModelsRaw,
		)
		if err == nil {
			var allowedModels []string
			_ = json.Unmarshal([]byte(allowedModelsRaw), &allowedModels)
			if PlanAllowsModel(allowedModels, st.ModelID) {
				wasReset := false
				if !dailyResetAt.After(now) {
					dailyUsed = 0
					dailyResetAt = now.Truncate(24 * time.Hour).Add(24 * time.Hour)
					wasReset = true
				}
				var avail int64 = math.MaxInt64
				hasCap := false
				if monthlyQuota > 0 {
					hasCap = true
					m := monthlyQuota - periodUsed
					if m < 0 {
						m = 0
					}
					if m < avail {
						avail = m
					}
				}
				if dailyQuota > 0 {
					hasCap = true
					d := dailyQuota - dailyUsed
					if d < 0 {
						d = 0
					}
					if d < avail {
						avail = d
					}
				}
				if hasCap && avail > 0 {
					if avail >= remainingToCharge {
						subDeducted = remainingToCharge
					} else {
						subDeducted = avail
					}
					remainingToCharge -= subDeducted
					if wasReset {
						if _, err := tx.ExecContext(ctx, s.rebind(`
							UPDATE commercial_user_subscriptions
							SET daily_used_micro = ?, daily_reset_at = ?, period_used_micro = period_used_micro + ?, updated_at = ?
							WHERE id = ?
						`), subDeducted, dailyResetAt, subDeducted, now, subID); err != nil {
							return nil, err
						}
					} else {
						if _, err := tx.ExecContext(ctx, s.rebind(`
							UPDATE commercial_user_subscriptions
							SET daily_used_micro = daily_used_micro + ?, period_used_micro = period_used_micro + ?, updated_at = ?
							WHERE id = ?
						`), subDeducted, subDeducted, now, subID); err != nil {
							return nil, err
						}
					}
				}
			}
		}
	}

	// 2. Deduct any remaining charge from user wallet (post-usage actual settlement allows slight floor at 0 or exact deduction).
	if remainingToCharge > 0 {
		walletDeducted = remainingToCharge
		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE commercial_wallets
			SET balance_micro = balance_micro - ?,
			    total_consumed_micro = total_consumed_micro + ?,
			    updated_at = ?
			WHERE user_id = ?
		`), walletDeducted, walletDeducted, now, st.UserID); err != nil {
			return nil, err
		}
	}

	st.SubDeductedMicro = subDeducted
	st.WalletDeductedMicro = walletDeducted
	st.ProfitMicro = st.RetailChargeMicro - st.UpstreamCostMicro
	st.CreatedAt = now

	if _, err := tx.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_usage_settlements
		(usage_log_id, request_id, user_id, project_id, model_id, channel_id,
		 prompt_tokens, completion_tokens, cached_tokens,
		 upstream_cost_micro, retail_charge_micro, sub_deducted_micro, wallet_deducted_micro, profit_micro, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), st.UsageLogID, st.RequestID, st.UserID, st.ProjectID, st.ModelID, st.ChannelID,
		st.PromptTokens, st.CompletionTokens, st.CachedTokens,
		st.UpstreamCostMicro, st.RetailChargeMicro, st.SubDeductedMicro, st.WalletDeductedMicro, st.ProfitMicro, now); err != nil {
		return nil, err
	}

	if walletDeducted > 0 || subDeducted > 0 {
		w, err := s.getWalletTx(ctx, tx, st.UserID)
		if err != nil {
			return nil, err
		}
		note := fmt.Sprintf("API usage %s (prompt=%d, completion=%d)", st.ModelID, st.PromptTokens, st.CompletionTokens)
		if subDeducted > 0 && walletDeducted == 0 {
			note += " [plan quota]"
		} else if subDeducted > 0 && walletDeducted > 0 {
			note += " [plan + wallet]"
		}
		if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
			UserID:            st.UserID,
			EntryType:         LedgerTypeUsage,
			DeltaMicro:        -walletDeducted,
			BalanceAfterMicro: w.BalanceMicro,
			UpstreamCostMicro: st.UpstreamCostMicro,
			RetailChargeMicro: st.RetailChargeMicro,
			Currency:          "USD",
			RefID:             fmt.Sprintf("usage:%d", st.UsageLogID),
			ModelID:           st.ModelID,
			RequestID:         st.RequestID,
			UsageLogID:        st.UsageLogID,
			Note:              note,
			CreatedAt:         now,
		}); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &st, nil
}

// ---------- Invites & Rebates ----------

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

// ---------- Profit Reconciliation Overview ----------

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
