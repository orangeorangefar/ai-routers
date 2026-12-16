// 职责: 实现按 IP 限流的公开自助注册：按注册模式与邮箱验证码放行，创建用户与个人项目，初始化钱包赠金与邀请关系，并签发 JWT。
// 关联文件:
//   internal/commercial/handlers_register.go
//   internal/commercial/store_wallet.go
//   internal/commercial/ratelimit.go
//   internal/server/biz/auth.go
//   internal/server/biz/project.go
// 注意事项:
//   用户自助注册在 authz.RunWithSystemBypass 下同时创建 AxonHub User 与个人 Project，保证注册后立即可建 API Key。
//   钱包与赠金在 Ent 事务提交之后另行写入，不在同一事务内。
//   限流器出错时 CheckRegisterRateLimit 告警并返回错误，调用方一律 503，不放行注册。
//   按 IP 计数时 IPv6 按 /64 计（biz.ClientIPBucket），在同一 /64 里换地址绕不过限流。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
)

var (
	ErrRegistrationDisabled = errors.New("public self-registration is disabled")
	ErrEmailAlreadyExists   = errors.New("an account with this email already exists")
	ErrRateLimited          = errors.New("too many registration attempts from this IP, please try again later")
	// ErrRateLimiterUnavailable rejects sign-ups while the rate limiter cannot be checked.
	ErrRateLimiterUnavailable = errors.New("registration is temporarily unavailable, please retry shortly")
)

// CheckRegisterRateLimit limits public self-registration attempts per client IP.
func (s *Service) CheckRegisterRateLimit(ctx context.Context, clientIP string) (bool, time.Duration, error) {
	if s.rateLimiter == nil {
		return true, 0, nil
	}
	limit := s.cfg.RegisterRateLimitPerHour
	if limit <= 0 {
		limit = 5
	}
	ip := biz.ClientIPBucket(strings.TrimSpace(clientIP))
	if ip == "" {
		ip = "unknown"
	}
	allowed, retryAfter, err := s.rateLimiter.Allow(ctx, "register:"+ip, limit, time.Hour)
	if err != nil {
		// Callers fail closed: without the limiter, sign-ups (and their welcome credit) are unbounded.
		s.alerter.Notify(ctx, "rate_limiter_unavailable", "register", map[string]any{"error": err.Error()})
		return false, 0, err
	}
	return allowed, retryAfter, nil
}

type RegisterInput struct {
	Email          string `json:"email" binding:"required,email"`
	Password       string `json:"password" binding:"required,min=7"`
	FirstName      string `json:"firstName" binding:"required"`
	LastName       string `json:"lastName"`
	PreferLanguage string `json:"preferLanguage"`
	InviteCode     string `json:"inviteCode"`
	// EmailCode is the code from POST /commercial/public/email-code; required when email_verification_required is on.
	EmailCode string `json:"emailCode"`
	// TurnstileToken is required when Turnstile is on.
	TurnstileToken string `json:"turnstileToken"`
	// LegalVersions optionally holds the terms and privacy versions the sign-up form showed, e.g.
	// {"terms":2,"privacy":1}; an older one fails with ErrLegalOutdated instead of being recorded as accepted.
	LegalVersions map[string]int `json:"legalVersions"`
}

type RegisterResult struct {
	User   *objects.UserInfo `json:"user"`
	Token  string            `json:"token"`
	Wallet *Wallet           `json:"wallet"`
}

