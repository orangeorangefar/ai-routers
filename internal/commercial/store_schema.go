// 职责: 定义 SQL 方言（归一化、PostgreSQL 占位符改写、列类型）与 commercial_* 表的 baseline 建表迁移。
// 关联文件:
//   internal/commercial/migrations.go
//   internal/commercial/store.go
//   internal/server/db/ent.go
// 注意事项:
//   baseline 必须保持幂等且不再修改：老库升级时会对已有表再执行一次；改表一律追加新迁移。
//   MySQL 的 TEXT 列不能带 DEFAULT，带默认值的字符串列用 d.varchar(n)。
//   baseline 在 MySQL 上建索引失败只告警不中断，与旧版忽略索引错误一致；新迁移不要这样做。

package commercial

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/looplj/axonhub/internal/log"
)

// dialect is the normalized SQL dialect name: "sqlite3" | "postgres" | "mysql".
type dialect string

func normalizeDialect(d string) dialect {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "postgres", "postgresql", "pg", "pgx", "postgresdb":
		return "postgres"
	case "mysql", "tidb":
		return "mysql"
	default:
		return "sqlite3"
	}
}

func (s *Store) rebind(query string) string { return s.dialect.rebind(query) }

// rebind converts '?' placeholders to '$1, $2, ...' for PostgreSQL.
func (d dialect) rebind(query string) string {
	if d != "postgres" {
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

func (d dialect) autoIncPK() string {
	switch d {
	case "postgres":
		return "BIGSERIAL PRIMARY KEY"
	case "mysql":
		return "BIGINT AUTO_INCREMENT PRIMARY KEY"
	default:
		return "INTEGER PRIMARY KEY AUTOINCREMENT"
	}
}

func (d dialect) varchar(n int) string {
	if d == "mysql" {
		return fmt.Sprintf("VARCHAR(%d)", n)
	}
	return "TEXT"
}

// migrateBaseline creates the original commercial_* tables and indexes across SQLite, PostgreSQL, and MySQL.
// Databases created before versioned migrations already have them, so every statement stays IF NOT EXISTS.
func migrateBaseline(ctx context.Context, tx *sql.Tx, d dialect) error {
	pk := d.autoIncPK()
	vc64 := d.varchar(64)
	vc128 := d.varchar(128)
	vc255 := d.varchar(255)
	txt := "TEXT"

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
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec ddl: %w", err)
		}
	}

	indexes := [][3]string{ // name, table, columns
		{"idx_commercial_ledger_user_created", "commercial_ledger_entries", "user_id, created_at"},
		{"idx_commercial_subs_user_status", "commercial_user_subscriptions", "user_id, status, expires_at"},
		{"idx_commercial_orders_user_created", "commercial_orders", "user_id, created_at"},
		{"idx_commercial_orders_status", "commercial_orders", "status, created_at"},
		{"idx_commercial_rebates_inviter", "commercial_rebates", "inviter_user_id, created_at"},
		{"idx_commercial_settlements_created", "commercial_usage_settlements", "created_at"},
		{"idx_commercial_settlements_model", "commercial_usage_settlements", "model_id"},
		{"idx_commercial_wallets_inviter", "commercial_wallets", "invited_by_user_id"},
	}
	for _, idx := range indexes {
		if err := createIndexIfNotExists(ctx, tx, d, idx[0], idx[1], idx[2], false); err != nil {
			if d == "mysql" {
				// Pre-migration startups ignored MySQL index errors (e.g. key too long on 767-byte InnoDB
				// prefixes), so databases they created may lack an index; keep adopting them.
				log.Warn(ctx, "commercial baseline index not created", log.String("index", idx[0]), log.Cause(err))
				continue
			}
			return fmt.Errorf("create index %s: %w", idx[0], err)
		}
	}

	return nil
}
