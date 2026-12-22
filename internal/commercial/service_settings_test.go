// 职责: 测试服务器配置锁定：配置关闭沙箱支付时，即使数据库开启也不能下沙箱单、不能 sandbox-pay，且设置接口返回 locked_by_server。
// 关联文件:
//   internal/commercial/service_settings.go
//   internal/commercial/service_orders.go
//   internal/commercial/handlers_settings.go

package commercial

import (
	"context"
	"encoding/json"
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

func TestServerConfigLocksSandboxPayment(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	store := newTestStore(t)

	// Sandbox payment was switched on in the database while the server allowed it, and an order is pending.
	allowCfg := DefaultConfig()
	allowCfg.EnableSandboxPayment = true
	allowed := NewService(allowCfg, store, nil, nil, nil, nil, nil, "")
	rs, err := allowed.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.Payment.SandboxEnabled = true
	_, err = allowed.UpdateSettings(ctx, in)
	require.NoError(t, err)
	order, err := allowed.CreateOrder(ctx, 5, CreateOrderInput{AmountUSD: 10, Provider: "sandbox"}, "http://localhost:8090", "127.0.0.1")
	require.NoError(t, err)
	require.Empty(t, allowed.LockedByServer())

	// The server now runs with commercial.enable_sandbox_payment=false, the default.
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	stored, err := store.LoadRuntimeSettings(ctx)
	require.NoError(t, err)
	require.True(t, stored.Payment.SandboxEnabled)
	eff, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.False(t, eff.Payment.SandboxEnabled)
	channels, err := svc.ListEnabledPaymentChannels(ctx)
	require.NoError(t, err)
	require.NotContains(t, lo.Map(channels, func(c PaymentChannelInfo, _ int) string { return c.Provider }), "sandbox")

	router := gin.New()
	admin := router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 5, IsOwner: true}))
		c.Next()
	})
	NewHandlers(svc).RegisterAdminRoutes(admin)
	do := func(method, path, body string, want int) []byte {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		return w.Body.Bytes()
	}

	do(http.MethodPost, "/admin/commercial/orders", `{"amount_usd":10,"provider":"sandbox"}`, http.StatusServiceUnavailable)
	do(http.MethodPost, "/admin/commercial/orders/"+order.OrderNo+"/sandbox-pay", "", http.StatusForbidden)
	pending, err := store.GetOrderByNo(ctx, order.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, pending.Status)

	type settingsView struct {
		LockedByServer []string `json:"locked_by_server"`
		Payment        struct {
			SandboxEnabled bool `json:"sandbox_enabled"`
		} `json:"payment"`
	}
	body := do(http.MethodGet, "/admin/commercial/manage/settings", "", http.StatusOK)
	var view settingsView
	require.NoError(t, json.Unmarshal(body, &view))
	require.Equal(t, []string{"payment.sandbox_enabled"}, view.LockedByServer)
	require.False(t, view.Payment.SandboxEnabled)

	// The console can send the GET body straight back; the response still reports the lock.
	view = settingsView{}
	require.NoError(t, json.Unmarshal(do(http.MethodPut, "/admin/commercial/manage/settings", string(body), http.StatusOK), &view))
	require.Equal(t, []string{"payment.sandbox_enabled"}, view.LockedByServer)
	require.False(t, view.Payment.SandboxEnabled)
}
