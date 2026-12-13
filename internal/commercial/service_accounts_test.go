// 职责: 测试邮箱验证码：一次性与次数上限、限流预算、注册必须带码、已注册邮箱不暴露账号（改发提醒邮件、注册返回通用错误）。
// 关联文件:
//   internal/commercial/service_accounts.go
//   internal/commercial/store_accounts.go
//   internal/commercial/service_register.go

package commercial

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
)

// newAccountsService returns a Service on an in-memory Ent database with the biz services that
// registration, password reset and JWT checks use.
func newAccountsService(t *testing.T, cfg Config) (*Service, *ent.Client) {
	t.Helper()
	client := enttest.NewEntClient(t, "sqlite3", fmt.Sprintf("file:%s-ent?mode=memory&_fk=1", t.Name()))
	t.Cleanup(func() { _ = client.Close() })

	cacheCfg := xcache.Config{Mode: xcache.ModeMemory}
	system := biz.NewSystemService(biz.SystemServiceParams{CacheConfig: cacheCfg, Ent: client})
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	require.NoError(t, system.SetSecretKey(ctx, "accounts-test-secret"))
	users := biz.NewUserService(biz.UserServiceParams{CacheConfig: cacheCfg, Ent: client})
	auth := biz.NewAuthService(biz.AuthServiceParams{SystemService: system, UserService: users, Ent: client})
	projects := biz.NewProjectService(biz.ProjectServiceParams{CacheConfig: cacheCfg, Ent: client})
	return NewService(cfg, newTestStore(t), nil, client, auth, projects, system, ""), client
}

// saveSettings applies changes to the current settings through UpdateSettings.
func saveSettings(t *testing.T, svc *Service, change func(rs *RuntimeSettings)) {
	t.Helper()
	rs, err := svc.GetSettings(context.Background())
	require.NoError(t, err)
	change(rs)
	_, err = svc.UpdateSettings(context.Background(), *rs)
	require.NoError(t, err)
}

func enableSMTP(srv *fakeSMTP) func(rs *RuntimeSettings) {
	return func(rs *RuntimeSettings) {
		smtp := srv.settings()
		rs.SMTPHost, rs.SMTPPort, rs.SMTPUsername, rs.SMTPPassword = smtp.SMTPHost, smtp.SMTPPort, smtp.SMTPUsername, smtp.SMTPPassword
		rs.SMTPFrom, rs.SMTPTLSMode = smtp.SMTPFrom, smtp.SMTPTLSMode
	}
}

var sixDigits = regexp.MustCompile(`\b\d{6}\b`)

func codeFrom(t *testing.T, m fakeMail) string {
	t.Helper()
	code := sixDigits.FindString(m.body)
	require.NotEmpty(t, code, "no code in %q", m.body)
	return code
}

func registerInput(email, code string) RegisterInput {
	return RegisterInput{Email: email, Password: "password-123", FirstName: "Test", PreferLanguage: "en", EmailCode: code}
}

func TestEmailCode_SingleUseLatestOnlyAndAttemptLimit(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	const email, purpose = "a@example.com", EmailPurposeRegister

	code, err := store.CreateEmailCode(ctx, email, purpose, "1.2.3.4", time.Minute)
	require.NoError(t, err)
	require.Len(t, code, 6)
	require.ErrorIs(t, store.ConsumeEmailCode(ctx, email, "reset_password", code, 5), ErrInvalidEmailCode, "codes are bound to their purpose")
	require.ErrorIs(t, store.ConsumeEmailCode(ctx, "b@example.com", purpose, code, 5), ErrInvalidEmailCode, "and to their email")
	require.NoError(t, store.ConsumeEmailCode(ctx, email, purpose, code, 5))
	require.ErrorIs(t, store.ConsumeEmailCode(ctx, email, purpose, code, 5), ErrInvalidEmailCode, "single use")

	older, err := store.CreateEmailCode(ctx, email, purpose, "", time.Minute)
	require.NoError(t, err)
	newer, err := store.CreateEmailCode(ctx, email, purpose, "", time.Minute)
	require.NoError(t, err)
	if older != newer {
		require.ErrorIs(t, store.ConsumeEmailCode(ctx, email, purpose, older, 5), ErrInvalidEmailCode, "a resend voids the older code")
	}
	for range 5 {
		require.ErrorIs(t, store.ConsumeEmailCode(ctx, email, purpose, "abcdef", 5), ErrInvalidEmailCode)
	}
	require.ErrorIs(t, store.ConsumeEmailCode(ctx, email, purpose, newer, 5), ErrInvalidEmailCode, "5 wrong guesses burn the code")

	expired, err := store.CreateEmailCode(ctx, email, purpose, "", -time.Second)
	require.NoError(t, err)
	require.ErrorIs(t, store.ConsumeEmailCode(ctx, email, purpose, expired, 5), ErrInvalidEmailCode)
}

