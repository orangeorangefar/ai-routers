// 职责: 测试按次计费：端点识别、没有按次价格时 403 model_not_priced、按次价格 × 张数预扣、2xx 后只扣一次、
//   同一请求的 usage_log 不重复收费，以及按次价格管理接口的增删改查与审计。
// 关联文件:
//   internal/commercial/billing_percall.go
//   internal/commercial/store_charges.go
//   internal/commercial/handlers_billing.go

package commercial

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

func TestIsPerCallEndpoint(t *testing.T) {
	for path, want := range map[string]bool{
		"/v1/images/generations":                true,
		"/codex/images/edits":                   true,
		"/v1/videos":                            true,
		"/doubao/v3/contents/generations/tasks": true,
		"/v1/audio/speech":                      true,
		"/v1/audio/transcriptions/":             true,
		"/v1/AUDIO/Translations":                true,
		"/v1/moderations":                       true,
		"/v1/alpha/search":                      true,
		"/v1/chat/completions":                  false,
		"/v1/embeddings":                        false,
		"/v1/rerank":                            false,
		"/v1/videos/task-1":                     false,
	} {
		require.Equal(t, want, isPerCallEndpoint(httptest.NewRequest(http.MethodPost, path, nil)), path)
	}
	require.False(t, isPerCallEndpoint(httptest.NewRequest(http.MethodGet, "/v1/videos", nil)), "polling is not billed")
}

func createCallPrice(t *testing.T, store *Store, model string, priceMicro int64, enabled bool) *CallPrice {
	t.Helper()
	p, err := store.CreateCallPrice(context.Background(), CallPrice{Model: model, PriceMicro: priceMicro, Enabled: enabled})
	require.NoError(t, err)
	return p
}

// perCallRouter serves POST /v1/images/generations behind the billing middleware as userID; the handler reports
// request record recordID like the orchestrator does, then answers status.
func perCallRouter(svc *Service, userID, recordID int, status *int, during func(c *gin.Context)) *gin.Engine {
	router := gin.New()
	router.POST("/v1/images/generations", asUser(userID), BillingMiddleware(svc), func(c *gin.Context) {
		if recordID > 0 {
			contexts.NotifyRequestRecord(c.Request.Context(), recordID)
		}
		if during != nil {
			during(c)
		}
		c.JSON(*status, gin.H{"data": []any{}})
	})
	return router
}

func imageRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestBillingMiddleware_PerCallEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	reservations := NewMemoryReservationStore()
	svc := NewService(DefaultConfig(), store, reservations, nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	svc.pricing.pricer = fixedRoutes(channelRoute("1", "1")) // token prices must not matter on per-call endpoints
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.AllowUnpricedModels = true })
	status := http.StatusOK

	serve := func(router *gin.Engine, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, imageRequest(body))
		return w
	}
	balance := func(uid int) int64 {
		w, err := store.GetWallet(context.Background(), uid)
		require.NoError(t, err)
		return w.BalanceMicro
	}

	t.Run("no per-call price is refused even when unpriced models are allowed", func(t *testing.T) {
		fund(t, store, 61, 1_000_000)
		router := perCallRouter(svc, 61, 0, &status, nil)
		w := serve(router, `{"model":"img-unpriced","prompt":"x"}`)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Contains(t, w.Body.String(), "model_not_priced")

		createCallPrice(t, store, "img-disabled", 10_000, false)
		require.Equal(t, http.StatusForbidden, serve(router, `{"model":"img-disabled"}`).Code, "a disabled price is no price")
		require.Equal(t, http.StatusForbidden, serve(router, `{"prompt":"no model"}`).Code)
		require.EqualValues(t, 1_000_000, balance(61))
	})

	t.Run("reserves price x n and charges once after 2xx", func(t *testing.T) {
		createCallPrice(t, store, "img", 20_000, true)
		var held int64
		router := perCallRouter(svc, 62, 501, &status, func(c *gin.Context) {
			held, _ = reservations.ActiveSum(c.Request.Context(), 62)
			// A usage log of the same request (gpt-image style usage) records the upstream cost only.
			cost := 0.5
			svc.HandleUsageLogRecorded(c.Request.Context(), &ent.UsageLog{ID: 9001, RequestID: 501, ModelID: "img", TotalCost: &cost, TotalTokens: 10})
		})

		fund(t, store, 62, 39_999)
		require.Equal(t, http.StatusPaymentRequired, serve(router, `{"model":"img","n":2}`).Code, "one micro-USD short of 2 images")
		fund(t, store, 62, 1)
		require.Equal(t, http.StatusOK, serve(router, `{"model":"img","n":2}`).Code)
		require.EqualValues(t, 40_000, held)
		require.Zero(t, balance(62))
		sum, _ := reservations.ActiveSum(context.Background(), 62)
		require.Zero(t, sum, "released after the charge")

		up, retail := settledCost(t, store, 9001)
		require.EqualValues(t, 500_000, up)
		require.Zero(t, retail, "the per-call price paid for the request")

		entries, _, err := store.ListLedger(context.Background(), 62, LedgerTypeUsage, 10, 0)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.Equal(t, "per_call:req:501", entries[0].RefID)
		require.EqualValues(t, -40_000, entries[0].DeltaMicro)
		require.EqualValues(t, 40_000, entries[0].RetailChargeMicro)
		require.Equal(t, 501, entries[0].RequestID)
		require.Equal(t, "Per-call img x2", entries[0].Note)

		// Charging the same request again changes nothing.
		_, charged, err := store.ChargeRequest(context.Background(), RequestCharge{
			Key: "req:501", Kind: chargeKindPerCall, UserID: 62, ModelID: "img", Units: 2, RetailChargeMicro: 40_000,
		})
		require.NoError(t, err)
		require.False(t, charged)
		require.Zero(t, balance(62))

		// A usage log of the request that arrives later (reconcile) is not charged either.
		res, err := store.SettleUsage(context.Background(), UsageSettlement{UsageLogID: 9002, RequestID: 501, UserID: 62, ModelID: "img", UpstreamCostMicro: 500_000, RetailChargeMicro: 600_000})
		require.NoError(t, err)
		require.Zero(t, res.RetailChargeMicro)
		require.Zero(t, balance(62))
	})

	t.Run("a failed request is not charged", func(t *testing.T) {
		fund(t, store, 63, 100_000)
		failed := http.StatusBadGateway
		router := perCallRouter(svc, 63, 502, &failed, nil)
		require.Equal(t, http.StatusBadGateway, serve(router, `{"model":"img"}`).Code)
		require.EqualValues(t, 100_000, balance(63))
		sum, _ := reservations.ActiveSum(context.Background(), 63)
		require.Zero(t, sum)
	})

	t.Run("without a request record the correlation ID keys the charge", func(t *testing.T) {
		fund(t, store, 64, 100_000)
		router := perCallRouter(svc, 64, 0, &status, nil)
		require.Equal(t, http.StatusOK, serve(router, `{"model":"img"}`).Code)
		require.Equal(t, http.StatusOK, serve(router, `{"model":"img"}`).Code)
		require.EqualValues(t, 60_000, balance(64), "two requests, two charges")
		entries, _, err := store.ListLedger(context.Background(), 64, LedgerTypeUsage, 10, 0)
		require.NoError(t, err)
		require.Len(t, entries, 2)
		require.True(t, strings.HasPrefix(entries[0].RefID, "per_call:corr:"))
		require.NotEqual(t, entries[0].RefID, entries[1].RefID)
	})

	t.Run("the plan pays first when its whitelist covers the model", func(t *testing.T) {
		subscribeWhitelistPlan(t, store, 65, 0, "img")
		router := perCallRouter(svc, 65, 503, &status, nil)
		require.Equal(t, http.StatusOK, serve(router, `{"model":"img"}`).Code)
		require.Zero(t, balance(65))
		entries, _, err := store.ListLedger(context.Background(), 65, LedgerTypeUsage, 10, 0)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.Zero(t, entries[0].DeltaMicro)
		require.Equal(t, "Per-call img x1 [plan quota]", entries[0].Note)
	})

	t.Run("multipart requests read model and n from the form", func(t *testing.T) {
		fund(t, store, 66, 100_000)
		router := gin.New()
		router.POST("/v1/images/edits", asUser(66), BillingMiddleware(svc), func(c *gin.Context) {
			require.NoError(t, c.Request.ParseMultipartForm(1<<20), "the body is put back for the handler")
			require.Equal(t, "3", c.Request.FormValue("n"))
			c.JSON(http.StatusOK, gin.H{"data": []any{}})
		})
		body := "--b\r\nContent-Disposition: form-data; name=\"image\"; filename=\"a.png\"\r\n\r\nPNG\r\n" +
			"--b\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nimg\r\n" +
			"--b\r\nContent-Disposition: form-data; name=\"n\"\r\n\r\n3\r\n--b--\r\n"
		req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", strings.NewReader(body))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.EqualValues(t, 40_000, balance(66))
	})
}

func TestCallPriceAdminRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	router := gin.New()
	NewHandlers(svc).RegisterAdminRoutes(router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 1, IsOwner: true}))
		c.Next()
	}))
	do := func(method, path, body string, want int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/admin/commercial/manage"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		return w.Body.Bytes()
	}

	var created CallPrice
	require.NoError(t, json.Unmarshal(do(http.MethodPost, "/call-prices", `{"model":" tts-1 ","price_micro":15000}`, http.StatusCreated), &created))
	require.Equal(t, "tts-1", created.Model)
	require.True(t, created.Enabled, "enabled by default")
	do(http.MethodPost, "/call-prices", `{"model":"tts-1","price_micro":1}`, http.StatusConflict)
	do(http.MethodPost, "/call-prices", `{"model":"","price_micro":1}`, http.StatusBadRequest)
	do(http.MethodPost, "/call-prices", `{"model":"x","price_micro":-1}`, http.StatusBadRequest)
	do(http.MethodPost, "/call-prices", fmt.Sprintf(`{"model":"x","price_micro":%d}`, maxCallPriceMicro+1), http.StatusBadRequest)
	do(http.MethodPost, "/call-prices", `{"model":"dall-e-3","price_micro":40000,"enabled":false}`, http.StatusCreated)

	path := fmt.Sprintf("/call-prices/%d", created.ID)
	var updated CallPrice
	require.NoError(t, json.Unmarshal(do(http.MethodPut, path, `{"model":"tts-1","price_micro":20000}`, http.StatusOK), &updated))
	require.EqualValues(t, 20_000, updated.PriceMicro)
	require.True(t, updated.Enabled, "enabled left out keeps the stored value")
	do(http.MethodPut, path, `{"model":"dall-e-3","price_micro":1}`, http.StatusConflict)
	do(http.MethodPut, "/call-prices/999", `{"model":"y","price_micro":1}`, http.StatusNotFound)
	do(http.MethodPut, "/call-prices/abc", `{"model":"y","price_micro":1}`, http.StatusBadRequest)

	var list struct {
		Items []CallPrice `json:"items"`
	}
	require.NoError(t, json.Unmarshal(do(http.MethodGet, "/call-prices", "", http.StatusOK), &list))
	require.Equal(t, []string{"dall-e-3", "tts-1"}, lo.Map(list.Items, func(p CallPrice, _ int) string { return p.Model }))

	price, ok, err := store.EnabledCallPrice(context.Background(), "dall-e-3")
	require.NoError(t, err)
	require.False(t, ok, "disabled")
	require.Zero(t, price)

	do(http.MethodDelete, path, "", http.StatusOK)
	do(http.MethodDelete, path, "", http.StatusNotFound)

	audits, _, err := store.ListAuditLogs(context.Background(), "", 10, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"call_price.delete", "call_price.update", "call_price.create", "call_price.create"},
		lo.Map(audits, func(e AuditLog, _ int) string { return e.Action }))
	require.JSONEq(t, `{"model":"tts-1","price_micro":20000,"changed_keys":["price_micro"]}`, string(audits[1].Detail))
}

func TestBillingMigrations_AreReentrant(t *testing.T) {
	store := newTestStore(t) // already migrated
	for _, up := range []func(context.Context, *sql.Tx, dialect) error{
		migrateModelCallPrices, migrateCallPriceDescription, migrateRequestCharges, migrateSettlementRequestIndex,
		migrateJobState, migrateDailySpend, migrateWalletDailySpendCap, migrateSubscriptionPlanSnapshot, migrateLedgerTypeIndex,
		migrateRequestChargeCreatedIndex, migrateSettlementUserIndex,
	} {
		tx, err := store.db.Begin()
		require.NoError(t, err)
		require.NoError(t, up(context.Background(), tx, store.dialect))
		require.NoError(t, tx.Rollback())
	}
}
