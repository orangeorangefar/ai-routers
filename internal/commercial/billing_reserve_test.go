// 职责: 测试按价格估算的预扣：请求解析、估算公式与边界、余额扣掉在途预扣后的准入、每用户在途请求数上限，以及并发下的透支上限。
// 关联文件:
//   internal/commercial/billing_reserve.go
//   internal/commercial/billing.go
//   internal/commercial/reservation.go

package commercial

import (
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

func fixedRoutes(routes ...routePrice) routePricer {
	return func(context.Context, string) ([]routePrice, error) { return routes, nil }
}

func channelRoute(input, output string) routePrice {
	p := tokenPrice(input, output)
	return routePrice{price: &p}
}

func chatRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func asUser(userID int) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: userID}))
		c.Next()
	}
}

// updateSettings saves the runtime settings as an Owner would, after mutate edits them.
func updateSettings(t *testing.T, svc *Service, mutate func(*RuntimeSettings)) {
	t.Helper()
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 1, IsOwner: true})
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	mutate(rs)
	_, err = svc.UpdateSettings(ctx, *rs)
	require.NoError(t, err)
}

func fund(t *testing.T, store *Store, userID int, micro int64) {
	t.Helper()
	_, err := store.AdjustWallet(context.Background(), userID, micro, LedgerTypeTopup, "fund", "test", true, false)
	require.NoError(t, err)
}

func inspect(t *testing.T, req *http.Request) billingRequest {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	br, _, err := inspectBillingRequest(c)
	require.NoError(t, err)
	return br
}

func TestInspectBillingRequest(t *testing.T) {
	body := `{"model":"gpt-x","max_tokens":100,"max_completion_tokens":300,"n":2,"messages":[]}`
	req := chatRequest(body)
	br := inspect(t, req)
	require.Equal(t, billingRequest{model: "gpt-x", bodyBytes: int64(len(body)), maxOutput: 300, choices: 2}, br)
	rest, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, body, string(rest), "handlers still read the whole body")

	// A model hidden after 135KB of padding is still found: the whole body is read.
	padded := "{" + strings.Repeat(" ", 135*1024) + `"model":"deep","max_output_tokens":7}`
	require.Equal(t, billingRequest{model: "deep", bodyBytes: int64(len(padded)), maxOutput: 7}, inspect(t, chatRequest(padded)))

	gemini := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-x:generateContent",
		strings.NewReader(`{"generationConfig":{"maxOutputTokens":64,"candidateCount":3}}`))
	br = inspect(t, gemini)
	require.Equal(t, "gemini-x", br.model)
	require.EqualValues(t, 64, br.maxOutput)
	require.EqualValues(t, 3, br.choices)

	rt := httptest.NewRequest(http.MethodGet, "/v1/realtime?model=rt-x", nil)
	require.Equal(t, billingRequest{model: "rt-x"}, inspect(t, rt))

	huge := inspect(t, chatRequest(`{"model":"m","max_tokens":1e30,"n":1e9}`))
	require.EqualValues(t, maxEstimatedOutputTokens, huge.maxOutput, "claims are clamped so the estimate cannot overflow")
	require.EqualValues(t, maxEstimatedChoices, huge.choices)
	require.Zero(t, inspect(t, chatRequest(`{"model":"m","max_tokens":-5}`)).maxOutput)

	var form strings.Builder
	mw := multipart.NewWriter(&form)
	require.NoError(t, mw.WriteField("model", "whisper-x"))
	require.NoError(t, mw.Close())
	upload := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", strings.NewReader(form.String()))
	upload.Header.Set("Content-Type", mw.FormDataContentType())
	br = inspect(t, upload)
	require.Equal(t, "whisper-x", br.model, "multipart bodies give the model form field")
	require.EqualValues(t, form.Len(), br.bodyBytes)
}

