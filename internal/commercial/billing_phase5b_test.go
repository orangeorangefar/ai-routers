// 职责: 验证 Phase 5B 资金与计费加固：URL 模型参数限制、严格 JSON 重复键/大小写冲突与字符串 NaN 拒绝、图片按次 n 上限与伪造 multipart 拦截、预扣续期释放、负数钱包部分入账与亚微美元拒绝、对账失败 UTF-8 截断与原子递增、金额溢出饱和及待扣估算扣减校验。
// 关联文件:
//   internal/commercial/billing_reserve.go
//   internal/commercial/billing.go
//   internal/commercial/store_wallet.go
//   internal/commercial/reconcile.go
//   internal/commercial/money.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package commercial

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestInspectBillingRequest_Phase5BHardening(t *testing.T) {
	run := func(method, path, ct, body string) (billingRequest, error) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		c.Request = req
		br, _, err := inspectBillingRequest(c)
		return br, err
	}

	// ?model= is ignored on POST and only read on GET Realtime routes.
	br, err := run(http.MethodPost, "/v1/chat/completions?model=cheap", "application/json", `{"model":"expensive"}`)
	require.NoError(t, err)
	require.Equal(t, "expensive", br.model)

	br, err = run(http.MethodPost, "/v1/realtime?model=cheap", "application/json", `{"model":"expensive"}`)
	require.NoError(t, err)
	require.Equal(t, "expensive", br.model)

	br, err = run(http.MethodGet, "/v1/realtime?model=rt-ok", "", "")
	require.NoError(t, err)
	require.Equal(t, "rt-ok", br.model)

	// Duplicate and case-colliding billing keys are rejected (top-level and generationConfig).
	for _, body := range []string{
		`{"model":"cheap","model":"expensive"}`,
		`{"model":"cheap","Model":"expensive"}`,
		`{"model":"m","n":1,"N":10}`,
		`{"model":"m","generationConfig":{"candidateCount":1,"candidatecount":5}}`,
	} {
		_, err = run(http.MethodPost, "/v1/chat/completions", "application/json", body)
		require.Error(t, err, "body=%s", body)
	}

	// String "NaN"/"Inf" in candidateCount is ignored so n=10 still counts.
	br, err = run(http.MethodPost, "/v1/chat/completions", "application/json", `{"model":"m","n":10,"generationConfig":{"candidateCount":"NaN"}}`)
	require.NoError(t, err)
	require.EqualValues(t, 10, br.choices)

	// Image per-call path rejects n > maxEstimatedChoices.
	_, err = run(http.MethodPost, "/v1/images/generations", "application/json", `{"model":"gpt-image-1","n":129}`)
	require.Error(t, err)

	// Fake multipart without boundary carrying "application/json" parameter is rejected.
	_, err = run(http.MethodPost, "/v1/chat/completions", `multipart/form-data; x="application/json"`, `{"model":"expensive"}`)
	require.Error(t, err)

	// Malformed Content-Type is rejected.
	_, err = run(http.MethodPost, "/v1/chat/completions", "application/json; ;", `{"model":"m"}`)
	require.Error(t, err)
}

func TestReleaseReservationStopsRenewEvenWhenAlreadyReleased(t *testing.T) {
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	var stopped atomic.Int32
	state := &inflightBillingState{
		userID:    7,
		requestID: "req-renew-1",
		stopRenew: func() { stopped.Add(1) },
	}
	state.released.Store(true)
	svc.releaseReservation(state)
	require.EqualValues(t, 1, stopped.Load())
}

