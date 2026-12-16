// 职责: 验证 SetupRoutes 为所有调用上游的计费路由挂载了商业计费中间件。
// 关联文件:
//   internal/server/routes.go
//   internal/server/codex_routes.go
//   internal/commercial/billing.go
// 注意事项:
//   测试关闭商业层内存 SQLite 连接，使 BillingMiddleware 在调用下游空 handler 前以 503 billing_unavailable 熔断返回。

package server

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/commercial"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/api"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestSetupRoutes_BillableRoutesMountBillingMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)

	entClient := enttest.NewEntClient(t, "sqlite3", "file:routes_billing_test?mode=memory&_fk=0")
	t.Cleanup(func() { require.NoError(t, entClient.Close()) })

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), entClient))
	owner := entClient.User.Create().
		SetEmail("billing-routes@example.invalid").
		SetPassword("test").
		SetIsOwner(true).
		SaveX(ctx)
	project := entClient.Project.Create().SetName("billing-routes").SaveX(ctx)
	key := entClient.APIKey.Create().
		SetName("billing-routes-key").
		SetKey("ah-billing-routes-test").
		SetUserID(owner.ID).
		SetProjectID(project.ID).
		SetType(apikey.TypeUser).
		SaveX(ctx)
	source := entClient.Channel.Create().
		SetName("codex-source").
		SetType(channel.TypeCodex).
		SetStatus(channel.StatusDisabled).
		SetBaseURL("https://example.invalid").
		SetCredentials(objects.ChannelCredentials{APIKey: "upstream"}).
		SetDefaultTestModel("gpt-5").
		SetSupportedModels([]string{"gpt-5"}).
		SaveX(ctx)

	cache := xcache.Config{Mode: xcache.ModeMemory}
	system := biz.NewSystemService(biz.SystemServiceParams{Ent: entClient, CacheConfig: cache})
	require.NoError(t, system.SetSecretKey(ctx, "test-secret-key-for-routes-billing"))
	require.NoError(t, system.SetCodexCompatibilitySettings(ctx, biz.CodexCompatibilitySettings{
		Enabled:   true,
		ChannelID: &source.ID,
	}))
	channels := biz.NewChannelServiceForTest(entClient)
	t.Cleanup(channels.Stop)
	projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: entClient, CacheConfig: cache})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{
		Ent:            entClient,
		CacheConfig:    cache,
		ProjectService: projects,
		KeyPrefix:      "ah",
	})
	t.Cleanup(keys.Stop)
	users := biz.NewUserService(biz.UserServiceParams{
		Ent:           entClient,
		CacheConfig:   cache,
		APIKeyService: keys,
	})
	auth := biz.NewAuthService(biz.AuthServiceParams{
		Ent:           entClient,
		SystemService: system,
		APIKeyService: keys,
		UserService:   users,
	})
	jwtToken, err := auth.GenerateJWTToken(ctx, owner)
	require.NoError(t, err)

	sqlDB, err := sql.Open("sqlite3", "file:routes_billing_commercial?mode=memory")
	require.NoError(t, err)
	store, err := commercial.NewStore(t.Context(), sqlDB, "sqlite3")
	require.NoError(t, err)
	// Close after migrations so GetSettings fails closed inside BillingMiddleware with 503 billing_unavailable.
	require.NoError(t, sqlDB.Close())

	commercialSvc := commercial.NewService(
		commercial.Config{Enabled: true, EnforceBilling: true},
		store,
		commercial.NewMemoryReservationStore(),
		entClient,
		auth,
		projects,
		system,
		"",
	)

	srv := New(Config{
		RequestTimeout:          time.Second,
		LLMRequestTimeout:       time.Second,
		LLMStreamRequestTimeout: time.Second,
	})
	ipACL, err := NewIPAccessControlRuntime(srv.Config)
	require.NoError(t, err)
	SetupRoutes(srv, Handlers{
		OpenAI:             &api.OpenAIHandlers{ResponseCompletionHandlers: &api.ChatCompletionHandlers{}},
		Realtime:           &api.RealtimeHandlers{},
		Doubao:             &api.DoubaoHandlers{},
		Anthropic:          &api.AnthropicHandlers{},
		Gemini:             &api.GeminiHandlers{},
		Playground:         &api.PlaygroundHandlers{},
		System:             &api.SystemHandlers{},
		Auth:               &api.AuthHandlers{},
		Invitation:         &api.InvitationHandlers{},
		Jina:               &api.JinaHandlers{},
		TypeSafe:           &api.TypeSafeHandlers{},
		Codex:              &api.CodexHandlers{},
		CodexCompatibility: api.NewCodexCompatibilityHandlers(system, channels, nil),
		XAI:                &api.XAIHandlers{},
		ClaudeCode:         &api.ClaudeCodeHandlers{},
		Antigravity:        &api.AntigravityHandlers{},
		Copilot:            &api.CopilotHandlers{},
		RequestContent:     &api.RequestContentHandlers{},
		OIDC:               &api.OIDCHandlers{},
		RequestPreview:     &api.RequestPreviewHandlers{},
	}, entClient, Services{
		AuthService:       auth,
		SystemService:     system,
		CommercialService: commercialSvc,
	}, ipACL)

	type routeCase struct {
		method string
		path   string
		auth   string // "bearer", "gemini", "jwt"
		ws     bool
	}
	cases := []routeCase{
		{http.MethodPost, "/v1/chat/completions", "bearer", false},
		{http.MethodPost, "/v1/completions", "bearer", false},
		{http.MethodPost, "/v1/responses", "bearer", false},
		{http.MethodPost, "/v1/responses/compact", "bearer", false},
		{http.MethodGet, "/v1/responses", "bearer", true},
		{http.MethodPost, "/v1/embeddings", "bearer", false},
		{http.MethodPost, "/v1/moderations", "bearer", false},
		{http.MethodPost, "/v1/alpha/search", "bearer", false},
		{http.MethodPost, "/v1/decisions", "bearer", false},
		{http.MethodPost, "/v1/images/generations", "bearer", false},
		{http.MethodPost, "/v1/images/edits", "bearer", false},
		{http.MethodPost, "/v1/videos", "bearer", false},
		{http.MethodPost, "/v1/audio/speech", "bearer", false},
		{http.MethodPost, "/v1/audio/transcriptions", "bearer", false},
		{http.MethodPost, "/v1/audio/translations", "bearer", false},
		{http.MethodPost, "/v1/messages", "bearer", false},
		{http.MethodPost, "/v1/rerank", "bearer", false},
		{http.MethodPost, "/v1/systemone", "bearer", false},
		{http.MethodPost, "/jina/v1/embeddings", "bearer", false},
		{http.MethodPost, "/jina/v1/rerank", "bearer", false},
		{http.MethodPost, "/typesafe/v1/systemone", "bearer", false},
		{http.MethodPost, "/anthropic/v1/messages", "bearer", false},
		{http.MethodPost, "/doubao/v3/contents/generations/tasks", "bearer", false},
		{http.MethodPost, "/gemini/v1beta/models/gemini-2.5-flash:generateContent", "gemini", false},
		{http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", "gemini", false},
		{http.MethodGet, "/v1/realtime?model=gpt-realtime", "bearer", true},
		{http.MethodGet, "/v1/realtime/translations?model=gpt-realtime", "bearer", true},
		{http.MethodGet, "/qwen/v1/realtime?model=qwen-realtime", "bearer", true},
		{http.MethodPost, "/codex/responses", "bearer", false},
		{http.MethodGet, "/codex/responses", "bearer", true},
		{http.MethodPost, "/codex/images/generations", "bearer", false},
		{http.MethodPost, "/codex/images/edits", "bearer", false},
		{http.MethodPost, "/admin/playground/chat", "jwt", false},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			switch tc.auth {
			case "bearer":
				req.Header.Set("Authorization", "Bearer "+key.Key)
			case "gemini":
				req.Header.Set("x-goog-api-key", key.Key)
			case "jwt":
				req.Header.Set("Authorization", "Bearer "+jwtToken)
			}
			if tc.ws {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
			}

			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			require.Equal(t, http.StatusServiceUnavailable, rec.Code, "body=%s", rec.Body.String())
			require.Contains(t, rec.Body.String(), "billing_unavailable")
		})
	}
}
