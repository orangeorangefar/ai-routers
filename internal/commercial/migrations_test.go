// 职责: 测试版本化迁移：ID 约定与排序、baseline 冻结、全新库与旧表库都能迁移、重复与并发启动只执行一次、失败回滚，以及加列/建索引辅助的幂等性。
// 关联文件:
//   internal/commercial/migrations.go
//   internal/commercial/store_schema.go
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
