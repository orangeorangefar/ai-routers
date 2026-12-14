// 职责: 测试商业化账务引擎、并发防刷穿在途预扣 (内存 + miniredis Lua)、订单幂等核销、返佣、兑换码、套餐混合扣费及网关拦截中间件。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/reservation.go
//   internal/commercial/billing.go
//   internal/commercial/service.go

package commercial

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	_ "github.com/looplj/axonhub/internal/pkg/sqlite"

	"github.com/looplj/axonhub/internal/commercial/payment"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := NewStore(context.Background(), openTestDB(t, t.Name()), string(testDialect()))
	require.NoError(t, err)
	return store
}

func TestMemoryReservationStore_ConcurrencyPreventsOverdraw(t *testing.T) {
	store := NewMemoryReservationStore()
	runReservationConcurrencySuite(t, store)
}

func TestRedisReservationStore_ConcurrencyPreventsOverdraw(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	store := NewRedisReservationStore(client)
	runReservationConcurrencySuite(t, store)
}

func runReservationConcurrencySuite(t *testing.T, resStore ReservationStore) {
	t.Helper()
	ctx := context.Background()
	const (
		userID      = 42
		reserveUnit = int64(10_000) // $0.01
		balance     = int64(30_000) // Exactly 3 concurrent requests fit
		workers     = 50
	)

	var (
		wg       sync.WaitGroup
		allowed  atomic.Int32
		rejected atomic.Int32
		passed   sync.Map
	)

	wg.Add(workers)
	for i := 0; i < workers; i++ {
		reqID := fmt.Sprintf("req-%d", i)
		go func() {
			defer wg.Done()
			ok, _, err := resStore.Reserve(ctx, userID, reqID, reserveUnit, balance, time.Minute)
			require.NoError(t, err)
			if ok {
				allowed.Add(1)
				passed.Store(reqID, true)
			} else {
				rejected.Add(1)
			}
		}()
	}
	wg.Wait()

	require.Equal(t, int32(3), allowed.Load(), "exactly 3 concurrent reservations should fit in $0.03 balance")
	require.Equal(t, int32(workers-3), rejected.Load())

	sum, err := resStore.ActiveSum(ctx, userID)
	require.NoError(t, err)
	require.Equal(t, balance, sum)

	// Release all 3 reservations and verify active sum drops to 0.
	passed.Range(func(key, _ any) bool {
		require.NoError(t, resStore.Release(ctx, userID, key.(string)))
		// Idempotent second release must not fail.
		require.NoError(t, resStore.Release(ctx, userID, key.(string)))
		return true
	})

	sumAfter, err := resStore.ActiveSum(ctx, userID)
	require.NoError(t, err)
	require.Equal(t, int64(0), sumAfter)
}

func TestOrderIdempotencyAndReferralRebate(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	// Create inviter (user 1) and invitee (user 2).
	inviter, err := store.EnsureWallet(ctx, 1, 0, nil)
	require.NoError(t, err)
	inviterID := inviter.UserID
	_, err = store.EnsureWallet(ctx, 2, 1_000_000, &inviterID) // $1 welcome bonus
	require.NoError(t, err)

	// Create pending $20 top-up order for user 2.
	ord, err := store.CreateOrder(ctx, Order{
		OrderNo:          "ORD-TEST-001",
		UserID:           2,
		OrderType:        OrderTypeTopup,
		Provider:         "easypay",
		PayChannel:       "alipay",
		AmountMicro:      20_000_000,
		PayAmountCNYCent: 14400,
		Currency:         "CNY",
		Status:           OrderStatusPending,
	})
	require.NoError(t, err)

	rs := &RuntimeSettings{
		InviteRebateEnabled: true,
		InviteRebateMode:    "percent",
		InviteRebatePercent: 10.0,
	}

	// First webhook settlement succeeds and credits both user 2 ($20) and inviter 1 ($2).
	paidOrd, already, err := store.CompleteOrderPaid(ctx, ord.OrderNo, "TRADE-999", rs)
	require.NoError(t, err)
	require.False(t, already)
	require.Equal(t, OrderStatusPaid, paidOrd.Status)

	// Duplicate webhook callback MUST be idempotent (no double credit, no duplicate rebate).
	paidOrd2, already2, err := store.CompleteOrderPaid(ctx, ord.OrderNo, "TRADE-999", rs)
	require.NoError(t, err)
	require.True(t, already2)
	require.Equal(t, OrderStatusPaid, paidOrd2.Status)

	w2, err := store.GetWallet(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, int64(21_000_000), w2.BalanceMicro) // $1 welcome + $20 top-up
	require.Equal(t, int64(20_000_000), w2.TotalRechargedMicro)

	w1, err := store.GetWallet(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(2_000_000), w1.BalanceMicro) // 10% of $20 = $2 rebate

	invitedCount, totalRebate, records, err := store.GetInviteStats(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1), invitedCount)
	require.Equal(t, int64(2_000_000), totalRebate)
	require.Len(t, records, 1)
}