func TestAdjustWalletNegativePartialCreditAndSubMicro(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	_, err := store.EnsureWallet(ctx, 42, 0, nil)
	require.NoError(t, err)

	// Push wallet negative via settlement debt.
	_, err = store.db.ExecContext(ctx, store.rebind(`UPDATE commercial_wallets SET balance_micro = -500 WHERE user_id = ?`), 42)
	require.NoError(t, err)

	// Partial positive credit must succeed even though balance stays negative.
	w, err := store.AdjustWallet(ctx, 42, 200, LedgerTypeAdminAdjust, "admin:1", "partial credit", false, true)
	require.NoError(t, err)
	require.EqualValues(t, -300, w.BalanceMicro)

	// Debit against negative wallet still fails.
	_, err = store.AdjustWallet(ctx, 42, -100, LedgerTypeAdminAdjust, "admin:1", "debit", false, false)
	require.ErrorIs(t, err, ErrInsufficientBalance)

	// Zero-micro adjustment is rejected.
	_, err = store.AdjustWallet(ctx, 42, 0, LedgerTypeAdminAdjust, "admin:1", "zero", false, false)
	require.ErrorIs(t, err, ErrInvalidInput)

	// Sub-micro delta_usd in HTTP handler is rejected with 400 (not recorded as 0).
	require.EqualValues(t, 0, USDToMicro(0.0000001))
	gin.SetMode(gin.TestMode)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	h := NewHandlers(svc)
	wRec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(wRec)
	c.Params = gin.Params{{Key: "id", Value: "42"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/admin/commercial/manage/wallets/42/adjust", strings.NewReader(`{"delta_usd":0.0000001}`))
	c.Request.Header.Set("Content-Type", "application/json")
	h.AdminAdjustWallet(c)
	require.Equal(t, http.StatusBadRequest, wRec.Code)
}

func TestReconcileFailureUTF8AndAtomicIncrement(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	now := time.Now().UTC()

	longMsg := strings.Repeat("错", 1500)
	c1, s1, err := store.recordReconcileFailure(ctx, 9001, longMsg, now)
	require.NoError(t, err)
	require.Equal(t, 1, c1)
	require.False(t, s1)

	var stored string
	require.NoError(t, store.db.QueryRowContext(ctx, store.rebind(`SELECT last_error FROM commercial_reconcile_failures WHERE usage_log_id = ?`), 9001).Scan(&stored))
	require.True(t, utf8.ValidString(stored))
	require.Equal(t, 1000, utf8.RuneCountInString(stored))

	c2, s2, err := store.recordReconcileFailure(ctx, 9001, "err2", now)
	require.NoError(t, err)
	require.Equal(t, 2, c2)
	require.False(t, s2)

	c3, s3, err := store.recordReconcileFailure(ctx, 9001, "err3", now)
	require.NoError(t, err)
	require.Equal(t, 3, c3)
	require.True(t, s3)
}

func TestMoneyAndFallbackOverflowSaturates(t *testing.T) {
	require.Equal(t, int64(math.MaxInt64/2), fallbackRetailMicro(math.MaxInt64/2, 1000))
	require.Equal(t, int64(math.MaxInt64), fallbackRetailMicro(math.MaxInt64/2, 3000))
	require.Equal(t, int64(math.MaxInt64), USDToMicro(1e18))
	require.Equal(t, int64(math.MaxInt64), USDToMicro(math.Inf(1)))
	require.Equal(t, int64(math.MinInt64), USDToMicro(math.Inf(-1)))
	require.Equal(t, int64(0), USDToMicro(math.NaN()))
	require.Equal(t, int64(math.MaxInt64), ApplyMultiplier(math.MaxInt64/2, 10))
	require.Equal(t, int64(math.MaxInt64), ApplyMultiplier(100, math.Inf(1)))
	require.Equal(t, int64(0), ApplyMultiplier(100, math.NaN()))
}

func TestSubscribeFromWalletSubtractsPendingEstimates(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	fund(t, store, 55, 10_000_000) // $10
	plan, err := store.CreatePlan(ctx, Plan{
		Slug: "pending-check", NameZh: "测", NameEn: "Test",
		PriceMicro: 8_000_000, DurationDays: 30, Enabled: true,
	})
	require.NoError(t, err)

	_, inserted, err := store.InsertPendingEstimate(ctx, RequestCharge{
		Key: "req:55:1", UserID: 55, ModelID: "m", RetailChargeMicro: 5_000_000,
	}, time.Now().UTC().Add(time.Hour))
	require.NoError(t, err)
	require.True(t, inserted)

	_, _, err = store.SubscribeFromWallet(ctx, 55, plan.ID, nil)
	require.ErrorIs(t, err, ErrInsufficientBalance)
}
