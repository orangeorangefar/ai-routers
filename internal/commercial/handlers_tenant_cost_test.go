// 职责: 测试面向租户与公开的商业接口都不返回上游成本、毛利或零售倍率，账变流水只给租户看自己的扣费。
// 关联文件:
//   internal/commercial/handlers.go
//   internal/commercial/handlers_wallet.go
//   internal/commercial/models.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

func TestTenantEndpointsHideUpstreamCost(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// A real account, so the account endpoints (the data export among them) answer too.
	svc, client := newAccountsService(t, DefaultConfig())
	store := svc.store
	tenant := client.User.Create().SetEmail("tenant@example.com").SetPassword("x").SaveX(authz.WithTestBypass(context.Background()))
	useSystemCurrency(svc, "USD")
	fund(t, store, tenant.ID, 1_000_000)
	cost := 0.1
	svc.HandleUsageLogRecorded(contexts.WithUser(context.Background(), &ent.User{ID: tenant.ID}),
		&ent.UsageLog{ID: 1, ModelID: "m", TotalCost: &cost, TotalTokens: 10})

	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group("/"))
	NewHandlers(svc).RegisterAdminRoutes(router.Group("/admin", asUser(tenant.ID)))

	checked := 0
	for _, r := range router.Routes() {
		if r.Method != http.MethodGet || strings.Contains(r.Path, "/manage") || strings.Contains(r.Path, ":") {
			continue // Owner-only routes, and routes that need a resource id
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, r.Path, nil))
		require.Equal(t, http.StatusOK, w.Code, r.Path)
		for _, secret := range []string{"upstream", "profit", "sell_price_multiplier"} {
			require.NotContains(t, w.Body.String(), secret, r.Path)
		}
		checked++
	}
	require.GreaterOrEqual(t, checked, 7, "wallet, ledger, plans, payment channels, orders, invites, public pricing")

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/commercial/ledger?entry_type="+LedgerTypeUsage, nil))
	var page struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	require.EqualValues(t, 120_000, page.Items[0]["retail_charge_micro"], "tenants still see what they were charged")
	require.NotContains(t, page.Items[0], "upstream_cost_micro")
}
