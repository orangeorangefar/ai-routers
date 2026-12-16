// 职责: 测试计费取价：USD/CNY/不支持币种的成本换算、结算与准入对系统货币的处理、按路由取价，以及公开价格表与结算同口径。
// 关联文件:
//   internal/commercial/pricing.go
//   internal/commercial/billing.go
//   internal/commercial/service_public.go
//   internal/server/biz/commercial_price.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

// useSystemCurrency pins the cached system currency, standing in for Settings > General.
func useSystemCurrency(svc *Service, code string) {
	svc.pricing.currency, svc.pricing.currencyAt = code, time.Now().Add(time.Hour)
}

// perMillion is a per-unit price: rate per 1M tokens of item code.
func perMillion(code objects.PriceItemCode, rate string) objects.ModelPriceItem {
	d := decimal.RequireFromString(rate)
	return objects.ModelPriceItem{ItemCode: code, Pricing: objects.Pricing{Mode: objects.PricingModeUsagePerUnit, UsagePerUnit: &d}}
}

func tokenPrice(input, output string) objects.ModelPrice {
	return objects.ModelPrice{Items: []objects.ModelPriceItem{
		perMillion(objects.PriceItemCodeUsage, input),
		perMillion(objects.PriceItemCodeCompletion, output),
	}}
}

func settledCost(t *testing.T, store *Store, usageLogID int) (upstream, retail int64) {
	t.Helper()
	require.NoError(t, store.db.QueryRow(
		store.rebind(`SELECT upstream_cost_micro, retail_charge_micro FROM commercial_usage_settlements WHERE usage_log_id = ?`), usageLogID,
	).Scan(&upstream, &retail))
	return upstream, retail
}

func TestCostMicroUSD(t *testing.T) {
	cases := []struct {
		cost      float64
		currency  string
		cnyPerUSD float64
		want      int64
		err       bool
	}{
		{cost: 0.5, currency: "USD", want: 500_000},
		{cost: 7.2, currency: "CNY", cnyPerUSD: 7.2, want: 1_000_000},
		{cost: 1, currency: "cny", cnyPerUSD: 8, want: 125_000},
		{cost: 0, currency: "USD", want: 0},
		{cost: -3, currency: "CNY", cnyPerUSD: 7.2, want: 0},
		{cost: 1, currency: "CNY", cnyPerUSD: 0, err: true},
		{cost: 1, currency: "JPY", cnyPerUSD: 7.2, err: true},
		{cost: 0, currency: "EUR", err: true},
	}
	for _, tc := range cases {
		got, err := costMicroUSD(tc.cost, tc.currency, tc.cnyPerUSD)
		if tc.err {
			require.ErrorIs(t, err, ErrUnsupportedCurrency, "%+v", tc)
			continue
		}
		require.NoError(t, err, "%+v", tc)
		require.Equal(t, tc.want, got, "%+v", tc)
	}
}

func TestSettlement_ConvertsUsageCostToUSD(t *testing.T) {
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "") // sell multiplier 1.2, cny_per_usd 7.2
	settle := func(id int, cost float64, ref string) {
		ctx := contexts.WithUser(context.Background(), &ent.User{ID: 31})
		svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: id, TotalCost: &cost, CostPriceReferenceID: ref, TotalTokens: 100})
	}

	useSystemCurrency(svc, "USD")
	settle(1, 0.5, "ref-usd")
	up, retail := settledCost(t, store, 1)
	require.EqualValues(t, 500_000, up)
	require.EqualValues(t, 600_000, retail)

	useSystemCurrency(svc, "CNY")
	settle(2, 7.2, "ref-cny")
	up, retail = settledCost(t, store, 2)
	require.EqualValues(t, 1_000_000, up, "CNY channel price is divided by cny_per_usd")
	require.EqualValues(t, 1_200_000, retail)

	settle(3, 0.5, biz.ModelLibraryPriceReferencePrefix+"gpt-x")
	up, _ = settledCost(t, store, 3)
	require.EqualValues(t, 500_000, up, "model library prices are USD whatever the system currency")

	w, err := store.GetWallet(context.Background(), 31)
	require.NoError(t, err)
	require.EqualValues(t, -600_000-1_200_000-600_000, w.BalanceMicro)
}

