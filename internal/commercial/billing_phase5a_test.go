// 职责: 验证 Phase 5A 计费加固：gzip 压缩请求体解压、预扣 TTL 续期、单次最大扣费上限、按次价格描述字段、非图片端点忽略 n、按 user_id 导出报表与用户流水流式 CSV 导出。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/billing_reserve.go
//   internal/commercial/reservation.go
//   internal/commercial/handlers_reports.go
//   internal/commercial/handlers_wallet.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package commercial

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := zw.Write(data)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestInspectBillingRequest_DecompressesGzipAndPreservesRawBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	plain := []byte(`{"model":"gpt-4o","max_tokens":512,"n":3}`)
	compressed := gzipBytes(t, plain)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(compressed))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("Content-Encoding", "gzip")

	breq, decoded, err := inspectBillingRequest(c)
	require.NoError(t, err)
	require.Equal(t, "gpt-4o", breq.model)
	require.EqualValues(t, 512, breq.maxOutput)
	require.EqualValues(t, 3, breq.choices)
	require.EqualValues(t, len(plain), breq.bodyBytes)
	require.Equal(t, plain, decoded)

	restored, err := io.ReadAll(c.Request.Body)
	require.NoError(t, err)
	require.Equal(t, compressed, restored)

	// Moderation reuses the already-decoded bytes without double-decompressing.
	require.Contains(t, moderationTextDecoded("application/json", []byte(`{"prompt":"hello world"}`)), "hello world")
}

func TestInspectBillingRequest_RejectsCorruptGzip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("not-gzip"))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("Content-Encoding", "gzip")

	_, _, err := inspectBillingRequest(c)
	require.Error(t, err)
}

func TestReservationStore_Renew(t *testing.T) {
	ctx := t.Context()

	t.Run("memory", func(t *testing.T) {
		now := time.Unix(1_700_000_000, 0)
		m := NewMemoryReservationStore()
		m.nowFunc = func() time.Time { return now }

		ok, _, err := m.Reserve(ctx, 1, "r1", 100, 1000, 10*time.Second)
		require.NoError(t, err)
		require.True(t, ok)

		now = now.Add(8 * time.Second)
		require.NoError(t, m.Renew(ctx, 1, "r1", 10*time.Second))

		now = now.Add(8 * time.Second)
		sum, err := m.ActiveSum(ctx, 1)
		require.NoError(t, err)
		require.EqualValues(t, 100, sum)

		require.NoError(t, m.Release(ctx, 1, "r1"))
		require.NoError(t, m.Renew(ctx, 1, "r1", 10*time.Second))
		sum, err = m.ActiveSum(ctx, 1)
		require.NoError(t, err)
		require.Zero(t, sum)
	})

	t.Run("redis", func(t *testing.T) {
		r := NewRedisReservationStore(newTestRedisClient(t))
		ok, _, err := r.Reserve(ctx, 2, "r1", 250, 1000, 2*time.Second)
		require.NoError(t, err)
		require.True(t, ok)

		require.NoError(t, r.Renew(ctx, 2, "r1", time.Minute))
		sum, err := r.ActiveSum(ctx, 2)
		require.NoError(t, err)
		require.EqualValues(t, 250, sum)

		require.NoError(t, r.Release(ctx, 2, "r1"))
		require.NoError(t, r.Renew(ctx, 2, "r1", time.Minute))
		sum, err = r.ActiveSum(ctx, 2)
		require.NoError(t, err)
		require.Zero(t, sum)
	})
}

