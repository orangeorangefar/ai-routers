// 职责: 提供 SQL 方言归一化、PostgreSQL 占位符改写与 commercial_* 表的幂等建表 DDL。
// 关联文件:
//   internal/commercial/store.go
//   internal/server/db/ent.go
// 注意事项:
//   MySQL < 8.0.29 不支持 CREATE INDEX IF NOT EXISTS，建索引时去掉该子句并忽略重复索引错误。

package commercial

import (
	"context"
	"fmt"
	"strings"
)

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
