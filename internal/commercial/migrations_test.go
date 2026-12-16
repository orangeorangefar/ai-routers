// 职责: 测试版本化迁移：ID 约定与排序、baseline 冻结、全新库与旧表库都能迁移、只跑过 base 迁移的带数据老库能升级
//   （保留数据、回填快照、可重复执行）、重复与并发启动只执行一次、失败回滚，以及加列/建索引辅助的幂等性。
// 关联文件:
//   internal/commercial/migrations.go
//   internal/commercial/store_schema.go
//   internal/commercial/store_subscriptions.go
// 注意事项:
//   跟随 AXONHUB_COMMERCIAL_TEST_PG_DSN / _MYSQL_DSN 在对应方言上跑；baseline 冻结的哈希取自 sqlite_master，只在 SQLite 上校验。

package commercial

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func appliedMigrationIDs(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT version FROM commercial_schema_migrations ORDER BY version`)
	require.NoError(t, err)
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}

func registeredMigrationIDs() []string {
	ids := make([]string, 0, len(migrations))
	for _, m := range migrations {
		ids = append(ids, m.ID)
	}
	return ids
}

// Every registered ID follows <date>_<domain>_<seq>_<desc>. The baseline sorts first, since a migration
// ordered before it would find no commercial tables on a fresh database, and every work-stream migration
// sorts after every base migration, so it can rely on the whole base schema.
func TestMigrations_IDsFollowConventionAndBaselineRunsFirst(t *testing.T) {
	idPattern := regexp.MustCompile(`^\d{8}_(base|billing|payments|security|accounts)_\d{4}_[a-z0-9_]+$`)
	ids := registeredMigrationIDs()
	maxBase := ""
	for _, id := range ids {
		m := idPattern.FindStringSubmatch(id)
		require.NotNil(t, m, "migration id %s must follow <date>_<domain>_<seq>_<desc>", id)
		if m[1] == "base" {
			maxBase = max(maxBase, id)
		}
	}
	require.Equal(t, "20261212_base_0001_baseline", slices.Min(ids))
	for _, id := range ids {
		if idPattern.FindStringSubmatch(id)[1] != "base" {
			require.Greater(t, id, maxBase, "work-stream migration %s must sort after every base migration", id)
		}
	}
}

// migrateBaseline is frozen. Databases created before versioned migrations already hold exactly its schema
// and only record it as applied, so an edit would reach fresh databases alone: append a migration instead.
func TestMigrations_BaselineIsFrozen(t *testing.T) {
	skipUnlessSQLite(t, "the hash pins the baseline DDL SQLite stores in sqlite_master")
	ctx := context.Background()
	db := openTestDB(t, t.Name())
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, migrateBaseline(ctx, tx, "sqlite3"))
	require.NoError(t, tx.Commit())

	rows, err := db.Query(`SELECT sql FROM sqlite_master WHERE sql IS NOT NULL AND name LIKE '%commercial%' ORDER BY name`)
	require.NoError(t, err)
	defer rows.Close()
	h := sha256.New()
	for rows.Next() {
		var stmt string
		require.NoError(t, rows.Scan(&stmt))
		h.Write([]byte(stmt + "\n"))
	}
	require.NoError(t, rows.Err())
	require.Equal(t, "24c1c8e06725e0d5bedf8a5e1b51f34a98a59c3b46aabaf7c0a6d200da72cf3e", hex.EncodeToString(h.Sum(nil)),
		"migrateBaseline changed; it is frozen, append a migration instead")

	// The dialect helpers render the PostgreSQL and MySQL baseline, so their output is frozen too.
	for d, want := range map[dialect][2]string{
		"sqlite3":  {"INTEGER PRIMARY KEY AUTOINCREMENT", "TEXT"},
		"postgres": {"BIGSERIAL PRIMARY KEY", "TEXT"},
		"mysql":    {"BIGINT AUTO_INCREMENT PRIMARY KEY", "VARCHAR(64)"},
	} {
		require.Equal(t, want, [2]string{d.autoIncPK(), d.varchar(64)}, d)
	}
}

func TestMigrations_FreshDatabaseRecordsEveryMigration(t *testing.T) {
	store := newTestStore(t)
	require.ElementsMatch(t, registeredMigrationIDs(), appliedMigrationIDs(t, store.db))

	for _, table := range []string{"commercial_settings", "commercial_wallets", "commercial_ledger_entries", "commercial_orders", "commercial_usage_settlements"} {
		var n int
		require.NoError(t, store.db.QueryRow("SELECT COUNT(*) FROM "+table).Scan(&n), table)
	}
}

func TestMigrations_LegacyDatabaseAdoptsBaseline(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t, t.Name())

	// A database created before versioned migrations: tables exist, no commercial_schema_migrations.
	// migrateBaseline is that DDL verbatim (TestMigrations_BaselineIsFrozen pins it).
	d := testDialect()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, migrateBaseline(ctx, tx, d))
	require.NoError(t, tx.Commit())
	now := time.Now().UTC()
	_, err = db.Exec(d.rebind(`INSERT INTO commercial_wallets (user_id, balance_micro, invite_code, created_at, updated_at) VALUES (7, 123, 'ARLEGACY', ?, ?)`), now, now)
	require.NoError(t, err)

	store, err := NewStore(ctx, db, string(d))
	require.NoError(t, err)
	require.ElementsMatch(t, registeredMigrationIDs(), appliedMigrationIDs(t, db))

	w, err := store.GetWallet(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, int64(123), w.BalanceMicro)
}

// A database an earlier release left: only the base migrations ran, and it holds money data. Upgrading keeps the
// data, gives the new columns their defaults and backfills the subscription snapshots, and every work-stream
// migration can run again over its own changes (MySQL commits DDL as it goes, so a failed one reruns over its part).
func TestMigrations_UpgradeFromTheBaseSchemaKeepsAndBackfillsData(t *testing.T) {
	ctx := t.Context()
	db := openTestDB(t, t.Name())
	d := testDialect()
	var base []migration
	for _, m := range migrations {
		if strings.HasPrefix(m.ID, "20261212_") {
			base = append(base, m)
		}
	}
	require.NoError(t, (&Store{db: db, dialect: d}).migrate(ctx, base))

	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, d.rebind(q), args...)
		require.NoError(t, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	exec(`INSERT INTO commercial_wallets (user_id, balance_micro, total_recharged_micro, total_consumed_micro, total_bonus_micro,
		invite_code, invited_by_user_id, created_at, updated_at) VALUES (1, 1000000, 0, 0, 1000000, 'AROLDINVITER', NULL, ?, ?)`, now, now)
	exec(`INSERT INTO commercial_wallets (user_id, balance_micro, total_recharged_micro, total_consumed_micro, total_bonus_micro,
		invite_code, invited_by_user_id, created_at, updated_at) VALUES (2, 4000000, 10000000, 6000000, 0, 'AROLDPAYER', 1, ?, ?)`, now, now)
	for _, e := range []struct {
		user         int
		kind, ref    string
		delta, after int64
	}{
		{1, LedgerTypeInviteRebate, "ORD-OLD-TOPUP", 1_000_000, 1_000_000},
		{2, LedgerTypeTopup, "ORD-OLD-TOPUP", 10_000_000, 10_000_000},
		{2, LedgerTypePlanPurchase, "sub:1", -3_000_000, 7_000_000},
		{2, LedgerTypeUsage, "usage:77", -3_000_000, 4_000_000},
	} {
		exec(`INSERT INTO commercial_ledger_entries (user_id, entry_type, delta_micro, balance_after_micro, upstream_cost_micro,
			retail_charge_micro, currency, ref_id, model_id, request_id, usage_log_id, note, created_at)
			VALUES (?, ?, ?, ?, 0, 0, 'USD', ?, '', 0, 0, 'old', ?)`, e.user, e.kind, e.delta, e.after, e.ref, now)
	}
	exec(`INSERT INTO commercial_plans (slug, name_zh, name_en, desc_zh, desc_en, price_micro, duration_days, daily_quota_micro,
		monthly_quota_micro, allowed_models_json, sort_order, enabled, created_at, updated_at)
		VALUES ('legacy', '旧套餐', 'Legacy', '', '', 3000000, 30, 1000000, 20000000, '["m"]', 0, ?, ?, ?)`, true, now, now)
	var planID int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT id FROM commercial_plans WHERE slug = 'legacy'`).Scan(&planID))
	// 24 whole days of 30 are left.
	exec(`INSERT INTO commercial_user_subscriptions (user_id, plan_id, status, started_at, expires_at, daily_used_micro,
		daily_reset_at, period_used_micro, created_at, updated_at) VALUES (2, ?, 'active', ?, ?, 200000, ?, 1500000, ?, ?)`,
		planID, now.Add(-121*time.Hour), now.Add(599*time.Hour), now.Add(time.Hour), now, now)
	for _, o := range []struct {
		no, kind, status string
		plan             any
		amount           int64
		paidAt           any
	}{
		{"ORD-OLD-TOPUP", OrderTypeTopup, OrderStatusPaid, nil, 10_000_000, now.Add(-time.Hour)},
		{"ORD-OLD-PLAN", OrderTypePlan, OrderStatusPaid, planID, 3_000_000, now.Add(-time.Hour)},
		{"ORD-OLD-PENDING", OrderTypeTopup, OrderStatusPending, nil, 5_000_000, nil},
	} {
		exec(`INSERT INTO commercial_orders (order_no, user_id, order_type, plan_id, provider, pay_channel, amount_micro,
			pay_amount_cny_cents, currency, status, provider_trade_no, pay_url, qr_code, paid_at, expires_at, metadata_json, created_at, updated_at)
			VALUES (?, 2, ?, ?, 'easypay', 'alipay', ?, 0, 'USD', ?, '', '', '', ?, ?, '{}', ?, ?)`,
			o.no, o.kind, o.plan, o.amount, o.status, o.paidAt, now.Add(time.Hour), now, now)
	}
	var topupID int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT id FROM commercial_orders WHERE order_no = 'ORD-OLD-TOPUP'`).Scan(&topupID))
	exec(`INSERT INTO commercial_rebates (inviter_user_id, invitee_user_id, order_id, order_amount_micro, rebate_amount_micro,
		rebate_mode, created_at) VALUES (1, 2, ?, 10000000, 1000000, 'percent', ?)`, topupID, now)
	exec(`INSERT INTO commercial_usage_settlements (usage_log_id, request_id, user_id, project_id, model_id, channel_id,
		prompt_tokens, completion_tokens, cached_tokens, upstream_cost_micro, retail_charge_micro, sub_deducted_micro,
		wallet_deducted_micro, profit_micro, created_at) VALUES (77, 7, 2, 1, 'm', 1, 100, 50, 0, 1000000, 3000000, 0, 3000000, 2000000, ?)`, now)

	store, err := NewStore(ctx, db, string(d))
	require.NoError(t, err)
	check := func() {
		t.Helper()
		require.ElementsMatch(t, registeredMigrationIDs(), appliedMigrationIDs(t, db))

		w, err := store.GetWallet(ctx, 2)
		require.NoError(t, err)
		require.EqualValues(t, 4_000_000, w.BalanceMicro)
		require.Equal(t, 1, *w.InvitedByUserID)
		usage, err := store.dailyUsage(ctx, 2, quotaDay(nil, time.Now()))
		require.NoError(t, err)
		require.Nil(t, usage.capOverride, "no daily spend cap of its own")
		requireLedgerAddsUp(t, store, 1)
		requireLedgerAddsUp(t, store, 2)

		// The snapshot is the plan as it was at the upgrade, stored on the row.
		sub, err := store.GetActiveSubscription(ctx, 2, nil)
		require.NoError(t, err)
		require.Equal(t, "legacy", sub.PlanSlug)
		require.EqualValues(t, 3_000_000, sub.PriceMicro)
		require.EqualValues(t, 3_000_000, sub.PaidMicro)
		require.Equal(t, 30, sub.PeriodDays)
		require.EqualValues(t, 1_000_000, sub.DailyQuotaMicro)
		require.EqualValues(t, 20_000_000, sub.PeriodQuotaMicro)
		require.EqualValues(t, 1_500_000, sub.PeriodUsedMicro)
		require.Equal(t, []string{"m"}, sub.AllowedModels)
		require.Zero(t, sub.SellMultiplierPPM)
		var price sql.NullInt64
		require.NoError(t, db.QueryRowContext(ctx, d.rebind(`SELECT price_micro FROM commercial_user_subscriptions WHERE id = ?`), sub.ID).Scan(&price))
		require.True(t, price.Valid)

		ord, err := store.GetOrderByNo(ctx, "ORD-OLD-PLAN")
		require.NoError(t, err)
		require.Equal(t, OrderStatusPaid, ord.Status)
		require.Zero(t, ord.RefundedMicro)
		require.Nil(t, ord.SubscriptionID)
		var polls int
		var nextPoll sql.NullTime
		require.NoError(t, db.QueryRowContext(ctx, d.rebind(`SELECT poll_attempts, next_poll_at FROM commercial_orders WHERE order_no = ?`),
			"ORD-OLD-PENDING").Scan(&polls, &nextPoll))
		require.Zero(t, polls)
		require.False(t, nextPoll.Valid)
		require.False(t, settlementCostUnknown(t, store, 77))

		userID := 2
		_, total, err := store.ListOrders(ctx, &userID, "", 50, 0)
		require.NoError(t, err)
		require.EqualValues(t, 3, total)
		_, total, err = store.ListWalletsFiltered(ctx, "", nil, 50, 0)
		require.NoError(t, err)
		require.EqualValues(t, 2, total)
		charges, _, err := store.ListUserCharges(ctx, 2, lastDays(t, 7), 50, 0)
		require.NoError(t, err)
		require.Len(t, charges, 1)
		require.EqualValues(t, 3_000_000, charges[0].WalletPaidMicro)
		var legalDocs int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM commercial_legal_docs`).Scan(&legalDocs))
		require.Len(t, legalSeedDocs, legalDocs)
	}
	check()

	// A second start applies nothing; rerunning every work-stream migration keeps the snapshots taken at the upgrade
	// even though the plan changed since.
	require.NoError(t, store.Migrate(ctx))
	exec(`UPDATE commercial_plans SET price_micro = 9000000, daily_quota_micro = 1 WHERE id = ?`, planID)
	exec(`DELETE FROM commercial_schema_migrations WHERE version >= '20261213'`)
	require.NoError(t, store.Migrate(ctx))
	check()

	// The upgraded rows carry on: the old subscription pays for usage and refunds what its days left are worth.
	subPaid, _ := settle(t, store, 78, 2, "m", 10_000, 20_000, 1_000_000)
	require.EqualValues(t, 20_000, subPaid)
	_, refund, _, err := store.CancelSubscription(ctx, 2, true)
	require.NoError(t, err)
	require.EqualValues(t, 3_000_000*24/30, refund)
	requireLedgerAddsUp(t, store, 2)
}