func TestSubscriptionSpilloverAndProfitReconciliation(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	plan, err := store.CreatePlan(ctx, Plan{
		Slug:              "test-pro",
		NameZh:            "测试专业版",
		NameEn:            "Test Pro",
		PriceMicro:        10_000_000, // $10
		DurationDays:      30,
		DailyQuotaMicro:   500_000,   // $0.50 daily cap
		MonthlyQuotaMicro: 5_000_000, // $5.00 monthly cap
		Enabled:           true,
	})
	require.NoError(t, err)

	// Fund user 10 with $12.00.
	_, err = store.AdjustWallet(ctx, 10, 12_000_000, LedgerTypeTopup, "init", "initial topup", true, false)
	require.NoError(t, err)

	// Subscribe to $10 plan -> remaining wallet balance is $2.00.
	sub, wallet, err := store.SubscribeFromWallet(ctx, 10, plan.ID, nil)
	require.NoError(t, err)
	require.Equal(t, SubStatusActive, sub.Status)
	require.Equal(t, int64(2_000_000), wallet.BalanceMicro)

	// Settle an API usage costing $0.60 upstream and $0.80 retail:
	// $0.50 should come from daily plan quota, and $0.30 should spill over to wallet ($2.00 -> $1.70).
	st, err := store.SettleUsage(ctx, UsageSettlement{
		UsageLogID:        1001,
		RequestID:         501,
		UserID:            10,
		ProjectID:         1,
		ModelID:           "claude-sonnet-4",
		ChannelID:         1,
		PromptTokens:      10000,
		CompletionTokens:  2000,
		UpstreamCostMicro: 600_000,
		RetailChargeMicro: 800_000,
	})
	require.NoError(t, err)
	require.Equal(t, int64(500_000), st.SubDeductedMicro)
	require.Equal(t, int64(300_000), st.WalletDeductedMicro)
	require.Equal(t, int64(200_000), st.ProfitMicro)

	// Idempotent duplicate settlement on same usage_log_id must NOT double-charge.
	_, err = store.SettleUsage(ctx, UsageSettlement{
		UsageLogID:        1001,
		UserID:            10,
		UpstreamCostMicro: 600_000,
		RetailChargeMicro: 800_000,
	})
	require.NoError(t, err)

	wAfter, err := store.GetWallet(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, int64(1_700_000), wAfter.BalanceMicro)

	ov, err := store.GetProfitOverview(ctx, lastDays(t, 7))
	require.NoError(t, err)
	require.Equal(t, int64(600_000), ov.TotalUpstreamMicro)
	// Revenue is the $10 plan sold and the $0.30 the wallet paid; the $0.50 the plan's quota covered is not revenue again.
	require.Equal(t, int64(10_300_000), ov.TotalRetailMicro)
	require.Equal(t, int64(9_700_000), ov.GrossProfitMicro)
	require.Equal(t, 94.17, ov.GrossMarginPercent)
	require.Len(t, ov.TopModels, 1)
	require.Equal(t, "claude-sonnet-4", ov.TopModels[0].ModelID)
}

func TestRedeemCodesAtomicClaim(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	codes, err := store.BatchCreateRedeemCodes(ctx, 2, "PROMO-", 5_000_000, 1, nil, "launch", 1)
	require.NoError(t, err)
	require.Len(t, codes, 2)

	// User 7 claims first code.
	credited, wallet, err := store.ClaimRedeemCode(ctx, 7, codes[0].Code)
	require.NoError(t, err)
	require.Equal(t, int64(5_000_000), credited)
	require.Equal(t, int64(5_000_000), wallet.BalanceMicro)

	// Same user cannot claim again.
	_, _, err = store.ClaimRedeemCode(ctx, 7, codes[0].Code)
	require.ErrorIs(t, err, ErrRedeemAlreadyClaimed)

	// Another user cannot claim an exhausted single-use code.
	_, _, err = store.ClaimRedeemCode(ctx, 8, codes[0].Code)
	require.ErrorIs(t, err, ErrRedeemUnavailable)
}

func TestSettingsSecretMaskingPreservesSecrets(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")

	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	rs.Payment.StripeEnabled = true
	rs.Payment.StripeSecretKey = "sk_live_super_secret"
	rs.Payment.StripeWebhookSecret = "whsec_super_secret"
	rs.Payment.EasyPayKey = "easypay_secret_123"

	masked, err := svc.UpdateSettings(ctx, *rs)
	require.NoError(t, err)
	require.Equal(t, secretMaskPlaceholder, masked.Payment.StripeSecretKey)
	require.Equal(t, secretMaskPlaceholder, masked.Payment.EasyPayKey)

	// Update brand name sending back the masked placeholders -> secrets must be preserved.
	masked.BrandName = "MyCustomGateway"
	_, err = svc.UpdateSettings(ctx, *masked)
	require.NoError(t, err)

	unmasked, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, "MyCustomGateway", unmasked.BrandName)
	require.Equal(t, "sk_live_super_secret", unmasked.Payment.StripeSecretKey)
	require.Equal(t, "easypay_secret_123", unmasked.Payment.EasyPayKey)
}

