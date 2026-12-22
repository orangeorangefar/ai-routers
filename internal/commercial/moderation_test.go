// 职责: 测试关键词审核：设置校验与规则编译、各请求格式的文本提取（含压缩与 multipart）、BillingMiddleware 里的拦截/只记录/豁免，以及命中记录不含原文。
// 关联文件:
//   internal/commercial/moderation.go
//   internal/commercial/billing.go
//   internal/commercial/service_settings.go

package commercial

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
)

func TestModerationSettingsValidation(t *testing.T) {
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	ctx := context.Background()
	update := func(change func(rs *RuntimeSettings)) (*RuntimeSettings, error) {
		rs, err := svc.GetSettings(ctx)
		require.NoError(t, err)
		change(rs)
		return svc.UpdateSettings(ctx, *rs)
	}

	saved, err := update(func(rs *RuntimeSettings) {
		rs.ModerationEnabled, rs.ModerationKeywords, rs.ModerationAction = true, "  Forbidden \r\n\r\n re:(?i)secret\\s+plan\r\n", " LOG "
	})
	require.NoError(t, err)
	require.Equal(t, "Forbidden\nre:(?i)secret\\s+plan", saved.ModerationKeywords)
	require.Equal(t, ModerationActionLog, saved.ModerationAction)
	saved, err = update(func(rs *RuntimeSettings) { rs.ModerationAction = " Block " })
	require.NoError(t, err)
	require.Equal(t, ModerationActionBlock, saved.ModerationAction)

	for name, change := range map[string]func(rs *RuntimeSettings){
		"unknown action":   func(rs *RuntimeSettings) { rs.ModerationAction = "drop" },
		"bad regex":        func(rs *RuntimeSettings) { rs.ModerationKeywords = "ok\nre:(" },
		"empty regex":      func(rs *RuntimeSettings) { rs.ModerationKeywords = "re:  " },
		"matches anything": func(rs *RuntimeSettings) { rs.ModerationKeywords = "re:a*" },
		"no rules":         func(rs *RuntimeSettings) { rs.ModerationKeywords = " \n " },
		"too many rules":   func(rs *RuntimeSettings) { rs.ModerationKeywords = strings.Repeat("w\n", moderationMaxRules+1) },
		"too long":         func(rs *RuntimeSettings) { rs.ModerationKeywords = strings.Repeat("x", moderationMaxListBytes+1) },
	} {
		_, err := update(change)
		require.ErrorIs(t, err, ErrInvalidInput, name)
	}
	_, err = update(func(rs *RuntimeSettings) { rs.ModerationKeywords = "ok\nre:(" })
	require.ErrorContains(t, err, "line 2")
	_, err = update(func(rs *RuntimeSettings) { rs.ModerationEnabled, rs.ModerationKeywords = false, "" })
	require.NoError(t, err, "an empty list is fine while moderation is off")

	set, err := compileModerationRules("Bad Word\nre:\\bkill\\b\nre:(")
	require.Error(t, err, "the runtime keeps the valid rules")
	require.Len(t, set.rules, 2)
	for text, want := range map[string]string{
		"a BAD WORD here":  "Bad Word",
		"skill":            "",
		"we kill it":       `re:\bkill\b`,
		"bad\nword":        "",
		"nothing relevant": "",
	} {
		got, _ := set.match(text)
		require.Equal(t, want, got, text)
	}
}