func TestMigrations_RerunAndConcurrentStartsApplyOnce(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	var runs atomic.Int32
	list := append(append([]migration{}, migrations...), migration{
		ID: "20261213_test_0001_counter",
		Up: func(ctx context.Context, tx *sql.Tx, _ dialect) error {
			runs.Add(1)
			_, err := tx.ExecContext(ctx, `CREATE TABLE commercial_test_counter (id INTEGER PRIMARY KEY)`)
			return err
		},
	})

	require.NoError(t, store.migrate(ctx, list))
	require.NoError(t, store.migrate(ctx, list))

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { errs <- store.migrate(ctx, list) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	require.Equal(t, int32(1), runs.Load())
	require.Contains(t, appliedMigrationIDs(t, store.db), "20261213_test_0001_counter")
}

func TestMigrations_RunInIDOrderAndRollBackFailures(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	var order []string
	record := func(id string) func(context.Context, *sql.Tx, dialect) error {
		return func(context.Context, *sql.Tx, dialect) error {
			order = append(order, id)
			return nil
		}
	}
	require.NoError(t, store.migrate(ctx, []migration{
		{ID: "20261213_test_0003_c", Up: record("c")},
		{ID: "20261213_test_0001_a", Up: record("a")},
		{ID: "20261213_test_0002_b", Up: record("b")},
	}))
	require.Equal(t, []string{"a", "b", "c"}, order)

	require.ErrorContains(t, store.migrate(ctx, []migration{
		{ID: "20261213_test_0009_dup", Up: record("x")},
		{ID: "20261213_test_0009_dup", Up: record("y")},
	}), "duplicate")

	failing := migration{
		ID: "20261213_test_0004_fails",
		Up: func(ctx context.Context, tx *sql.Tx, _ dialect) error {
			if _, err := tx.ExecContext(ctx, `CREATE TABLE commercial_test_partial (id INTEGER PRIMARY KEY)`); err != nil {
				return err
			}
			return errors.New("boom")
		},
	}
	err := store.migrate(ctx, []migration{failing})
	require.ErrorContains(t, err, "20261213_test_0004_fails")
	require.NotContains(t, appliedMigrationIDs(t, store.db), failing.ID)
	if store.dialect != "mysql" { // MySQL commits DDL implicitly, which is why every Up must be re-entrant
		var rows int
		require.Error(t, store.db.QueryRow(`SELECT COUNT(*) FROM commercial_test_partial`).Scan(&rows), "a failed migration must roll back its DDL")
	}

	failing.Up = record("fixed")
	require.NoError(t, store.migrate(ctx, []migration{failing}))
	require.Contains(t, appliedMigrationIDs(t, store.db), failing.ID)
}

func TestMigrationHelpers_AreIdempotent(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	for range 2 {
		tx, err := store.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, addColumnIfNotExists(ctx, tx, store.dialect, "commercial_orders", "refunded_micro",
			map[dialect]string{anyDialect: "BIGINT NOT NULL DEFAULT 0"}))
		require.NoError(t, addColumnIfNotExists(ctx, tx, store.dialect, "commercial_orders", "refund_reason",
			map[dialect]string{anyDialect: "TEXT NOT NULL DEFAULT ''", "mysql": "VARCHAR(255) NOT NULL DEFAULT ''"}))
		require.NoError(t, createIndexIfNotExists(ctx, tx, store.dialect, "idx_commercial_orders_refunded", "commercial_orders", "refunded_micro", false))
		require.NoError(t, createIndexIfNotExists(ctx, tx, store.dialect, "uq_commercial_orders_trade", "commercial_orders", "provider, provider_trade_no", true))
		require.NoError(t, tx.Commit())
	}

	for _, column := range []string{"refunded_micro", "refund_reason"} {
		exists, err := columnExists(ctx, store.db, store.dialect, "commercial_orders", column)
		require.NoError(t, err)
		require.True(t, exists, column)
	}
	for _, index := range []string{"idx_commercial_orders_refunded", "uq_commercial_orders_trade"} {
		exists, err := indexExists(ctx, store.db, store.dialect, "commercial_orders", index)
		require.NoError(t, err)
		require.True(t, exists, index)
	}

	tx, err := store.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.ErrorContains(t, addColumnIfNotExists(ctx, tx, store.dialect, "commercial_orders", "x", map[dialect]string{"oracle": "TEXT"}), "no DDL")
}

func TestMigrationLockWaitFollowsTheMigrationDeadline(t *testing.T) {
	require.Equal(t, migrationMySQLLockWait, migrationLockWait(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	require.InDelta(t, 1800, migrationLockWait(ctx), 2, "waits as long as the migrations may run, not the old 30s")
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	require.Equal(t, 1, migrationLockWait(expired))
}
