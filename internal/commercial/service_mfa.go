// 职责: 两步验证业务：查询状态、凭当前密码开通、提交首个验证码后启用并发放恢复码、停用、重新生成恢复码，以及密码登录的二次校验。
// 关联文件:
//   internal/commercial/store_mfa.go
//   internal/commercial/totp.go
//   internal/commercial/handlers_mfa.go
//   internal/server/biz/signin_second_factor.go
//   internal/server/api/auth.go
// 注意事项:
//   开通需要当前密码：拿到会话的人不能绑定自己的验证器把账号主人锁在外面；仅限 SSO 的账号没有密码，不能开通。
//   恢复码明文只出现在启用和重新生成的返回值里，库里只存哈希。
//   商业关闭时不提供登录钩子，登录与上游一致；读两步验证记录失败时登录报错，不能当成未开通放行。

package commercial

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

const defaultMFAIssuer = "AI Routers"

// mfaNow is the clock codes are checked against; tests move it to step through TOTP windows.
var mfaNow = time.Now

var (
	errMFAUnavailable    = errors.New("two-factor authentication requires the commercial module")
	errMFAAlreadyEnabled = errors.New("two-factor authentication is already enabled")
	errMFANotEnabled     = errors.New("two-factor authentication is not enabled")
	errMFASetupRequired  = errors.New("start two-factor setup first")
	errMFAInvalidCode    = errors.New("invalid two-factor code")
	errWrongPassword     = errors.New("current password is incorrect")
	errSSOOnlyAccount    = errors.New("this account signs in with SSO only and has no password to protect")
	errMFATooManyTries   = errors.New("too many password attempts, please try again later")
)

// MFAStatus is what GET /admin/commercial/mfa returns.
type MFAStatus struct {
	Enabled                bool       `json:"enabled"`
	Pending                bool       `json:"pending"`
	EnabledAt              *time.Time `json:"enabled_at"`
	RecoveryCodesRemaining int        `json:"recovery_codes_remaining"`
}

// MFASetup is the secret of a pending setup, for the authenticator app.
type MFASetup struct {
	Secret     string `json:"secret"`
	OTPAuthURI string `json:"otpauth_uri"`
}

func (s *Service) MFAStatus(ctx context.Context, userID int) (MFAStatus, error) {
	m, err := s.store.GetUserMFA(ctx, userID)
	if errors.Is(err, ErrNotFound) {
		return MFAStatus{}, nil
	}
	if err != nil {
		return MFAStatus{}, err
	}
	if m.EnabledAt == nil {
		return MFAStatus{Pending: true}, nil
	}
	return MFAStatus{
		Enabled:                true,
		EnabledAt:              m.EnabledAt,
		RecoveryCodesRemaining: lo.CountBy(m.RecoveryCodes, func(c recoveryCode) bool { return !c.Used }),
	}, nil
}

// BeginMFASetup checks the current password and stores a new pending secret; MFA stays off until EnableMFA.
func (s *Service) BeginMFASetup(ctx context.Context, u *ent.User, password string) (*MFASetup, error) {
	if err := s.checkPassword(ctx, u, password); err != nil {
		return nil, err
	}
	secret, err := newTOTPSecret()
	if err != nil {
		return nil, err
	}
	sealed, err := s.secrets.Encrypt(secret)
	if err != nil {
		return nil, err
	}
	saved, err := s.store.SaveUserMFASetup(ctx, u.ID, sealed, mfaNow().UTC())
	if err != nil {
		return nil, err
	}
	if !saved {
		return nil, errMFAAlreadyEnabled
	}
	return &MFASetup{Secret: secret, OTPAuthURI: totpURI(s.mfaIssuer(ctx), u.Email, secret)}, nil
}

// EnableMFA turns the pending setup on once code proves the app holds its secret, and returns the
// recovery codes, which are never shown again.
func (s *Service) EnableMFA(ctx context.Context, userID int, code string) ([]string, error) {
	m, err := s.store.GetUserMFA(ctx, userID)
	if errors.Is(err, ErrNotFound) {
		return nil, errMFASetupRequired
	}
	if err != nil {
		return nil, err
	}
	if m.EnabledAt != nil {
		return nil, errMFAAlreadyEnabled
	}
	secret, err := s.secrets.Decrypt(m.SecretEnc)
	if err != nil {
		return nil, err
	}
	now := mfaNow().UTC()
	step, ok := matchTOTP(secret, code, now, m.LastUsedStep)
	if !ok {
		return nil, errMFAInvalidCode
	}
	codes, stored, err := newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	enabled, err := s.store.EnableUserMFA(ctx, userID, m.SecretEnc, step, stored, now)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, errMFASetupRequired // setup restarted or finished meanwhile
	}
	return codes, nil
}