func TestBillingMiddleware_RejectsUnfundedAndAllowsFunded(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	store := newTestStore(t)
	resStore := NewMemoryReservationStore()
	svc := NewService(DefaultConfig(), store, resStore, nil, nil, nil, nil, "")

	router := gin.New()
	router.Use(func(c *gin.Context) {
		key := &ent.APIKey{ID: 1, UserID: 99, ProjectID: 1, Type: apikey.TypeUser}
		c.Request = c.Request.WithContext(contexts.WithAPIKey(c.Request.Context(), key))
		c.Next()
	})
	router.Use(BillingMiddleware(svc))
	router.GET("/v1/models", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	router.POST("/v1/chat/completions", func(c *gin.Context) {
		// Reservation must be active inside handler.
		sum, err := resStore.ActiveSum(c.Request.Context(), 99)
		require.NoError(t, err)
		require.Equal(t, int64(10_000), sum)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 1. GET /v1/models is allowed even with $0 balance.
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	require.Equal(t, http.StatusOK, w.Code)

	// 2. POST /v1/chat/completions is rejected with 402 Payment Required when balance is $0.
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	require.Equal(t, http.StatusPaymentRequired, w.Code)
	require.Contains(t, w.Body.String(), "insufficient_balance")

	// 3. Fund user 99 with $1.00 -> request passes and reservation is released after handler returns.
	_, err := store.AdjustWallet(ctx, 99, 1_000_000, LedgerTypeTopup, "topup-1", "test", true, false)
	require.NoError(t, err)

	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	require.Equal(t, http.StatusOK, w.Code)

	// Reservation must be cleanly released via defer.
	sumAfter, err := resStore.ActiveSum(ctx, 99)
	require.NoError(t, err)
	require.Equal(t, int64(0), sumAfter)
}

func TestAdversarial_PaymentWebhookAmountAndSandboxBlock(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	cfg := DefaultConfig()
	cfg.EnableSandboxPayment = true
	svc := NewService(cfg, store, NewMemoryReservationStore(), nil, nil, nil, nil, "")

	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	rs.Payment.SandboxEnabled = true
	rs.Payment.EasyPayEnabled = true
	rs.Payment.EasyPayBaseURL = "https://pay.example.com"
	rs.Payment.EasyPayPID = "10088"
	rs.Payment.EasyPayKey = "secret_ep_key"
	_, err = svc.UpdateSettings(ctx, *rs)
	require.NoError(t, err)

	// 1. Public webhook for "sandbox" MUST be rejected with ErrForbidden even when SandboxEnabled=true.
	sbxBody := []byte(`{"order_no":"ORD-SBX-001","paid":true}`)
	sbxReq := httptest.NewRequest(http.MethodPost, "/commercial/payments/webhook/sandbox", bytes.NewReader(sbxBody))
	_, err = svc.HandlePaymentWebhook(ctx, "sandbox", sbxReq, sbxBody)
	require.ErrorIs(t, err, ErrForbidden)

	// 2. Create a pending $20.00 (14400 CNY cents) EasyPay order.
	_, err = store.EnsureWallet(ctx, 77, 0, nil)
	require.NoError(t, err)
	ord, err := store.CreateOrder(ctx, Order{
		OrderNo:          "ORD-EP-SEC-1",
		UserID:           77,
		OrderType:        OrderTypeTopup,
		Provider:         "easypay",
		PayChannel:       "alipay",
		AmountMicro:      20_000_000,
		PayAmountCNYCent: 14400,
		Currency:         "CNY",
		Status:           OrderStatusPending,
	})
	require.NoError(t, err)

	// Attacker crafts a validly-signed EasyPay notification with underpaid money=0.01 -> MUST BE REJECTED.
	buildEasyPayReq := func(money string) *http.Request {
		params := map[string]string{
			"pid":          "10088",
			"trade_no":     "EP-TR-01",
			"out_trade_no": ord.OrderNo,
			"money":        money,
			"trade_status": "TRADE_SUCCESS",
		}
		q := url.Values{}
		for k, v := range params {
			q.Set(k, v)
		}
		q.Set("sign", payment.SignEasyPay(params, "secret_ep_key"))
		q.Set("sign_type", "MD5")
		return httptest.NewRequest(http.MethodGet, "/commercial/payments/webhook/easypay?"+q.Encode(), nil)
	}

	_, err = svc.HandlePaymentWebhook(ctx, "easypay", buildEasyPayReq("0.01"), nil)
	require.ErrorContains(t, err, "amount mismatch")

	// Wallet must still be $0 and order still pending.
	w, err := store.GetWallet(ctx, 77)
	require.NoError(t, err)
	require.Equal(t, int64(0), w.BalanceMicro)
	storedOrd, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, storedOrd.Status)

	// Exact amount (144.00) succeeds and credits $20.00.
	res, err := svc.HandlePaymentWebhook(ctx, "easypay", buildEasyPayReq("144.00"), nil)
	require.NoError(t, err)
	require.True(t, res.Paid)
	w, err = store.GetWallet(ctx, 77)
	require.NoError(t, err)
	require.Equal(t, int64(20_000_000), w.BalanceMicro)
}

func TestAdversarial_BillingBypassRoutes_PlaygroundRealtimeCodexAndHighCost(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	store := newTestStore(t)
	resStore := NewMemoryReservationStore()
	svc := NewService(DefaultConfig(), store, resStore, nil, nil, nil, nil, "")

	// Playground router (JWT user auth + channel override guard + billing).
	pgRouter := gin.New()
	pgRouter.POST("/admin/playground/chat",
		func(c *gin.Context) {
			isOwner := c.GetHeader("X-Test-Owner") == "1"
			uid := 201
			if isOwner {
				uid = 1
			}
			c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{
				ID:      uid,
				IsOwner: isOwner,
			}))
			c.Next()
		},
		PlaygroundChannelGuardMiddleware(),
		BillingMiddleware(svc),
		func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) },
	)

	// 1. Unfunded normal JWT user on Playground -> 402.
	w := httptest.NewRecorder()
	pgRouter.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/playground/chat", bytes.NewReader([]byte(`{"model":"gpt-4o"}`))))
	require.Equal(t, http.StatusPaymentRequired, w.Code)

	// 2. Normal user attempting channel_id override on Playground -> 403 Forbidden.
	_, err := store.AdjustWallet(ctx, 201, 5_000_000, LedgerTypeTopup, "fund-201", "test", true, false)
	require.NoError(t, err)
	w = httptest.NewRecorder()
	pgRouter.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/playground/chat?channel_id=gid://axonhub/Channel/1", nil))
	require.Equal(t, http.StatusForbidden, w.Code)

	// 3. Normal user without channel_id override & funded wallet -> 200 OK.
	w = httptest.NewRecorder()
	pgRouter.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/playground/chat", nil))
	require.Equal(t, http.StatusOK, w.Code)

	// 4. Owner with channel_id override -> 200 OK.
	w = httptest.NewRecorder()
	ownerReq := httptest.NewRequest(http.MethodPost, "/admin/playground/chat?channel_id=gid://axonhub/Channel/1", nil)
	ownerReq.Header.Set("X-Test-Owner", "1")
	pgRouter.ServeHTTP(w, ownerReq)
	require.Equal(t, http.StatusOK, w.Code)

	// API Key router covering Realtime, Codex, and Video high-cost reserve.
	apiRouter := gin.New()
	apiRouter.Use(func(c *gin.Context) {
		key := &ent.APIKey{ID: 55, UserID: 202, ProjectID: 1, Type: apikey.TypeUser}
		c.Request = c.Request.WithContext(contexts.WithAPIKey(c.Request.Context(), key))
		c.Next()
	})
	apiRouter.Use(BillingMiddleware(svc))
	apiRouter.GET("/v1/realtime", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	apiRouter.POST("/codex/responses", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	apiRouter.GET("/codex/v1/user-auth-credential/whoami", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	apiRouter.POST("/v1/videos", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })

	// Unfunded user 202 on Realtime & Codex responses -> 402, while Codex whoami -> 200.
	w = httptest.NewRecorder()
	apiRouter.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/realtime?model=gpt-4o-realtime", nil))
	require.Equal(t, http.StatusPaymentRequired, w.Code)

	w = httptest.NewRecorder()
	apiRouter.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/codex/responses", nil))
	require.Equal(t, http.StatusPaymentRequired, w.Code)

	w = httptest.NewRecorder()
	apiRouter.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/codex/v1/user-auth-credential/whoami", nil))
	require.Equal(t, http.StatusOK, w.Code)

	// /v1/videos is billed per call: it reserves the per-call price ($0.10 = 100_000 microUSD).
	// With $0.05 (50_000 microUSD) balance -> rejected 402; after topping up to $0.15 -> allowed 200.
	_, err = store.CreateCallPrice(ctx, CallPrice{Model: "sora", PriceMicro: 100_000, Enabled: true})
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, 202, 50_000, LedgerTypeTopup, "fund-202-a", "test", true, false)
	require.NoError(t, err)
	w = httptest.NewRecorder()
	apiRouter.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/videos", bytes.NewReader([]byte(`{"model":"sora"}`))))
	require.Equal(t, http.StatusPaymentRequired, w.Code)

	_, err = store.AdjustWallet(ctx, 202, 100_000, LedgerTypeTopup, "fund-202-b", "test", true, false)
	require.NoError(t, err)
	w = httptest.NewRecorder()
	apiRouter.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/videos", bytes.NewReader([]byte(`{"model":"sora"}`))))
	require.Equal(t, http.StatusOK, w.Code)
}

