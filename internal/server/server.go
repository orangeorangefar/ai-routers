package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/commercial"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/api"
	"github.com/looplj/axonhub/internal/server/backup"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/dependencies"
	"github.com/looplj/axonhub/internal/server/events"
	"github.com/looplj/axonhub/internal/server/gc"
	"github.com/looplj/axonhub/internal/server/gql"
	"github.com/looplj/axonhub/internal/server/gql/openapi"
	"github.com/looplj/axonhub/internal/server/lifecycle"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/internal/server/plugin"
	"github.com/looplj/axonhub/internal/server/realtime"
	"github.com/looplj/axonhub/internal/server/safeguards"
	"github.com/looplj/axonhub/internal/server/scheduler"
	"github.com/looplj/axonhub/internal/server/video_storage"
	"github.com/looplj/axonhub/internal/tracing"
)

func New(config Config) *Server {
	if !config.Debug {
		gin.SetMode(gin.ReleaseMode)
	}

	engine := gin.New()
	serverLifetime := lifecycle.New()
	engine.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(serverLifetime.Attach(c.Request.Context()))
		c.Next()
	})

	// Gin trusts all proxies by default. Never inherit that unsafe default:
	// forwarded client IP headers must only be honored for explicitly configured
	// proxy networks, otherwise IP access controls and API-key IP restrictions
	// can be bypassed with a forged request header.
	if err := engine.SetTrustedProxies(config.TrustedProxies); err != nil {
		panic(fmt.Errorf("invalid server.trusted_proxies: %w", err))
	}

	// Set max multipart memory for file uploads (e.g., backup restore).
	// Default 32 MB may be insufficient for large backup files.
	if config.MaxMultipartMemory > 0 {
		engine.MaxMultipartMemory = int64(config.MaxMultipartMemory)
	}

	engine.Use(middleware.Recovery())

	return &Server{
		Config:   config,
		Engine:   engine,
		lifetime: serverLifetime,
	}
}

type Server struct {
	*gin.Engine

	Config   Config
	server   *http.Server
	addr     string
	lifetime *lifecycle.Manager
}

func (srv *Server) Run() error {
	log.Info(context.Background(), "run server",
		log.String("name", srv.Config.Name),
		log.String("host", srv.Config.Host),
		log.Int("port", srv.Config.Port),
	)
	addr := listenAddr(srv.Config.Host, srv.Config.Port)
	srv.server = &http.Server{
		Addr:         addr,
		Handler:      mountBasePath(srv.Config.BasePath, srv.Engine),
		ReadTimeout:  srv.Config.ReadTimeout,
		WriteTimeout: srv.Config.writeTimeout(),
	}
	srv.addr = addr

	err := srv.server.ListenAndServe()
	if err != nil {
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}

		return err
	}

	return nil
}

// listenAddr is the address passed to net.Listen. JoinHostPort brackets an
// IPv6 host, so "::1" listens on "[::1]:port".
func listenAddr(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (srv *Server) Shutdown(ctx context.Context) error {
	if srv.lifetime != nil {
		srv.lifetime.Shutdown(context.Cause(ctx))
	}
	if srv.server == nil {
		return nil
	}
	return srv.server.Shutdown(ctx)
}

func Run(opts ...fx.Option) {
	fx.New(AppOptions(opts...)...).Run()
}

// AppOptions assembles the server's fx application with opts appended, as Run starts it. Tests pass it to
// fx.ValidateApp to check the whole graph.
func AppOptions(opts ...fx.Option) []fx.Option {
	constructors := []any{
		openapi.NewGraphqlHandlers,
		gql.NewGraphqlHandlers,
		gc.NewWorker,
		New,
		NewIPAccessControlRuntime,
	}

	return append(
		[]fx.Option{
			fx.NopLogger,
			fx.Provide(constructors...),
			dependencies.Module,
			// Register ent.Close before all downstream modules so Fx closes it last on shutdown,
			// after the HTTP server and background workers (e.g. commercial reconciler/jobs) stop.
			fx.Invoke(func(lc fx.Lifecycle, client *ent.Client) {
				lc.Append(fx.Hook{
					OnStop: func(context.Context) error {
						if err := client.Close(); err != nil {
							log.Error(context.Background(), "ent close error:", log.Cause(err))
						}
						return nil
					},
				})
			}),
			scheduler.Module,
			biz.Module,
			orchestrator.Module,
			events.Module,
			plugin.Module,
			backup.Module,
			video_storage.Module,
			api.Module,
			commercial.Module,
			// Seals channel credentials at rest once commercial.secret_key is set; as a root decorator it
			// runs before any constructor reads channels.
			fx.Decorate(commercial.DecorateEntClient),
			fx.Provide(fx.Annotate(func(cfg Config) string { return cfg.PublicURL }, fx.ResultTags(`name:"public_url"`))),
			fx.Provide(func(cfg Config) safeguards.Config { return cfg.Safeguards }),
			fx.Provide(func(cfg Config) realtime.Config { return cfg.Realtime }),
			fx.Provide(func(cfg Config) api.SSEKeepAliveConfig {
				return api.SSEKeepAliveConfig{
					Enabled:  cfg.SSEKeepAlive.Enabled,
					Interval: cfg.SSEKeepAlive.Interval,
				}
			}),
			fx.Invoke(func(cfg log.Config) {
				log.SetGlobalConfig(cfg)
				tracing.SetupLogger(log.GetGlobalLogger())
				slog.SetDefault(log.GetGlobalLogger().AsSlog())
			}),
			fx.Invoke(func(usageLogSvc *biz.UsageLogService, commercialSvc *commercial.Service) {
				usageLogSvc.OnUsageLogCreated = gql.InvalidateAllTimeTokenStatsCache
				usageLogSvc.OnUsageLogRecorded = commercialSvc.HandleUsageLogRecorded
			}),
			fx.Invoke(func(cfg Config) {
				if cfg.Dashboard.AllTimeTokenStatsSoftTTL > 0 && cfg.Dashboard.AllTimeTokenStatsHardTTL > 0 {
					gql.SetTokenStatsCacheTTL(cfg.Dashboard.AllTimeTokenStatsSoftTTL, cfg.Dashboard.AllTimeTokenStatsHardTTL)
				}
			}),
			fx.Invoke(func(lc fx.Lifecycle, worker *gc.Worker, s *scheduler.Scheduler) {
				lc.Append(fx.Hook{
					OnStart: func(ctx context.Context) error {
						return worker.RegisterScheduledTasks(ctx, s)
					},
				})
			}),
			fx.Invoke(SetupRoutes),
			fx.Invoke(registerPprof),
		}, opts...)
}
