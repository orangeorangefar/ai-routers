// 职责: 实现邮箱验证码的申请（限流后异步发信）、凭验证码重置密码、生效注册模式与登录注册页配置，并提供按邮箱查找账号、密码规则等账户线共用逻辑。
// 关联文件:
//   internal/commercial/store_accounts.go
//   internal/commercial/mailer.go
//   internal/commercial/captcha.go
//   internal/commercial/service_register.go
//   internal/commercial/handlers_accounts.go
// 注意事项:
//   allow_self_registration=false 或 commercial.enabled=false 时，不论 registration_mode 是什么都视为关闭注册。
//   auth-config 在商业模式关闭时也回 200，前端（hooks/use-tenant.ts）只靠其中的 commercial_enabled 判断商业模式。
//   申请接口的响应不能随账号是否存在而变化：查账号、写验证码、发信都在后台 goroutine 里做，失败只记日志并告警。
//   已注册邮箱申请注册验证码时改发「你已有账号」邮件，不发验证码；找回密码时未注册或已停用的邮箱什么都不发。
//   限流走 Service.rateLimiter（多副本需配 Redis 才全局生效）；限流器出错时拒绝发信，避免被用来轰炸邮箱。按 IP 的计数 IPv6 按 /64 计。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

const (
	RegistrationOpen       = "open"
	RegistrationInviteOnly = "invite_only"
	RegistrationClosed     = "closed"

	EmailPurposeRegister      = "register"
	EmailPurposeResetPassword = "reset_password"

	emailCodeTTL               = 10 * time.Minute
	emailCodeMaxAttempts       = 5
	emailCodeResendInterval    = time.Minute
	emailCodeEmailLimitPerHour = 5
	emailCodeIPLimitPerHour    = 20
)

var (
	ErrCommercialDisabled        = errors.New("commercial features are disabled")
	ErrInviteCodeRequired        = errors.New("an invite code is required to sign up")
	ErrInvalidInviteCode         = errors.New("invalid invite code")
	ErrInvalidEmailCode          = errors.New("invalid or expired email verification code")
	ErrEmailVerificationDisabled = errors.New("email verification is not enabled")
)

// accountsState is the account work stream's per-Service runtime state.
type accountsState struct {
	deliveries    sync.WaitGroup // background email deliveries
	revocations   revocationCache
	announcements announcementCache
	moderation    atomic.Pointer[moderationRuleSet]
}

// registrationMode is the effective sign-up policy: commercial.enabled=false and
// allow_self_registration=false each close sign-up, whatever registration_mode says.
func (s *Service) registrationMode(rs *RuntimeSettings) string {
	switch {
	case !s.cfg.Enabled || !rs.AllowSelfRegistration || rs.RegistrationMode == RegistrationClosed:
		return RegistrationClosed
	case rs.RegistrationMode == RegistrationInviteOnly:
		return RegistrationInviteOnly
	}
	return RegistrationOpen
}

// RateLimitError reports an exhausted request budget; RetryAfter feeds the Retry-After header.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string { return "too many requests, please try again later" }

func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

// checkRateLimits applies each (key, limit, window) budget in order. Limiter failures are returned
// as errors: callers that send email must not fail open.
func (s *Service) checkRateLimits(ctx context.Context, budgets ...rateBudget) error {
	for _, b := range budgets {
		allowed, retryAfter, err := s.rateLimiter.Allow(ctx, b.key, b.limit, b.window)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrRateLimiterUnavailable, err)
		}
		if !allowed {
			return &RateLimitError{RetryAfter: retryAfter}
		}
	}
	return nil
}