func TestAdversarial_SubscribePlanVsInflightDoubleSpend(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	resStore := NewMemoryReservationStore()
	svc := NewService(DefaultConfig(), store, resStore, nil, nil, nil, nil, "")

	plan, err := store.CreatePlan(ctx, Plan{
		Slug:              "exact-10-plan",
		NameZh:            "十元套餐",
		NameEn:            "$10 Plan",
		PriceMicro:        10_000_000, // $10.00
		DurationDays:      30,
		DailyQuotaMicro:   5_000_000,
		MonthlyQuotaMicro: 20_000_000,
		Enabled:           true,
	})
	require.NoError(t, err)

	_, err = store.AdjustWallet(ctx, 301, 10_000_000, LedgerTypeTopup, "init-301", "test", true, false)
	require.NoError(t, err)

	// Simulate an active in-flight API call reserving $0.01 (10_000 microUSD).
	ok, _, err := resStore.Reserve(ctx, 301, "inflight-req-1", 10_000, 10_000_000, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)

	// Trying to buy the $10.00 plan while $0.01 is reserved MUST FAIL with ErrInsufficientBalance.
	_, _, err = svc.SubscribePlanFromWallet(ctx, 301, plan.ID)
	require.ErrorIs(t, err, ErrInsufficientBalance)

	// Wallet must remain untouched at $10.00.
	w, err := store.GetWallet(ctx, 301)
	require.NoError(t, err)
	require.Equal(t, int64(10_000_000), w.BalanceMicro)

	// Release in-flight reservation -> subscription purchase now succeeds!
	require.NoError(t, resStore.Release(ctx, 301, "inflight-req-1"))
	sub, wAfter, err := svc.SubscribePlanFromWallet(ctx, 301, plan.ID)
	require.NoError(t, err)
	require.Equal(t, SubStatusActive, sub.Status)
	require.Equal(t, int64(0), wAfter.BalanceMicro)
}

