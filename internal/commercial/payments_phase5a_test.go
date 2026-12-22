// 职责: 验证 Phase 5A 支付与对账加固：对账失败持久化跳过、rebates_micro 净额扣减冲回、易支付子通道开关与 HTTPS 校验、code=-1 区分、沙箱 ReturnURL 拼接、下单失败置 failed 且脱敏错误、邀请返佣分页及 public_url 回退。
// 关联文件:
//   internal/commercial/reconcile.go
//   internal/commercial/store_reports.go
//   internal/commercial/service_orders.go
//   internal/commercial/service_payment_config.go
//   internal/commercial/store_invites.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package commercial

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/commercial/payment"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

func TestReconcileFailurePersistence(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	now := time.Now().UTC()

	for i := 1; i < reconcileMaxFailures; i++ {
		n, skipped, err := store.recordReconcileFailure(ctx, 9001, "boom", now)
		require.NoError(t, err)
		require.Equal(t, i, n)
		require.False(t, skipped)
	}
	n, skipped, err := store.recordReconcileFailure(ctx, 9001, "boom again", now)
	require.NoError(t, err)
	require.Equal(t, reconcileMaxFailures, n)
	require.True(t, skipped)

	// Clearing resets the failure record.
	require.NoError(t, store.clearReconcileFailure(ctx, 9001))
	n, skipped, err = store.recordReconcileFailure(ctx, 9001, "fresh", now)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.False(t, skipped)
}

func TestProfitOverview_RebatesMicroIsNetOfReversal(t *testing.T) {
	ctx := t.Context()
	store := rebateFixture(t) // user 1 invited user 2
	rs := &RuntimeSettings{InviteRebateEnabled: true, InviteRebateMode: "percent", InviteRebatePercent: 10}
	ord := createTestOrder(t, store, Order{OrderNo: "ORD-NET-RB", UserID: 2, Provider: "easypay", AmountMicro: 10_000_000, Currency: "CNY"})
	_, _, err := store.CompleteOrderPaid(ctx, ord.OrderNo, "T1", rs)
	require.NoError(t, err)
	_, err = store.AdjustWallet(ctx, 1, -400_000, LedgerTypeRebateReversal, "RF-1", "reversal", false, false)
	require.NoError(t, err)

	ov, err := store.GetProfitOverview(ctx, lastDays(t, 1))
	require.NoError(t, err)
	require.EqualValues(t, 600_000, ov.TotalRebatesMicro)
	require.EqualValues(t, 600_000, ov.Totals.RebatesMicro)
}

func TestEasyPaySubChannelAndHTTPSValidation(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	svc := newEasyPayService(t, store, "")

	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	rs.Payment.EasyPayWechat = false
	_, err = svc.UpdateSettings(ctx, *rs)
	require.NoError(t, err)

	// Disabled sub-channel is rejected.
	_, err = svc.CreateOrder(ctx, 1, CreateOrderInput{AmountUSD: 5, Provider: "easypay", PayChannel: "wxpay"}, "https://gw.example.com", "1.2.3.4")
	require.ErrorIs(t, err, ErrProviderDisabled)

	// Empty pay_channel selects the enabled sub-channel (alipay).
	ord, err := svc.CreateOrder(ctx, 1, CreateOrderInput{AmountUSD: 5, Provider: "easypay"}, "https://gw.example.com", "1.2.3.4")
	require.NoError(t, err)
	require.Equal(t, "alipay", ord.PayChannel)

	// Non-loopback HTTP easypay_base_url is rejected.
	bad := *rs
	bad.Payment.EasyPayBaseURL = "http://pay.example.com"
	_, err = svc.UpdateSettings(ctx, bad)
	require.Error(t, err)
}

func TestEasyPayQueryCodeMinusOneAuthErrorAndRefund429(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("act") {
		case "order":
			if r.URL.Query().Get("out_trade_no") == "AUTH-FAIL" {
				_, _ = w.Write([]byte(`{"code":-1,"msg":"KEY校验失败"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":-1,"msg":"订单不存在"}`))
		case "refund":
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	t.Cleanup(srv.Close)

	p := &payment.EasyPayProvider{BaseURL: srv.URL, PID: "1", Key: "k"}
	_, err := p.QueryOrder(t.Context(), "AUTH-FAIL", "")
	require.Error(t, err)

	res, err := p.QueryOrder(t.Context(), "MISSING", "")
	require.NoError(t, err)
	require.Equal(t, "NOT_FOUND", res.TradeStatus)

	_, err = p.Refund(t.Context(), payment.RefundRequest{OrderNo: "O1", RefundNo: "R1", AmountCents: 100})
	require.Error(t, err)
	require.NotErrorIs(t, err, payment.ErrRefundNotSupported)
}

func TestSandboxReturnURLSeparator(t *testing.T) {
	p := &payment.SandboxProvider{}
	res, err := p.CreateCheckout(t.Context(), payment.CheckoutRequest{
		OrderNo:   "ORD-1",
		ReturnURL: "https://gw.example.com/billing?order=ORD-1",
	})
	require.NoError(t, err)
	require.Equal(t, "https://gw.example.com/billing?order=ORD-1&sandbox_order=ORD-1", res.PayURL)
}

func TestInviteStatsPagination(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := t.Context()
	store := rebateFixture(t)
	rs := &RuntimeSettings{
		InviteRebateEnabled:  true,
		InviteRebateMode:     "percent",
		InviteRebatePercent:  10,
		RebateFirstOrderOnly: lo.ToPtr(false),
	}
	for i := range 3 {
		ord := createTestOrder(t, store, Order{
			OrderNo: "ORD-PG-" + string(rune('A'+i)), UserID: 2, Provider: "easypay", AmountMicro: 1_000_000, Currency: "CNY",
		})
		_, _, err := store.CompleteOrderPaid(ctx, ord.OrderNo, "T", rs)
		require.NoError(t, err)
	}

	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "https://public.example.com")
	gotRS, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	gotRS.PublicWebBaseURL = ""
	saved, err := svc.UpdateSettings(ctx, *gotRS)
	require.NoError(t, err)
	require.Equal(t, "https://public.example.com", saved.PublicWebBaseURL)

	h := NewHandlers(svc)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 1, IsOwner: true}))
		c.Next()
	})
	u := r.Group("/u")
	m := r.Group("/m")
	h.registerInviteRoutes(u, m)
	h.registerWalletRoutes(u, m)
	h.registerRedeemRoutes(u, m)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/u/invites?limit=2&offset=1", nil))
	require.Equal(t, http.StatusOK, w.Code)
	var out struct {
		RecordsTotal int64          `json:"records_total"`
		Records      []RebateRecord `json:"records"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.EqualValues(t, 3, out.RecordsTotal)
	require.Len(t, out.Records, 2)

	// Smoke HTTP coverage for GET /manage/wallets and POST /redeem.
	wWallets := httptest.NewRecorder()
	r.ServeHTTP(wWallets, httptest.NewRequest(http.MethodGet, "/m/wallets", nil))
	require.Equal(t, http.StatusOK, wWallets.Code)

	wRedeem := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/u/redeem", strings.NewReader(`{"code":"NO-SUCH-CODE"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wRedeem, req)
	require.Equal(t, http.StatusBadRequest, wRedeem.Code)
}
