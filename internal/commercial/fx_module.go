// 职责: 定义商业化扩展的 Uber Fx 依赖注入模块，自动初始化独立账务存储、Redis/内存预扣引擎、默认套餐和生命周期钩子。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/reservation.go
//   internal/commercial/service.go
//   internal/commercial/handlers.go
//   internal/server/server.go
// 注意事项:
//   商业层使用独立连接池；SQLite 下通过 SetMaxOpenConns(1) 串行化商业池内写入以减少锁竞争（Ent 池仍独立）。
//   配置了 Redis 时优先初始化 Redis Lua 后端；连接失败时默认回退内存并打 WARN，设置 commercial.require_redis=true 则启动报错退出。

package commercial

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xredis"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/db"
)

type ModuleParams struct {
	fx.In

	Lifecycle      fx.Lifecycle
	Config         Config
	DBConfig       db.Config
	CacheConfig    xcache.Config
	EntClient      *ent.Client
	AuthService    *biz.AuthService
	ProjectService *biz.ProjectService
	SystemService  *biz.SystemService
	PublicURL      string `name:"public_url" optional:"true"`
}

func provideCommercialStore(params ModuleParams) (*Store, error) {
	dialectName, sqlDB, err := db.OpenSQLDB(params.DBConfig)
	if err != nil {
		return nil, err
	}
	if normalizeDialect(dialectName) == "sqlite3" {
		// Serialize SQLite writes inside the commercial store pool to reduce lock contention.
		sqlDB.SetMaxOpenConns(1)
	}

	timeout := params.Config.MigrationTimeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	migrateCtx, cancelMigrate := context.WithTimeout(context.Background(), timeout)
	defer cancelMigrate()
	store, err := NewStore(migrateCtx, sqlDB, dialectName)
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := store.SeedDefaultPlans(ctx); err != nil {
		log.Warn(ctx, "failed to seed default commercial plans", log.Cause(err))
	}

	params.Lifecycle.Append(fx.Hook{
		OnStop: func(_ context.Context) error {
			return sqlDB.Close()
		},
	})
	return store, nil
}

type runtimeBackends struct {
	Reservations ReservationStore
	RateLimiter  RateLimiter
}

func provideRuntimeBackends(lc fx.Lifecycle, cfg Config, cacheCfg xcache.Config) (runtimeBackends, error) {
	mode := strings.ToLower(strings.TrimSpace(cacheCfg.Mode))
	hasRedis := mode == xcache.ModeRedis || mode == xcache.ModeTwoLevel ||
		strings.TrimSpace(cacheCfg.Redis.URL) != "" ||
		strings.TrimSpace(cacheCfg.Redis.Addr) != "" ||
		len(cacheCfg.Redis.Addrs) > 0

	if hasRedis {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, err := xredis.NewClientContext(ctx, cacheCfg.Redis)
		if err == nil {
			lc.Append(fx.Hook{
				OnStop: func(_ context.Context) error {
					return client.Close()
				},
			})
			log.Info(context.Background(), "commercial inflight reservation and rate limiter initialized with Redis Lua backend")
			return runtimeBackends{
				Reservations: NewRedisReservationStore(client),
				RateLimiter:  NewRedisRateLimiter(client),
			}, nil
		}
		if cfg.Enabled && cfg.RequireRedis {
			return runtimeBackends{}, fmt.Errorf("commercial.require_redis is enabled but Redis is unreachable: %w", err)
		}
		log.Warn(context.Background(), "commercial Redis backend unavailable, falling back to in-memory backend", log.Cause(err))
	} else if cfg.Enabled && cfg.RequireRedis {
		return runtimeBackends{}, fmt.Errorf("commercial.require_redis is enabled but no Redis connection is configured")
	}
	return runtimeBackends{
		Reservations: NewMemoryReservationStore(),
		RateLimiter:  NewMemoryRateLimiter(),
	}, nil
}

func provideService(params ModuleParams, store *Store, backends runtimeBackends) *Service {
	svc := NewService(
		params.Config,
		store,
		backends.Reservations,
		params.EntClient,
		params.AuthService,
		params.ProjectService,
		params.SystemService,
		params.PublicURL,
	)
	svc.SetRateLimiter(backends.RateLimiter)
	return svc
}

var Module = fx.Module("commercial",
	fx.Provide(provideCommercialStore),
	fx.Provide(provideRuntimeBackends),
	fx.Provide(provideService),
	fx.Provide(NewHandlers),

	// Work-stream sections: append fx.Invoke/fx.Provide lines (e.g. background jobs)
	// only under your own heading so parallel branches merge cleanly.

	// billing
	fx.Invoke(func(svc *Service, channels *biz.ChannelService, models *biz.ModelService) {
		svc.pricing.pricer = newRoutePricer(channels, models)
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *Service) {
		r := newReconciler(svc)
		lc.Append(fx.Hook{OnStart: r.start, OnStop: r.stop})
		lc.Append(fx.Hook{OnStop: svc.background.stop}) // after the store's, so it runs before the database closes
	}),

	// payments
	fx.Invoke(registerOrderJobs),

	// security
	fx.Provide(fx.Annotate(provideCostVisibility, fx.ResultTags(`name:"hide_upstream_cost"`))),
	fx.Provide(fx.Annotate(provideSignInSecondFactor, fx.ResultTags(`name:"signin_second_factor"`))),
	fx.Provide(fx.Annotate(provideSignInCaptcha, fx.ResultTags(`name:"signin_captcha"`))),
	fx.Invoke(startChannelSecretSync),
	fx.Invoke(backfillSettingsSecretsHook),
	fx.Invoke(lockUsageCostInjection),

	// accounts
	fx.Invoke(installAccountHooks),
)