// RegisterUser creates an AxonHub user, provisions a dedicated personal Project with owner scopes,
// initializes their Commercial Wallet + welcome bonus + optional inviter link, and returns a live JWT.
func (s *Service) RegisterUser(ctx context.Context, input RegisterInput) (*RegisterResult, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	mode := s.registrationMode(rs)
	if mode == RegistrationClosed {
		return nil, ErrRegistrationDisabled
	}

	if err := checkNewPassword(input.Password); err != nil {
		return nil, err
	}
	if err := s.verifyCaptcha(ctx, rs, input.TurnstileToken); err != nil {
		return nil, err
	}
	email := normalizeEmail(input.Email)
	firstName := strings.TrimSpace(input.FirstName)
	lastName := strings.TrimSpace(input.LastName)
	if lastName == "" {
		lastName = "-"
	}
	preferLang := strings.TrimSpace(input.PreferLanguage)
	if preferLang == "" {
		preferLang = "zh-CN"
	}

	var invitedBy *int
	inviteCode := strings.TrimSpace(input.InviteCode)
	if mode == RegistrationInviteOnly && inviteCode == "" {
		return nil, ErrInviteCodeRequired
	}
	if inviteCode != "" && !strings.HasPrefix(strings.ToUpper(inviteCode), "CLOSED") {
		inviterID, err := s.store.FindUserIDByInviteCode(ctx, inviteCode)
		switch {
		case err == nil && inviterID > 0:
			active, actErr := s.accountActive(ctx, inviterID)
			if actErr != nil {
				return nil, actErr
			}
			if active {
				invitedBy = &inviterID
			} else if mode == RegistrationInviteOnly {
				return nil, ErrInvalidInviteCode
			}
		case mode != RegistrationInviteOnly:
			// Open sign-up ignores an unknown invite code, as before.
		case err == nil || errors.Is(err, ErrNotFound):
			return nil, ErrInvalidInviteCode
		default:
			return nil, err
		}
	} else if inviteCode != "" && mode == RegistrationInviteOnly {
		return nil, ErrInvalidInviteCode
	}

	legalLocale := mailLang(preferLang)
	legalVersions, err := s.currentRegistrationLegal(ctx, legalLocale, input.LegalVersions)
	if err != nil {
		return nil, err
	}

	// Spend the code last among the checks so a bad invite code does not cost a new email, and before the
	// existence check so the answer for a taken email cannot be told apart without the mailbox.
	if rs.EmailVerificationRequired {
		if err := s.store.ConsumeEmailCode(ctx, email, EmailPurposeRegister, strings.TrimSpace(input.EmailCode), emailCodeMaxAttempts); err != nil {
			return nil, err
		}
	}

	var createdUser *ent.User
	err = authz.RunWithSystemBypassVoid(ctx, "commercial-self-register", func(bctx context.Context) error {
		tx, txErr := s.entClient.BeginTx(bctx, nil)
		if txErr != nil {
			return fmt.Errorf("begin register tx: %w", txErr)
		}
		committed := false
		defer func() {
			if !committed {
				_ = tx.Rollback()
			}
		}()

		txCtx := ent.NewContext(ent.NewTxContext(bctx, tx), tx.Client())

		exists, err := tx.User.Query().Where(user.EmailEqualFold(email)).Exist(txCtx)
		if err != nil {
			return err
		}
		if exists {
			return ErrEmailAlreadyExists
		}

		hashed, err := biz.HashPassword(input.Password)
		if err != nil {
			return err
		}

		u, err := tx.User.Create().
			SetEmail(email).
			SetPassword(hashed).
			SetFirstName(firstName).
			SetLastName(lastName).
			SetPreferLanguage(preferLang).
			SetIsOwner(false).
			Save(txCtx)
		if err != nil {
			if ent.IsConstraintError(err) {
				return ErrEmailAlreadyExists
			}
			return err
		}

		// Create a dedicated personal project owned by the newly registered user inside the same transaction.
		projCtx := contexts.WithUser(txCtx, u)
		projName := fmt.Sprintf("Personal-%d", u.ID)
		if _, err := s.projectService.CreateProject(projCtx, ent.CreateProjectInput{
			Name:        projName,
			Description: lo.ToPtr("Personal workspace"), // project descriptions show up in shared views; keep the email out
		}); err != nil {
			return fmt.Errorf("create personal project: %w", err)
		}

		// Reload user with projects & roles for JWT/UserInfo conversion.
		createdUser, err = tx.User.Query().
			Where(user.IDEQ(u.ID)).
			WithRoles().
			WithProjectUsers(func(q *ent.UserProjectQuery) {
				q.WithProject()
			}).
			Only(txCtx)
		if err != nil {
			return err
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit register tx: %w", err)
		}
		committed = true
		return nil
	})
	if err != nil {
		return nil, err
	}

	s.recordRegistrationLegal(ctx, createdUser.ID, legalLocale, legalVersions)

	wallet, err := s.store.EnsureWallet(ctx, createdUser.ID, rs.WelcomeCreditMicroUSD, invitedBy)
	if err != nil {
		return nil, err
	}

	token, err := authz.RunWithSystemBypass(ctx, "commercial-register-jwt", func(bctx context.Context) (string, error) {
		return s.authService.GenerateJWTToken(bctx, createdUser)
	})
	if err != nil {
		return nil, err
	}

	userInfo := biz.ConvertUserToUserInfo(ctx, createdUser)
	return &RegisterResult{
		User:   userInfo,
		Token:  token,
		Wallet: wallet,
	}, nil
}