func TestAdversarial_PlanAllowedModelsWhitelist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	store := newTestStore(t)
	resStore := NewMemoryReservationStore()
	svc := NewService(DefaultConfig(), store, resStore, nil, nil, nil, nil, "")

	plan, err := store.CreatePlan(ctx, Plan{
		Slug:              "deepseek-only",
		NameZh:            "DeepSeek 专享包",
		NameEn:            "DeepSeek Only",
		PriceMicro:        5_000_000,
		DurationDays:      30,
		DailyQuotaMicro:   5_000_000,
		MonthlyQuotaMicro: 20_000_000,
		AllowedModels:     []string{"deepseek-*", "gpt-4o-mini"},
		Enabled:           true,
	})
	require.NoError(t, err)

	// Fund user 401 with exact $5.00 and subscribe -> wallet becomes $0, only restricted plan quota remains.
	_, err = store.AdjustWallet(ctx, 401, 5_000_000, LedgerTypeTopup, "init-401", "test", true, false)
	require.NoError(t, err)
	_, _, err = svc.SubscribePlanFromWallet(ctx, 401, plan.ID)
	require.NoError(t, err)

	var seenBody string
	router := gin.New()
	router.Use(func(c *gin.Context) {
		key := &ent.APIKey{ID: 401, UserID: 401, ProjectID: 1, Type: apikey.TypeUser}
		c.Request = c.Request.WithContext(contexts.WithAPIKey(c.Request.Context(), key))
		c.Next()
	})
	router.Use(BillingMiddleware(svc))
	router.POST("/v1/chat/completions", func(c *gin.Context) {
		b, _ := io.ReadAll(c.Request.Body)
		seenBody = string(b)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 1. Disallowed model ("claude-opus-4") MUST be rejected with 402 since wallet is $0 and plan forbids it.
	w := httptest.NewRecorder()
	disallowedReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(`{"model":"claude-opus-4","messages":[{"role":"user","content":"hi"}]}`)))
	disallowedReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, disallowedReq)
	require.Equal(t, http.StatusPaymentRequired, w.Code)

	// 2. Allowed model ("deepseek-chat") passes AND downstream handler receives the intact request body!
	allowedPayload := `{"model":"deepseek-chat","messages":[{"role":"user","content":"hello world"}]}`
	w = httptest.NewRecorder()
	allowedReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(allowedPayload)))
	allowedReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, allowedReq)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, allowedPayload, seenBody)

	// 3. Settlement check: fund $1.00 wallet; disallowed model charges wallet (not plan), allowed model charges plan!
	_, err = store.AdjustWallet(ctx, 401, 1_000_000, LedgerTypeTopup, "topup-401", "test", true, false)
	require.NoError(t, err)

	st1, err := store.SettleUsage(ctx, UsageSettlement{
		UsageLogID:        40101,
		UserID:            401,
		ModelID:           "claude-opus-4",
		RequestModel:      "claude-opus-4",
		UpstreamCostMicro: 200_000,
		RetailChargeMicro: 300_000,
	})
	require.NoError(t, err)
	require.Equal(t, int64(0), st1.SubDeductedMicro)
	require.Equal(t, int64(300_000), st1.WalletDeductedMicro)

	st2, err := store.SettleUsage(ctx, UsageSettlement{
		UsageLogID:        40102,
		UserID:            401,
		ModelID:           "deepseek-reasoner",
		RequestModel:      "deepseek-reasoner",
		UpstreamCostMicro: 100_000,
		RetailChargeMicro: 150_000,
	})
	require.NoError(t, err)
	require.Equal(t, int64(150_000), st2.SubDeductedMicro)
	require.Equal(t, int64(0), st2.WalletDeductedMicro)
}

