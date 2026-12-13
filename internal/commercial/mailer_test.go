// 职责: 用 net.Listen 起一个只回最基本应答的假 SMTP 服务，测试发信、明确的失败原因、SMTP 设置校验与管理端测试邮件接口。
// 关联文件:
//   internal/commercial/mailer.go
//   internal/commercial/handlers_accounts.go

package commercial

import (
	"bufio"
	"context"
	"encoding/base64"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

type fakeMail struct {
	auth    string // decoded AUTH PLAIN payload, "" when the client did not authenticate
	from    string
	to      string
	subject string
	body    string
}

type fakeSMTP struct {
	port int
	mail chan fakeMail
}

// startFakeSMTP accepts plain-text SMTP on 127.0.0.1 and pushes every accepted message to mail.
// rejectAuth answers AUTH with 535.
func startFakeSMTP(t *testing.T, rejectAuth bool) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	srv := &fakeSMTP{port: ln.Addr().(*net.TCPAddr).Port, mail: make(chan fakeMail, 64)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serve(conn, rejectAuth)
		}
	}()
	return srv
}

func (f *fakeSMTP) serve(conn net.Conn, rejectAuth bool) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	reply := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
	reply("220 fake ESMTP")
	var m fakeMail
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		switch upper := strings.ToUpper(cmd); {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			reply("250-fake")
			reply("250 AUTH PLAIN")
		case strings.HasPrefix(upper, "AUTH PLAIN "):
			raw, _ := base64.StdEncoding.DecodeString(cmd[len("AUTH PLAIN "):])
			m.auth = string(raw)
			if rejectAuth {
				reply("535 5.7.8 authentication failed")
				continue
			}
			reply("235 ok")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			m.from = strings.Trim(cmd[len("MAIL FROM:"):], "<> ")
			reply("250 ok")
		case strings.HasPrefix(upper, "RCPT TO:"):
			m.to = strings.Trim(cmd[len("RCPT TO:"):], "<> ")
			reply("250 ok")
		case upper == "DATA":
			reply("354 go ahead")
			var data strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				data.WriteString(strings.TrimPrefix(l, "."))
			}
			msg, err := mail.ReadMessage(strings.NewReader(data.String()))
			if err != nil {
				reply("554 bad message")
				continue
			}
			m.subject, _ = new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
			raw, _ := io.ReadAll(msg.Body)
			body, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(string(raw), "\r\n", ""))
			m.body = string(body)
			f.mail <- m
			m = fakeMail{}
			reply("250 queued")
		case upper == "QUIT":
			reply("221 bye")
			return
		default:
			reply("502 unknown command")
		}
	}
}

func (f *fakeSMTP) settings() RuntimeSettings {
	return RuntimeSettings{
		BrandName:    "AI Routers",
		BrandNameZh:  "AI 路由",
		SMTPHost:     "127.0.0.1",
		SMTPPort:     f.port,
		SMTPUsername: "mailer",
		SMTPPassword: "s3cret-pass",
		SMTPFrom:     "AI Routers <noreply@example.com>",
		SMTPTLSMode:  smtpTLSNone,
	}
}

func (f *fakeSMTP) next(t *testing.T) fakeMail {
	t.Helper()
	select {
	case m := <-f.mail:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no email arrived at the fake SMTP server")
		return fakeMail{}
	}
}

func TestSendSMTP_DeliversUTF8MessageWithAuth(t *testing.T) {
	srv := startFakeSMTP(t, false)
	rs := srv.settings()

	err := sendSMTP(context.Background(), &rs, Mail{To: "User <user@example.com>", Subject: "验证码 Subject\r\nBcc: x@evil.test", Body: "你好 hello"})
	require.NoError(t, err)

	got := srv.next(t)
	require.Equal(t, "\x00mailer\x00s3cret-pass", got.auth)
	require.Equal(t, "noreply@example.com", got.from)
	require.Equal(t, "user@example.com", got.to)
	require.Equal(t, "验证码 Subject\r\nBcc: x@evil.test", got.subject, "CR/LF stays inside the encoded subject")
	require.Equal(t, "你好 hello", got.body)
}