func TestSettlement_UnsupportedCurrencyAlertsWithoutCharging(t *testing.T) {
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 32})
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.AlertWebhookURL = srv.URL
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)

	useSystemCurrency(svc, "JPY")
	cost := 100.0
	svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: 5, TotalCost: &cost, TotalTokens: 10})

	var msg alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
	require.Equal(t, "billing_currency_unsupported", msg.Kind)
	require.Equal(t, "system_currency", msg.Key)
	var n int
	require.NoError(t, store.db.QueryRow(`SELECT COUNT(*) FROM commercial_usage_settlements`).Scan(&n))
	require.Zero(t, n, "no guessed exchange rate: nothing is settled")
}

func TestAdmission_UnsupportedCurrencyFailsClosedForTenants(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	useSystemCurrency(svc, "EUR")
	_, err := store.AdjustWallet(context.Background(), 33, 5_000_000, LedgerTypeTopup, "t-33", "test", true, false)
	require.NoError(t, err)

	reached := false
	router := gin.New()
	router.POST("/v1/chat/completions", func(c *gin.Context) {
		u := &ent.User{ID: 33, IsOwner: c.GetHeader("X-Owner") == "1"}
		if u.IsOwner {
			u.ID = 1
		}
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), u))
		c.Next()
	}, BillingMiddleware(svc), func(c *gin.Context) {
		reached = true
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m"}`)))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), `"code":"billing_currency_unsupported"`)
	require.False(t, reached)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
	req.Header.Set("X-Owner", "1")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, "exempt owners are not metered, so the currency does not matter")
}

func TestLedgerCurrencyIsAlwaysUSD(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	tx, err := store.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, store.insertLedgerTx(ctx, tx, LedgerEntry{UserID: 34, EntryType: LedgerTypeTopup, DeltaMicro: 1_000_000, Currency: "CNY", Note: "CNY order"}))
	require.NoError(t, tx.Commit())

	entries, _, err := store.ListLedger(ctx, 34, "", 10, 0)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "USD", entries[0].Currency, "delta is micro-USD, so is the currency")
}

// Paid orders used to label their ledger rows with the payment currency; the amounts were micro-USD all along.
func TestMigrateLedgerCurrencyUSD_RelabelsOldRows(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, row := range []struct {
		entryType, currency string
		delta, retail       int64
	}{
		{LedgerTypeTopup, "CNY", 10_000_000, 0},
		{LedgerTypePlanPurchase, "CNY", 0, 5_000_000},
		{LedgerTypeUsage, "USD", -1_000, 1_000},
	} {
		_, err := store.db.ExecContext(ctx, store.rebind(`INSERT INTO commercial_ledger_entries
			(user_id, entry_type, delta_micro, balance_after_micro, upstream_cost_micro, retail_charge_micro, currency, ref_id, model_id,
			 request_id, usage_log_id, note, created_at)
			VALUES (35, ?, ?, 0, 0, ?, ?, '', '', 0, 0, 'old release', ?)`), row.entryType, row.delta, row.retail, row.currency, now)
		require.NoError(t, err)
	}
	for range 2 { // re-entrant
		tx, err := store.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, migrateLedgerCurrencyUSD(ctx, tx, store.dialect))
		require.NoError(t, tx.Commit())
	}

	entries, _, err := store.ListLedger(ctx, 35, "", 10, 0)
	require.NoError(t, err)
	require.Len(t, entries, 3)
	for _, e := range entries {
		require.Equal(t, "USD", e.Currency, e.EntryType)
	}
	top, _, err := store.ListLedger(ctx, 35, LedgerTypeTopup, 10, 0)
	require.NoError(t, err)
	require.Equal(t, int64(10_000_000), top[0].DeltaMicro, "amounts stay as they are")
}