func TestAdversarial_ConcurrentSettleUsageSubscriptionNoLostUpdate(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	plan, err := store.CreatePlan(ctx, Plan{
		Slug:              "concurrent-plan",
		NameZh:            "并发测试包",
		NameEn:            "Concurrent Plan",
		PriceMicro:        1_000_000,
		DurationDays:      30,
		DailyQuotaMicro:   10_000_000,
		MonthlyQuotaMicro: 100_000_000,
		Enabled:           true,
	})
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, 501, 2_000_000, LedgerTypeTopup, "init-501", "test", true, false)
	require.NoError(t, err)
	_, _, err = store.SubscribeFromWallet(ctx, 501, plan.ID, nil)
	require.NoError(t, err)

	const workers = 20
	const eachCharge = int64(100_000)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		logID := 50100 + i
		go func() {
			defer wg.Done()
			_, setErr := store.SettleUsage(ctx, UsageSettlement{
				UsageLogID:        logID,
				UserID:            501,
				ModelID:           "gpt-4o",
				UpstreamCostMicro: 80_000,
				RetailChargeMicro: eachCharge,
			})
			require.NoError(t, setErr)
		}()
	}
	wg.Wait()

	sub, err := store.GetActiveSubscription(ctx, 501, nil)
	require.NoError(t, err)
	require.NotNil(t, sub)
	require.Equal(t, int64(workers)*eachCharge, sub.DailyUsedMicro, "daily_used_micro must equal exact sum with zero lost updates")
	require.Equal(t, int64(workers)*eachCharge, sub.PeriodUsedMicro, "period_used_micro must equal exact sum with zero lost updates")

	// Also verify SQL GROUP BY daily aggregation populated today's series bucket!
	ov, err := store.GetProfitOverview(ctx, lastDays(t, 7))
	require.NoError(t, err)
	today := quotaDay(nil, time.Now())
	var foundToday *DailyProfitPoint
	for i := range ov.DailySeries {
		if ov.DailySeries[i].Date == today {
			foundToday = &ov.DailySeries[i]
			break
		}
	}
	require.NotNil(t, foundToday)
	require.Equal(t, int64(workers), foundToday.Requests)
	require.Equal(t, int64(workers)*eachCharge, foundToday.UsageRetailMicro)
	require.Equal(t, int64(workers)*eachCharge, foundToday.PlanQuotaUsedMicro)
	// The plan paid for all of it: today's revenue is the $1 plan sold.
	require.Equal(t, int64(1_000_000)-int64(workers)*80_000, foundToday.ProfitMicro)
}

func TestAdversarial_RegisterIPRateLimiter(t *testing.T) {
	ctx := context.Background()

	runCase := func(t *testing.T, rl RateLimiter) {
		for i := 0; i < 5; i++ {
			allowed, _, err := rl.Allow(ctx, "register:203.0.113.10", 5, time.Hour)
			require.NoError(t, err)
			require.True(t, allowed, "attempt %d should be allowed", i+1)
		}
		allowed, retryAfter, err := rl.Allow(ctx, "register:203.0.113.10", 5, time.Hour)
		require.NoError(t, err)
		require.False(t, allowed, "6th attempt from same IP must be rejected")
		require.GreaterOrEqual(t, retryAfter, time.Second)

		// Different IP is unaffected.
		otherAllowed, _, err := rl.Allow(ctx, "register:203.0.113.11", 5, time.Hour)
		require.NoError(t, err)
		require.True(t, otherAllowed)
	}

	t.Run("memory", func(t *testing.T) {
		runCase(t, NewMemoryRateLimiter())
	})
	t.Run("redis", func(t *testing.T) {
		mr := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		runCase(t, NewRedisRateLimiter(client))
	})
}