func TestSendSMTP_FailuresNameTheStage(t *testing.T) {
	srv := startFakeSMTP(t, true)
	rs := srv.settings()

	err := sendSMTP(context.Background(), &rs, Mail{To: "user@example.com", Subject: "s", Body: "b"})
	require.ErrorIs(t, err, ErrEmailSendFailed)
	require.Contains(t, err.Error(), "smtp auth")
	require.Contains(t, err.Error(), "535")
	require.NotContains(t, err.Error(), "s3cret-pass")

	rs.SMTPTLSMode = smtpTLSStartTLS
	err = sendSMTP(context.Background(), &rs, Mail{To: "user@example.com", Subject: "s", Body: "b"})
	require.ErrorIs(t, err, ErrEmailSendFailed)
	require.Contains(t, err.Error(), "STARTTLS", "no silent downgrade when STARTTLS is missing")

	err = sendSMTP(context.Background(), &rs, Mail{To: "not-an-address", Subject: "s", Body: "b"})
	require.ErrorIs(t, err, ErrInvalidInput)

	err = sendSMTP(context.Background(), &RuntimeSettings{}, Mail{To: "user@example.com"})
	require.ErrorIs(t, err, ErrEmailNotConfigured)
}

func TestNormalizeSMTPSettings(t *testing.T) {
	for mode, port := range map[string]int{"": 587, "STARTTLS": 587, "tls": 465, "none": 25} {
		rs := RuntimeSettings{SMTPHost: " smtp.example.com ", SMTPFrom: "noreply@example.com", SMTPTLSMode: mode}
		require.NoError(t, normalizeSMTPSettings(&rs), mode)
		require.Equal(t, port, rs.SMTPPort, mode)
		require.Equal(t, "smtp.example.com", rs.SMTPHost)
	}

	bad := []RuntimeSettings{
		{SMTPHost: "smtp.example.com", SMTPFrom: "noreply@example.com", SMTPTLSMode: "ssl"},
		{SMTPHost: "smtp.example.com", SMTPFrom: "noreply@example.com", SMTPPort: 70000},
		{SMTPHost: "smtp.example.com:465", SMTPFrom: "noreply@example.com"},
		{SMTPHost: "smtp://smtp.example.com", SMTPFrom: "noreply@example.com"},
		{SMTPHost: "smtp.example.com"},
		{SMTPHost: "smtp.example.com", SMTPFrom: "not an address"},
	}
	for _, rs := range bad {
		require.Error(t, normalizeSMTPSettings(&rs), "%+v", rs)
	}

	off := RuntimeSettings{}
	require.NoError(t, normalizeSMTPSettings(&off), "an empty host turns email off")
	ipv6 := RuntimeSettings{SMTPHost: "::1", SMTPFrom: "noreply@example.com"}
	require.NoError(t, normalizeSMTPSettings(&ipv6))
}

func TestMailLang(t *testing.T) {
	require.Equal(t, "zh", mailLang("", "zh-CN,zh;q=0.9,en;q=0.8"))
	require.Equal(t, "en", mailLang("en-US,en;q=0.9,zh-CN;q=0.8"))
	require.Equal(t, "zh", mailLang("zh-TW"))
	require.Equal(t, "en", mailLang("en", "zh-CN"), "the first non-empty hint wins")
	require.Equal(t, "en", mailLang("", " "))
}

func TestAdminSendTestEmail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := startFakeSMTP(t, false)
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	owner := &ent.User{ID: 1, IsOwner: true, Email: "owner@example.com", PreferLanguage: "zh-CN"}

	router := gin.New()
	admin := router.Group("/admin", func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithUser(c.Request.Context(), owner))
		c.Next()
	})
	NewHandlers(svc).RegisterAdminRoutes(admin)
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/commercial/manage/smtp/test", strings.NewReader(body)))
		return w
	}

	w := post("")
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"code":"email_not_configured"`)

	ctx := contexts.WithUser(context.Background(), owner)
	_, err := svc.UpdateSettings(ctx, srv.settings())
	require.NoError(t, err)
	masked, err := svc.GetMaskedSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, secretMaskPlaceholder, masked.SMTPPassword)
	_, err = svc.UpdateSettings(ctx, *masked) // saving the masked form back keeps the password
	require.NoError(t, err)

	w = post("")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got := srv.next(t)
	require.Equal(t, "owner@example.com", got.to)
	require.Equal(t, "\x00mailer\x00s3cret-pass", got.auth)
	require.Equal(t, "AI 路由 测试邮件", got.subject, "zh template for a zh-CN owner")

	w = post(`{"to":"ops@example.com"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "ops@example.com", srv.next(t).to)

	logs, _, err := svc.Store().ListAuditLogs(context.Background(), "smtp.test", 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 2)
	require.Equal(t, owner.ID, logs[0].ActorUserID)
	require.NotContains(t, string(logs[0].Detail), "s3cret-pass")

	// A server that refuses delivery gives 502 with the failing SMTP stage.
	failing := startFakeSMTP(t, true)
	_, err = svc.UpdateSettings(ctx, failing.settings())
	require.NoError(t, err)
	w = post("")
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Contains(t, w.Body.String(), `"code":"email_send_failed"`)
	require.Contains(t, w.Body.String(), "smtp auth")
}