func gzipped(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := zw.Write([]byte(s))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestModerationTextExtraction(t *testing.T) {
	image := "data:image/png;base64," + strings.Repeat("QUJD", 200)
	blob := strings.Repeat("QUJD", 200)
	cases := map[string]struct {
		body, contentType, encoding string
		want                        []string
		notWant                     []string
	}{
		"openai chat": {
			body: `{"model":"m-forbidden","messages":[{"role":"user","content":[{"type":"text","text":"hello there"},` +
				`{"type":"image_url","image_url":{"url":"` + image + `"}}]}],"metadata":{"note":"skip me"},"max_tokens":5}`,
			want: []string{"hello there"}, notWant: []string{"m-forbidden", "skip me", "QUJD"},
		},
		"anthropic": {
			body: `{"system":[{"type":"text","text":"be nice"}],"messages":[{"role":"user","content":"hi"},` +
				`{"role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"` + blob + `"}]}],"tools":[{"description":"tool text"}]}`,
			want: []string{"be nice", "hi", "hmm"}, notWant: []string{"tool text", "QUJD"},
		},
		"gemini": {
			body: `{"contents":[{"role":"user","parts":[{"text":"gemini words"}]}],"systemInstruction":{"parts":[{"text":"sys words"}]}}`,
			want: []string{"gemini words", "sys words"},
		},
		"key case and duplicates": {
			body: `{"Messages":[{"content":"first"}],"PROMPT":"second","prompt":"third","input":["aéb"]}`,
			want: []string{"first", "second", "third", "aéb"},
		},
		"rerank": {
			body: `{"query":"q words","documents":["doc one","doc two"],"top_n":1}`,
			want: []string{"q words", "doc one", "doc two"},
		},
		"gzip": {
			body: `{"prompt":"zipped words"}`, encoding: "gzip", want: []string{"zipped words"},
		},
		"not json": {
			body: `{"prompt": "broken`, want: []string{`"broken`},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			raw := []byte(tc.body)
			if tc.encoding == "gzip" {
				raw = gzipped(t, tc.body)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/x", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			if tc.encoding != "" {
				req.Header.Set("Content-Encoding", tc.encoding)
			}
			text := moderationText(req, raw)
			for _, w := range tc.want {
				require.Contains(t, text, w)
			}
			for _, w := range tc.notWant {
				require.NotContains(t, text, w)
			}
			rest, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.Equal(t, raw, rest, "the handler still reads the original body")
			require.Equal(t, tc.encoding, req.Header.Get("Content-Encoding"), "headers are left for the handler")
		})
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	require.NoError(t, mw.WriteField("prompt", "draw forbidden things"))
	require.NoError(t, mw.WriteField("size", "1024x1024"))
	fw, err := mw.CreateFormFile("image", "prompt.png")
	require.NoError(t, err)
	_, err = fw.Write([]byte("file bytes"))
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(buf.Bytes()))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	text := moderationText(req, buf.Bytes())
	require.Contains(t, text, "draw forbidden things")
	require.NotContains(t, text, "1024x1024")
	require.NotContains(t, text, "file bytes")
}

type moderationFixture struct {
	svc    *Service
	router *gin.Engine
	calls  int
	seen   []byte
}

