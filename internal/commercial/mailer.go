// 职责: 用标准库 net/smtp 发送中英双语纯文本邮件（STARTTLS / 隐式 TLS / 明文），并提供管理端测试邮件与 SMTP 设置校验。
// 关联文件:
//   internal/commercial/models.go
//   internal/commercial/service_settings.go
//   internal/commercial/handlers_accounts.go
// 注意事项:
//   不要在数据库事务里发邮件：SMTP 往返可能长达数秒，SQLite 单连接池下会卡住所有商业写入。
//   net/smtp 的 PlainAuth 只在 TLS 或 localhost 连接上发送凭据，tls_mode=none 配用户名连外部主机会报错，这是有意保留的保护。
//   只支持 AUTH PLAIN；只接受 LOGIN 的服务器（如 Office 365）需要另加一个 smtp.Auth 实现。

package commercial

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

const (
	smtpTLSStartTLS = "starttls"
	smtpTLSImplicit = "tls"
	smtpTLSNone     = "none"

	smtpTimeout = 20 * time.Second
)

var (
	ErrEmailNotConfigured = errors.New("email delivery is not configured: set smtp_host and smtp_from first")
	ErrEmailSendFailed    = errors.New("email send failed")
)

// Mail is one plain-text email.
type Mail struct {
	To      string
	Subject string
	Body    string
}

func smtpConfigured(rs *RuntimeSettings) bool {
	return rs.SMTPHost != "" && rs.SMTPFrom != ""
}

// normalizeSMTPSettings trims the SMTP settings, fills the port for the TLS mode, and rejects values
// that cannot work. An empty smtp_host turns email off and leaves the other fields as they are.
func normalizeSMTPSettings(rs *RuntimeSettings) error {
	rs.SMTPHost = strings.TrimSpace(rs.SMTPHost)
	rs.SMTPUsername = strings.TrimSpace(rs.SMTPUsername)
	rs.SMTPFrom = strings.TrimSpace(rs.SMTPFrom)
	if rs.SMTPHost == "" {
		return nil
	}
	if strings.ContainsAny(rs.SMTPHost, " \t\r\n/@") || (strings.Contains(rs.SMTPHost, ":") && net.ParseIP(rs.SMTPHost) == nil) {
		return errors.New("smtp_host must be a bare host name or IP, without scheme or port")
	}
	rs.SMTPTLSMode = strings.ToLower(strings.TrimSpace(rs.SMTPTLSMode))
	if rs.SMTPTLSMode == "" {
		rs.SMTPTLSMode = smtpTLSStartTLS
	}
	defaultPort := map[string]int{smtpTLSStartTLS: 587, smtpTLSImplicit: 465, smtpTLSNone: 25}[rs.SMTPTLSMode]
	if defaultPort == 0 {
		return errors.New("smtp_tls_mode must be starttls, tls or none")
	}
	if rs.SMTPPort == 0 {
		rs.SMTPPort = defaultPort
	}
	if rs.SMTPPort < 1 || rs.SMTPPort > 65535 {
		return errors.New("smtp_port must be between 1 and 65535")
	}
	if rs.SMTPFrom == "" {
		return errors.New("smtp_from is required when smtp_host is set")
	}
	if _, err := mail.ParseAddress(rs.SMTPFrom); err != nil {
		return fmt.Errorf("invalid smtp_from: %w", err)
	}
	return nil
}

// sendSMTP delivers m with the SMTP settings in rs. Delivery errors wrap ErrEmailSendFailed, name the
// failed SMTP stage, and never contain the password.
func sendSMTP(ctx context.Context, rs *RuntimeSettings, m Mail) error {
	if !smtpConfigured(rs) {
		return ErrEmailNotConfigured
	}
	from, err := mail.ParseAddress(rs.SMTPFrom)
	if err != nil {
		return fmt.Errorf("%w: invalid smtp_from: %w", ErrEmailSendFailed, err)
	}
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return fmt.Errorf("%w: invalid recipient: %w", ErrInvalidInput, err)
	}
	if err := smtpDialog(ctx, rs, from.Address, to.Address, buildMessage(from, to, m.Subject, m.Body, time.Now())); err != nil {
		return fmt.Errorf("%w: %w", ErrEmailSendFailed, err)
	}
	return nil
}

