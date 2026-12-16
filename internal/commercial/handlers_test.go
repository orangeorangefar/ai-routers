// 职责: 测试商业路由表：/admin/commercial/manage 下的每条路由都拒绝非 System Owner。
// 关联文件:
//   internal/commercial/handlers.go

package commercial

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

func TestManageRoutesRequireOwner(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	admin := router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), &ent.User{ID: 2, IsOwner: false}))
		c.Next()
	})
	// A nil service is fine: requireOwner must abort before any handler touches it.
	NewHandlers(nil).RegisterAdminRoutes(admin)

	manageRoutes := 0
	for _, r := range router.Routes() {
		if !strings.HasPrefix(r.Path, "/admin/commercial/manage") {
			continue
		}
		manageRoutes++
		path := strings.NewReplacer(":userId", "1", ":id", "1", ":orderNo", "ORD1").Replace(r.Path)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(r.Method, path, nil))
		require.Equal(t, http.StatusForbidden, w.Code, "%s %s must be owner-only", r.Method, r.Path)
	}
	require.Positive(t, manageRoutes)
}