func TestEmailCode_ConcurrentGuessesStayWithinLimit(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	code, err := store.CreateEmailCode(ctx, "a@example.com", EmailPurposeRegister, "", time.Minute)
	require.NoError(t, err)

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = store.ConsumeEmailCode(ctx, "a@example.com", EmailPurposeRegister, "wrong!", 5)
		}()
	}
	wg.Wait()
	var attempts int
	require.NoError(t, store.db.QueryRow(`SELECT attempts FROM commercial_email_codes`).Scan(&attempts))
	require.Equal(t, 5, attempts)
	require.ErrorIs(t, store.ConsumeEmailCode(ctx, "a@example.com", EmailPurposeRegister, code, 5), ErrInvalidEmailCode)
}

type recordingLimiter struct {
	mu      sync.Mutex
	budgets []rateBudget
}

func (r *recordingLimiter) Allow(_ context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.budgets = append(r.budgets, rateBudget{key, limit, window})
	return true, 0, nil
}

func TestRequestEmailCode_RateLimits(t *testing.T) {
	srv := startFakeSMTP(t, false)
	svc, _ := newAccountsService(t, DefaultConfig())
	saveSettings(t, svc, enableSMTP(srv))
	saveSettings(t, svc, func(rs *RuntimeSettings) { rs.EmailVerificationRequired = true })
	ctx := context.Background()
	req := EmailCodeRequest{Email: "New@Example.com", Purpose: EmailPurposeRegister}

	rec := &recordingLimiter{}
	svc.SetRateLimiter(rec)
	require.NoError(t, svc.RequestEmailCode(ctx, req, "9.9.9.9", ""))
	require.Equal(t, []rateBudget{
		{"email-code:ip:9.9.9.9", 20, time.Hour},
		{"email-code:email:new@example.com", 1, time.Minute},
		{"email-code:email-hour:new@example.com", 5, time.Hour},
	}, rec.budgets)

	svc.SetRateLimiter(NewMemoryRateLimiter())
	require.NoError(t, svc.RequestEmailCode(ctx, req, "1.1.1.1", ""))
	var rl *RateLimitError
	require.ErrorAs(t, svc.RequestEmailCode(ctx, req, "2.2.2.2", ""), &rl, "one code per email per minute")
	require.Positive(t, rl.RetryAfter)

	for i := range 19 {
		require.NoError(t, svc.RequestEmailCode(ctx, EmailCodeRequest{Email: fmt.Sprintf("u%d@example.com", i), Purpose: EmailPurposeRegister}, "1.1.1.1", ""))
	}
	require.ErrorAs(t, svc.RequestEmailCode(ctx, EmailCodeRequest{Email: "u99@example.com", Purpose: EmailPurposeRegister}, "1.1.1.1", ""), &rl, "20 per IP per hour")
	svc.acct.deliveries.Wait()
}

func TestRequestEmailCode_Policy(t *testing.T) {
	srv := startFakeSMTP(t, false)
	svc, _ := newAccountsService(t, DefaultConfig())
	ctx := context.Background()
	req := EmailCodeRequest{Email: "a@example.com", Purpose: EmailPurposeRegister}

	_, err := svc.UpdateSettings(ctx, RuntimeSettings{EmailVerificationRequired: true})
	require.ErrorIs(t, err, ErrInvalidInput, "verification needs SMTP")

	saveSettings(t, svc, enableSMTP(srv))
	require.ErrorIs(t, svc.RequestEmailCode(ctx, req, "", ""), ErrEmailVerificationDisabled)

	saveSettings(t, svc, func(rs *RuntimeSettings) { rs.EmailVerificationRequired, rs.AllowSelfRegistration = true, false })
	require.ErrorIs(t, svc.RequestEmailCode(ctx, req, "", ""), ErrRegistrationDisabled)

	cfg := DefaultConfig()
	cfg.Enabled = false
	disabled := NewService(cfg, newTestStore(t), nil, nil, nil, nil, nil, "")
	require.ErrorIs(t, disabled.RequestEmailCode(ctx, req, "", ""), ErrCommercialDisabled)
}

