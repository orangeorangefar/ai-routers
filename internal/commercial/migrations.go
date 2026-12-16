// 职责: 按 ID 字典序执行 commercial_* 表的版本化迁移并记录到 commercial_schema_migrations，并提供幂等加列与建索引辅助。
// 关联文件:
//   internal/commercial/store_schema.go
//   internal/commercial/store.go
//   internal/commercial/fx_module.go
// 注意事项:
//   迁移 ID 形如 <日期>_<领域>_<四位序号>_<描述>，按字典序执行：base 用 20261212 保证排在各条线之前
//   （同一天里 accounts 会排在 base 前面）；不同领域同日的迁移顺序不可依赖。已发布的迁移不能改名或改内容，只能追加。
//   每个迁移独立事务执行并记录版本；PostgreSQL 用 pg_advisory_xact_lock、MySQL 用 GET_LOCK 防多副本并发，SQLite 依赖单连接。
//   MySQL 的 DDL 会隐式提交，失败的迁移可能留下部分变更，所以 Up 必须可重入（IF NOT EXISTS / addColumnIfNotExists）。
//   PostgreSQL 的 DDL 表锁持有到迁移事务提交：建索引走 createIndexIfNotExists（已存在时不锁表），一个迁移只改一张
//   业务表，否则滚动发布时可能与旧副本的多表写事务死锁。
//   启动时全部迁移共用 commercial.migration_timeout（默认 30 分钟），不与启动的其他步骤共用 30 秒；超时的迁移回滚，下次启动重跑，
//   所以大表的回填要能分批重入。MySQL 等锁的时间取这个超时的剩余时间。

package commercial

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/log"
)

type migration struct {
	ID string
	Up func(ctx context.Context, tx *sql.Tx, d dialect) error
}

// migrations run in ID order, so slice order does not matter. Each work stream appends under its own
// region below; keeping regions apart lets parallel branches merge without touching the same lines.
var migrations = []migration{
	{ID: "20261212_base_0001_baseline", Up: migrateBaseline},
	{ID: "20261212_base_0002_audit_logs", Up: migrateAuditLogs},

	// billing: 20261213_billing_*
	{ID: "20261213_billing_0001_settlement_cost_unknown", Up: migrateSettlementCostUnknown},
	{ID: "20261213_billing_0002_model_call_prices", Up: migrateModelCallPrices},
	{ID: "20261213_billing_0003_request_charges", Up: migrateRequestCharges},
	{ID: "20261213_billing_0004_settlement_request_index", Up: migrateSettlementRequestIndex},
	{ID: "20261213_billing_0005_job_state", Up: migrateJobState},
	{ID: "20261213_billing_0006_daily_spend", Up: migrateDailySpend},
	{ID: "20261213_billing_0007_wallet_daily_spend_cap", Up: migrateWalletDailySpendCap},
	{ID: "20261213_billing_0008_subscription_plan_snapshot", Up: migrateSubscriptionPlanSnapshot},
	{ID: "20261213_billing_0009_ledger_type_created_index", Up: migrateLedgerTypeIndex},
	{ID: "20261213_billing_0010_request_charge_created_index", Up: migrateRequestChargeCreatedIndex},
	{ID: "20261213_billing_0011_settlement_user_index", Up: migrateSettlementUserIndex},
	{ID: "20261213_billing_0012_ledger_currency_usd", Up: migrateLedgerCurrencyUSD},
	{ID: "20261216_billing_0001_call_price_description", Up: migrateCallPriceDescription},
	{ID: "20261216_billing_0002_reconcile_failures", Up: migrateReconcileFailures},

	// payments: 20261213_payments_*
	{ID: "20261213_payments_0001_payment_events", Up: migratePaymentEvents},
	{ID: "20261213_payments_0002_order_polls", Up: migrateOrderPolls},
	{ID: "20261213_payments_0003_rebate_invitee_index", Up: migrateRebateInviteeIndex},
	{ID: "20261213_payments_0004_refunds", Up: migrateRefunds},
	{ID: "20261213_payments_0005_order_refunds", Up: migrateOrderRefunds},
	{ID: "20261213_payments_0006_webhook_events", Up: migrateWebhookEvents},
	{ID: "20261213_payments_0007_plan_order_subscriptions", Up: migratePlanOrderSubscriptions},

	// security: 20261213_security_*
	{ID: "20261213_security_0001_user_mfa", Up: migrateUserMFA},

	// accounts: 20261213_accounts_*
	{ID: "20261213_accounts_0001_email_codes", Up: migrateEmailCodes},
	{ID: "20261213_accounts_0002_session_revocations", Up: migrateSessionRevocations},
	{ID: "20261213_accounts_0003_announcements", Up: migrateAnnouncements},
	{ID: "20261213_accounts_0004_legal_docs", Up: migrateLegalDocs},
	{ID: "20261213_accounts_0005_legal_acceptances", Up: migrateLegalAcceptances},
	{ID: "20261213_accounts_0006_moderation_hits", Up: migrateModerationHits},
	{ID: "20261216_accounts_0001_announcement_pinned", Up: migrateAnnouncementPinned},
	{ID: "20261216_accounts_0002_moderation_hits_created_idx", Up: migrateModerationHitsCreatedIndex},
}

const (
	migrationPGLockKey     int64 = 0x4149_524f_5554 // "AIROUT": app-wide advisory lock id for commercial migrations
	migrationMySQLLockName       = "axonhub_commercial_migrations"
	migrationMySQLLockWait       = 30 // seconds, when ctx has no deadline
)

// anyDialect is the ddlByDialect key used for dialects without their own entry.
const anyDialect dialect = "*"

