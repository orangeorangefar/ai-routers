// 职责: 测试套餐周期按天表述：响应同时带 period_days/period_quota_micro 与旧字段，保存时两种字段名都能用，默认种子不出现“月”字样。
// 关联文件:
//   internal/commercial/models.go
//   internal/commercial/handlers_plans.go
//   internal/commercial/store_plans.go

package commercial

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPlans_PeriodIsStatedInDays(t *testing.T) {
	store := newTestStore(t)
	router := ownerRouter(NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, ""))

	w := serveJSON(router, http.MethodPost, "/admin/commercial/manage/plans",
		`{"slug":"d7","name_en":"Week","price_micro":1000000,"period_days":7,"period_quota_micro":3000000}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	for _, key := range []string{"duration_days", "period_days"} {
		require.EqualValues(t, 7, created[key], key)
	}
	for _, key := range []string{"monthly_quota_micro", "period_quota_micro"} {
		require.EqualValues(t, 3_000_000, created[key], key)
	}

	path := fmt.Sprintf("/admin/commercial/manage/plans/%v", created["id"])
	w = serveJSON(router, http.MethodPut, path, `{"slug":"d7","price_micro":1000000,"duration_days":10,"monthly_quota_micro":4000000}`)
	require.Equal(t, http.StatusOK, w.Code, "the legacy names still save: %s", w.Body.String())
	plan, err := store.GetPlan(t.Context(), int64(created["id"].(float64)))
	require.NoError(t, err)
	require.Equal(t, 10, plan.PeriodDays)
	require.EqualValues(t, 4_000_000, plan.PeriodQuotaMicro)

	w = serveJSON(router, http.MethodPut, path, `{"slug":"d7","price_micro":1000000,"duration_days":10,"period_days":30,"daily_quota_micro":1}`)
	require.Equal(t, http.StatusBadRequest, w.Code, "conflicting names are refused, not resolved silently")

	plans, err := store.ListPlans(t.Context(), false)
	require.NoError(t, err)
	require.Equal(t, 10, plans[0].PeriodDays)

	t.Run("seeded plans", func(t *testing.T) {
		store := newTestStore(t)
		require.NoError(t, store.SeedDefaultPlans(t.Context()))
		plans, err := store.ListPlans(t.Context(), false)
		require.NoError(t, err)
		require.NotEmpty(t, plans)
		for _, p := range plans {
			text := strings.ToLower(strings.Join([]string{p.Slug, p.NameZh, p.NameEn, p.DescZh, p.DescEn}, " "))
			require.NotContains(t, text, "month", p.Slug)
			require.NotContains(t, text, "月", p.Slug)
			require.Contains(t, p.NameZh, fmt.Sprintf("%d 天", p.PeriodDays))
		}
	})
}