// DisableMFA needs the current password and one of the second factors. It returns which factor was used.
func (s *Service) DisableMFA(ctx context.Context, u *ent.User, password, code, recoveryCode string) (string, error) {
	m, err := s.enabledMFA(ctx, u.ID)
	if err != nil {
		return "", err
	}
	if err := s.checkPassword(ctx, u, password); err != nil {
		return "", err
	}
	method, err := s.consumeSecondFactor(ctx, m, code, recoveryCode)
	if err != nil {
		return "", err
	}
	_, err = s.store.DeleteUserMFA(ctx, u.ID)
	return method, err
}

// RegenerateRecoveryCodes replaces every recovery code once code checks out.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, userID int, code string) ([]string, error) {
	m, err := s.enabledMFA(ctx, userID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(code) == "" {
		return nil, errMFAInvalidCode
	}
	if _, err := s.consumeSecondFactor(ctx, m, code, ""); err != nil {
		return nil, err
	}
	codes, stored, err := newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	replaced, err := s.store.ReplaceRecoveryCodes(ctx, userID, stored, mfaNow().UTC())
	if err != nil {
		return nil, err
	}
	if !replaced {
		return nil, errMFANotEnabled // disabled meanwhile
	}
	return codes, nil
}

// provideSignInSecondFactor is the fx value signin_second_factor; nil with the commercial module off.
func provideSignInSecondFactor(svc *Service) biz.SignInSecondFactor {
	if !svc.cfg.Enabled {
		return nil
	}
	return svc.VerifySignInSecondFactor
}

// VerifySignInSecondFactor is the second step of a password sign-in for users with MFA enabled:
// totpCode is checked when given, otherwise recoveryCode, and either is used up on success.
func (s *Service) VerifySignInSecondFactor(ctx context.Context, u *ent.User, totpCode, recoveryCode string) error {
	m, err := s.store.GetUserMFA(ctx, u.ID)
	if errors.Is(err, ErrNotFound) || (err == nil && m.EnabledAt == nil) {
		return nil
	}
	if err != nil {
		log.Error(ctx, "sign-in second factor: failed to load two-factor settings", log.Int("user_id", u.ID), log.Cause(err))
		return err
	}
	if strings.TrimSpace(totpCode) == "" && strings.TrimSpace(recoveryCode) == "" {
		return biz.ErrSecondFactorRequired
	}
	_, err = s.consumeSecondFactor(ctx, m, totpCode, recoveryCode)
	if errors.Is(err, errMFAInvalidCode) {
		return biz.ErrSecondFactorInvalid
	}
	if err != nil {
		log.Error(ctx, "sign-in second factor: check failed", log.Int("user_id", u.ID), log.Cause(err))
	}
	return err
}

func (s *Service) enabledMFA(ctx context.Context, userID int) (*UserMFA, error) {
	m, err := s.store.GetUserMFA(ctx, userID)
	if errors.Is(err, ErrNotFound) || (err == nil && m.EnabledAt == nil) {
		return nil, errMFANotEnabled
	}
	return m, err
}

// consumeSecondFactor checks code, or recoveryCode when code is empty, against an enabled record and
// uses it up: a TOTP step cannot be replayed and a recovery code works once, also across concurrent
// requests. It returns "totp" or "recovery_code".
func (s *Service) consumeSecondFactor(ctx context.Context, m *UserMFA, code, recoveryCode string) (string, error) {
	now := mfaNow().UTC()
	if strings.TrimSpace(code) != "" {
		secret, err := s.secrets.Decrypt(m.SecretEnc)
		if err != nil {
			return "", err
		}
		step, ok := matchTOTP(secret, code, now, m.LastUsedStep)
		if !ok {
			return "", errMFAInvalidCode
		}
		consumed, err := s.store.ConsumeTOTPStep(ctx, m.UserID, step, now)
		if err != nil {
			return "", err
		}
		if !consumed {
			return "", errMFAInvalidCode // a concurrent request used this step first
		}
		return "totp", nil
	}
	codes := slices.Clone(m.RecoveryCodes)
	if !useRecoveryCode(codes, recoveryCode) {
		return "", errMFAInvalidCode
	}
	consumed, err := s.store.ConsumeRecoveryCode(ctx, m, codes, now)
	if err != nil {
		return "", err
	}
	if !consumed {
		return "", errMFAInvalidCode // a concurrent request changed the codes first
	}
	return "recovery_code", nil
}

// checkPassword re-runs the sign-in password check for u, so it costs the same bcrypt work.
func (s *Service) checkPassword(ctx context.Context, u *ent.User, password string) error {
	if s.authService == nil {
		return errors.New("auth service is not configured")
	}
	if err := s.authService.VerifyAccountPassword(ctx, u, password); err != nil {
		switch {
		case errors.Is(err, biz.ErrOIDCLoginRequired):
			return errSSOOnlyAccount
		case errors.Is(err, biz.ErrTooManyPasswordAttempts):
			return errMFATooManyTries
		default:
			return errWrongPassword
		}
	}
	return nil
}

func (s *Service) mfaIssuer(ctx context.Context) string {
	if rs, err := s.GetSettings(ctx); err == nil && strings.TrimSpace(rs.BrandName) != "" {
		return strings.TrimSpace(rs.BrandName)
	}
	return defaultMFAIssuer
}
