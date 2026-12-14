// 职责: 用真实 /admin/graphql HTTP 请求验证自助注册租户（个人项目 Owner）拿不到系统级能力，而项目级能力照常可用。
// 关联文件:
//   internal/authz/scope.go
//   internal/scopes/rule_user_project_scope.go
//   internal/server/gql/dashboard.resolvers.go
//   internal/server/gql/axonhub.resolvers.go
// 注意事项:
//   租户请求都带 X-Project-ID=自己的个人项目，这正是攻击者能做的事；拒绝的断言同时检查响应里没有受害者邮箱和各类密钥。
//   每个拒绝用例都配一个系统 Owner 的正向对照，证明数据确实存在、拒绝不是因为夹具里没数据。

package gql

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/llm/httpclient"
)

const (
	victimEmail         = "victim@corp.example"
	victimName          = "Victoria"
	presetProxySecret   = "preset-proxy-secret"
	webhookHeaderSecret = "Bearer webhook-header-secret"
	channelProxySecret  = "channel-proxy-secret"
	channelHeaderSecret = "channel-header-secret"
	channelRemarkSecret = "bought from reseller account 42"
)

type tenantFixture struct {
	db       *ent.Client
	setupCtx context.Context
	engine   *gin.Engine
	handler  *GraphqlHandler
	auth     *biz.AuthService

	owner, tenant, victim        *ent.User
	tenantProject, victimProject *ent.Project
	ownerToken, tenantToken      string

	fetchURL  string
	fetchHits *atomic.Int32
}

