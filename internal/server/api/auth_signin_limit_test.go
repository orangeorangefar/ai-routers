// 职责: 验证 POST /admin/auth/signin 的防爆破：同一邮箱 5 次、同一 IP 20 次失败后返回 429 和 Retry-After，且响应不暴露邮箱是否存在。
// 关联文件:
//   internal/server/api/auth.go
//   internal/server/biz/signin_limiter.go
//   internal/server/biz/auth.go

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestSignInLockout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := enttest.NewEntClient(t, "sqlite3", "file:signin-lockout?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	require.NoError(t, client.System.Create().SetKey(biz.SystemKeySecretKey).SetValue("test-secret").Exec(ctx))
	hash, err := biz.HashPassword("correct-password")
	require.NoError(t, err)
	for _, email := range []string{"owner@example.com", "staff@example.com"} {
		require.NoError(t, client.User.Create().SetEmail(email).SetPassword(hash).SetStatus(user.StatusActivated).Exec(ctx))
	}
	require.NoError(t, client.User.Create().SetEmail("sso@example.com").SetPassword(biz.OIDC_ONLY_PLACEHOLDER).SetStatus(user.StatusActivated).Exec(ctx))

	oidc, err := biz.NewOIDCService(biz.OIDCServiceParams{DB: client})
	require.NoError(t, err)
	limiter, err := biz.NewSignInLimiter(biz.SignInLimiterParams{})
	require.NoError(t, err)
	h := NewAuthHandlers(AuthHandlersParams{
		AuthService: biz.NewAuthService(biz.AuthServiceParams{
			Ent: client, OIDCService: oidc, SystemService: biz.NewSystemService(biz.SystemServiceParams{Ent: client}),
		}),
		SignInLimiter: limiter,
	})
	router := gin.New()
	router.POST("/admin/auth/signin", h.SignIn)

	signIn := func(t *testing.T, ip, email, password string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(SignInRequest{Email: email, Password: password})
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(ent.NewContext(t.Context(), client), http.MethodPost, "/admin/auth/signin", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":40000"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	t.Run("existing and unknown emails lock alike", func(t *testing.T) {
		var unauthorized, locked []string
		for i, email := range []string{"owner@example.com", "ghost@example.com"} {
			ip := fmt.Sprintf("192.0.2.%d", i+1)
			for range 5 {
				w := signIn(t, ip, email, "wrong-password")
				require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
				unauthorized = append(unauthorized, w.Body.String())
			}
			w := signIn(t, ip, email, "correct-password")
			require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
			require.Equal(t, "900", w.Header().Get("Retry-After"))
			require.Contains(t, w.Body.String(), "Too many sign-in attempts")
			locked = append(locked, w.Body.String())
		}
		require.Equal(t, unauthorized[0], unauthorized[len(unauthorized)-1])
		require.Equal(t, locked[0], locked[1])
	})

	t.Run("oidc-only accounts answer like a wrong password", func(t *testing.T) {
		w := signIn(t, "192.0.2.10", "sso@example.com", "anything")
		require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	})

	t.Run("success clears the email counter", func(t *testing.T) {
		for range 3 {
			for range 4 {
				require.Equal(t, http.StatusUnauthorized, signIn(t, "192.0.2.20", "staff@example.com", "wrong-password").Code)
			}
			w := signIn(t, "192.0.2.20", "staff@example.com", "correct-password")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		}
	})

	t.Run("ip locks after twenty failures", func(t *testing.T) {
		for i := range 20 {
			require.Equal(t, http.StatusUnauthorized, signIn(t, "198.51.100.7", fmt.Sprintf("guess%d@example.com", i), "wrong-password").Code)
		}
		w := signIn(t, "198.51.100.7", "staff@example.com", "correct-password")
		require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
		require.Equal(t, "900", w.Header().Get("Retry-After"))

		require.Equal(t, http.StatusOK, signIn(t, "198.51.100.8", "staff@example.com", "correct-password").Code)
	})
}
