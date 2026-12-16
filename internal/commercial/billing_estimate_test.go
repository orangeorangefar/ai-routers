// 职责: 测试估算结算：成功结束却没有用量的请求记待扣估算并在宽限期后扣费，等待期间估算额计入准入占用；
//   宽限期内到达的 usage 作废估算，之后到达的按差额多退少补且只调一次，套餐支付的部分退回套餐；停机开始后定时器不再扣费、
//   留给对账，停机等后台任务跑完。
// 关联文件:
//   internal/commercial/billing_estimate.go
//   internal/commercial/store_charges.go
//   internal/commercial/store_settlement.go

package commercial

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

// Prices: input $100/M, output $250/M, x1.2 retail. The 30-byte body estimates 10 prompt tokens, and 400 bytes
// written 100 completion tokens: $0.026 upstream, 31_200 retail, which is also the reserve for max_tokens 100.
const (
	estimateBody   = `{"model":"m","max_tokens":100}`
	estimateRetail = 31_200
)

func newEstimateService(t *testing.T, grace time.Duration) (*Service, *Store) {
	t.Helper()
	store := newTestStore(t)
	cfg := DefaultConfig()
	cfg.SettlementGrace = grace
	svc := NewService(cfg, store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	useSystemCurrency(svc, "USD")
	svc.pricing.pricer = fixedRoutes(channelRoute("100", "250"))
	return svc, store
}

// serveChat runs one chat request as userID whose handler reports request record recordID (0: none), runs during,
// then writes written bytes with status.
func serveChat(svc *Service, userID, recordID, status, written int, during func(c *gin.Context)) int {
	router := gin.New()
	router.POST("/v1/chat/completions", asUser(userID), BillingMiddleware(svc), func(c *gin.Context) {
		if recordID > 0 {
			contexts.NotifyRequestRecord(c.Request.Context(), recordID)
		}
		if during != nil {
			during(c)
		}
		if written > 0 {
			c.Data(status, "text/event-stream", bytes.Repeat([]byte("x"), written))
			return
		}
		c.Status(status)
	})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, chatRequest(estimateBody))
	return w.Code
}

func chargeByKey(t *testing.T, store *Store, key string) *RequestCharge {
	t.Helper()
	tx, err := store.db.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	c, err := store.lockChargeTx(context.Background(), tx, `charge_key = ?`, key)
	require.NoError(t, err)
	return c
}

func usageLedger(t *testing.T, store *Store, userID int) []LedgerEntry {
	t.Helper()
	entries, _, err := store.ListLedger(context.Background(), userID, LedgerTypeUsage, 20, 0)
	require.NoError(t, err)
	return lo.Reverse(entries) // oldest first
}

func lateUsage(svc *Service, userID, usageLogID, requestID int, costUSD float64) {
	svc.HandleUsageLogRecorded(contexts.WithUser(context.Background(), &ent.User{ID: userID}),
		&ent.UsageLog{ID: usageLogID, RequestID: requestID, ModelID: "m", TotalCost: &costUSD, TotalTokens: 10})
}

func TestEstimate_ChargedAfterGraceAndHeldUntilThen(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, store := newEstimateService(t, time.Hour)
	ctx := context.Background()

	fund(t, store, 71, 2*estimateRetail-1)
	require.Equal(t, http.StatusOK, serveChat(svc, 71, 701, http.StatusOK, 400, nil), "an interrupted stream: no usage log")
	c := chargeByKey(t, store, "req:701")
	require.NotNil(t, c)
	require.Equal(t, chargeStatusPending, c.Status)
	require.Equal(t, chargeKindEstimate, c.Kind)
	require.EqualValues(t, 10, c.PromptTokens)
	require.EqualValues(t, 100, c.CompletionTokens)
	require.EqualValues(t, estimateRetail, c.RetailChargeMicro)
	require.Equal(t, 701, c.RequestID)
	require.EqualValues(t, 2*estimateRetail-1, walletBalance(t, store, 71), "nothing charged during the grace period")

	require.Equal(t, http.StatusPaymentRequired, serveChat(svc, 71, 0, http.StatusOK, 0, nil), "the pending estimate holds its amount")

	svc.chargeDueEstimate(ctx, c.ID)
	require.EqualValues(t, estimateRetail-1, walletBalance(t, store, 71))
	usage, err := store.dailyUsage(ctx, 71, "")
	require.NoError(t, err)
	require.Zero(t, usage.pendingMicro)
	entries := usageLedger(t, store, 71)
	require.Len(t, entries, 1)
	require.Equal(t, "estimate:req:701", entries[0].RefID)
	require.EqualValues(t, -estimateRetail, entries[0].DeltaMicro)
	require.EqualValues(t, estimateRetail, entries[0].RetailChargeMicro)
	require.Equal(t, "Estimated charge m (no usage reported; prompt~10, completion~100 tokens)", entries[0].Note)

	_, charged, err := store.ChargeDueEstimate(ctx, c.ID, "", nil)
	require.NoError(t, err)
	require.False(t, charged, "charged once")
	require.EqualValues(t, estimateRetail-1, walletBalance(t, store, 71))
}