func newTenantFixture(t *testing.T, opts ...func(*Dependencies)) *tenantFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)

	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	db := enttest.NewEntClient(t, "sqlite3", "file:"+name+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = db.Close() })
	db.Driver().(*entsql.Driver).DB().SetMaxOpenConns(4)
	setupCtx := authz.WithTestBypass(ent.NewContext(context.Background(), db))

	hashed, err := biz.HashPassword("test-password")
	require.NoError(t, err)
	makeUser := func(email, first string, owner bool) *ent.User {
		return db.User.Create().SetEmail(email).SetPassword(hashed).SetFirstName(first).SetLastName("User").
			SetStatus(user.StatusActivated).SetIsOwner(owner).SaveX(setupCtx)
	}
	fx := &tenantFixture{db: db, setupCtx: setupCtx}
	fx.owner = makeUser("owner@example.test", "Owner", true)
	fx.tenant = makeUser("tenant@example.test", "Tenant", false)
	fx.victim = makeUser(victimEmail, victimName, false)

	// The commercial registration path: every sign-up owns a personal project.
	fx.tenantProject = db.Project.Create().SetName("Personal-tenant").SetDescription("Personal workspace").SaveX(setupCtx)
	db.UserProject.Create().SetUserID(fx.tenant.ID).SetProjectID(fx.tenantProject.ID).SetIsOwner(true).SaveX(setupCtx)
	fx.victimProject = db.Project.Create().SetName("Victim Co").SetDescription("Personal workspace for " + victimEmail).SaveX(setupCtx)
	db.UserProject.Create().SetUserID(fx.victim.ID).SetProjectID(fx.victimProject.ID).SetIsOwner(true).SaveX(setupCtx)

	ch := db.Channel.Create().
		SetName("upstream").SetType(channel.TypeOpenai).SetStatus(channel.StatusEnabled).SetBaseURL("https://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "sk-upstream-secret"}).
		SetSupportedModels([]string{"gpt-4"}).SetDefaultTestModel("gpt-4").
		SetRemark(channelRemarkSecret).
		SetSettings(&objects.ChannelSettings{
			Proxy:           &httpclient.ProxyConfig{Type: httpclient.ProxyTypeURL, URL: "http://proxy.internal:3128", Username: "proxy-user", Password: channelProxySecret},
			OverrideHeaders: []objects.HeaderEntry{{Key: "X-Upstream-Token", Value: channelHeaderSecret}},
		}).
		SaveX(setupCtx)

	seedUsage := func(owner *ent.User, proj *ent.Project, keyName string) {
		key, err := biz.GenerateAPIKey("ah")
		require.NoError(t, err)
		ak := db.APIKey.Create().SetName(keyName).SetKey(key).SetUserID(owner.ID).SetProjectID(proj.ID).SaveX(setupCtx)
		req := db.Request.Create().SetProjectID(proj.ID).SetAPIKeyID(ak.ID).SetChannelID(ch.ID).SetModelID("gpt-4").
			SetRequestBody(objects.JSONRawMessage(`{}`)).SetStatus(request.StatusCompleted).SaveX(setupCtx)
		db.UsageLog.Create().SetRequestID(req.ID).SetProjectID(proj.ID).SetAPIKeyID(ak.ID).SetChannelID(ch.ID).SetModelID("gpt-4").
			SetPromptTokens(10).SetCompletionTokens(5).SetTotalTokens(15).SetTotalCost(1.25).SaveX(setupCtx)
	}
	seedUsage(fx.victim, fx.victimProject, "victim-key")
	seedUsage(fx.tenant, fx.tenantProject, "tenant-key")

	cacheCfg := xcache.Config{Mode: xcache.ModeMemory}
	projectSvc := &biz.ProjectService{ProjectCache: xcache.NewFromConfig[xcache.Entry[ent.Project]](cacheCfg)}
	apiKeySvc := biz.NewAPIKeyService(biz.APIKeyServiceParams{CacheConfig: cacheCfg, Ent: db, ProjectService: projectSvc, KeyPrefix: "ah"})
	t.Cleanup(apiKeySvc.Stop)
	systemSvc := biz.NewSystemService(biz.SystemServiceParams{CacheConfig: cacheCfg, Ent: db})
	require.NoError(t, systemSvc.SetSecretKey(setupCtx, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"))
	require.NoError(t, systemSvc.SaveProxyPreset(setupCtx, biz.ProxyPreset{Name: "corp", URL: "http://proxy.corp:8080", Username: "corp", Password: presetProxySecret}))
	require.NoError(t, systemSvc.SetWebhookNotifierConfig(setupCtx, &biz.WebhookNotifierConfig{Targets: []biz.WebhookTarget{{
		Name: "ops", Enabled: true, URL: "https://hooks.example.test/ops", TimeoutMs: 1000,
		Headers: []objects.HeaderEntry{{Key: "Authorization", Value: webhookHeaderSecret}},
	}}}))
	userSvc := biz.NewUserService(biz.UserServiceParams{CacheConfig: cacheCfg, Ent: db, APIKeyService: apiKeySvc})
	authSvc := biz.NewAuthService(biz.AuthServiceParams{SystemService: systemSvc, APIKeyService: apiKeySvc, UserService: userSvc, Ent: db})
	channelSvc := biz.NewChannelServiceForTest(db)
	t.Cleanup(channelSvc.Stop)

	fx.fetchHits = &atomic.Int32{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fx.fetchHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"internal-model","object":"model"}]}`))
	}))
	t.Cleanup(upstream.Close)
	fx.fetchURL = upstream.URL + "/v1"

	deps := Dependencies{
		Ent: db, AuthService: authSvc, APIKeyService: apiKeySvc, UserService: userSvc, SystemService: systemSvc,
		ChannelService: channelSvc, ProjectService: projectSvc, QuotaService: biz.NewQuotaService(db, systemSvc),
		HttpClient: httpclient.NewHttpClient(),
	}
	for _, opt := range opts {
		opt(&deps)
	}
	fx.handler = NewGraphqlHandlers(deps)
	fx.engine = gin.New()
	fx.engine.Use(middleware.WithEntClient(db))
	fx.engine.POST("/admin/graphql", middleware.WithAdminGraphqlAuth(authSvc), middleware.WithProjectID(), func(c *gin.Context) {
		fx.handler.Graphql.ServeHTTP(c.Writer, c.Request)
	})

	fx.auth = authSvc
	fx.ownerToken = fx.token(t, fx.owner)
	fx.tenantToken = fx.token(t, fx.tenant)
	return fx
}

func (fx *tenantFixture) token(t *testing.T, u *ent.User) string {
	t.Helper()
	signed, err := fx.auth.GenerateJWTToken(fx.setupCtx, u)
	require.NoError(t, err)
	return signed
}

// post sends one admin GraphQL request; projectID 0 omits X-Project-ID.
func (fx *tenantFixture) post(t *testing.T, token string, projectID int, query string, vars map[string]any) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/admin/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if projectID != 0 {
		req.Header.Set("X-Project-ID", fmt.Sprintf("gid://axonhub/Project/%d", projectID))
	}
	w := httptest.NewRecorder()
	fx.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (fx *tenantFixture) tenantPost(t *testing.T, query string, vars map[string]any) string {
	t.Helper()
	_, raw := fx.post(t, fx.tenantToken, fx.tenantProject.ID, query, vars)
	return raw
}

func requireDenied(t *testing.T, raw, field string, secrets ...string) {
	t.Helper()
	require.Truef(t, gjson.Get(raw, "errors.0").Exists(), "%s must be rejected: %s", field, raw)
	require.Falsef(t, gjson.Get(raw, "data."+field).IsObject() || gjson.Get(raw, "data."+field).IsArray(), "%s must not return data: %s", field, raw)
	for _, secret := range secrets {
		require.NotContainsf(t, raw, secret, "%s leaked %q", field, secret)
	}
}

func TestTenantProjectOwnerCannotReachSystemSurfaces(t *testing.T) {
	fx := newTenantFixture(t)
	ownerPost := func(query string) string {
		_, raw := fx.post(t, fx.ownerToken, 0, query, nil)
		require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
		return raw
	}

	t.Run("fetchModels SSRF", func(t *testing.T) {
		query := `query($u:String!){ fetchModels(input:{channelType:"openai", baseURL:$u, apiKey:"k"}) { models { id } error } }`
		raw := fx.tenantPost(t, query, map[string]any{"u": fx.fetchURL})
		requireDenied(t, raw, "fetchModels", "internal-model")
		require.Zero(t, fx.fetchHits.Load(), "the gateway must not send the tenant's request")

		_, raw = fx.post(t, fx.ownerToken, 0, query, map[string]any{"u": fx.fetchURL})
		require.Contains(t, raw, "internal-model", "positive control: the target is reachable for a system owner")
	})

	t.Run("proxy preset password", func(t *testing.T) {
		query := `{ proxyPresets { url username password } }`
		requireDenied(t, fx.tenantPost(t, query, nil), "proxyPresets", presetProxySecret)
		require.Contains(t, ownerPost(query), presetProxySecret)
	})

	t.Run("webhook headers", func(t *testing.T) {
		query := `{ webhookNotifierConfig { targets { url headers { key value } } } }`
		requireDenied(t, fx.tenantPost(t, query, nil), "webhookNotifierConfig", webhookHeaderSecret)
		require.Contains(t, ownerPost(query), webhookHeaderSecret)
	})

	for _, tc := range []struct{ field, query string }{
		{"dashboardOverview", `{ dashboardOverview { totalRequests failedRequests requestStats { requestsToday } } }`},
		{"requestStats", `{ requestStats { requestsToday requestsThisMonth } }`},
		{"topRequestsProjects", `{ topRequestsProjects { projectName projectDescription requestCount } }`},
		{"requestStatsByAPIKey", `{ requestStatsByAPIKey(timeWindow:"allTime") { apiKeyName count } }`},
		{"costStatsByAPIKey", `{ costStatsByAPIKey(timeWindow:"allTime") { apiKeyName cost } }`},
		{"analyticsOverview", `{ analyticsOverview { totalRequests totalCost } }`},
		{"analyticsDimensionStats", `{ analyticsDimensionStats(dimension:"user") { name requestCount } }`},
	} {
		t.Run("dashboard "+tc.field, func(t *testing.T) {
			requireDenied(t, fx.tenantPost(t, tc.query, nil), tc.field, victimEmail, victimName, "victim-key", "Victim Co")
		})
	}
	require.Contains(t, ownerPost(`{ topRequestsProjects { projectDescription } }`), victimEmail, "positive control: dashboards do see the victim")
	require.Contains(t, ownerPost(`{ analyticsDimensionStats(dimension:"user") { name } }`), victimName)

	t.Run("project channel list hides channel secrets", func(t *testing.T) {
		query := `{ allChannelSummarys { name remark errorMessage settings { proxy { url username password } headerOverrideOperations { op path value } quotaRoutingMode } } }`
		raw := fx.tenantPost(t, query, nil)
		require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
		require.Equal(t, "upstream", gjson.Get(raw, "data.allChannelSummarys.0.name").String(), "project members still pick channels for key profiles")
		for _, secret := range []string{channelProxySecret, "proxy-user", channelHeaderSecret, channelRemarkSecret, "sk-upstream-secret"} {
			require.NotContains(t, raw, secret)
		}
		require.Contains(t, ownerPost(query), channelProxySecret)
	})
}

func TestTenantProjectOwnerKeepsProjectLevelAccess(t *testing.T) {
	fx := newTenantFixture(t)
	projectGID := fmt.Sprintf("gid://axonhub/Project/%d", fx.tenantProject.ID)

	raw := fx.tenantPost(t, `mutation($p:ID!){ createAPIKey(input:{name:"ci-key", projectID:$p}) { id name } }`, map[string]any{"p": projectGID})
	require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
	require.Equal(t, "ci-key", gjson.Get(raw, "data.createAPIKey.name").String())

	raw = fx.tenantPost(t, `{ apiKeys(first: 20) { edges { node { name } } } }`, nil)
	require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
	require.ElementsMatch(t, []string{"tenant-key", "ci-key"}, namesOf(raw, "data.apiKeys.edges.#.node.name"))

	for _, conn := range []string{"usageLogs", "requests"} {
		raw = fx.tenantPost(t, `{ `+conn+`(first: 20) { totalCount edges { node { id } } } }`, nil)
		require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
		require.EqualValues(t, 1, gjson.Get(raw, "data."+conn+".totalCount").Int(), "%s: only the tenant's own project: %s", conn, raw)
	}

	raw = fx.tenantPost(t, `{ usageStatsByUser(timeWindow:"allTime") { userName requestCount } }`, nil)
	require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
	require.NotContains(t, raw, victimName)
}

func TestTenantChannelSummariesHideUpstreamDetails(t *testing.T) {
	fx := newTenantFixture(t)
	ch := fx.db.Channel.Query().OnlyX(fx.setupCtx)
	fx.db.Channel.UpdateOne(ch).
		SetEndpoints([]objects.ChannelEndpoint{{APIFormat: "openai/chat_completions", BaseURL: "https://relay.internal.example/v1"}}).
		SetSettings(&objects.ChannelSettings{Realtime: &objects.ChannelRealtimeConfig{Enabled: true, Protocol: "openai", BaseURL: "wss://realtime.internal.example"}}).
		SetPolicies(objects.ChannelPolicies{APIKeyAutoDisableRules: []objects.APIKeyAutoDisableRule{{KeywordPatterns: []string{"reseller-quota-exceeded"}}}}).
		ExecX(fx.setupCtx)
	fx.db.ProviderQuotaStatus.Create().SetChannelID(ch.ID).SetProviderType(providerquotastatus.ProviderTypeDeepseek).
		SetStatus(providerquotastatus.StatusAvailable).SetQuotaData(map[string]any{"total_balance": "4242.42"}).SetNextCheckAt(time.Now()).
		ExecX(fx.setupCtx)
	secrets := []string{"api.openai.com", "relay.internal.example", "realtime.internal.example", "reseller-quota-exceeded", "4242.42"}

	const summaries = `{ allChannelSummarys { name baseURL endpoints { baseURL } settings { realtime { enabled protocol baseURL } }
		policies { apiKeyAutoDisableRules { keywordPatterns } } providerQuotaStatus { quotaData } } }`

	raw := fx.tenantPost(t, summaries, nil)
	require.Equal(t, "upstream", gjson.Get(raw, "data.allChannelSummarys.0.name").String(), raw)
	require.True(t, gjson.Get(raw, "data.allChannelSummarys.0.settings.realtime.enabled").Bool(), "members still see whether realtime is on: %s", raw)
	for _, secret := range secrets {
		require.NotContains(t, raw, secret)
	}

	_, raw = fx.post(t, fx.ownerToken, fx.tenantProject.ID, summaries, nil)
	require.False(t, gjson.Get(raw, "errors.0").Exists(), raw)
	for _, secret := range secrets {
		require.Contains(t, raw, secret, "positive control")
	}
}

func namesOf(raw, path string) []string {
	var out []string
	for _, v := range gjson.Get(raw, path).Array() {
		out = append(out, v.String())
	}
	return out
}