func TestPerCallQuote_OnlyImagesMultiplyChoicesAndDescriptionRoundTrips(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")

	created, err := store.CreateCallPrice(ctx, CallPrice{
		Model:       "tts-1",
		PriceMicro:  15_000,
		Description: "Standard speech synthesis",
		Enabled:     true,
	})
	require.NoError(t, err)
	require.Equal(t, "Standard speech synthesis", created.Description)

	audio, ok, err := svc.perCallQuote(ctx, "/v1/audio/speech", billingRequest{model: "tts-1", choices: 5})
	require.NoError(t, err)
	require.True(t, ok)
	require.EqualValues(t, 1, audio.units)

	img, ok, err := svc.perCallQuote(ctx, "/v1/images/generations", billingRequest{model: "tts-1", choices: 5})
	require.NoError(t, err)
	require.True(t, ok)
	require.EqualValues(t, 5, img.units)

	h := NewHandlers(svc)
	r := gin.New()
	u := r.Group("/u")
	m := r.Group("/m")
	h.registerBillingRoutes(u, m)

	// Omitting description on update preserves the existing value.
	req := httptest.NewRequest(http.MethodPut, "/m/call-prices/1", strings.NewReader(`{"model":"tts-1","price_micro":20000,"enabled":false}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var updated CallPrice
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &updated))
	require.Equal(t, "Standard speech synthesis", updated.Description)
	require.False(t, updated.Enabled)
}

func TestMaxChargePerCallCap_BlocksAdmission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := t.Context()
	store := newTestStore(t)
	cfg := DefaultConfig()
	svc := NewService(cfg, store, nil, nil, nil, nil, nil, "")
	capMicro := int64(50_000)
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	rs.MaxChargePerCallMicro = &capMicro
	_, err = svc.UpdateSettings(ctx, *rs)
	require.NoError(t, err)

	_, err = store.CreateCallPrice(ctx, CallPrice{Model: "expensive-img", PriceMicro: 100_000, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 10, 1_000_000)

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 10}))
		c.Next()
	})
	r.Use(BillingMiddleware(svc))
	r.POST("/admin/playground/images/generations", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.POST("/v1/images/generations", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"expensive-img"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "max_charge_per_call_exceeded")
}

func TestExportLedgerAndReportByUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := t.Context()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")

	_, err := store.AdjustWallet(ctx, 1, 5_000_000, LedgerTypeAdminAdjust, "ref1", "seed", true, false)
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, 1, -1_250_000, LedgerTypeUsage, "ref2", "=CMD|' /C calc'!A0", false, false)
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, 2, 9_000_000, LedgerTypeAdminAdjust, "ref3", "other user", false, true)
	require.NoError(t, err)

	h := NewHandlers(svc)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 1, IsOwner: true}))
		c.Next()
	})
	u := r.Group("/u")
	m := r.Group("/m")
	h.registerWalletRoutes(u, m)
	h.registerReportRoutes(u, m)

	// User ledger CSV export: BOM, no upstream cost column, negative number stays numeric, formula escaped.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/u/ledger/export", nil))
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	require.True(t, strings.HasPrefix(body, "\uFEFF"))
	require.NotContains(t, body, "upstream_cost")
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(body, "\uFEFF"))).ReadAll()
	require.NoError(t, err)
	require.Len(t, recs, 3) // header + 2 rows for user 1
	require.Equal(t, "-1.250000", recs[1][3])
	require.Equal(t, "'=CMD|' /C calc'!A0", recs[1][10])

	// Admin report export filtered by user_id returns only that user's events.
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/m/reports/export?days=7&user_id=2", nil))
	require.Equal(t, http.StatusOK, w2.Code)
	recs2, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(w2.Body.String(), "\uFEFF"))).ReadAll()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(recs2), 2)
	for _, row := range recs2[1:] {
		require.Equal(t, "2", row[3])
	}

	// Invalid user_id -> 400.
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, httptest.NewRequest(http.MethodGet, "/m/reports/export?days=7&user_id=abc", nil))
	require.Equal(t, http.StatusBadRequest, w3.Code)
}

func TestSubscribePlanFromWallet_SubtractsPendingEstimate(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	plan, err := store.CreatePlan(ctx, Plan{Slug: "p", PriceMicro: 1_000_000, DurationDays: 7, DailyQuotaMicro: 100, Enabled: true})
	require.NoError(t, err)
	fund(t, store, 11, 1_000_000)

	_, _, err = store.InsertPendingEstimate(ctx, RequestCharge{
		Key:               "est:11",
		UserID:            11,
		ModelID:           "gpt-4o",
		RetailChargeMicro: 200_000,
	}, time.Now().UTC())
	require.NoError(t, err)

	_, _, err = svc.SubscribePlanFromWallet(ctx, 11, plan.ID)
	require.ErrorIs(t, err, ErrInsufficientBalance)
}
