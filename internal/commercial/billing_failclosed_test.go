// 职责: 测试计费失败即拒绝：查询计费用户、Redis 预扣与注册限流出错时请求被拒绝（503）且不会漏过未计量的请求，结算时查不到付款人不会猜；
//   付款人账户已停用时它的 Key 返回 403 account_disabled。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/service_users.go
//   internal/commercial/service_register.go

package commercial

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	entgo "entgo.io/ent"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/user"
)

// ownerProjectFixture is a tenant's API key in a project owned by the system Owner: if the tenant cannot be
// read, falling back to the project owner would exempt the request from billing.
type ownerProjectFixture struct {
	db     *ent.Client
	key    *ent.APIKey
	owner  *ent.User
	tenant *ent.User
}

func newOwnerProjectFixture(t *testing.T) ownerProjectFixture {
	t.Helper()
	db := enttest.NewEntClient(t, "sqlite3", "file:"+t.Name()+"_ent?mode=memory&_fk=0")
	t.Cleanup(func() { _ = db.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), db))
	owner := db.User.Create().SetEmail("owner@example.com").SetPassword("x").SetIsOwner(true).SaveX(ctx)
	tenant := db.User.Create().SetEmail("tenant@example.com").SetPassword("x").SaveX(ctx)
	project := db.Project.Create().SetName("owner project").SaveX(ctx)
	db.UserProject.Create().SetUserID(owner.ID).SetProjectID(project.ID).SetIsOwner(true).SaveX(ctx)
	key := &ent.APIKey{ID: 7, UserID: tenant.ID, ProjectID: project.ID, Type: apikey.TypeUser}
	return ownerProjectFixture{db: db, key: key, owner: owner, tenant: tenant}
}

// failUserLookups makes every single-user lookup fail, as a flaky database would; project queries still work.
func failUserLookups(db *ent.Client) {
	db.User.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			if qc := entgo.QueryFromContext(ctx); qc != nil && qc.Op == entgo.OpQueryOnly {
				return nil, errors.New("injected: user lookup failed")
			}
			return next.Query(ctx, q)
		})
	}))
}

func TestResolveAPIKeyOwner_FailsInsteadOfFallingBackToProjectOwner(t *testing.T) {
	f := newOwnerProjectFixture(t)
	svc := NewService(DefaultConfig(), newTestStore(t), nil, f.db, nil, nil, nil, "")
	ctx := context.Background()

	uid, owner, err := svc.ResolveAPIKeyOwner(ctx, f.key, f.key.ProjectID)
	require.NoError(t, err)
	require.Equal(t, f.tenant.ID, uid)
	require.False(t, owner)

	orphan := *f.key
	orphan.ID, orphan.UserID = 8, 999_999 // the key's creator was deleted
	uid, owner, err = svc.ResolveAPIKeyOwner(ctx, &orphan, orphan.ProjectID)
	require.NoError(t, err)
	require.Equal(t, f.owner.ID, uid, "a key without a creator bills the project owner")
	require.True(t, owner)

	failUserLookups(f.db)
	fresh := *f.key
	fresh.ID = 9 // not cached
	_, _, err = svc.ResolveAPIKeyOwner(ctx, &fresh, fresh.ProjectID)
	require.Error(t, err, "a failed lookup must not fall back to the (exempt) project owner")
}

// Upstream API key auth checks the key and its project, not the account that created the key.
func TestBillingMiddleware_RefusesDisabledAccountKeys(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newOwnerProjectFixture(t)
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), f.db, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	fund(t, store, f.tenant.ID, 100_000_000)
	f.db.User.UpdateOneID(f.tenant.ID).SetStatus(user.StatusDeactivated).
		ExecX(authz.WithTestBypass(ent.NewContext(context.Background(), f.db)))

	serve := func(key *ent.APIKey) (*httptest.ResponseRecorder, bool) {
		reached := false
		router := gin.New()
		router.POST("/v1/chat/completions", func(c *gin.Context) {
			ctx := contexts.WithAPIKey(c.Request.Context(), key)
			c.Request = c.Request.WithContext(contexts.WithProjectID(ctx, key.ProjectID))
		}, BillingMiddleware(svc), func(c *gin.Context) {
			reached = true
			c.Status(http.StatusOK)
		})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, chatRequest(`{"model":"m"}`))
		return w, reached
	}

	w, reached := serve(f.key)
	require.Equal(t, http.StatusForbidden, w.Code, "money in the wallet does not matter")
	require.Equal(t, "account_disabled", gjson.Get(w.Body.String(), "error.code").String())
	require.False(t, reached)

	ownerKey := &ent.APIKey{ID: 10, UserID: f.owner.ID, ProjectID: f.key.ProjectID, Type: apikey.TypeUser}
	w, reached = serve(ownerKey)
	require.Equal(t, http.StatusOK, w.Code, "the system Owner is still exempt from billing")
	require.True(t, reached)
}