type rateBudget struct {
	key    string
	limit  int
	window time.Duration
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// findUserByEmail returns the one user whose email matches case-insensitively, or nil when there is
// none or the match is ambiguous (accounts created outside the commercial flow keep their casing).
func (s *Service) findUserByEmail(ctx context.Context, email string) (*ent.User, error) {
	if s.entClient == nil {
		return nil, nil
	}
	users, err := authz.RunWithSystemBypass(ctx, "commercial-find-user-by-email", func(bctx context.Context) ([]*ent.User, error) {
		return s.entClient.User.Query().Where(user.EmailEqualFold(email)).Limit(2).All(bctx)
	})
	if err != nil || len(users) != 1 {
		return nil, err
	}
	return users[0], nil
}

// EmailCodeRequest is the body of POST /commercial/public/email-code.
type EmailCodeRequest struct {
	Email    string `json:"email" binding:"required,email,max=254"`
	Purpose  string `json:"purpose" binding:"required,oneof=register reset_password"`
	Language string `json:"language"`
	// TurnstileToken is required when Turnstile is on.
	TurnstileToken string `json:"turnstile_token"`
}

// RequestEmailCode checks the policy and rate limits, then emails a code in the background.
// The result never depends on whether the email has an account.
func (s *Service) RequestEmailCode(ctx context.Context, req EmailCodeRequest, clientIP, acceptLanguage string) error {
	if !s.cfg.Enabled {
		return ErrCommercialDisabled
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return err
	}
	email := normalizeEmail(req.Email)
	if req.Purpose == EmailPurposeRegister {
		if s.registrationMode(rs) == RegistrationClosed {
			return ErrRegistrationDisabled
		}
		if !rs.EmailVerificationRequired {
			return ErrEmailVerificationDisabled
		}
	}
	if !smtpConfigured(rs) {
		return ErrEmailNotConfigured
	}
	// Before the limits, so requests without a solved captcha cannot use up someone's email budget.
	if err := s.verifyCaptcha(ctx, rs, req.TurnstileToken); err != nil {
		return err
	}
	if err := s.checkRateLimits(ctx,
		rateBudget{"email-code:ip:" + biz.ClientIPBucket(clientIP), emailCodeIPLimitPerHour, time.Hour},
		rateBudget{"email-code:email:" + email, 1, emailCodeResendInterval},
		rateBudget{"email-code:email-hour:" + email, emailCodeEmailLimitPerHour, time.Hour},
	); err != nil {
		return err
	}

	s.acct.deliveries.Add(1)
	go s.deliverEmailCode(context.WithoutCancel(ctx), rs, email, req.Purpose, clientIP, req.Language, acceptLanguage)
	return nil
}

// deliverEmailCode looks up the account and sends the mail for purpose: a code, an "account exists"
// notice for sign-up, or nothing for a reset of an unknown or deactivated account.
func (s *Service) deliverEmailCode(ctx context.Context, rs *RuntimeSettings, email, purpose, ip, reqLang, acceptLang string) {
	defer s.acct.deliveries.Done()
	defer func() {
		if r := recover(); r != nil {
			log.Error(ctx, "commercial email code delivery panicked", log.Any("panic", r))
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout+10*time.Second)
	defer cancel()

	fail := func(stage string, err error) {
		log.Error(ctx, "commercial email code delivery failed", log.String("purpose", purpose), log.String("stage", stage), log.Cause(err))
		s.Alerter().Notify(ctx, "email_delivery_failed", stage, map[string]any{"purpose": purpose, "error": err.Error()})
	}

	u, err := s.findUserByEmail(ctx, email)
	if err != nil {
		fail("lookup_user", err)
		return
	}

	var m Mail
	switch {
	case purpose == EmailPurposeRegister && u != nil:
		// Do not reveal the account to the requester; tell the owner instead.
		m = renderMail(rs, mailAccountExists, mailLang(reqLang, u.PreferLanguage, acceptLang), u.Email, nil)
	case purpose == EmailPurposeResetPassword && (u == nil || u.Status != user.StatusActivated || s.isRestrictedToOIDC(ctx, u)):
		return
	default:
		code, err := s.store.CreateEmailCode(ctx, email, purpose, ip, emailCodeTTL)
		if err != nil {
			fail("store_code", err)
			return
		}
		kind, lang := mailRegisterCode, mailLang(reqLang, acceptLang)
		if purpose == EmailPurposeResetPassword {
			kind, lang = mailResetCode, mailLang(reqLang, u.PreferLanguage, acceptLang)
		}
		m = renderMail(rs, kind, lang, email, map[string]string{
			"code": code, "minutes": strconv.Itoa(int(emailCodeTTL / time.Minute)),
		})
	}
	if err := sendSMTP(ctx, rs, m); err != nil {
		fail("smtp", err)
	}
}

// checkNewPassword applies upstream's rule (at least 7 characters) plus bcrypt's 72-byte limit, and
// refuses the OIDC-only marker, which HashPassword would store as is.
func checkNewPassword(password string) error {
	switch {
	case utf8.RuneCountInString(password) < 7:
		return fmt.Errorf("%w: password must be at least 7 characters", ErrInvalidInput)
	case len(password) > 72:
		return fmt.Errorf("%w: password must be at most 72 bytes", ErrInvalidInput)
	case password == biz.OIDC_ONLY_PLACEHOLDER:
		return fmt.Errorf("%w: this password is not allowed", ErrInvalidInput)
	}
	return nil
}

// ResetPasswordInput is the body of POST /commercial/auth/reset-password.
type ResetPasswordInput struct {
	Email          string `json:"email" binding:"required,email,max=254"`
	Code           string `json:"code" binding:"required"`
	NewPassword    string `json:"new_password" binding:"required"`
	TurnstileToken string `json:"turnstile_token"`
}

// ResetPassword sets a new password for the account that received the reset code.
func (s *Service) ResetPassword(ctx context.Context, in ResetPasswordInput) error {
	if !s.cfg.Enabled {
		return ErrCommercialDisabled
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return err
	}
	// Password reset is off without SMTP (auth-config says so): answer like the code request, not "invalid code".
	if !smtpConfigured(rs) {
		return ErrEmailNotConfigured
	}
	if err := checkNewPassword(in.NewPassword); err != nil {
		return err
	}
	if err := s.verifyCaptcha(ctx, rs, in.TurnstileToken); err != nil {
		return err
	}
	email := normalizeEmail(in.Email)
	if err := s.store.ConsumeEmailCode(ctx, email, EmailPurposeResetPassword, strings.TrimSpace(in.Code), emailCodeMaxAttempts); err != nil {
		return err
	}
	u, err := s.findUserByEmail(ctx, email)
	if err != nil {
		return err
	}
	if u == nil || u.Status != user.StatusActivated || s.isRestrictedToOIDC(ctx, u) {
		// The account was removed, deactivated, or restricted to OIDC-only after the code was sent.
		return ErrInvalidEmailCode
	}
	err = authz.RunWithSystemBypassVoid(ctx, "commercial-reset-password", func(bctx context.Context) error {
		return s.authService.UserService.ResetPassword(bctx, u.ID, in.NewPassword)
	})
	if err != nil {
		return err
	}
	if s.authService != nil {
		s.authService.ClearSignInLockout(ctx, email, clientIPFromContext(ctx))
	}
	log.Info(ctx, "commercial password reset", log.Int("user_id", u.ID))
	return nil
}

func (s *Service) isRestrictedToOIDC(ctx context.Context, u *ent.User) bool {
	if u == nil || s.authService == nil || s.authService.OIDCService == nil {
		return false
	}
	return s.authService.OIDCService.IsUserRestrictedToOIDC(ctx, u)
}

// AuthConfig is returned by GET /commercial/public/auth-config for the sign-up, sign-in and password reset pages,
// and tells the web app whether commercial mode is on: the route answers either way.
type AuthConfig struct {
	CommercialEnabled         bool   `json:"commercial_enabled"`
	RegistrationMode          string `json:"registration_mode"` // open | invite_only | closed
	EmailVerificationRequired bool   `json:"email_verification_required"`
	PasswordResetEnabled      bool   `json:"password_reset_enabled"`
	TurnstileEnabled          bool   `json:"turnstile_enabled"`
	TurnstileSiteKey          string `json:"turnstile_site_key"`
}

func (s *Service) GetAuthConfig(ctx context.Context) (*AuthConfig, error) {
	if !s.cfg.Enabled {
		return &AuthConfig{RegistrationMode: RegistrationClosed}, nil
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	out := &AuthConfig{
		CommercialEnabled:         true,
		RegistrationMode:          s.registrationMode(rs),
		EmailVerificationRequired: rs.EmailVerificationRequired,
		PasswordResetEnabled:      smtpConfigured(rs),
		TurnstileEnabled:          captchaEnabled(rs),
	}
	if out.TurnstileEnabled {
		out.TurnstileSiteKey = rs.TurnstileSiteKey
	}
	return out, nil
}