func TestAdversarial_SQLiteMaxOpenConns1_PlanOrderNoDeadlock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Reproduce production SQLite single-writer pool (MaxOpenConns=1).
	store := newTestStore(t)
	store.db.SetMaxOpenConns(1)

	plan, err := store.CreatePlan(ctx, Plan{
		Slug:              "sqlite-plan-order",
		NameZh:            "直购套餐",
		NameEn:            "Direct Plan",
		PriceMicro:        9_900_000,
		DurationDays:      30,
		DailyQuotaMicro:   1_000_000,
		MonthlyQuotaMicro: 20_000_000,
		Enabled:           true,
	})
	require.NoError(t, err)

	ord, err := store.CreateOrder(ctx, Order{
		OrderNo:          "ORD-SQLITE-PLAN-001",
		UserID:           601,
		OrderType:        OrderTypePlan,
		PlanID:           &plan.ID,
		Provider:         "sandbox",
		PayChannel:       "sandbox",
		AmountMicro:      plan.PriceMicro,
		PayAmountCNYCent: 7128,
		Currency:         "CNY",
		Status:           OrderStatusPending,
		ExpiresAt:        time.Now().UTC().Add(30 * time.Minute),
	})
	require.NoError(t, err)

	paid, alreadyPaid, err := store.CompleteOrderPaid(ctx, ord.OrderNo, "TX-PLAN-1", nil)
	require.NoError(t, err, "CompleteOrderPaid for OrderTypePlan must not deadlock on SQLite MaxOpenConns=1")
	require.False(t, alreadyPaid)
	require.Equal(t, OrderStatusPaid, paid.Status)

	sub, err := store.GetActiveSubscription(ctx, 601, nil)
	require.NoError(t, err)
	require.NotNil(t, sub)
	require.Equal(t, plan.ID, sub.PlanID)
}

func TestAdversarial_ChannelAdminAndInvitationGuards(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	cfg := DefaultConfig()
	svc := NewService(cfg, store, NewMemoryReservationStore(), nil, nil, nil, nil, "")

	router := gin.New()
	router.POST("/admin/copilot/oauth/start", func(c *gin.Context) {
		roleHeader := c.GetHeader("X-Test-Role")
		u := &ent.User{ID: 701, IsOwner: roleHeader == "owner"}
		if roleHeader == "channel_admin" {
			u.Scopes = []string{"write_channels"}
		}
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), u))
		c.Next()
	}, ChannelAdminGuardMiddleware(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	router.POST("/admin/invitations", func(c *gin.Context) {
		roleHeader := c.GetHeader("X-Test-Role")
		u := &ent.User{ID: 702, IsOwner: roleHeader == "owner"}
		if roleHeader == "user_admin" {
			u.Scopes = []string{"write_users"}
		}
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), u))
		c.Next()
	}, InvitationCreateGuardMiddleware(svc), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// Self-registered tenant MUST be blocked with 403 on OAuth helper routes (SSRF prevention).
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/copilot/oauth/start", nil)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusForbidden, w.Code)

	// Channel admin & owner pass.
	for _, role := range []string{"owner", "channel_admin"} {
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/admin/copilot/oauth/start", nil)
		req.Header.Set("X-Test-Role", role)
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "role=%s should be allowed", role)
	}

	// Self-registered tenant MUST be blocked with 403 on invitation creation.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/invitations", nil)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusForbidden, w.Code)

	for _, role := range []string{"owner", "user_admin"} {
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/admin/invitations", nil)
		req.Header.Set("X-Test-Role", role)
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "role=%s should be allowed", role)
	}
}

func TestAdversarial_WhitelistPaddingFailClosedAndChunkedReserve(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	store := newTestStore(t)
	cfg := DefaultConfig()
	cfg.MinReserveMicroUSD = 10_000
	svc := NewService(cfg, store, NewMemoryReservationStore(), nil, nil, nil, nil, "")

	// 1. Chunked transfer (ContentLength = -1) on POST must scale reserve 5x.
	chunkedReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	chunkedReq.ContentLength = -1
	require.Equal(t, int64(50_000), computeReserveMicro(10_000, chunkedReq))

	// 2. Plan with AllowedModels must fail CLOSED when "model" is hidden past 128KB padding.
	plan, err := store.CreatePlan(ctx, Plan{
		Slug:              "mini-only-pad",
		NameZh:            "Mini 专属",
		NameEn:            "Mini Only",
		PriceMicro:        1_000_000,
		DurationDays:      30,
		DailyQuotaMicro:   5_000_000,
		MonthlyQuotaMicro: 20_000_000,
		AllowedModels:     []string{"gpt-4o-mini"},
		Enabled:           true,
	})
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, 703, 1_000_000, LedgerTypeTopup, "top-703", "test", true, false)
	require.NoError(t, err)
	_, _, err = store.SubscribeFromWallet(ctx, 703, plan.ID, nil) // wallet now $0
	require.NoError(t, err)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		key := &ent.APIKey{ID: 703, UserID: 703, ProjectID: 1, Type: apikey.TypeUser}
		c.Request = c.Request.WithContext(contexts.WithAPIKey(c.Request.Context(), key))
		c.Next()
	})
	router.Use(BillingMiddleware(svc))
	router.POST("/v1/chat/completions", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	padded := make([]byte, 0, 140*1024)
	padded = append(padded, '{')
	padded = append(padded, bytes.Repeat([]byte(" "), 135*1024)...)
	padded = append(padded, []byte(`"model":"claude-opus-4-6","messages":[]}`)...)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(padded))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusPaymentRequired, w.Code, "unparseable padded model on whitelisted plan must fail closed with 402")
}