func TestBillingMiddleware_FailsClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newRouter := func(svc *Service, key *ent.APIKey, reached *bool) *gin.Engine {
		router := gin.New()
		router.POST("/v1/chat/completions", func(c *gin.Context) {
			ctx := contexts.WithAPIKey(c.Request.Context(), key)
			c.Request = c.Request.WithContext(contexts.WithProjectID(ctx, key.ProjectID))
			c.Next()
		}, BillingMiddleware(svc), func(c *gin.Context) {
			*reached = true
			c.Status(http.StatusOK)
		})
		return router
	}
	requireUnavailable := func(t *testing.T, router *gin.Engine, reached *bool) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, chatRequest(`{"model":"m"}`))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Contains(t, w.Body.String(), `"type":"billing_unavailable"`)
		require.False(t, *reached, "an unmetered request reached the upstream handler")
	}

	t.Run("billing user lookup fails", func(t *testing.T) {
		f := newOwnerProjectFixture(t)
		store := newTestStore(t)
		svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), f.db, nil, nil, nil, "")
		failUserLookups(f.db)
		var reached bool
		requireUnavailable(t, newRouter(svc, f.key, &reached), &reached)
	})

	t.Run("redis reservation store fails", func(t *testing.T) {
		srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
		mr := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
		t.Cleanup(func() { _ = client.Close() })
		store := newTestStore(t)
		svc := NewService(DefaultConfig(), store, NewRedisReservationStore(client), nil, nil, nil, nil, "")
		updateSettings(t, svc, func(rs *RuntimeSettings) { rs.AlertWebhookURL = srv.URL })
		key := &ent.APIKey{ID: 61, UserID: 61, ProjectID: 1, Type: apikey.TypeUser}
		fund(t, store, 61, 100_000_000) // plenty of balance: only the reservation store stands in the way
		mr.Close()

		var reached bool
		requireUnavailable(t, newRouter(svc, key, &reached), &reached)
		var msg alertMessage
		require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
		require.Equal(t, "billing_unavailable", msg.Kind)
		require.Equal(t, "reservation_store", msg.Key)
	})
}

func TestSettlement_DoesNotGuessThePayer(t *testing.T) {
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	f := newOwnerProjectFixture(t)
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, f.db, nil, nil, nil, "")
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.AlertWebhookURL = srv.URL })
	useSystemCurrency(svc, "USD")
	failUserLookups(f.db)

	cost := 1.0
	ctx := contexts.WithAPIKey(context.Background(), f.key)
	svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: 71, ProjectID: f.key.ProjectID, TotalCost: &cost, TotalTokens: 10})

	var msg alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
	require.Equal(t, "settlement_failed", msg.Kind)
	require.Equal(t, "resolve_user", msg.Key)
	var n int
	require.NoError(t, store.db.QueryRow(`SELECT COUNT(*) FROM commercial_usage_settlements`).Scan(&n))
	require.Zero(t, n, "neither billed to nor exempted as the project owner")
}

func TestRegistrationRateLimiterFailsClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	svc.SetRateLimiter(NewRedisRateLimiter(client))
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.AlertWebhookURL = srv.URL })
	mr.Close()

	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group("/"))
	reached := false
	router.POST("/auth/invitations/:token/register", InvitationRegisterGuardMiddleware(svc), func(c *gin.Context) { reached = true })

	for _, path := range []string{"/commercial/auth/register", "/auth/invitations/t/register"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"email":"a@example.com","password":"secret12"}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusServiceUnavailable, w.Code, path)
	}
	require.False(t, reached)
	var msg alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
	require.Equal(t, "rate_limiter_unavailable", msg.Kind)
}