func TestQuoteReserveMicro(t *testing.T) {
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "") // ×1.2, 7.2 CNY/USD
	rs, err := svc.GetSettings(context.Background())
	require.NoError(t, err)
	quote := func(routes []routePrice, currency string, br billingRequest) int64 {
		t.Helper()
		svc.pricing.pricer = fixedRoutes(routes...)
		svc.pricing.routes = nil
		q, err := svc.quoteReserveMicro(context.Background(), br, currency, rs)
		require.NoError(t, err)
		return q
	}
	usd := []routePrice{channelRoute("30", "60")} // $30 / $60 per 1M
	// 30_000 bytes ≈ 10_000 input tokens: (10_000×$30 + 1_000×$60)/1M = $0.36, ×1.2.
	req := billingRequest{model: "m", bodyBytes: 30_000, maxOutput: 1_000}
	require.EqualValues(t, 432_000, quote(usd, "USD", req))

	req.maxOutput = 0 // no cap in the request: default_max_output_tokens (4096)
	require.EqualValues(t, ApplyMultiplier(300_000+245_760, 1.2), quote(usd, "USD", req))
	rs.DefaultMaxOutputTokens = 1_000
	require.EqualValues(t, 432_000, quote(usd, "USD", req))
	rs.DefaultMaxOutputTokens = 0

	req.maxOutput, req.choices = 1_000, 2 // n=2 doubles the output
	require.EqualValues(t, ApplyMultiplier(300_000+120_000, 1.2), quote(usd, "USD", req))
	req.choices = 0

	cny := []routePrice{channelRoute("216", "432")} // ¥216 / ¥432 per 1M = $30 / $60
	require.EqualValues(t, 432_000, quote(cny, "CNY", req), "channel prices are in the system currency")
	lib := []routePrice{{price: usd[0].price, library: true}}
	require.EqualValues(t, 432_000, quote(lib, "CNY", req), "model library prices are USD")

	dear := []routePrice{channelRoute("1", "1"), usd[0]}
	require.EqualValues(t, 432_000, quote(dear, "USD", req), "the dearest route counts")

	rs.AllowUnpricedModels = true // otherwise unpriced routes are refused (billing_unpriced_test.go)
	unpriced := []routePrice{{}}
	require.EqualValues(t, fallbackRetailMicro(11_000, rs.FallbackPer1KMicroUSD), quote(unpriced, "USD", req))
	rs.AllowUnpricedModels = false

	require.Zero(t, quote(nil, "USD", req), "no route serves the model")
	require.Zero(t, quote(usd, "USD", billingRequest{bodyBytes: 30_000}), "unknown model")
}

func TestBillingMiddleware_ReservesThePriceEstimate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	reservations := NewMemoryReservationStore()
	svc := NewService(DefaultConfig(), store, reservations, nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	svc.pricing.pricer = fixedRoutes(channelRoute("0", "250")) // 1_000 output tokens: $0.25, ×1.2 = $0.30
	const reserve = 300_000
	body := `{"model":"m","max_tokens":1000}`

	var held atomic.Int64
	block := make(chan struct{})
	router := gin.New()
	router.POST("/v1/chat/completions", asUser(41), BillingMiddleware(svc), func(c *gin.Context) {
		sum, _ := reservations.ActiveSum(c.Request.Context(), 41)
		held.Store(sum)
		if c.Query("hold") != "" {
			<-block
		}
		c.Status(http.StatusOK)
	})
	serve := func(path string) int {
		w := httptest.NewRecorder()
		req := chatRequest(body)
		req.URL.RawQuery = path
		router.ServeHTTP(w, req)
		return w.Code
	}

	fund(t, store, 41, reserve-1)
	require.Equal(t, http.StatusPaymentRequired, serve(""), "balance one micro-USD short of the estimate")
	fund(t, store, 41, 1)
	require.Equal(t, http.StatusOK, serve(""), "balance equal to the estimate")
	require.EqualValues(t, reserve, held.Load())

	// The balance left after in-flight reserves must cover the next request.
	fund(t, store, 41, reserve-1) // 2×reserve - 1
	done := make(chan int)
	go func() { done <- serve("hold=1") }()
	require.Eventually(t, func() bool { s, _ := reservations.ActiveSum(context.Background(), 41); return s == reserve }, 5*time.Second, 5*time.Millisecond)
	require.Equal(t, http.StatusPaymentRequired, serve(""))
	close(block)
	require.Equal(t, http.StatusOK, <-done)
	require.Equal(t, http.StatusOK, serve(""), "released after the held request finished")
}