func TestAdversarial_WebSocketMultiTurnExhaustionCancelsContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	store := newTestStore(t)
	cfg := DefaultConfig()
	cfg.MinReserveMicroUSD = 10_000 // 5x for /realtime => $0.05
	svc := NewService(cfg, store, NewMemoryReservationStore(), nil, nil, nil, nil, "")

	// Give user $0.06 so initial Realtime WS admission passes.
	_, err := store.AdjustWallet(ctx, 704, 60_000, LedgerTypeTopup, "top-704", "test", true, false)
	require.NoError(t, err)

	var wsCancelled bool
	router := gin.New()
	router.Use(func(c *gin.Context) {
		key := &ent.APIKey{ID: 704, UserID: 704, ProjectID: 1, Type: apikey.TypeUser}
		c.Request = c.Request.WithContext(contexts.WithAPIKey(c.Request.Context(), key))
		c.Next()
	})
	router.Use(BillingMiddleware(svc))
	router.GET("/v1/realtime", func(c *gin.Context) {
		// Simulate first turn costing $0.10 (> $0.06 balance).
		cost := 0.10
		svc.HandleUsageLogRecorded(c.Request.Context(), &ent.UsageLog{
			ID:        70401,
			ProjectID: 1,
			ModelID:   "gpt-4o-realtime-preview",
			TotalCost: &cost,
		})
		wsCancelled = c.Request.Context().Err() != nil
		c.JSON(http.StatusOK, gin.H{"cancelled": wsCancelled})
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/realtime?model=gpt-4o-realtime-preview", nil)
	req.Header.Set("Upgrade", "websocket")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.True(t, wsCancelled, "WS session context must be cancelled once settled balance drops <= 0")
}

func TestAdversarial_DeletePlanProtectedAndUpdatePlanValidated(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	handlers := NewHandlers(svc)

	plan, err := store.CreatePlan(ctx, Plan{
		Slug:              "active-sub-plan",
		NameZh:            "活跃套餐",
		NameEn:            "Active Plan",
		PriceMicro:        5_000_000,
		DurationDays:      30,
		DailyQuotaMicro:   1_000_000,
		MonthlyQuotaMicro: 15_000_000,
		Enabled:           true,
	})
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, 705, 5_000_000, LedgerTypeTopup, "top-705", "test", true, false)
	require.NoError(t, err)
	_, _, err = store.SubscribeFromWallet(ctx, 705, plan.ID, nil)
	require.NoError(t, err)

	// Deleting plan with active subscriber MUST return ErrPlanInUse and HTTP 409.
	require.ErrorIs(t, store.DeletePlan(ctx, plan.ID), ErrPlanInUse)

	router := gin.New()
	admin := router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 1, IsOwner: true}))
		c.Next()
	})
	handlers.RegisterAdminRoutes(admin)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/admin/commercial/manage/plans/%d", plan.ID), nil)
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusConflict, w.Code)

	// AdminUpdatePlan must reject negative price / negative quota / empty slug.
	w = httptest.NewRecorder()
	badBody := `{"slug":"active-sub-plan","price_micro":-100,"duration_days":30,"daily_quota_micro":-5}`
	req = httptest.NewRequest(http.MethodPut, fmt.Sprintf("/admin/commercial/manage/plans/%d", plan.ID), bytes.NewBufferString(badBody))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAdversarial_RequestOriginIgnoresSpoofedForwardedHostAndSafeSettingsURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")

	// 1. Spoofed X-Forwarded-Host must NOT poison requestOrigin.
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodGet, "http://legit.airouters.dev/commercial/public/brand", nil)
	req.Host = "legit.airouters.dev"
	req.Header.Set("X-Forwarded-Host", "evil.attacker.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	c.Request = req
	require.Equal(t, "http://legit.airouters.dev", requestOrigin(c))

	// The public brand's API base never comes from the request's Host, which a path-keyed CDN would cache.
	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group(""))
	brandReq := httptest.NewRequest(http.MethodGet, "/commercial/public/brand", nil)
	brandReq.Host = "evil.attacker.com"
	bw := httptest.NewRecorder()
	router.ServeHTTP(bw, brandReq)
	require.Equal(t, http.StatusOK, bw.Code, bw.Body.String())
	require.NotContains(t, bw.Body.String(), "evil.attacker.com")

	// 2. UpdateSettings must reject javascript: brand_logo_url and clamp negative micro values.
	badSettings := *svc.defaultRuntimeSettings()
	badSettings.BrandLogoURL = "javascript:alert(1)"
	_, err := svc.UpdateSettings(ctx, badSettings)
	require.ErrorIs(t, err, ErrInvalidInput)

	negSettings := *svc.defaultRuntimeSettings()
	negSettings.WelcomeCreditMicroUSD = -500
	negSettings.MinReserveMicroUSD = -100
	negSettings.BrandLogoURL = "https://cdn.airouters.dev/logo.svg"
	saved, err := svc.UpdateSettings(ctx, negSettings)
	require.NoError(t, err)
	require.Equal(t, int64(0), saved.WelcomeCreditMicroUSD)
	require.Equal(t, int64(0), saved.MinReserveMicroUSD)
}
