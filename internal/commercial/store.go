// 职责: 定义商业化存储 Store 的结构与构造函数（构造时执行建表迁移），以及跨领域共用的错误和查询辅助。
// 关联文件:
//   internal/commercial/store_schema.go
//   internal/commercial/models.go
//   internal/commercial/fx_module.go
//   internal/server/db/ent.go
// 注意事项:
//   不侵入 AxonHub 的 Ent Schema 代码生成，独立维护 commercial_* 表以避免上游合并冲突。
//   事务内的读写只能走 tx：SQLite 下商业连接池 MaxOpenConns(1)，事务中再用 s.db 会死锁。
//   所有余额扣减、订单核销与兑换码领取均在数据库事务与条件更新下完成，确保并发幂等。

package commercial

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrNotFound = errors.New("record not found")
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

func generateCode(prefix string, byteLen int) string {
	b := make([]byte, byteLen)
	_, _ = rand.Read(b)
	return prefix + strings.ToUpper(hex.EncodeToString(b))
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
