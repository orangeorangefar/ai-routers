// 职责: 实现邮箱验证码的申请（限流后异步发信）与校验，并提供按邮箱查找账号等账户线共用逻辑。
// 关联文件:
//   internal/commercial/store_accounts.go
//   internal/commercial/mailer.go
//   internal/commercial/service_register.go
//   internal/commercial/handlers_accounts.go
// 注意事项:
//   申请接口的响应不能随账号是否存在而变化：查账号、写验证码、发信都在后台 goroutine 里做，失败只记日志并告警。
//   已注册邮箱申请注册验证码时改发「你已有账号」邮件，不发验证码。
//   限流走 Service.rateLimiter（多副本需配 Redis 才全局生效）；限流器出错时拒绝发信，避免被用来轰炸邮箱。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/log"
)

const (
	EmailPurposeRegister = "register"

	emailCodeTTL               = 10 * time.Minute
	emailCodeMaxAttempts       = 5
	emailCodeResendInterval    = time.Minute
	emailCodeEmailLimitPerHour = 5
	emailCodeIPLimitPerHour    = 20
)

var (
	ErrCommercialDisabled        = errors.New("commercial features are disabled")
	ErrInvalidEmailCode          = errors.New("invalid or expired email verification code")
	ErrEmailVerificationDisabled = errors.New("email verification is not enabled")
)

// accountsState is the account work stream's per-Service runtime state.
type accountsState struct {
	deliveries sync.WaitGroup // background email deliveries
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
			return fmt.Errorf("rate limiter: %w", err)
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
	Purpose  string `json:"purpose" binding:"required,oneof=register"`
	Language string `json:"language"`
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
		if !rs.AllowSelfRegistration {
			return ErrRegistrationDisabled
		}
		if !rs.EmailVerificationRequired {
			return ErrEmailVerificationDisabled
		}
	}
	if !smtpConfigured(rs) {
		return ErrEmailNotConfigured
	}
	if err := s.checkRateLimits(ctx,
		rateBudget{"email-code:ip:" + clientIP, emailCodeIPLimitPerHour, time.Hour},
		rateBudget{"email-code:email:" + email, 1, emailCodeResendInterval},
		rateBudget{"email-code:email-hour:" + email, emailCodeEmailLimitPerHour, time.Hour},
	); err != nil {
		return err
	}

	s.acct.deliveries.Add(1)
	go s.deliverEmailCode(context.WithoutCancel(ctx), rs, email, req.Purpose, clientIP, []string{req.Language, acceptLanguage})
	return nil
}

func (s *Service) deliverEmailCode(ctx context.Context, rs *RuntimeSettings, email, purpose, ip string, langHints []string) {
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
	if purpose == EmailPurposeRegister && u != nil {
		// Do not reveal the account to the requester; tell the owner instead.
		m = renderMail(rs, mailAccountExists, mailLang(append([]string{u.PreferLanguage}, langHints...)...), u.Email, nil)
	} else {
		code, err := s.store.CreateEmailCode(ctx, email, purpose, ip, emailCodeTTL)
		if err != nil {
			fail("store_code", err)
			return
		}
		m = renderMail(rs, mailRegisterCode, mailLang(langHints...), email, map[string]string{
			"code": code, "minutes": strconv.Itoa(int(emailCodeTTL / time.Minute)),
		})
	}
	if err := sendSMTP(ctx, rs, m); err != nil {
		fail("smtp", err)
	}
}
