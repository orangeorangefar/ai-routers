// 职责: 验证 OIDC 一次性 exchange code 在多副本 Redis 与双层缓存模式下的原子单次消费语义。
// 关联文件:
//   internal/server/biz/oidc.go

package biz

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	_ "github.com/looplj/axonhub/internal/pkg/sqlite"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xredis"
)

func TestOIDCExchangeCodeRedisAtomicSingleUseAcrossReplicas(t *testing.T) {
	mr := miniredis.RunT(t)
	client := enttest.NewEntClient(t, "sqlite3", "file:oidc_redis_test?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	u, err := client.User.Create().
		SetEmail("oidc-atomic@example.com").
		SetPassword(OIDC_ONLY_PLACEHOLDER).
		Save(ctx)
	require.NoError(t, err)

	for _, mode := range []string{xcache.ModeRedis, xcache.ModeTwoLevel} {
		t.Run(mode, func(t *testing.T) {
			cacheCfg := xcache.Config{
				Mode:  mode,
				Redis: xredis.Config{Addrs: []string{mr.Addr()}},
			}
			// Two distinct OIDCService instances share only Redis (simulating two replicas).
			replicaA, err := NewOIDCService(OIDCServiceParams{CacheConfig: cacheCfg, DB: client})
			require.NoError(t, err)
			defer func() { _ = replicaA.exchangeRedis.Close() }()

			replicaB, err := NewOIDCService(OIDCServiceParams{CacheConfig: cacheCfg, DB: client})
			require.NoError(t, err)
			defer func() { _ = replicaB.exchangeRedis.Close() }()

			code := "code-" + mode + "-once"
			require.NoError(t, replicaA.setExchangeCode(ctx, code, fmt.Appendf(nil, "%d:google", u.ID), 5*time.Minute))

			const workers = 16
			var successes atomic.Int32
			var start sync.WaitGroup
			start.Add(1)
			var wg sync.WaitGroup
			for i := range workers {
				wg.Go(func() {
					start.Wait()
					svc := replicaA
					if i%2 == 1 {
						svc = replicaB
					}
					gotUser, providerID, exErr := svc.ExchangeCodeWithProvider(ctx, code)
					if exErr == nil {
						require.Equal(t, u.ID, gotUser.ID)
						require.Equal(t, "google", providerID)
						successes.Add(1)
					} else {
						require.Contains(t, exErr.Error(), "invalid or expired exchange code")
					}
				})
			}
			start.Done()
			wg.Wait()

			require.Equal(t, int32(1), successes.Load(), "exchange code must be consumed exactly once across replicas")
		})
	}
}