func TestEstimate_LateUsageReplacesTheEstimate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, store := newEstimateService(t, time.Hour)
	ctx := context.Background()

	t.Run("usage within the grace period voids the estimate", func(t *testing.T) {
		fund(t, store, 72, 100_000)
		require.Equal(t, http.StatusOK, serveChat(svc, 72, 702, http.StatusOK, 400, nil))
		lateUsage(svc, 72, 7201, 702, 0.01) // 12_000 retail
		c := chargeByKey(t, store, "req:702")
		require.Equal(t, chargeStatusVoid, c.Status)
		require.Equal(t, 7201, c.UsageLogID)
		svc.chargeDueEstimate(ctx, c.ID)
		require.EqualValues(t, 100_000-12_000, walletBalance(t, store, 72))
		entries := usageLedger(t, store, 72)
		require.Len(t, entries, 1)
		require.Equal(t, "usage:7201", entries[0].RefID)
	})

	t.Run("usage after the estimate was charged refunds the difference once", func(t *testing.T) {
		fund(t, store, 73, 100_000)
		require.Equal(t, http.StatusOK, serveChat(svc, 73, 703, http.StatusOK, 400, nil))
		svc.chargeDueEstimate(ctx, chargeByKey(t, store, "req:703").ID)
		require.EqualValues(t, 100_000-estimateRetail, walletBalance(t, store, 73))

		lateUsage(svc, 73, 7301, 703, 0.01)
		lateUsage(svc, 73, 7301, 703, 0.01) // the same usage log again
		require.EqualValues(t, 100_000-12_000, walletBalance(t, store, 73), "the actual cost replaces the estimate")
		entries := usageLedger(t, store, 73)
		require.Len(t, entries, 2)
		require.EqualValues(t, estimateRetail-12_000, entries[1].DeltaMicro)
		require.EqualValues(t, 12_000-estimateRetail, entries[1].RetailChargeMicro)
		require.EqualValues(t, 100_000-12_000, entries[1].BalanceAfterMicro)
		require.Equal(t, "Adjusted estimate: API usage m (prompt=0, completion=0), actual $0.012000 replaces estimated $0.031200", entries[1].Note)
		require.EqualValues(t, -12_000, entries[0].DeltaMicro+entries[1].DeltaMicro)
		require.EqualValues(t, 12_000, entries[0].RetailChargeMicro+entries[1].RetailChargeMicro)
		_, retail := settledCost(t, store, 7301)
		require.EqualValues(t, 12_000, retail)
		require.Equal(t, 7301, chargeByKey(t, store, "req:703").UsageLogID)

		// Another usage log of the same request is charged in full: the estimate was already replaced.
		lateUsage(svc, 73, 7302, 703, 0.001)
		require.EqualValues(t, 100_000-12_000-1_200, walletBalance(t, store, 73))
	})

	t.Run("usage dearer than the estimate charges the difference", func(t *testing.T) {
		fund(t, store, 74, 100_000)
		require.Equal(t, http.StatusOK, serveChat(svc, 74, 704, http.StatusOK, 400, nil))
		svc.chargeDueEstimate(ctx, chargeByKey(t, store, "req:704").ID)
		lateUsage(svc, 74, 7401, 704, 0.05) // 60_000 retail
		require.EqualValues(t, 100_000-60_000, walletBalance(t, store, 74))
		require.EqualValues(t, estimateRetail-60_000, usageLedger(t, store, 74)[1].DeltaMicro)
	})

	t.Run("a settlement recorded before its estimate voids it", func(t *testing.T) {
		fund(t, store, 75, 100_000)
		_, err := store.SettleUsage(ctx, UsageSettlement{UsageLogID: 7501, RequestID: 705, UserID: 75, ModelID: "m", RetailChargeMicro: 5_000})
		require.NoError(t, err)
		id, inserted, err := store.InsertPendingEstimate(ctx, RequestCharge{Key: "req:705", RequestID: 705, UserID: 75, ModelID: "m", RetailChargeMicro: estimateRetail}, time.Now())
		require.NoError(t, err)
		require.True(t, inserted)
		_, charged, err := store.ChargeDueEstimate(ctx, id, "", nil)
		require.NoError(t, err)
		require.False(t, charged)
		c := chargeByKey(t, store, "req:705")
		require.Equal(t, chargeStatusVoid, c.Status)
		require.Equal(t, 7501, c.UsageLogID)
		require.EqualValues(t, 100_000-5_000, walletBalance(t, store, 75))
	})

	t.Run("the plan's share of a replaced estimate goes back to the plan", func(t *testing.T) {
		subscribeWhitelistPlan(t, store, 77, 0, "m")
		require.Equal(t, http.StatusOK, serveChat(svc, 77, 707, http.StatusOK, 400, nil))
		svc.chargeDueEstimate(ctx, chargeByKey(t, store, "req:707").ID)
		sub, err := store.GetActiveSubscription(ctx, 77, nil)
		require.NoError(t, err)
		require.EqualValues(t, estimateRetail, sub.PeriodUsedMicro)

		// Reconcile reads the requested model from the request record; there is none here.
		_, err = store.SettleUsage(ctx, UsageSettlement{UsageLogID: 7701, RequestID: 707, UserID: 77, ModelID: "m", RequestModel: "m", RetailChargeMicro: 12_000})
		require.NoError(t, err)
		sub, err = store.GetActiveSubscription(ctx, 77, nil)
		require.NoError(t, err)
		require.EqualValues(t, 12_000, sub.PeriodUsedMicro)
		require.EqualValues(t, 12_000, sub.DailyUsedMicro)
		require.Zero(t, walletBalance(t, store, 77))
		entries := usageLedger(t, store, 77)
		require.Len(t, entries, 2)
		require.Zero(t, entries[1].DeltaMicro)
		require.True(t, strings.HasPrefix(entries[1].Note, "Adjusted estimate: API usage m (prompt=0, completion=0) [plan quota]"))
	})
}