func TestRegistrationRequiresEmailCodeWhenVerificationIsOn(t *testing.T) {
	srv := startFakeSMTP(t, false)
	svc, client := newAccountsService(t, DefaultConfig())
	saveSettings(t, svc, enableSMTP(srv))
	saveSettings(t, svc, func(rs *RuntimeSettings) { rs.EmailVerificationRequired = true })
	ctx := context.Background()

	require.NoError(t, svc.RequestEmailCode(ctx, EmailCodeRequest{Email: "New@Example.com", Purpose: EmailPurposeRegister, Language: "zh-CN"}, "1.1.1.1", ""))
	m := srv.next(t)
	require.Equal(t, "new@example.com", m.to)
	require.Contains(t, m.subject, "注册验证码")
	code := codeFrom(t, m)

	_, err := svc.RegisterUser(ctx, registerInput("new@example.com", ""))
	require.ErrorIs(t, err, ErrInvalidEmailCode)
	res, err := svc.RegisterUser(ctx, registerInput("NEW@example.com", code))
	require.NoError(t, err)
	require.NotEmpty(t, res.Token)
	require.Equal(t, 1, client.User.Query().CountX(authz.WithTestBypass(ctx)))

	_, err = svc.RegisterUser(ctx, registerInput("other@example.com", code))
	require.ErrorIs(t, err, ErrInvalidEmailCode, "a code only works for its own email")
}

func TestEmailCodeForRegisteredEmailSendsNoticeNotCode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := startFakeSMTP(t, false)
	svc, _ := newAccountsService(t, DefaultConfig())
	saveSettings(t, svc, enableSMTP(srv))
	ctx := context.Background()
	_, err := svc.RegisterUser(ctx, RegisterInput{Email: "taken@example.com", Password: "password-123", FirstName: "T", PreferLanguage: "zh-CN"})
	require.NoError(t, err)
	saveSettings(t, svc, func(rs *RuntimeSettings) { rs.EmailVerificationRequired = true })

	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group(""))
	ask := func(email string) (int, string) {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/commercial/public/email-code",
			strings.NewReader(`{"email":"`+email+`","purpose":"register"}`)))
		return w.Code, w.Body.String()
	}

	takenStatus, takenBody := ask("taken@example.com")
	freeStatus, freeBody := ask("free@example.com")
	require.Equal(t, http.StatusOK, takenStatus)
	require.Equal(t, freeStatus, takenStatus)
	require.Equal(t, freeBody, takenBody, "the response must not reveal which email is registered")

	svc.acct.deliveries.Wait()
	byRecipient := map[string]fakeMail{}
	for range 2 {
		m := srv.next(t)
		byRecipient[m.to] = m
	}
	require.Contains(t, byRecipient["taken@example.com"].subject, "注册提醒", "the account owner gets a notice in their language")
	require.False(t, sixDigits.MatchString(byRecipient["taken@example.com"].body), "and no code")
	require.Regexp(t, sixDigits, byRecipient["free@example.com"].body)

	_, err = svc.RegisterUser(ctx, registerInput("taken@example.com", "000000"))
	require.ErrorIs(t, err, ErrInvalidEmailCode)
}

func TestRegisterExistingEmailGetsGenericError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, _ := newAccountsService(t, DefaultConfig())
	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group(""))
	register := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/commercial/auth/register",
			strings.NewReader(`{"email":"dup@example.com","password":"password-123","firstName":"D"}`)))
		return w
	}

	require.Equal(t, http.StatusCreated, register().Code)
	w := register()
	require.Equal(t, http.StatusBadRequest, w.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, "registration_failed", body["code"])
	require.NotContains(t, body["error"], "exists")
}
