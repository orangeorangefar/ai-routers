// 职责: 验证系统初始化只成功一次：多个副本并发初始化时只有一个建出 Owner，其余返回 ErrSystemAlreadyInitialized；Initialize 仍保持幂等。
// 关联文件:
//   internal/server/biz/system.go
//   internal/server/api/system.go

package biz

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/user"
)

func TestInitializeOnceAdmitsOneInitializer(t *testing.T) {
	// A file database with WAL lets the replicas read and race for the write lock, as real ones do.
	dsn := "file:" + filepath.Join(t.TempDir(), "init.db") + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)"
	client := enttest.NewEntClient(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	client.Driver().(*entsql.Driver).DB().SetMaxOpenConns(8)

	const replicas = 4
	errs := make([]error, replicas)
	var wg sync.WaitGroup
	for i := range replicas {
		wg.Go(func() {
			svc := NewSystemService(SystemServiceParams{})
			errs[i] = svc.InitializeOnce(ent.NewContext(t.Context(), client), &InitializeSystemParams{
				OwnerEmail: fmt.Sprintf("owner%d@example.com", i), OwnerPassword: "password123",
				OwnerFirstName: "System", OwnerLastName: "Owner", BrandName: "Brand",
			})
		})
	}
	wg.Wait()

	succeeded := 0
	for _, err := range errs {
		if err == nil {
			succeeded++
			continue
		}
		require.ErrorIs(t, err, ErrSystemAlreadyInitialized)
	}
	require.Equal(t, 1, succeeded, "%v", errs)

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	require.Equal(t, 1, client.User.Query().Where(user.IsOwner(true)).CountX(ctx))
	require.Equal(t, 1, client.Project.Query().CountX(ctx))
	require.Equal(t, 1, client.DataStorage.Query().CountX(ctx))

	// Initialize keeps its idempotent contract for existing callers.
	svc := NewSystemService(SystemServiceParams{})
	params := &InitializeSystemParams{OwnerEmail: "late@example.com", OwnerPassword: "password123", OwnerFirstName: "L", OwnerLastName: "L", BrandName: "B"}
	require.ErrorIs(t, svc.InitializeOnce(ent.NewContext(t.Context(), client), params), ErrSystemAlreadyInitialized)
	require.NoError(t, svc.Initialize(ent.NewContext(t.Context(), client), params))
	require.Equal(t, 1, client.User.Query().Where(user.IsOwner(true)).CountX(ctx))
}