// pricingFixture is a real channel/model setup priced like production: system currency CNY at 7.2 CNY/USD.
//
//	m-a      model with a "model" association to ch1 and ch2, priced on both channels in CNY
//	m-lib    model routed to ch3, which has no channel price: model library price (USD)
//	m-none   model routed to ch3 with neither price
//	alias    model mapped to ch4's "real-x", priced under the actual model id
//	legacy   no AxonHub model: served directly by ch4
type pricingFixture struct {
	svc   *Service
	store *Store
}

func newPricingFixture(t *testing.T) pricingFixture {
	t.Helper()
	db := enttest.NewEntClient(t, "sqlite3", "file:"+t.Name()+"_ent?mode=memory&_fk=0")
	t.Cleanup(func() { _ = db.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), db))

	newChannel := func(name string, models ...string) *ent.Channel {
		return db.Channel.Create().SetName(name).SetType(channel.TypeOpenai).SetStatus(channel.StatusEnabled).
			SetBaseURL("https://example.invalid").SetCredentials(objects.ChannelCredentials{APIKey: "k"}).
			SetDefaultTestModel(models[0]).SetSupportedModels(models).SaveX(ctx)
	}
	setPrice := func(ch *ent.Channel, modelID string, price objects.ModelPrice) {
		db.ChannelModelPrice.Create().SetChannelID(ch.ID).SetModelID(modelID).SetPrice(price).
			SetReferenceID(ch.Name + ":" + modelID).SaveX(ctx)
	}
	newModel := func(id string, card *objects.ModelCard, assoc *objects.ModelAssociation) {
		if card == nil {
			card = &objects.ModelCard{}
		}
		db.Model.Create().SetDeveloper("dev").SetModelID(id).SetName(id).SetIcon("i").SetGroup("g").
			SetModelCard(card).SetSettings(&objects.ModelSettings{Associations: []*objects.ModelAssociation{assoc}}).
			SetStatus(model.StatusEnabled).SaveX(ctx)
	}
	byModel := func(id string) *objects.ModelAssociation {
		return &objects.ModelAssociation{Type: "model", ModelID: &objects.ModelIDAssociation{ModelID: id}}
	}

	ch1 := newChannel("ch1", "m-a")
	ch2 := newChannel("ch2", "m-a")
	ch3 := newChannel("ch3", "m-lib", "m-none")
	ch4 := newChannel("ch4", "real-x", "legacy")
	setPrice(ch1, "m-a", tokenPrice("7.2", "14.4"))  // $1 / $2 per 1M
	setPrice(ch2, "m-a", tokenPrice("14.4", "7.2"))  // $2 / $1 per 1M
	setPrice(ch4, "real-x", tokenPrice("72", "144")) // $10 / $20 per 1M
	setPrice(ch4, "legacy", tokenPrice("3.6", "3.6"))
	newModel("m-a", nil, byModel("m-a"))
	newModel("m-lib", &objects.ModelCard{Cost: objects.ModelCardCost{Input: 1, Output: 2}}, byModel("m-lib"))
	newModel("m-none", nil, byModel("m-none"))
	newModel("alias", nil, &objects.ModelAssociation{Type: "channel_model", ChannelModel: &objects.ChannelModelAssociation{ChannelID: ch4.ID, ModelID: "real-x"}})

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	require.NoError(t, system.SetGeneralSettings(ctx, biz.SystemGeneralSettings{CurrencyCode: "CNY", Timezone: "UTC"}))
	channels := biz.NewChannelServiceForTest(db)
	t.Cleanup(channels.Stop)
	var enabled []*biz.Channel
	for _, ch := range []*ent.Channel{ch1, ch2, ch3, ch4} {
		built, err := channels.GetChannel(ctx, ch.ID)
		require.NoError(t, err)
		channels.PreloadModelPricesForTest(ctx, built)
		enabled = append(enabled, built)
	}
	channels.SetEnabledChannelsForTest(enabled)
	modelCache := biz.NewModelCacheService(biz.ModelCacheServiceParams{Ent: db})
	t.Cleanup(modelCache.Stop)
	models := biz.NewModelService(biz.ModelServiceParams{ModelCache: modelCache, Ent: db, SystemService: system, ChannelService: channels})

	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), db, nil, nil, system, "")
	svc.pricing.pricer = newRoutePricer(channels, models)
	return pricingFixture{svc: svc, store: store}
}