func smtpDialog(ctx context.Context, rs *RuntimeSettings, from, to string, msg []byte) error {
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
	defer cancel()

	addr := net.JoinHostPort(rs.SMTPHost, strconv.Itoa(rs.SMTPPort))
	tlsConfig := &tls.Config{ServerName: rs.SMTPHost, MinVersion: tls.VersionTLS12}
	var (
		conn net.Conn
		err  error
	)
	if rs.SMTPTLSMode == smtpTLSImplicit {
		conn, err = (&tls.Dialer{Config: tlsConfig}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("smtp connect %s: %w", addr, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	c, err := smtp.NewClient(conn, rs.SMTPHost)
	if err != nil {
		return fmt.Errorf("smtp greeting: %w", err)
	}
	defer c.Close()

	if rs.SMTPTLSMode == smtpTLSStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("smtp starttls: server does not offer STARTTLS, use smtp_tls_mode tls or none")
		}
		if err := c.StartTLS(tlsConfig); err != nil {
			return fmt.Errorf("smtp starttls: %w", err)
		}
	}
	if rs.SMTPUsername != "" {
		if err := c.Auth(smtp.PlainAuth("", rs.SMTPUsername, rs.SMTPPassword, rs.SMTPHost)); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	if err := c.Rcpt(to); err != nil {
		return fmt.Errorf("smtp RCPT TO: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	_ = c.Quit() // the server accepted the message; a failed QUIT does not unsend it
	return nil
}

// buildMessage renders a UTF-8 text/plain message. The subject is RFC 2047 encoded, so a brand name
// with CR/LF cannot inject headers; the addresses come from mail.ParseAddress.
func buildMessage(from, to *mail.Address, subject, body string, now time.Time) []byte {
	var b bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	domain := from.Address[strings.LastIndexByte(from.Address, '@')+1:]

	header("From", from.String())
	header("To", to.String())
	header("Subject", mime.BEncoding.Encode("UTF-8", subject))
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", "<"+hex.EncodeToString(id)+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", `text/plain; charset="UTF-8"`)
	header("Content-Transfer-Encoding", "base64")
	b.WriteString("\r\n")
	enc := base64.StdEncoding.EncodeToString([]byte(body))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return b.Bytes()
}

type mailKind string

const (
	mailSMTPTest      mailKind = "smtp_test"
	mailRegisterCode  mailKind = "register_code"
	mailAccountExists mailKind = "account_exists"
	mailResetCode     mailKind = "reset_code"
)

// mailTemplates maps kind → language → {subject, body}. {brand}, {code} and {minutes} are replaced when rendering.
var mailTemplates = map[mailKind]map[string][2]string{
	mailSMTPTest: {
		"zh": {"{brand} 测试邮件", "这是一封来自 {brand} 的测试邮件。收到它说明 SMTP 设置可以正常发信。"},
		"en": {"{brand} test email", "This is a test email from {brand}. If you received it, the SMTP settings work."},
	},
	mailRegisterCode: {
		"zh": {"{brand} 注册验证码", "你的注册验证码是：{code}\n\n验证码 {minutes} 分钟内有效。如果不是你本人操作，请忽略这封邮件。"},
		"en": {"{brand} verification code", "Your verification code is: {code}\n\nIt expires in {minutes} minutes. If you did not request it, ignore this email."},
	},
	mailResetCode: {
		"zh": {"{brand} 重置密码验证码", "你正在重置 {brand} 账号的密码，验证码是：{code}\n\n验证码 {minutes} 分钟内有效。重置成功后，所有已登录的设备都需要重新登录。如果不是你本人操作，请忽略这封邮件，你的密码不会改变。"},
		"en": {"{brand} password reset code", "Your {brand} password reset code is: {code}\n\nIt expires in {minutes} minutes. After the reset, every signed-in device has to sign in again. If you did not request it, ignore this email and your password stays the same."},
	},
	mailAccountExists: {
		"zh": {"{brand} 注册提醒", "有人尝试用这个邮箱注册 {brand}，但这个邮箱已经有账号了。\n\n如果是你本人，请直接登录；忘记密码可以在登录页找回。如果不是你本人操作，请忽略这封邮件。"},
		"en": {"{brand} sign-up attempt", "Someone tried to sign up for {brand} with this email address, but it already has an account.\n\nIf this was you, sign in instead, or reset your password from the sign-in page. If it was not you, ignore this email."},
	},
}

// mailLang returns "zh" or "en" from the first non-empty language hint: a user's prefer_language,
// a request field, or an Accept-Language header (only its first tag counts).
func mailLang(hints ...string) string {
	for _, h := range hints {
		tag, _, _ := strings.Cut(strings.TrimSpace(h), ",")
		tag = strings.ToLower(strings.TrimSpace(tag))
		if tag == "" {
			continue
		}
		if strings.HasPrefix(tag, "zh") {
			return "zh"
		}
		return "en"
	}
	return "en"
}

func renderMail(rs *RuntimeSettings, kind mailKind, lang, to string, vars map[string]string) Mail {
	brand := rs.BrandName
	if lang == "zh" && strings.TrimSpace(rs.BrandNameZh) != "" {
		brand = rs.BrandNameZh
	}
	pairs := []string{"{brand}", brand}
	for k, v := range vars {
		pairs = append(pairs, "{"+k+"}", v)
	}
	r := strings.NewReplacer(pairs...)
	tpl := mailTemplates[kind][lang]
	return Mail{To: to, Subject: r.Replace(tpl[0]), Body: r.Replace(tpl[1])}
}

// SendTestEmail sends the SMTP test email with the saved settings and records the attempt in the audit log.
func (s *Service) SendTestEmail(ctx context.Context, to, lang string) error {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return err
	}
	if !smtpConfigured(rs) {
		return ErrEmailNotConfigured
	}
	err = sendSMTP(ctx, rs, renderMail(rs, mailSMTPTest, lang, to, nil))
	s.Audit(ctx, "smtp.test", "smtp", rs.SMTPHost, map[string]any{"to": to, "ok": err == nil})
	return err
}