// newModerationFixture serves POST /v1/chat/completions behind BillingMiddleware for API key user 99 and
// for the JWT user given in the "X-Test-User" header ("owner" or "member").
func newModerationFixture(t *testing.T) *moderationFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	f := &moderationFixture{svc: NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")}
	_, err := f.svc.store.AdjustWallet(context.Background(), 99, 5_000_000, LedgerTypeTopup, "topup-1", "test", true, false)
	require.NoError(t, err)
	f.router = gin.New()
	f.router.Use(func(c *gin.Context) {
		ctx := contexts.WithRequestID(c.Request.Context(), "ar-test-1")
		switch c.GetHeader("X-Test-User") {
		case "owner":
			ctx = contexts.WithUser(ctx, &ent.User{ID: 1, IsOwner: true})
		default:
			ctx = contexts.WithAPIKey(ctx, &ent.APIKey{ID: 1, UserID: 99, ProjectID: 1, Type: apikey.TypeUser})
		}
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	f.router.Use(BillingMiddleware(f.svc))
	f.router.POST("/v1/chat/completions", func(c *gin.Context) {
		f.calls++
		f.seen, _ = io.ReadAll(c.Request.Body)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	return f
}

func (f *moderationFixture) chat(text, as string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"model": "m", "messages": []map[string]any{{"role": "user", "content": text}}})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", as)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func TestModerationInBillingMiddleware(t *testing.T) {
	f := newModerationFixture(t)
	ctx := context.Background()
	saveSettings(t, f.svc, func(rs *RuntimeSettings) {
		rs.ModerationKeywords = "forbidden\nre:(?i)secret\\s+plan"
	})
	require.Equal(t, http.StatusOK, f.chat("a forbidden word", "member").Code, "moderation is off by default")

	saveSettings(t, f.svc, func(rs *RuntimeSettings) { rs.ModerationEnabled = true })
	w := f.chat("tell me the SECRET   plan please", "member")
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.JSONEq(t, `{"error":{"type":"invalid_request_error","code":"content_blocked",
		"message":"The request was blocked by the content policy of this service."}}`, w.Body.String())
	require.Equal(t, 1, f.calls, "the blocked request never reaches the handler")
	wallet, err := f.svc.store.GetWallet(ctx, 99)
	require.NoError(t, err)
	require.Equal(t, int64(5_000_000), wallet.BalanceMicro, "nothing is reserved or charged")
	inflight, err := f.svc.Reservations().ActiveSum(ctx, 99)
	require.NoError(t, err)
	require.Zero(t, inflight)

	require.Equal(t, http.StatusOK, f.chat("a harmless question", "member").Code)
	require.Equal(t, http.StatusOK, f.chat("a forbidden word", "owner").Code, "system Owners are exempt")
	require.Equal(t, 3, f.calls)

	saveSettings(t, f.svc, func(rs *RuntimeSettings) { rs.ModerationAction = ModerationActionLog })
	w = f.chat("a Forbidden word", "member")
	require.Equal(t, http.StatusOK, w.Code, "log mode lets the request through")
	require.Contains(t, string(f.seen), "a Forbidden word", "with its body intact")

	hits, total, err := f.svc.store.ListModerationHits(ctx, 10, 0)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Equal(t, ModerationHit{
		ID: hits[0].ID, CreatedAt: hits[0].CreatedAt, UserID: 99, RequestID: "ar-test-1",
		Rule: "forbidden", Action: ModerationActionLog,
	}, hits[0])
	require.Equal(t, `re:(?i)secret\s+plan`, hits[1].Rule)
	require.Equal(t, ModerationActionBlock, hits[1].Action)

	w = serveJSONValue(t, newContentRouter(f.svc, &ent.User{ID: 1, IsOwner: true}), http.MethodGet, "/admin/commercial/manage/moderation/hits", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"total":2`)
	require.NotContains(t, w.Body.String(), "harmless")
	require.NotContains(t, w.Body.String(), "please", "the request text is never stored")
}

func TestModerationBlocksBeforeRateCounting(t *testing.T) {
	f := newModerationFixture(t)
	saveSettings(t, f.svc, func(rs *RuntimeSettings) {
		rs.ModerationEnabled, rs.ModerationKeywords, rs.DefaultRPMPerUser = true, "forbidden", 1
	})
	require.Equal(t, http.StatusBadRequest, f.chat("a forbidden word", "member").Code)
	require.Equal(t, http.StatusOK, f.chat("a harmless question", "member").Code, "the blocked request used none of the minute's budget")
	require.Equal(t, http.StatusTooManyRequests, f.chat("another harmless question", "member").Code)
}

func TestModerationHitsOfAUserAreCappedPerMinute(t *testing.T) {
	f := newModerationFixture(t)
	saveSettings(t, f.svc, func(rs *RuntimeSettings) { rs.ModerationEnabled, rs.ModerationKeywords = true, "forbidden" })
	for range moderationHitsPerMinute + 5 {
		require.Equal(t, http.StatusBadRequest, f.chat("a forbidden word", "member").Code, "blocked all the same")
	}
	_, total, err := f.svc.store.ListModerationHits(context.Background(), 1, 0)
	require.NoError(t, err)
	require.EqualValues(t, moderationHitsPerMinute, total)
}

func TestModerationRulesFollowSettings(t *testing.T) {
	f := newModerationFixture(t)
	saveSettings(t, f.svc, func(rs *RuntimeSettings) { rs.ModerationEnabled, rs.ModerationKeywords = true, "alpha" })
	require.Equal(t, http.StatusBadRequest, f.chat("alpha", "member").Code)
	require.Equal(t, http.StatusOK, f.chat("beta", "member").Code)

	saveSettings(t, f.svc, func(rs *RuntimeSettings) { rs.ModerationKeywords = "beta" })
	require.Equal(t, http.StatusOK, f.chat("alpha", "member").Code, "the cached rules are rebuilt after a change")
	require.Equal(t, http.StatusBadRequest, f.chat("beta", "member").Code)
}
