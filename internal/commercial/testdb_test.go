// 职责: 给商业层测试按名字分配独立的数据库：默认是共享内存 SQLite，设置环境变量后改用真实的 PostgreSQL 或 MySQL。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/store_schema.go
//   internal/commercial/commercial_test.go
//   .github/workflows/test.yml
// 注意事项:
//   AXONHUB_COMMERCIAL_TEST_PG_DSN 或 AXONHUB_COMMERCIAL_TEST_MYSQL_DSN 只设一个（都设时用 PostgreSQL），账号要能建库删库。
//   每个名字一个库（ct_ 加名字和摘要），测试结束时删除；同一测试里再打开同名库得到同一个库，与 SQLite 共享缓存一致。
//   库名不含进程号，开库前先删掉中断运行留下的同名库，所以一台数据库服务器上同时只能跑一个测试进程。

package commercial

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
)

const (
	testPGDSNEnv    = "AXONHUB_COMMERCIAL_TEST_PG_DSN"
	testMySQLDSNEnv = "AXONHUB_COMMERCIAL_TEST_MYSQL_DSN"
)

// testDialect is the dialect the tests run on: PostgreSQL or MySQL when its DSN is set, SQLite otherwise.
func testDialect() dialect {
	switch {
	case os.Getenv(testPGDSNEnv) != "":
		return "postgres"
	case os.Getenv(testMySQLDSNEnv) != "":
		return "mysql"
	}
	return "sqlite3"
}

// skipUnlessSQLite skips a test that checks SQLite-only behavior when the tests run on another dialect.
func skipUnlessSQLite(t *testing.T, reason string) {
	t.Helper()
	if d := testDialect(); d != "sqlite3" {
		t.Skipf("SQLite only, skipped on %s: %s", d, reason)
	}
}

var (
	testDBMu      sync.Mutex
	testDBCreated = map[string]bool{} // server databases this process created and has not dropped yet
	testDBUnsafe  = regexp.MustCompile(`[^a-z0-9]+`)
)

// serverTestDBName is the PostgreSQL/MySQL database for test database name: lower case, within both length limits.
func serverTestDBName(name string) string {
	sum := sha256.Sum256([]byte(name))
	slug := strings.Trim(testDBUnsafe.ReplaceAllString(strings.ToLower(name), "_"), "_")
	return "ct_" + slug[:min(len(slug), 40)] + "_" + hex.EncodeToString(sum[:4])
}

// openTestDB opens test database name, which lasts until the test ends. Opening it again in the same test reaches
// the same data.
func openTestDB(t *testing.T, name string) *sql.DB {
	t.Helper()
	var db *sql.DB
	switch testDialect() {
	case "postgres":
		cfg, err := pgx.ParseConfig(os.Getenv(testPGDSNEnv))
		require.NoError(t, err)
		cfg.Database = createServerTestDB(t, stdlib.OpenDB(*cfg.Copy()), name, `DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, `CREATE DATABASE "%s"`)
		db = stdlib.OpenDB(*cfg)
	case "mysql":
		cfg, err := mysql.ParseDSN(os.Getenv(testMySQLDSNEnv))
		require.NoError(t, err)
		cfg.ParseTime = true // the store scans TIMESTAMP columns into time.Time
		admin, err := sql.Open("mysql", cfg.FormatDSN())
		require.NoError(t, err)
		cfg.DBName = createServerTestDB(t, admin, name, "DROP DATABASE IF EXISTS `%s`", "CREATE DATABASE `%s` CHARACTER SET utf8mb4")
		db, err = sql.Open("mysql", cfg.FormatDSN())
		require.NoError(t, err)
	default:
		var err error
		db, err = sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared&_pragma=busy_timeout(5000)", name))
		require.NoError(t, err)
		db.SetMaxOpenConns(1) // SQLite in-memory shared cache works cleanly serialized
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// createServerTestDB creates the server database for name through admin, unless this test already did, and drops
// it when the test ends; it returns the database name. A database an interrupted run left behind is dropped first.
func createServerTestDB(t *testing.T, admin *sql.DB, name, dropSQL, createSQL string) string {
	t.Helper()
	dbName := serverTestDBName(name)
	testDBMu.Lock()
	defer testDBMu.Unlock()
	if testDBCreated[dbName] {
		_ = admin.Close()
		return dbName
	}
	ctx := context.Background()
	_, err := admin.ExecContext(ctx, fmt.Sprintf(dropSQL, dbName))
	require.NoError(t, err)
	_, err = admin.ExecContext(ctx, fmt.Sprintf(createSQL, dbName))
	require.NoError(t, err)
	testDBCreated[dbName] = true
	// Registered before the caller's Close, so it runs after the test's connections are closed.
	t.Cleanup(func() {
		defer func() { _ = admin.Close() }()
		testDBMu.Lock()
		delete(testDBCreated, dbName)
		testDBMu.Unlock()
		if _, err := admin.ExecContext(context.Background(), fmt.Sprintf(dropSQL, dbName)); err != nil {
			t.Logf("drop test database %s: %v", dbName, err)
		}
	})
	return dbName
}