func TestEstimate_OnlyForSuccessfulRequestsWithoutUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, store := newEstimateService(t, time.Hour)
	fund(t, store, 76, 1_000_000)

	cost := 0.001
	settles := func(c *gin.Context) {
		svc.HandleUsageLogRecorded(c.Request.Context(), &ent.UsageLog{ID: 7601, RequestID: 761, ModelID: "m", TotalCost: &cost})
	}
	require.Equal(t, http.StatusOK, serveChat(svc, 76, 761, http.StatusOK, 400, settles))
	require.Nil(t, chargeByKey(t, store, "req:761"), "usage settled")
	require.Equal(t, http.StatusBadGateway, serveChat(svc, 76, 762, http.StatusBadGateway, 400, nil))
	require.Nil(t, chargeByKey(t, store, "req:762"), "failed requests are not charged")
	require.Equal(t, http.StatusOK, serveChat(svc, 76, 763, http.StatusOK, 0, nil))
	require.Nil(t, chargeByKey(t, store, "req:763"), "nothing was written")

	// Without a request record the correlation ID keys the estimate.
	require.Equal(t, http.StatusOK, serveChat(svc, 76, 0, http.StatusOK, 400, nil))
	var key string
	require.NoError(t, store.db.QueryRow(`SELECT charge_key FROM commercial_request_charges WHERE user_id = 76`).Scan(&key))
	require.True(t, strings.HasPrefix(key, "corr:"), key)
}

func TestEstimate_TimerChargesAfterGrace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, store := newEstimateService(t, 50*time.Millisecond)
	fund(t, store, 78, 100_000)
	require.Equal(t, http.StatusOK, serveChat(svc, 78, 708, http.StatusOK, 400, nil))
	require.Eventually(t, func() bool { return walletBalance(t, store, 78) == 100_000-estimateRetail }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, chargeStatusCharged, chargeByKey(t, store, "req:708").Status)
}

func TestEstimate_TimerLeavesTheChargeToReconcileOnceShutdownBegins(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, store := newEstimateService(t, 50*time.Millisecond)
	fund(t, store, 79, 100_000)
	require.Equal(t, http.StatusOK, serveChat(svc, 79, 709, http.StatusOK, 400, nil))
	require.NoError(t, svc.background.stop(context.Background()))
	time.Sleep(150 * time.Millisecond) // past the grace
	require.EqualValues(t, 100_000, walletBalance(t, store, 79), "no charge once the database may be closing")
	require.Equal(t, chargeStatusPending, chargeByKey(t, store, "req:709").Status, "pending for the reconcile job")
}

func TestDrain_WaitsForRunningWorkThenStartsNone(t *testing.T) {
	var d drain
	require.True(t, d.enter())
	stopped := make(chan struct{})
	go func() {
		_ = d.stop(context.Background())
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("stopped while work was running")
	case <-time.After(20 * time.Millisecond):
	}
	d.leave()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stop kept waiting after the work ended")
	}
	require.False(t, d.enter())

	var busy drain
	require.True(t, busy.enter())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	require.NoError(t, busy.stop(ctx), "gives up waiting when the stop timeout ends")
}