func TestRoutePrices_FollowRoutingLikeSettlement(t *testing.T) {
	f := newPricingFixture(t)
	ctx := context.Background()

	routes, err := f.svc.routePrices(ctx, "m-a")
	require.NoError(t, err)
	require.Len(t, routes, 2, "both channels the association matches")
	for _, r := range routes {
		require.NotNil(t, r.price)
		require.False(t, r.library)
	}

	routes, err = f.svc.routePrices(ctx, "m-lib")
	require.NoError(t, err)
	require.Len(t, routes, 1)
	require.True(t, routes[0].library, "no channel price: the model library price, like computeUsageCost")

	routes, err = f.svc.routePrices(ctx, "m-none")
	require.NoError(t, err)
	require.Len(t, routes, 1)
	require.Nil(t, routes[0].price)

	routes, err = f.svc.routePrices(ctx, "alias")
	require.NoError(t, err)
	require.Len(t, routes, 1)
	require.Equal(t, tokenPrice("72", "144").Items[0].Pricing.UsagePerUnit.String(),
		routes[0].price.Items[0].Pricing.UsagePerUnit.String(), "priced under the actual model id")

	routes, err = f.svc.routePrices(ctx, "legacy")
	require.NoError(t, err)
	require.Len(t, routes, 1, "no AxonHub model: channels serving it directly")

	routes, err = f.svc.routePrices(ctx, "nobody-serves-this")
	require.NoError(t, err)
	require.Empty(t, routes)
}

func TestPublicPricing_MatchesSettlement(t *testing.T) {
	f := newPricingFixture(t)
	ctx := context.Background()

	rows, _, rs, err := f.svc.GetPublicPricing(ctx)
	require.NoError(t, err)
	byID := map[string]PublicModelPricing{}
	for _, r := range rows {
		byID[r.ModelID] = r
	}

	a := byID["m-a"]
	require.True(t, a.Priced)
	require.Equal(t, "channel", a.PriceSource)
	require.True(t, a.HighestOfChannel)
	require.Equal(t, 2.4, a.InputPer1MUSD, "highest of ¥7.2 and ¥14.4, /7.2 USD, ×1.2")
	require.Equal(t, 2.4, a.OutputPer1MUSD)

	lib := byID["m-lib"]
	require.True(t, lib.Priced)
	require.Equal(t, "model_library", lib.PriceSource)
	require.False(t, lib.HighestOfChannel)
	require.Equal(t, 1.2, lib.InputPer1MUSD, "USD library price ×1.2, no currency conversion")
	require.Equal(t, 2.4, lib.OutputPer1MUSD)

	require.False(t, byID["m-none"].Priced)
	require.Equal(t, 12.0, byID["alias"].InputPer1MUSD)

	// Settle 1M input tokens on ch2, the dearer input route, the way upstream costs a usage log.
	_, total := biz.ComputeUsageCost(&llm.Usage{PromptTokens: 1_000_000, TotalTokens: 1_000_000}, tokenPrice("14.4", "7.2"), time.Now())
	cost := total.InexactFloat64()
	userCtx := contexts.WithUser(ctx, &ent.User{ID: 35})
	f.svc.HandleUsageLogRecorded(userCtx, &ent.UsageLog{ID: 9, TotalCost: &cost, CostPriceReferenceID: "ch2:m-a", TotalTokens: 1_000_000})
	_, retail := settledCost(t, f.store, 9)
	require.Equal(t, USDToMicro(a.InputPer1MUSD), retail, "the listed price is what settlement charges")

	// The public JSON never carries the sell multiplier.
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewHandlers(f.svc).RegisterPublicRoutes(router.Group("/"))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/commercial/public/pricing", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.NotContains(t, w.Body.String(), "sell_price_multiplier")
	require.NotContains(t, w.Body.String(), "upstream")
	require.Equal(t, 1.2, rs.SellPriceMultiplier)
}
