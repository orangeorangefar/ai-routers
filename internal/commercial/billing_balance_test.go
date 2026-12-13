// 职责: 测试余额见底：结算可以把钱包扣成负数并发 wallet_negative 告警，余额 ≤ 0 时准入拦住新请求。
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

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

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
	serve := func() int {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, chatRequest(`{"model":"m"}`))
		return w.Code
	}

	require.Equal(t, http.StatusPaymentRequired, serve(), "a new wallet holds 0")

	fund(t, store, 82, 50_000)
	require.Equal(t, http.StatusOK, serve())
	w, err := store.GetWallet(context.Background(), 82)
	require.NoError(t, err)
	require.EqualValues(t, -10_000, w.BalanceMicro, "settlement overdrew the wallet")
	require.Equal(t, http.StatusPaymentRequired, serve(), "a negative balance blocks the next request")

	fund(t, store, 82, 10_000) // back to exactly 0
	require.Equal(t, http.StatusPaymentRequired, serve())
}
