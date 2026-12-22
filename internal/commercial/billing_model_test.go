// 职责: 测试套餐白名单的模型口径：准入与结算都按用户请求的模型（经 API Key 映射后）判断，而不是渠道映射后的实际模型；
//   没有准入状态时从请求记录读出请求模型，未知模型不在白名单内。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/store_settlement.go
//   internal/commercial/models.go

package commercial

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
)

// subscribeWhitelistPlan gives userID a $5 plan covering only allowed, plus walletMicro left in the wallet.
func subscribeWhitelistPlan(t *testing.T, store *Store, userID int, walletMicro int64, allowed ...string) {
	t.Helper()
	ctx := context.Background()
	plan, err := store.CreatePlan(ctx, Plan{
		Slug: "whitelist", NameZh: "白名单", NameEn: "Whitelist", PriceMicro: 5_000_000, DurationDays: 30,
		DailyQuotaMicro: 5_000_000, MonthlyQuotaMicro: 5_000_000, AllowedModels: allowed, Enabled: true,
	})
	require.NoError(t, err)
	fund(t, store, userID, 5_000_000+walletMicro)
	_, _, err = store.SubscribeFromWallet(ctx, userID, plan.ID, nil)
	require.NoError(t, err)
}

func settledSplit(t *testing.T, store *Store, usageLogID int) (sub, wallet int64) {
	t.Helper()
	require.NoError(t, store.db.QueryRow(
		store.rebind(`SELECT sub_deducted_micro, wallet_deducted_micro FROM commercial_usage_settlements WHERE usage_log_id = ?`), usageLogID,
	).Scan(&sub, &wallet))
	return sub, wallet
}

func TestPlanWhitelist_ChecksTheRequestedModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cost := 0.1 // $0.10 upstream, $0.12 retail

	// serve sends model through the middleware with key; the channel answers as actualModel.
	serve := func(t *testing.T, svc *Service, key *ent.APIKey, model, actualModel string) int {
		t.Helper()
		router := gin.New()
		router.POST("/v1/chat/completions", func(c *gin.Context) {
			c.Request = c.Request.WithContext(contexts.WithAPIKey(c.Request.Context(), key))
			c.Next()
		}, BillingMiddleware(svc), func(c *gin.Context) {
			svc.HandleUsageLogRecorded(c.Request.Context(), &ent.UsageLog{ID: 1, ModelID: actualModel, TotalCost: &cost, TotalTokens: 100})
			c.Status(http.StatusOK)
		})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, chatRequest(`{"model":"`+model+`","max_tokens":10}`))
		return w.Code
	}
	newSvc := func(t *testing.T) (*Service, *Store) {
		store := newTestStore(t)
		svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
		useSystemCurrency(svc, "USD")
		svc.pricing.pricer = fixedRoutes(channelRoute("1", "1"))
		return svc, store
	}

	t.Run("a channel mapping does not take the model out of the plan", func(t *testing.T) {
		svc, store := newSvc(t)
		subscribeWhitelistPlan(t, store, 81, 0, "deepseek-chat")
		key := &ent.APIKey{ID: 81, UserID: 81, ProjectID: 1, Type: apikey.TypeUser}
		require.Equal(t, http.StatusOK, serve(t, svc, key, "deepseek-chat", "deepseek-v3-0324"))
		sub, wallet := settledSplit(t, store, 1)
		require.EqualValues(t, 120_000, sub, "the plan pays for the model the user asked for")
		require.Zero(t, wallet)
	})

	t.Run("an API key mapping cannot route a whitelisted name to another model", func(t *testing.T) {
		svc, store := newSvc(t)
		subscribeWhitelistPlan(t, store, 82, 0, "deepseek-chat")
		key := &ent.APIKey{ID: 82, UserID: 82, ProjectID: 1, Type: apikey.TypeUser, Profiles: &objects.APIKeyProfiles{
			ActiveProfile: "p",
			Profiles:      []objects.APIKeyProfile{{Name: "p", ModelMappings: []objects.ModelMapping{{From: "deepseek-chat", To: "claude-opus"}}}},
		}}
		require.Equal(t, http.StatusPaymentRequired, serve(t, svc, key, "deepseek-chat", "claude-opus"),
			"claude-opus is outside the plan and the wallet is empty")

		fund(t, store, 82, 1_000_000)
		require.Equal(t, http.StatusOK, serve(t, svc, key, "deepseek-chat", "claude-opus"))
		sub, wallet := settledSplit(t, store, 1)
		require.Zero(t, sub)
		require.EqualValues(t, 120_000, wallet)
	})
}

func TestPlanWhitelist_RequestModelFromTheRequestRecord(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:"+t.Name()+"_ent?mode=memory&_fk=0")
	t.Cleanup(func() { _ = db.Close() })
	ectx := authz.WithTestBypass(ent.NewContext(context.Background(), db))
	req := db.Request.Create().SetModelID("deepseek-chat").SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).SaveX(ectx)

	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, db, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	subscribeWhitelistPlan(t, store, 83, 1_000_000, "deepseek-chat")

	cost := 0.1
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 83})
	// Settled without admission state (e.g. by the reconcile job): the request record names the model.
	svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: 1, RequestID: req.ID, ModelID: "deepseek-v3-0324", TotalCost: &cost, TotalTokens: 100})
	sub, wallet := settledSplit(t, store, 1)
	require.EqualValues(t, 120_000, sub)
	require.Zero(t, wallet)

	// No record to read the model from: a whitelist does not cover an unknown model.
	svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: 2, RequestID: req.ID + 100, ModelID: "deepseek-chat", TotalCost: &cost, TotalTokens: 100})
	sub, wallet = settledSplit(t, store, 2)
	require.Zero(t, sub)
	require.EqualValues(t, 120_000, wallet)
}

func TestPlanAllowsModel_UnknownModel(t *testing.T) {
	require.True(t, PlanAllowsModel(nil, ""), "no whitelist: every model")
	require.True(t, PlanAllowsModel([]string{"*"}, ""))
	require.False(t, PlanAllowsModel([]string{"deepseek-*"}, ""), "a whitelist does not cover an unknown model")
	require.True(t, PlanAllowsModel([]string{"deepseek-*"}, "DeepSeek-Chat"))
	require.False(t, PlanAllowsModel([]string{"deepseek-*"}, "gpt-4o"))
}
