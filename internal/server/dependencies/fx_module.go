package dependencies

import (
	"context"

	"github.com/zhenzou/executors"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/db"
	"github.com/looplj/axonhub/llm/httpclient"
)

type NewHttpClientParams struct {
	fx.In

	DisableSSLVerify     bool `name:"disable_ssl_verify"`
	AllowPrivateNetworks bool `name:"outbound_allow_private_networks"`
}

// NewHttpClient builds the shared client behind channels, model fetching, quota checks and
// webhooks, so every admin-configured URL passes the outbound guard.
func NewHttpClient(params NewHttpClientParams) *httpclient.HttpClient {
	return httpclient.NewHttpClient(
		httpclient.WithInsecureSkipVerify(params.DisableSSLVerify),
		httpclient.WithOutboundGuard(params.AllowPrivateNetworks),
	)
}

var Module = fx.Module("dependencies",
	fx.Provide(log.New),
	fx.Provide(db.NewEntClient),
	fx.Provide(NewHttpClient),
	fx.Provide(NewExecutors),
	fx.Invoke(func(lc fx.Lifecycle, executor executors.ScheduledExecutor) {
		lc.Append(fx.Hook{
			OnStop: func(ctx context.Context) error {
				return executor.Shutdown(ctx)
			},
		})
	}),
)