// Migrate applies all pending commercial schema migrations.
func (s *Store) Migrate(ctx context.Context) error {
	return s.migrate(ctx, migrations)
}

func (s *Store) migrate(ctx context.Context, list []migration) error {
	list = slices.Clone(list)
	slices.SortFunc(list, func(a, b migration) int { return strings.Compare(a.ID, b.ID) })
	for i := 1; i < len(list); i++ {
		if list[i].ID == list[i-1].ID {
			return fmt.Errorf("duplicate commercial migration id %s", list[i].ID)
		}
	}

	// Pin one connection: MySQL GET_LOCK is session-scoped, and every migration tx must run under it.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if s.dialect == "mysql" {
		var got sql.NullInt64
		if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", migrationMySQLLockName, migrationLockWait(ctx)).Scan(&got); err != nil {
			return fmt.Errorf("acquire commercial migration lock: %w", err)
		}
		if got.Int64 != 1 {
			return errors.New("acquire commercial migration lock: timed out waiting for another instance")
		}
		defer func() {
			var released sql.NullInt64
			_ = conn.QueryRowContext(context.WithoutCancel(ctx), "SELECT RELEASE_LOCK(?)", migrationMySQLLockName).Scan(&released)
		}()
	}

	if err := s.inMigrationTx(ctx, conn, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_schema_migrations (
			version %s PRIMARY KEY,
			applied_at TIMESTAMP NOT NULL
		)`, s.dialect.varchar(128)))
		return err
	}); err != nil {
		return fmt.Errorf("create commercial_schema_migrations: %w", err)
	}

	for _, m := range list {
		if err := s.inMigrationTx(ctx, conn, func(tx *sql.Tx) error {
			var applied int
			if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_schema_migrations WHERE version = ?`), m.ID).Scan(&applied); err != nil {
				return err
			}
			if applied > 0 {
				return nil
			}
			log.Info(ctx, "applying commercial migration", log.String("id", m.ID))
			if err := m.Up(ctx, tx, s.dialect); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO commercial_schema_migrations (version, applied_at) VALUES (?, ?)`), m.ID, time.Now().UTC())
			return err
		}); err != nil {
			return fmt.Errorf("commercial migration %s: %w", m.ID, err)
		}
	}
	return nil
}

// migrationLockWait is how many seconds another instance's migrations may hold the MySQL lock: what is left of ctx.
func migrationLockWait(ctx context.Context) int {
	if deadline, ok := ctx.Deadline(); ok {
		return max(1, int(time.Until(deadline).Seconds()))
	}
	return migrationMySQLLockWait
}

// inMigrationTx runs fn in one transaction on conn; on PostgreSQL the transaction first takes the
// migration advisory lock, so concurrent replicas apply each migration exactly once.
func (s *Store) inMigrationTx(ctx context.Context, conn *sql.Conn, fn func(tx *sql.Tx) error) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if s.dialect == "postgres" {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationPGLockKey); err != nil {
			return fmt.Errorf("acquire commercial migration lock: %w", err)
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// addColumnIfNotExists runs ALTER TABLE table ADD COLUMN column <ddl> unless the column exists.
// ddlByDialect maps a dialect to the column definition; the anyDialect key covers the rest:
//
//	map[dialect]string{anyDialect: "TEXT NOT NULL DEFAULT ''", "mysql": "VARCHAR(64) NOT NULL DEFAULT ''"}
func addColumnIfNotExists(ctx context.Context, tx *sql.Tx, d dialect, table, column string, ddlByDialect map[dialect]string) error {
	ddl, ok := ddlByDialect[d]
	if !ok {
		ddl, ok = ddlByDialect[anyDialect]
	}
	if !ok {
		return fmt.Errorf("add column %s.%s: no DDL for dialect %s", table, column, d)
	}

	if exists, err := columnExists(ctx, tx, d, table, column); err != nil || exists {
		return err
	}
	_, err := tx.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, ddl))
	return err
}

// columnExists reports whether table has column, looking in the catalog of the current schema.
func columnExists(ctx context.Context, q queryRower, d dialect, table, column string) (bool, error) {
	var query string
	switch d {
	case "postgres":
		query = `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`
	case "mysql":
		query = `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`
	default:
		query = `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`
	}
	var n int
	err := q.QueryRowContext(ctx, query, table, column).Scan(&n)
	return n > 0, err
}

// createIndexIfNotExists runs CREATE [UNIQUE] INDEX index ON table(columns) unless the index exists.
// PostgreSQL and MySQL check the catalog first: PostgreSQL's CREATE INDEX IF NOT EXISTS takes a ShareLock on
// the table before it checks and keeps it until commit, blocking live writes; MySQL before 8.0.29 lacks it.
func createIndexIfNotExists(ctx context.Context, tx *sql.Tx, d dialect, index, table, columns string, unique bool) error {
	kind := "INDEX"
	if unique {
		kind = "UNIQUE INDEX"
	}
	ifNotExists := "IF NOT EXISTS "
	if d == "mysql" {
		ifNotExists = ""
	}
	if d != "sqlite3" {
		if exists, err := indexExists(ctx, tx, d, table, index); err != nil || exists {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, fmt.Sprintf("CREATE %s %s%s ON %s(%s)", kind, ifNotExists, index, table, columns))
	return err
}

// indexExists reports whether index exists, looking in the catalog of the current schema. MySQL names indexes per
// table; the other dialects per schema.
func indexExists(ctx context.Context, q queryRower, d dialect, table, index string) (bool, error) {
	var n int
	var err error
	switch d {
	case "postgres":
		err = q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = $1`, index).Scan(&n)
	case "mysql":
		err = q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?`,
			table, index).Scan(&n)
	default:
		err = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, index).Scan(&n)
	}
	return n > 0, err
}
