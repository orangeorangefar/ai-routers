// 职责: 测试套餐保存校验：没有日额度和周期额度、价格非正、周期天数越界、slug 过长或重复的套餐都不能创建或更新；
//   停用或删除的套餐无论用钱包买还是下单付款，都回 404 plan_unavailable。
// 关联文件:
//   internal/commercial/handlers_plans.go
//   internal/commercial/handlers_orders.go
//   internal/commercial/store_plans.go

package commercial

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func serveJSON(router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	return w
}

func TestAdminPlans_RejectPlansThatMeterNothingOrBreakLimits(t *testing.T) {
	store := newTestStore(t)
	router := ownerRouter(NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, ""))
	valid := `"slug":"p","name_en":"P","price_micro":1000000,"duration_days":30`

	for name, body := range map[string]string{
		"no quota at all":   `{` + valid + `}`,
		"zero quotas":       `{` + valid + `,"daily_quota_micro":0,"monthly_quota_micro":0}`,
		"negative price":    `{"slug":"p","price_micro":-1,"duration_days":30,"daily_quota_micro":1}`,
		"free":              `{"slug":"p","price_micro":0,"duration_days":30,"daily_quota_micro":1}`,
		"zero days":         `{"slug":"p","price_micro":1,"duration_days":0,"daily_quota_micro":1}`,
		"too many days":     `{"slug":"p","price_micro":1,"duration_days":3651,"daily_quota_micro":1}`,
		"negative quota":    `{` + valid + `,"daily_quota_micro":-1,"monthly_quota_micro":5}`,
		"blank slug":        `{"slug":"  ","price_micro":1,"duration_days":30,"daily_quota_micro":1}`,
		"slug over 64":      `{"slug":"` + strings.Repeat("s", 65) + `","price_micro":1,"duration_days":30,"daily_quota_micro":1}`,
		"price over 1M USD": `{"slug":"p","price_micro":1000000000001,"duration_days":30,"daily_quota_micro":1}`,
	} {
		w := serveJSON(router, http.MethodPost, "/admin/commercial/manage/plans", body)
		require.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
	}
	plans, err := store.ListPlans(t.Context(), false)
	require.NoError(t, err)
	require.Empty(t, plans)

	// A daily quota alone, or a period quota alone, meters the plan.
	w := serveJSON(router, http.MethodPost, "/admin/commercial/manage/plans", `{`+valid+`,"daily_quota_micro":100000}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	w = serveJSON(router, http.MethodPost, "/admin/commercial/manage/plans", `{"slug":"q","price_micro":1,"duration_days":1,"monthly_quota_micro":5}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	plans, err = store.ListPlans(t.Context(), false)
	require.NoError(t, err)
	require.Len(t, plans, 2)
	path := fmt.Sprintf("/admin/commercial/manage/plans/%d", plans[0].ID)

	w = serveJSON(router, http.MethodPut, path, `{`+valid+`}`)
	require.Equal(t, http.StatusBadRequest, w.Code, "updates are validated the same way")
	w = serveJSON(router, http.MethodPut, path, `{"slug":"q","price_micro":1,"duration_days":30,"daily_quota_micro":1}`)
	require.Equal(t, http.StatusConflict, w.Code, "slug of the other plan")
	w = serveJSON(router, http.MethodPost, "/admin/commercial/manage/plans", `{"slug":" q ","price_micro":1,"duration_days":30,"daily_quota_micro":1}`)
	require.Equal(t, http.StatusConflict, w.Code, "slugs are trimmed before the uniqueness check")
	w = serveJSON(router, http.MethodPut, "/admin/commercial/manage/plans/999", `{"slug":"z","price_micro":1,"duration_days":30,"daily_quota_micro":1}`)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestPlanPurchase_DisabledOrDeletedPlanIsGoneEitherWay(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	cfg := DefaultConfig()
	cfg.EnableSandboxPayment = true
	svc := NewService(cfg, store, NewMemoryReservationStore(), nil, nil, nil, nil, "")
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.Payment.SandboxEnabled = true })
	router := userRouter(svc, 30)
	fund(t, store, 30, 5_000_000)
	p, err := store.CreatePlan(ctx, Plan{Slug: "off", PriceMicro: 1_000_000, DurationDays: 30, DailyQuotaMicro: 1_000_000})
	require.NoError(t, err)

	for _, id := range []int64{p.ID, p.ID + 100} { // disabled, then never existed
		w := serveJSON(router, http.MethodPost, fmt.Sprintf("/admin/commercial/plans/%d/subscribe", id), "")
		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"code":"plan_unavailable"`)
		w = serveJSON(router, http.MethodPost, "/admin/commercial/orders", fmt.Sprintf(`{"order_type":"plan","plan_id":%d,"provider":"sandbox"}`, id))
		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"code":"plan_unavailable"`)
	}
	require.EqualValues(t, 5_000_000, walletBalance(t, store, 30))
}
