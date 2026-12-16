package openapi

import (
	"context"
	"net/http"

	"entgo.io/contrib/entgql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/lru"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/vektah/gqlparser/v2/ast"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/gql/costmask"
)

type GraphqlHandler struct {
	Graphql http.Handler
}

type Dependencies struct {
	fx.In

	Ent                          *ent.Client
	APIKeyService                *biz.APIKeyService
	APIKeyProfileTemplateService *biz.APIKeyProfileTemplateService
	QuotaService                 *biz.QuotaService
	// HideUpstreamCost is provided by the commercial module only when it is enabled; see costmask.
	HideUpstreamCost func(context.Context) bool `name:"hide_upstream_cost" optional:"true"`
	// GraphqlIntrospection is server.graphql_introspection.
	GraphqlIntrospection bool `name:"graphql_introspection" optional:"true"`
}

func NewGraphqlHandlers(deps Dependencies) *GraphqlHandler {
	gqlSrv := handler.New(NewSchema(deps.APIKeyService, deps.APIKeyProfileTemplateService, deps.QuotaService))

	gqlSrv.AddTransport(transport.Options{})
	// Intentionally NOT registering transport.GET: the apiKeyQuotaUsages query
	// accepts a plaintext `key`, and gqlgen's GET transport reads operation
	// variables from the URL query string. Allowing GET would let secret API
	// keys land in URLs (reverse-proxy/access logs, browser history, traces).
	// Programmatic clients (and the genqlient SDK) use POST, so GET has no
	// legitimate consumer here.
	gqlSrv.AddTransport(transport.POST{})
	gqlSrv.AddTransport(transport.MultipartForm{})

	gqlSrv.SetQueryCache(lru.New[*ast.QueryDocument](1024))

	if deps.GraphqlIntrospection {
		gqlSrv.Use(extension.Introspection{})
	}
	gqlSrv.Use(extension.AutomaticPersistedQuery{
		Cache: lru.New[string](1024),
	})
	// gqlSrv.Use(&loggingTracer{})
	gqlSrv.Use(entgql.Transactioner{
		TxOpener: deps.Ent,
	})
	gqlSrv.AroundFields(costmask.FilterProbeMiddleware())
	if deps.HideUpstreamCost != nil {
		gqlSrv.AroundFields(costmask.Middleware(deps.HideUpstreamCost))
	}

	return &GraphqlHandler{
		Graphql: gqlSrv,
	}
}
