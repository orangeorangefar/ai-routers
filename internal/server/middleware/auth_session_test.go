// 职责: 测试 JWT 中间件把会话 auth_time 写入请求上下文，并按 SessionValidator 的结果返回 401 或 500。
// 关联文件:
//   internal/server/middleware/auth.go
//   internal/server/biz/auth.go

package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/server/biz"
)

func TestJWTMiddlewareSessionAuthTimeAndValidator(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := setupAdminGraphqlAuth(t)

	parsed, _, err := jwt.NewParser().ParseUnverified(fixture.jwt, jwt.MapClaims{})
	require.NoError(t, err)
	authTime := time.Unix(int64(parsed.Claims.(jwt.MapClaims)["auth_time"].(float64)), 0)

	var seen time.Time
	record := func(c *gin.Context) {
		seen, _ = biz.SessionAuthTime(c.Request.Context())
		c.Status(http.StatusOK)
	}
	engine := gin.New()
	engine.Use(WithEntClient(fixture.client))
	engine.GET("/admin/me", WithJWTAuth(fixture.auth), record)
	engine.POST("/admin/graphql", WithAdminGraphqlAuth(fixture.auth), record)
	call := func(method, path string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+fixture.jwt)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w.Code
	}
	routes := [][2]string{{http.MethodGet, "/admin/me"}, {http.MethodPost, "/admin/graphql"}}

	for _, r := range routes {
		seen = time.Time{}
		require.Equal(t, http.StatusOK, call(r[0], r[1]), r[1])
		require.True(t, authTime.Equal(seen), "%s records the session auth_time", r[1])
	}

	fixture.auth.SessionValidator = func(context.Context, int, time.Time) error {
		return fmt.Errorf("%w: revoked", biz.ErrInvalidJWT)
	}
	for _, r := range routes {
		require.Equal(t, http.StatusUnauthorized, call(r[0], r[1]), r[1])
	}

	fixture.auth.SessionValidator = func(context.Context, int, time.Time) error {
		return errors.New("revocation store unavailable")
	}
	for _, r := range routes {
		require.Equal(t, http.StatusInternalServerError, call(r[0], r[1]), r[1])
	}
}