func runInflightCapSuite(t *testing.T, store ReservationStore) {
	ctx := context.Background()
	for _, id := range []string{"a", "b"} {
		ok, _, err := store.ReserveCapped(ctx, 7, id, 10, 1_000, 2, time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
	}
	_, _, err := store.ReserveCapped(ctx, 7, "c", 10, 1_000, 2, time.Minute)
	require.ErrorIs(t, err, ErrTooManyInflight)
	ok, _, err := store.ReserveCapped(ctx, 7, "b", 10, 1_000, 2, time.Minute)
	require.NoError(t, err, "re-reserving the same request does not count against itself")
	require.True(t, ok)
	ok, _, err = store.ReserveCapped(ctx, 8, "c", 10, 1_000, 2, time.Minute)
	require.NoError(t, err, "the cap is per user")
	require.True(t, ok)

	require.NoError(t, store.Release(ctx, 7, "a"))
	ok, _, err = store.ReserveCapped(ctx, 7, "c", 10, 1_000, 2, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	ok, _, err = store.Reserve(ctx, 7, "d", 10, 1_000, time.Minute)
	require.NoError(t, err, "plain Reserve has no cap")
	require.True(t, ok)
}

func TestReservationStores_InflightCap(t *testing.T) {
	t.Run("memory", func(t *testing.T) { runInflightCapSuite(t, NewMemoryReservationStore()) })
	t.Run("redis", func(t *testing.T) { runInflightCapSuite(t, newMiniRedisReservations(t)) })
}

func newMiniRedisReservations(t *testing.T) *RedisReservationStore {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return NewRedisReservationStore(client)
}

// runConcurrentAdmission fires n identical requests at once, each held in the handler until all have been
// answered or admitted, and settles every admitted request at exactly its reserve. It returns the status codes.
func runConcurrentAdmission(t *testing.T, reservations ReservationStore, balance int64, n int, settings func(*RuntimeSettings)) (codes map[int]int, finalBalance int64) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, reservations, nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	svc.pricing.pricer = fixedRoutes(channelRoute("0", "250")) // reserve $0.30 per request
	if settings != nil {
		updateSettings(t, svc, settings)
	}
	fund(t, store, 42, balance)

	var usageID atomic.Int32
	entered := make(chan struct{}, n)
	release := make(chan struct{})
	router := gin.New()
	router.POST("/v1/chat/completions", asUser(42), BillingMiddleware(svc), func(c *gin.Context) {
		entered <- struct{}{}
		<-release
		cost := 0.25 // what the reserve was quoted for
		svc.HandleUsageLogRecorded(c.Request.Context(), &ent.UsageLog{ID: int(usageID.Add(1)), TotalCost: &cost, TotalTokens: 1000})
		c.Status(http.StatusOK)
	})

	results := make(chan int, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, chatRequest(`{"model":"m","max_tokens":1000}`))
			results <- w.Code
		})
	}
	codes = map[int]int{}
	for answered, admitted := 0, 0; answered+admitted < n; {
		select {
		case <-entered:
			admitted++
		case code := <-results:
			codes[code]++
			answered++
		case <-time.After(10 * time.Second):
			t.Fatal("requests neither answered nor admitted")
		}
	}
	close(release)
	wg.Wait()
	close(results)
	for code := range results {
		codes[code]++
	}
	w, err := store.GetWallet(context.Background(), 42)
	require.NoError(t, err)
	return codes, w.BalanceMicro
}

func TestBillingMiddleware_ConcurrentRequestsCannotOverdraw(t *testing.T) {
	stores := map[string]func(*testing.T) ReservationStore{
		"memory": func(*testing.T) ReservationStore { return NewMemoryReservationStore() },
		"redis":  func(t *testing.T) ReservationStore { return newMiniRedisReservations(t) },
	}
	for name, newStore := range stores {
		// $1.00 covers three $0.30 reserves: whatever the interleaving, at most three run at once.
		t.Run(name+"/balance", func(t *testing.T) {
			codes, final := runConcurrentAdmission(t, newStore(t), 1_000_000, 20, nil)
			require.Equal(t, map[int]int{http.StatusOK: 3, http.StatusPaymentRequired: 17}, codes)
			require.EqualValues(t, 100_000, final, "settled at their reserves, the admitted requests leave the wallet >= 0")
		})
		// Plenty of balance: the in-flight cap bounds concurrency instead.
		t.Run(name+"/cap", func(t *testing.T) {
			codes, _ := runConcurrentAdmission(t, newStore(t), 100_000_000, 20, func(rs *RuntimeSettings) { rs.MaxInflightPerUser = 5 })
			require.Equal(t, map[int]int{http.StatusOK: 5, http.StatusTooManyRequests: 15}, codes)
		})
		t.Run(name+"/default_cap", func(t *testing.T) {
			codes, _ := runConcurrentAdmission(t, newStore(t), 100_000_000, 20, nil)
			require.Equal(t, map[int]int{http.StatusOK: defaultMaxInflight, http.StatusTooManyRequests: 20 - defaultMaxInflight}, codes)
		})
	}
}

func TestBillingMiddleware_TooManyInflightResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reservations := NewMemoryReservationStore()
	for i := range defaultMaxInflight {
		_, _, err := reservations.ReserveCapped(context.Background(), 43, string(rune('a'+i)), 1, 1_000_000_000, 0, time.Minute)
		require.NoError(t, err)
	}
	store := newTestStore(t)
	fund(t, store, 43, 10_000_000)
	svc := NewService(DefaultConfig(), store, reservations, nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	router := gin.New()
	router.POST("/v1/chat/completions", asUser(43), BillingMiddleware(svc), func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	router.ServeHTTP(w, chatRequest(`{"model":"m"}`))
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Equal(t, "1", w.Header().Get("Retry-After"))
	require.JSONEq(t, `{"error":{"type":"rate_limit_error","code":"too_many_inflight",
		"message":"Too many concurrent requests for this account. Retry after a running request finishes."}}`, w.Body.String())
}
