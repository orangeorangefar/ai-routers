// 职责: 测试套餐保存校验：没有日额度和周期额度、价格非正、周期天数越界、slug 过长或重复的套餐都不能创建或更新。
// 关联文件:
//   internal/commercial/handlers_plans.go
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

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

// ownerRouter serves the commercial admin routes to the System Owner (user 1).
func ownerRouter(svc *Service) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewHandlers(svc).RegisterAdminRoutes(router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 1, IsOwner: true}))
		c.Next()
	}))
	return router
}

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
