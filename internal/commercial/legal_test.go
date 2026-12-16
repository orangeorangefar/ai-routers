// 职责: 测试法律文档的种子数据、公开读取与占位符替换、管理员按版本编辑与审计，以及注册时记录同意的条款版本。
// 关联文件:
//   internal/commercial/legal.go
//   internal/commercial/service_register.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
)

func TestLegalDocsSeedPublicReadAndVersionedEdits(t *testing.T) {
	ctx := context.Background()
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	router := newContentRouter(svc, &ent.User{ID: 3, IsOwner: true})

	seeded, err := svc.Store().ListLatestLegalDocs(ctx)
	require.NoError(t, err)
	require.Len(t, seeded, len(legalSlugs)*len(legalLocales))
	for _, d := range seeded {
		require.Equal(t, 1, d.Version)
		require.Contains(t, d.BodyMarkdown, "请由律师审阅后替换", "%s/%s carries the review notice", d.Slug, d.Locale)
	}

	// Re-running the migration, as after a crash before it was recorded, adds no rows.
	tx, err := svc.Store().db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, migrateLegalDocs(ctx, tx, svc.Store().dialect))
	require.NoError(t, tx.Commit())
	again, err := svc.Store().ListLatestLegalDocs(ctx)
	require.NoError(t, err)
	require.Len(t, again, len(seeded))

	get := func(path, lang string) (int, LegalDoc) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Language", lang)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var doc LegalDoc
		_ = json.Unmarshal(w.Body.Bytes(), &doc)
		return w.Code, doc
	}
	code, doc := get("/commercial/public/legal/terms?locale=zh-CN", "en")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "服务条款", doc.Title)
	require.NotContains(t, doc.BodyMarkdown, "{{", "placeholders are filled in")
	require.Contains(t, doc.BodyMarkdown, "请联系 平台客服", "no support email configured yet")
	code, doc = get("/commercial/public/legal/privacy", "en-US,en;q=0.9")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "Privacy Policy", doc.Title)
	saveSettings(t, svc, func(rs *RuntimeSettings) { rs.SupportEmail = "help@example.com" })
	_, doc = get("/commercial/public/legal/privacy", "en")
	require.Contains(t, doc.BodyMarkdown, "contact help@example.com")
	code, _ = get("/commercial/public/legal/cookies", "en")
	require.Equal(t, http.StatusNotFound, code)
	code, _ = get("/commercial/public/legal/terms?version=x", "en")
	require.Equal(t, http.StatusBadRequest, code)

	put := func(path string, body any) *httptest.ResponseRecorder {
		return serveJSONValue(t, router, http.MethodPut, path, body)
	}
	for _, bad := range []struct {
		path string
		body map[string]string
	}{
		{"/admin/commercial/manage/legal-docs/cookies/zh", map[string]string{"title": "x", "body_markdown": "x"}},
		{"/admin/commercial/manage/legal-docs/terms/fr", map[string]string{"title": "x", "body_markdown": "x"}},
		{"/admin/commercial/manage/legal-docs/terms/zh", map[string]string{"title": " ", "body_markdown": "x"}},
		{"/admin/commercial/manage/legal-docs/terms/zh", map[string]string{"title": "x", "body_markdown": ""}},
	} {
		require.Equal(t, http.StatusBadRequest, put(bad.path, bad.body).Code, bad)
	}

	edit := map[string]string{"title": "服务条款", "body_markdown": "# 新条款\n\n由 {{brand}} 提供。"}
	w := put("/admin/commercial/manage/legal-docs/terms/zh", edit)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var saved LegalDoc
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
	require.Equal(t, 2, saved.Version)
	require.Equal(t, 3, saved.UpdatedBy)
	w = put("/admin/commercial/manage/legal-docs/terms/zh", edit)
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
	require.Equal(t, 2, saved.Version, "an unchanged save makes no new version")

	_, doc = get("/commercial/public/legal/terms?locale=zh", "")
	require.Equal(t, 2, doc.Version)
	require.Zero(t, doc.UpdatedBy, "the editor stays private")
	require.NotContains(t, doc.BodyMarkdown, "{{brand}}")
	_, doc = get("/commercial/public/legal/terms?locale=zh&version=1", "")
	require.Contains(t, doc.BodyMarkdown, "请由律师审阅后替换", "accepted versions stay readable")
	code, _ = get("/commercial/public/legal/terms?locale=zh&version=9", "")
	require.Equal(t, http.StatusNotFound, code)

	w = serveJSONValue(t, router, http.MethodGet, "/admin/commercial/manage/legal-docs", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "由 {{brand}} 提供", "admins edit the raw text")

	logs, total, err := svc.Store().ListAuditLogs(ctx, "legal_doc.update", 10, 0)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Equal(t, "terms:zh", logs[0].TargetID)
	require.JSONEq(t, `{"version":2}`, string(logs[0].Detail))
}

func TestRegisterRecordsAcceptedLegalVersions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	svc, _ := newAccountsService(t, DefaultConfig())

	res, err := svc.RegisterUser(ctx, RegisterInput{Email: "a@example.com", Password: "password-123", FirstName: "A", PreferLanguage: "en-US"})
	require.NoError(t, err)
	accepted, err := svc.Store().ListLegalAcceptances(ctx, res.User.ID.ID)
	require.NoError(t, err)
	require.Len(t, accepted, 2)
	require.Equal(t, LegalAcceptance{Slug: LegalPrivacy, Locale: "en", Version: 1, AcceptedAt: accepted[0].AcceptedAt}, accepted[0])
	require.Equal(t, LegalTerms, accepted[1].Slug)

	_, err = svc.UpdateLegalDoc(ctx, LegalTerms, "en", "Terms of Service", "Updated terms")
	require.NoError(t, err)

	// The form showed terms v1, which is no longer current: the sign-up stops before anything is spent.
	_, err = svc.RegisterUser(ctx, RegisterInput{
		Email: "b@example.com", Password: "password-123", FirstName: "B",
		PreferLanguage: "en", LegalVersions: map[string]int{"terms": 1, "privacy": 1},
	})
	require.ErrorIs(t, err, ErrLegalOutdated)

	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group(""))
	w := serveJSONValue(t, router, http.MethodPost, "/commercial/auth/register", map[string]any{
		"email": "b@example.com", "password": "password-123", "firstName": "B", "preferLanguage": "en",
		"legalVersions": map[string]int{"terms": 1},
	})
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), `"code":"legal_outdated"`)

	res, err = svc.RegisterUser(ctx, RegisterInput{
		Email: "b@example.com", Password: "password-123", FirstName: "B",
		PreferLanguage: "zh-CN", LegalVersions: map[string]int{"terms": 1, "privacy": 1},
	})
	require.NoError(t, err, "the Chinese terms are still at v1")
	accepted, err = svc.Store().ListLegalAcceptances(ctx, res.User.ID.ID)
	require.NoError(t, err)
	require.Len(t, accepted, 2)
	require.Equal(t, "zh", accepted[0].Locale)
}
