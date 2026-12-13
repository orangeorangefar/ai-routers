// 职责: 测试未定价模型：默认在准入时以 403 model_not_priced 拒绝，allow_unpriced_models 打开后按兜底费率收费并把上游成本记为未知，
//   以及明确定价为 0 的模型收 0 元。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/billing_reserve.go
//   internal/commercial/store_settlement.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

// setUnpricedPolicy saves allow_unpriced_models and an alert webhook through the settings API.
func setUnpricedPolicy(t *testing.T, svc *Service, allow bool, webhookURL string) {
	t.Helper()
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 1, IsOwner: true})
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.AllowUnpricedModels = allow
	in.AlertWebhookURL = webhookURL
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)
}

func settlementCostUnknown(t *testing.T, store *Store, usageLogID int) bool {
	t.Helper()
	var unknown bool
	require.NoError(t, store.db.QueryRow(
		`SELECT upstream_cost_unknown FROM commercial_usage_settlements WHERE usage_log_id = ?`, usageLogID).Scan(&unknown))
	return unknown
}

func TestAdmission_UnpricedModels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	setUnpricedPolicy(t, svc, false, srv.URL)
	fund(t, store, 51, 10_000_000)

	routes := map[string][]routePrice{
		"none":    {{}},                                                   // no channel price, no model library price
		"partial": {channelRoute("1", "1"), {}},                           // one channel prices it, another does not
		"zero":    {channelRoute("0", "0")},                               // explicitly free
		"priced":  {{price: channelRoute("1", "1").price, library: true}}, // model library price
	}
	svc.pricing.pricer = func(_ context.Context, model string) ([]routePrice, error) { return routes[model], nil }

	router := gin.New()
	router.POST("/v1/chat/completions", func(c *gin.Context) {
		u := &ent.User{ID: 51, IsOwner: c.GetHeader("X-Owner") == "1"}
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), u))
		c.Next()
	}, BillingMiddleware(svc), func(c *gin.Context) { c.Status(http.StatusOK) })
	serve := func(model string, owner bool) *httptest.ResponseRecorder {
		req := chatRequest(`{"model":"` + model + `"}`)
		if owner {
			req.Header.Set("X-Owner", "1")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	w := serve("none", false)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), `"code":"model_not_priced"`)
	var msg alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
	require.Equal(t, "model_not_priced", msg.Kind)
	require.Equal(t, "none", msg.Payload["model"])

	require.Equal(t, http.StatusForbidden, serve("partial", false).Code, "any route without a price could bill at the fallback rate")
	require.Equal(t, http.StatusOK, serve("zero", false).Code, "a price of 0 is a price")
	require.Equal(t, http.StatusOK, serve("priced", false).Code)
	require.Equal(t, http.StatusOK, serve("unknown-model", false).Code, "no channel serves it: routing fails upstream, not billing")
	require.Equal(t, http.StatusOK, serve("none", true).Code, "exempt owners are not metered")

	setUnpricedPolicy(t, svc, true, srv.URL)
	require.Equal(t, http.StatusOK, serve("none", false).Code)
	require.Equal(t, http.StatusOK, serve("partial", false).Code)
}

func TestSettlement_UnpricedAndZeroPricedUsage(t *testing.T) {
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "") // fallback $0.001 per 1K tokens
	useSystemCurrency(svc, "USD")
	setUnpricedPolicy(t, svc, true, srv.URL)
	fund(t, store, 52, 1_000_000)
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 52})

	// No price at all: the fallback rate, the upstream cost recorded as unknown rather than 0.
	svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: 1, ModelID: "m", TotalTokens: 5_000})
	up, retail := settledCost(t, store, 1)
	require.Zero(t, up)
	require.EqualValues(t, 5_000, retail)
	require.True(t, settlementCostUnknown(t, store, 1))
	requireNoHit(t, hits) // allowed: no alert

	// Priced at 0: charged 0, no fallback fee, and the cost is known.
	zero := 0.0
	svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: 2, ModelID: "free", TotalCost: &zero, TotalTokens: 5_000})
	up, retail = settledCost(t, store, 2)
	require.Zero(t, up)
	require.Zero(t, retail)
	require.False(t, settlementCostUnknown(t, store, 2))

	cost := 0.01
	svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: 3, ModelID: "m", TotalCost: &cost, TotalTokens: 5_000})
	require.False(t, settlementCostUnknown(t, store, 3))

	w, err := store.GetWallet(context.Background(), 52)
	require.NoError(t, err)
	require.EqualValues(t, 1_000_000-5_000-12_000, w.BalanceMicro)

	// With unpriced models refused, usage that still arrives without a price is charged the fallback and alerts.
	setUnpricedPolicy(t, svc, false, srv.URL)
	svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: 4, ModelID: "m", TotalTokens: 2_000})
	_, retail = settledCost(t, store, 4)
	require.EqualValues(t, 2_000, retail)
	var msg alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
	require.Equal(t, "unpriced_usage", msg.Kind)
	require.EqualValues(t, 4, msg.Payload["usage_log_id"])
}

func TestMigrateSettlementCostUnknown_IsReentrant(t *testing.T) {
	store := newTestStore(t) // already migrated
	tx, err := store.db.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.NoError(t, migrateSettlementCostUnknown(context.Background(), tx, store.dialect))
}
