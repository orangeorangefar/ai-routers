// 职责: 测试余额见底：结算可以把钱包扣成负数并发 wallet_negative 告警，余额 ≤ 0 时准入拦住新请求，
//   钱包欠费时套餐额度再多也返回 wallet_in_debt，长连接在下一轮结算时断开；
//   准入读完余额、预扣之前另一请求结算时，按重读的余额核对。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/store_settlement.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

func TestSettlement_NegativeBalanceAlert(t *testing.T) {
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.AlertWebhookURL, rs.SellPriceMultiplier = srv.URL, 1 })
	useSystemCurrency(svc, "USD")
	fund(t, store, 81, 100_000)
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 81})
	settle := func(id int, usd float64) {
		svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: id, TotalCost: &usd, TotalTokens: 100})
	}

	settle(1, 0.1)
	requireNoHit(t, hits) // exactly 0 is not below zero

	settle(2, 0.04) // the usage already happened: the wallet goes negative rather than stopping at 0
	w, err := store.GetWallet(context.Background(), 81)
	require.NoError(t, err)
	require.EqualValues(t, -40_000, w.BalanceMicro)

	var msg alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
	require.Equal(t, "wallet_negative", msg.Kind)
	require.Equal(t, "balance_below_zero", msg.Key)
	require.EqualValues(t, 81, msg.Payload["user_id"])
	require.EqualValues(t, -40_000, msg.Payload["balance_micro"])
}

func TestAdmission_BlocksAtOrBelowZeroBalance(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	router := gin.New()
	router.POST("/v1/chat/completions", asUser(82), BillingMiddleware(svc), func(c *gin.Context) {
		cost := 0.05 // $0.06 retail: more than the $0.01 reserve, as a long answer would cost
		svc.HandleUsageLogRecorded(c.Request.Context(), &ent.UsageLog{ID: 1, TotalCost: &cost, TotalTokens: 100})
		c.Status(http.StatusOK)
	})
	serve := func() (int, string) {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, chatRequest(`{"model":"m"}`))
		return w.Code, gjson.Get(w.Body.String(), "error.code").String()
	}

	status, code := serve()
	require.Equal(t, http.StatusPaymentRequired, status, "a new wallet holds 0")
	require.Equal(t, "insufficient_balance", code)

	fund(t, store, 82, 50_000)
	status, _ = serve()
	require.Equal(t, http.StatusOK, status)
	w, err := store.GetWallet(context.Background(), 82)
	require.NoError(t, err)
	require.EqualValues(t, -10_000, w.BalanceMicro, "settlement overdrew the wallet")
	status, code = serve()
	require.Equal(t, http.StatusPaymentRequired, status, "a negative balance blocks the next request")
	require.Equal(t, "wallet_in_debt", code)

	fund(t, store, 82, 10_000) // back to exactly 0
	status, code = serve()
	require.Equal(t, http.StatusPaymentRequired, status)
	require.Equal(t, "insufficient_balance", code, "0 is not a debt")
}

// setBalance puts userID's wallet at micro, below zero included, as settlement overdraws or a forced refund leaves it.
func setBalance(t *testing.T, store *Store, userID int, micro int64) {
	t.Helper()
	_, err := store.db.Exec(store.rebind(`UPDATE commercial_wallets SET balance_micro = ? WHERE user_id = ?`), micro, userID)
	require.NoError(t, err)
}

func TestAdmission_WalletInDebtBlocksPlanUsers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	subscribeWhitelistPlan(t, store, 83, 0) // a $5 plan, the wallet at exactly 0
	router := gin.New()
	router.POST("/v1/chat/completions", asUser(83), BillingMiddleware(svc), func(c *gin.Context) { c.Status(http.StatusOK) })
	serve := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, chatRequest(`{"model":"m"}`))
		return w
	}

	require.Equal(t, http.StatusOK, serve().Code, "a plan user whose wallet holds 0 runs on the plan")

	setBalance(t, store, 83, -1)
	w := serve()
	require.Equal(t, http.StatusPaymentRequired, w.Code, "the plan still has quota, but the debt is paid off first")
	require.Equal(t, "wallet_in_debt", gjson.Get(w.Body.String(), "error.code").String())
	require.Equal(t, "insufficient_quota", gjson.Get(w.Body.String(), "error.type").String())
}

