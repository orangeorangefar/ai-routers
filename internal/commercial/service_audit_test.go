// 职责: 测试审计日志：操作者与 IP 取自上下文、按动作过滤分页、设置变更只记录键名，以及管理端写接口都会留痕；
//   带调账号重试的手工调账只记一次账、只审计一次。
// 关联文件:
//   internal/commercial/service_audit.go
//   internal/commercial/store_audit.go
//   internal/commercial/handlers_audit.go
//   internal/commercial/handlers_wallet.go

package commercial

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestAudit_RecordsActorIPAndFiltersByAction(t *testing.T) {
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	ctx := withClientIP(contexts.WithUser(context.Background(), &ent.User{ID: 42}), "203.0.113.9")

	svc.Audit(ctx, "plan.create", "plan", "1", map[string]any{"slug": "pro"})
	svc.Audit(ctx, "plan.delete", "plan", "1", nil)
	var noDetail map[string]any
	svc.Audit(context.Background(), "plan.create", "plan", "2", noDetail) // system action: no actor, no IP

	items, total, err := store.ListAuditLogs(ctx, "plan.create", 10, 0)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Len(t, items, 2)
	require.Equal(t, "2", items[0].TargetID, "newest first")
	require.Zero(t, items[0].ActorUserID)
	require.Empty(t, items[0].IP)
	require.JSONEq(t, `{}`, string(items[0].Detail))
	require.Equal(t, 42, items[1].ActorUserID)
	require.Equal(t, "203.0.113.9", items[1].IP)
	require.JSONEq(t, `{"slug":"pro"}`, string(items[1].Detail))

	page, total, err := store.ListAuditLogs(ctx, "", 1, 1)
	require.NoError(t, err)
	require.EqualValues(t, 3, total)
	require.Len(t, page, 1)
	require.Equal(t, "plan.delete", page[0].Action)
}

func TestAudit_SettingsUpdateRecordsKeyNamesOnly(t *testing.T) {
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 1, IsOwner: true})

	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.BrandName = "Renamed"
	in.Payment.StripeSecretKey = "sk_live_must_not_leak"
	masked, err := svc.UpdateSettings(ctx, in)
	require.NoError(t, err)

	// Saving the masked form back keeps the secret, so nothing is reported as changed.
	_, err = svc.UpdateSettings(ctx, *masked)
	require.NoError(t, err)

	items, _, err := store.ListAuditLogs(ctx, "settings.update", 10, 0)
	require.NoError(t, err)
	require.Len(t, items, 2)
	require.JSONEq(t, `{"changed_keys":[]}`, string(items[0].Detail))
	require.JSONEq(t, `{"changed_keys":["brand_name","payment.stripe_secret_key"]}`, string(items[1].Detail))
	for _, e := range items {
		require.NotContains(t, string(e.Detail), "sk_live_must_not_leak")
		require.Equal(t, 1, e.ActorUserID)
	}
}

// The diff is taken against the stored settings: a server lock must neither hide a stored change nor
// report a stored no-op as one.
func TestAudit_SettingsUpdateDiffsStoredValuesUnderServerLock(t *testing.T) {
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 1, IsOwner: true})
	store := newTestStore(t)
	allowCfg := DefaultConfig()
	allowCfg.EnableSandboxPayment = true
	allowed := NewService(allowCfg, store, nil, nil, nil, nil, nil, "")
	rs, err := allowed.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.Payment.SandboxEnabled = true
	_, err = allowed.UpdateSettings(ctx, in)
	require.NoError(t, err)

	// The server now locks sandbox payment off, so the console shows false for the stored true.
	locked := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	masked, err := locked.GetMaskedSettings(ctx)
	require.NoError(t, err)
	require.False(t, masked.Payment.SandboxEnabled)
	save := func(sandbox bool) string {
		in := *masked
		in.Payment.SandboxEnabled = sandbox
		_, err := locked.UpdateSettings(ctx, in)
		require.NoError(t, err)
		items, _, err := store.ListAuditLogs(ctx, "settings.update", 1, 0)
		require.NoError(t, err)
		return string(items[0].Detail)
	}

	changed, unchanged := `{"changed_keys":["payment.sandbox_enabled"]}`, `{"changed_keys":[]}`
	require.JSONEq(t, changed, save(false), "stored true -> false, though the effective value stays false")
	require.JSONEq(t, unchanged, save(false))
	require.JSONEq(t, changed, save(true))
	require.JSONEq(t, unchanged, save(true), "stored true -> true, though the effective value stays false")
}

