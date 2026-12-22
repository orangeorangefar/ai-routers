// 职责: 验证 POST /admin/system/initialize 必须带 init token（X-Init-Token 请求头或 body init_token），未配置时自动生成，并发请求只初始化一次。
// 关联文件:
//   internal/server/api/system.go
//   internal/server/biz/system.go
//   conf/conf.go

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/server/biz"
)

type initFixture struct {
	engine  *gin.Engine
	client  *ent.Client
	handler *SystemHandlers
}

func newInitFixture(t *testing.T, initToken string) *initFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	client := enttest.NewEntClient(t, "sqlite3", "file:"+name+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })

	h := NewSystemHandlers(SystemHandlersParams{SystemService: biz.NewSystemService(biz.SystemServiceParams{Ent: client}), InitToken: initToken})
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(ent.NewContext(c.Request.Context(), client))
		c.Next()
	})
	engine.POST("/admin/system/initialize", h.InitializeSystem)
	return &initFixture{engine: engine, client: client, handler: h}
}

func (f *initFixture) initialize(t *testing.T, email, headerToken, bodyToken string) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"ownerEmail": email, "ownerPassword": "password123", "ownerFirstName": "System", "ownerLastName": "Owner",
		"brandName": "Brand", "init_token": bodyToken,
	})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/admin/system/initialize", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if headerToken != "" {
		req.Header.Set("X-Init-Token", headerToken)
	}
	w := httptest.NewRecorder()
	f.engine.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (f *initFixture) owners(t *testing.T) int {
	t.Helper()
	return f.client.User.Query().Where(user.IsOwner(true)).CountX(authz.WithTestBypass(ent.NewContext(t.Context(), f.client)))
}

func TestInitializeSystemRequiresInitToken(t *testing.T) {
	f := newInitFixture(t, "configured-init-token")

	for name, tokens := range map[string][2]string{
		"missing":      {"", ""},
		"wrong header": {"guess", ""},
		"wrong body":   {"", "configured-init-tokeN"},
	} {
		code, body := f.initialize(t, "owner@example.com", tokens[0], tokens[1])
		require.Equalf(t, http.StatusForbidden, code, "%s: %s", name, body)
		require.Contains(t, body, "Invalid init token")
	}
	require.Zero(t, f.owners(t))

	code, body := f.initialize(t, "owner@example.com", "", "configured-init-token")
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, 1, f.owners(t))

	code, body = f.initialize(t, "second@example.com", "configured-init-token", "")
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "System is already initialized")
	require.Equal(t, 1, f.owners(t))
}

func TestInitializeSystemHeaderTokenTakesPrecedence(t *testing.T) {
	f := newInitFixture(t, "configured-init-token")
	code, body := f.initialize(t, "owner@example.com", "configured-init-token", "wrong")
	require.Equal(t, http.StatusOK, code, body)
}

func TestInitializeSystemGeneratesTokenWhenUnset(t *testing.T) {
	f := newInitFixture(t, "")
	code, _ := f.initialize(t, "owner@example.com", "", "")
	require.Equal(t, http.StatusForbidden, code, "an unset server.init_token never means no token")

	generated := f.handler.initTokenValue(t.Context())
	require.GreaterOrEqual(t, len(generated), 26)
	require.Equal(t, generated, f.handler.initTokenValue(t.Context()), "one token per process")

	code, body := f.initialize(t, "owner@example.com", generated, "")
	require.Equal(t, http.StatusOK, code, body)
}

func TestInitializeSystemConcurrentRequestsInitializeOnce(t *testing.T) {
	f := newInitFixture(t, "configured-init-token")

	const n = 6
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			codes[i], _ = f.initialize(t, fmt.Sprintf("owner%d@example.com", i), "configured-init-token", "")
		})
	}
	wg.Wait()

	ok := 0
	for _, code := range codes {
		if code == http.StatusOK {
			ok++
		} else {
			require.Equal(t, http.StatusBadRequest, code)
		}
	}
	require.Equal(t, 1, ok, "%v", codes)
	require.Equal(t, 1, f.owners(t))
}