// settleBeforeReserve runs settle, once, before the next reservation: a request of the user settling and letting go of
// its reservation after admission read the funds of another, before that one reserves.
type settleBeforeReserve struct {
	*MemoryReservationStore

	settle func()
}

func (s *settleBeforeReserve) ReserveCapped(ctx context.Context, userID int, requestID string, reserveMicro, availableMicro int64, maxInflight int, ttl time.Duration) (bool, int64, error) {
	if settle := s.settle; settle != nil {
		s.settle = nil
		settle()
	}
	return s.MemoryReservationStore.ReserveCapped(ctx, userID, requestID, reserveMicro, availableMicro, maxInflight, ttl)
}

func TestAdmission_ChecksAgainstWhatARequestSettlingMeanwhileLeft(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	store := newTestStore(t)
	reservations := &settleBeforeReserve{MemoryReservationStore: NewMemoryReservationStore()}
	svc := NewService(DefaultConfig(), store, reservations, nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.MinReserveMicroUSD = 900_000 })
	router := gin.New()
	router.POST("/v1/chat/completions", asUser(84), BillingMiddleware(svc), func(c *gin.Context) { c.Status(http.StatusOK) })
	// Request "a" holds $0.90 when the next request reads the funds, then settles at balanceAfter before it reserves.
	serveWhileSettling := func(balance, balanceAfter int64) *httptest.ResponseRecorder {
		setBalance(t, store, 84, balance)
		ok, _, err := reservations.ReserveCapped(ctx, 84, "a", 900_000, balance, 0, time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
		reservations.settle = func() {
			setBalance(t, store, 84, balanceAfter)
			require.NoError(t, reservations.Release(ctx, 84, "a"))
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, chatRequest(`{"model":"m"}`))
		active, err := reservations.ActiveSum(ctx, 84)
		require.NoError(t, err)
		require.Zero(t, active, "nothing is left reserved")
		return w
	}
	_, err := store.EnsureWallet(ctx, 84, 0, nil)
	require.NoError(t, err)

	w := serveWhileSettling(1_000_000, 100_000)
	require.Equal(t, http.StatusPaymentRequired, w.Code, "$0.10 is left, not the $1 read before the settlement")
	require.Equal(t, "insufficient_balance", gjson.Get(w.Body.String(), "error.code").String())

	w = serveWhileSettling(1_000_000, -50_000)
	require.Equal(t, http.StatusPaymentRequired, w.Code)
	require.Equal(t, "wallet_in_debt", gjson.Get(w.Body.String(), "error.code").String(), "the settlement overdrew the wallet")

	require.Equal(t, http.StatusOK, serveWhileSettling(2_000_000, 1_100_000).Code, "what is left still covers the request")
}

func TestRealtimeSessionEndsOnceTheWalletIsInDebt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	subscribeWhitelistPlan(t, store, 85, 0)
	var cancelled bool
	router := gin.New()
	router.GET("/v1/realtime", asUser(85), BillingMiddleware(svc), func(c *gin.Context) {
		setBalance(t, store, 85, -1) // e.g. a forced refund while the session is open
		cost := 0.001
		svc.HandleUsageLogRecorded(c.Request.Context(), &ent.UsageLog{ID: 8501, ModelID: "m", TotalCost: &cost, TotalTokens: 10})
		cancelled = c.Request.Context().Err() != nil
		c.Status(http.StatusOK)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/realtime?model=m", nil)
	req.Header.Set("Upgrade", "websocket")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.True(t, cancelled, "the plan has quota left, but a wallet in debt ends the session at the next turn")
}