func TestAudit_AdminWritesAreRecorded(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	router := gin.New()
	admin := router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 1, IsOwner: true}))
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

	var plan Plan
	require.NoError(t, json.Unmarshal(do(http.MethodPost, "/admin/commercial/manage/plans",
		`{"slug":"audit-pro","name_en":"Pro","price_micro":1000000,"duration_days":30,"daily_quota_micro":100000,"enabled":true}`, http.StatusCreated), &plan))
	planPath := fmt.Sprintf("/admin/commercial/manage/plans/%d", plan.ID)
	do(http.MethodPut, planPath, `{"slug":"audit-pro","name_en":"Pro","price_micro":2000000,"duration_days":30,"daily_quota_micro":100000,"enabled":false}`, http.StatusOK)
	do(http.MethodDelete, planPath, "", http.StatusOK)
	do(http.MethodPost, "/admin/commercial/manage/wallets/7/adjust", `{"delta_usd":5,"note":"goodwill"}`, http.StatusOK)
	var batch struct {
		Items []RedeemCode `json:"items"`
	}
	require.NoError(t, json.Unmarshal(do(http.MethodPost, "/admin/commercial/manage/redeem-codes/batch", `{"count":2,"value_usd":1,"batch_label":"promo"}`, http.StatusCreated), &batch))
	require.Len(t, batch.Items, 2)
	do(http.MethodDelete, fmt.Sprintf("/admin/commercial/manage/redeem-codes/%d", batch.Items[0].ID), "", http.StatusOK)

	var resp struct {
		Items []AuditLog `json:"items"`
		Total int64      `json:"total"`
	}
	require.NoError(t, json.Unmarshal(do(http.MethodGet, "/admin/commercial/manage/audit-logs", "", http.StatusOK), &resp))
	require.Equal(t, []string{"redeem.delete", "redeem.batch_create", "wallet.adjust", "plan.delete", "plan.disable", "plan.create"},
		lo.Map(resp.Items, func(e AuditLog, _ int) string { return e.Action }))
	for _, e := range resp.Items {
		require.Equal(t, 1, e.ActorUserID)
		require.Equal(t, "192.0.2.1", e.IP) // httptest's RemoteAddr via gin's ClientIP
		for _, rc := range batch.Items {
			require.NotContains(t, string(e.Detail), rc.Code, "redeem codes are credentials")
		}
	}
	require.JSONEq(t, `{"slug":"audit-pro","changed_keys":["enabled","price_micro"]}`, string(resp.Items[4].Detail))
	require.Equal(t, "promo", resp.Items[1].TargetID)

	require.NoError(t, json.Unmarshal(do(http.MethodGet, "/admin/commercial/manage/audit-logs?action=wallet.adjust", "", http.StatusOK), &resp))
	require.EqualValues(t, 1, resp.Total)
	require.Equal(t, "7", resp.Items[0].TargetID)
	require.JSONEq(t, `{"delta_micro":5000000,"balance_after_micro":5000000,"note":"goodwill"}`, string(resp.Items[0].Detail))
}

func TestAudit_WalletAdjustWithNumberAppliesOnce(t *testing.T) {
	store := newTestStore(t)
	router := ownerRouter(NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, ""))
	adjust := func(body string) (int, string) {
		w := serveJSON(router, http.MethodPost, "/admin/commercial/manage/wallets/7/adjust", body)
		return w.Code, w.Body.String()
	}

	for range 2 { // a retry after a timeout sends the same number
		code, body := adjust(`{"delta_usd":5,"note":"goodwill","adjust_no":"adj-retry-1"}`)
		require.Equal(t, http.StatusOK, code, body)
		require.Contains(t, body, `"balance_micro":5000000`)
	}
	code, body := adjust(`{"delta_usd":6,"adjust_no":"adj-retry-1"}`)
	require.Equal(t, http.StatusConflict, code, body)
	require.Contains(t, body, `"code":"adjust_no_conflict"`)
	code, body = adjust(`{"delta_usd":1,"adjust_no":"bad no!"}`)
	require.Equal(t, http.StatusBadRequest, code, body)
	code, body = adjust(`{"delta_usd":-2,"adjust_no":"adj-retry-2"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.EqualValues(t, 3_000_000, walletBalance(t, store, 7))

	ledger, _, err := store.ListLedger(t.Context(), 7, LedgerTypeAdminAdjust, 10, 0)
	require.NoError(t, err)
	require.Len(t, ledger, 2, "one entry per number")
	logs, _, err := store.ListAuditLogs(t.Context(), "wallet.adjust", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 2, "the replay is not audited again")
}
