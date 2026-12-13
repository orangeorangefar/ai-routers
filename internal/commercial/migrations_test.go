// 职责: 测试版本化迁移：全新库与旧表库都能迁移、重复与并发启动只执行一次、按 ID 排序、失败回滚，以及加列/建索引辅助的幂等性。
// 关联文件:
//   internal/commercial/migrations.go
//   internal/commercial/store_schema.go

package commercial

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func openTestDB(t *testing.T, name string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared&_pragma=busy_timeout(5000)", name))
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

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

// Every registered ID follows <date>_<domain>_<seq>_<desc>, and the baseline sorts first: a migration
// ordered before it would run against a fresh database that has no commercial tables yet.
func TestMigrations_IDsFollowConventionAndBaselineRunsFirst(t *testing.T) {
	idPattern := regexp.MustCompile(`^\d{8}_(base|billing|payments|security|accounts)_\d{4}_[a-z0-9_]+$`)
	ids := registeredMigrationIDs()
	for _, id := range ids {
		require.Regexp(t, idPattern, id)
	}
	slices.Sort(ids)
	require.Equal(t, "20261212_base_0001_baseline", ids[0])
	for _, id := range ids {
		if !strings.Contains(id, "_base_") {
			require.Greater(t, id, "20261213", "work-stream migration %s must sort after every base migration", id)
		}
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
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, migrateBaseline(ctx, tx, "sqlite3"))
	require.NoError(t, tx.Commit())
	now := time.Now().UTC()
	_, err = db.Exec(`INSERT INTO commercial_wallets (user_id, balance_micro, invite_code, created_at, updated_at) VALUES (7, 123, 'ARLEGACY', ?, ?)`, now, now)
	require.NoError(t, err)

	store, err := NewStore(ctx, db, "sqlite3")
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
	var tables int
	require.NoError(t, store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'commercial_test_partial'`).Scan(&tables))
	require.Zero(t, tables, "a failed migration must roll back its DDL")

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

	var cols int
	require.NoError(t, store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('commercial_orders') WHERE name IN ('refunded_micro', 'refund_reason')`).Scan(&cols))
	require.Equal(t, 2, cols)
	var idx int
	require.NoError(t, store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN ('idx_commercial_orders_refunded', 'uq_commercial_orders_trade')`).Scan(&idx))
	require.Equal(t, 2, idx)

	tx, err := store.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.ErrorContains(t, addColumnIfNotExists(ctx, tx, store.dialect, "commercial_orders", "x", map[dialect]string{"postgres": "TEXT"}), "no DDL")
}
