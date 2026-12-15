// 职责: 测试页脚站点信息设置（默认不带客服邮箱、校验、公开接口省略未配置项，品牌接口带出文档地址）与站内公告的增删改、生效窗口、缓存失效和审计。
// 关联文件:
//   internal/commercial/site.go
//   internal/commercial/service_settings.go

package commercial

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

// newContentRouter serves the public and admin commercial routes, with the given user signed in on /admin.
func newContentRouter(svc *Service, u *ent.User) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	h := NewHandlers(svc)
	h.RegisterPublicRoutes(router.Group(""))
	h.RegisterAdminRoutes(router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), u))
		c.Next()
	}))
	return router
}

func serveJSONValue(t *testing.T, router *gin.Engine, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestSiteInfoSettingsAndPublicSite(t *testing.T) {
	require.Empty(t, DefaultConfig().SupportEmail, "the unconfirmed default support domain is gone")
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	router := newContentRouter(svc, &ent.User{ID: 1, IsOwner: true})

	w := serveJSONValue(t, router, http.MethodGet, "/commercial/public/brand", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.NotContains(t, w.Body.String(), "support_email")
	require.NotContains(t, w.Body.String(), "docs_url")
	w = serveJSONValue(t, router, http.MethodGet, "/commercial/public/site", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"announcements":[]}`, w.Body.String())

	for _, bad := range []func(rs *RuntimeSettings){
		func(rs *RuntimeSettings) { rs.SupportEmail = "Help <help@example.com>" },
		func(rs *RuntimeSettings) { rs.SupportURL = "javascript:alert(1)" },
		func(rs *RuntimeSettings) { rs.PoliceRecordURL = "ftp://beian.example.com" },
		func(rs *RuntimeSettings) { rs.ICPNumber = strings.Repeat("号", 65) },
	} {
		rs, err := svc.GetSettings(context.Background())
		require.NoError(t, err)
		bad(rs)
		_, err = svc.UpdateSettings(context.Background(), *rs)
		require.ErrorIs(t, err, ErrInvalidInput)
	}

	saveSettings(t, svc, func(rs *RuntimeSettings) {
		rs.SupportEmail, rs.SupportURL = " help@example.com ", "https://example.com/help"
		rs.ICPNumber, rs.PoliceRecordNumber = "京ICP备00000000号-1", "京公网安备00000000000000号"
		rs.PoliceRecordURL = "https://beian.mps.gov.cn/#/query/webSearch?code=00000000000000"
		rs.DocsURL = "https://docs.example.com/start"
	})
	w = serveJSONValue(t, router, http.MethodGet, "/commercial/public/site", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"support_email":"help@example.com","support_url":"https://example.com/help",
		"icp_number":"京ICP备00000000号-1","police_record_number":"京公网安备00000000000000号",
		"police_record_url":"https://beian.mps.gov.cn/#/query/webSearch?code=00000000000000","announcements":[]}`, w.Body.String())
	w = serveJSONValue(t, router, http.MethodGet, "/commercial/public/brand", nil)
	require.Contains(t, w.Body.String(), `"support_email":"help@example.com"`)
	require.Contains(t, w.Body.String(), `"docs_url":"https://docs.example.com/start"`, "the console's docs links follow it")
}

func TestAnnouncementsCRUDWindowAndAudit(t *testing.T) {
	ctx := context.Background()
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	router := newContentRouter(svc, &ent.User{ID: 7, IsOwner: true})
	now := time.Now().UTC()
	at := func(d time.Duration) *time.Time { t := now.Add(d); return &t }

	for _, bad := range []map[string]any{
		{"body_en": "no title"},
		{"title_en": "x", "level": "urgent"},
		{"title_en": "x", "starts_at": now, "ends_at": now.Add(-time.Hour)},
		{"title_en": "x", "ends_at": time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		w := serveJSONValue(t, router, http.MethodPost, "/admin/commercial/manage/announcements", bad)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"code":"invalid_input"`)
	}

	create := func(a Announcement) Announcement {
		w := serveJSONValue(t, router, http.MethodPost, "/admin/commercial/manage/announcements", a)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var out Announcement
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}
	live := create(Announcement{TitleZh: "维护通知", TitleEn: "Maintenance", BodyEn: "Tonight", Enabled: true, EndsAt: at(time.Hour)})
	require.Equal(t, AnnouncementInfo, live.Level, "level defaults to info")
	create(Announcement{TitleEn: "disabled", Enabled: false})
	create(Announcement{TitleEn: "future", Enabled: true, StartsAt: at(time.Hour)})
	create(Announcement{TitleEn: "over", Enabled: true, StartsAt: at(-2 * time.Hour), EndsAt: at(-time.Hour)})

	publicTitles := func() []string {
		w := serveJSONValue(t, router, http.MethodGet, "/commercial/public/site", nil)
		require.Equal(t, http.StatusOK, w.Code)
		var site PublicSiteInfo
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &site))
		titles := []string{}
		for _, a := range site.Announcements {
			titles = append(titles, a.TitleEn)
		}
		return titles
	}
	require.Equal(t, []string{"Maintenance"}, publicTitles())

	w := serveJSONValue(t, router, http.MethodGet, "/admin/commercial/manage/announcements?limit=2", nil)
	require.Equal(t, http.StatusOK, w.Code)
	var page struct {
		Items []Announcement `json:"items"`
		Total int64          `json:"total"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.EqualValues(t, 4, page.Total)
	require.Len(t, page.Items, 2)
	require.Equal(t, "over", page.Items[0].TitleEn, "newest first")

	// A write in this process shows up at once, without waiting out the public cache.
	live.Level, live.Enabled = AnnouncementWarning, false
	w = serveJSONValue(t, router, http.MethodPut, "/admin/commercial/manage/announcements/"+strconv.FormatInt(live.ID, 10), live)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Empty(t, publicTitles())
	w = serveJSONValue(t, router, http.MethodPut, "/admin/commercial/manage/announcements/999", live)
	require.Equal(t, http.StatusNotFound, w.Code)

	w = serveJSONValue(t, router, http.MethodDelete, "/admin/commercial/manage/announcements/"+strconv.FormatInt(live.ID, 10), nil)
	require.Equal(t, http.StatusOK, w.Code)
	w = serveJSONValue(t, router, http.MethodDelete, "/admin/commercial/manage/announcements/"+strconv.FormatInt(live.ID, 10), nil)
	require.Equal(t, http.StatusNotFound, w.Code)

	logs, _, err := svc.Store().ListAuditLogs(ctx, "announcement.update", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 1)
	require.Equal(t, 7, logs[0].ActorUserID)
	require.JSONEq(t, `{"changed_keys":["enabled","level"]}`, string(logs[0].Detail))
	for _, action := range []string{"announcement.create", "announcement.delete"} {
		_, n, err := svc.Store().ListAuditLogs(ctx, action, 10, 0)
		require.NoError(t, err)
		require.Positive(t, n, action)
	}
}
