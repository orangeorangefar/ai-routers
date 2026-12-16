package biz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/fx"
	"golang.org/x/crypto/bcrypt"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/log"
)

const OIDC_ONLY_PLACEHOLDER = "!OIDC_SSO_ONLY!"

const (
	AdminSessionIdle    = 30 * 24 * time.Hour
	AdminSessionMaximum = 90 * 24 * time.Hour
	AdminSessionRenewal = 7 * 24 * time.Hour
)

// unknownUserPasswordHash is a fixed hash at the cost HashPassword uses, compared when no account matches.
var unknownUserPasswordHash = sync.OnceValue(func() []byte {
	hash, _ := bcrypt.GenerateFromPassword([]byte("axonhub-unknown-user"), bcrypt.DefaultCost)
	return hash
})

// HashPassword hashes a password using bcrypt.
func HashPassword(password string) (string, error) {
	if password == OIDC_ONLY_PLACEHOLDER {
		return OIDC_ONLY_PLACEHOLDER, nil
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("failed to hash password: %w", err)
	}

	return hex.EncodeToString(hashedPassword), nil
}

// VerifyPassword verifies a password against a hash.
func VerifyPassword(hashedPassword, password string) error {
	if hashedPassword == OIDC_ONLY_PLACEHOLDER {
		return ErrOIDCLoginRequired
	}

	decodedHashedPassword, err := hex.DecodeString(hashedPassword)
	if err != nil {
		return fmt.Errorf("failed to decode hashed password: %w", err)
	}

	return bcrypt.CompareHashAndPassword(decodedHashedPassword, []byte(password))
}

type AuthServiceParams struct {
	fx.In

	SystemService *SystemService
	APIKeyService *APIKeyService
	UserService   *UserService
	OIDCService   *OIDCService
	SignInLimiter *SignInLimiter `optional:"true"`
	Ent           *ent.Client
	AllowNoAuth   bool `name:"allow_no_auth"`
}

func NewAuthService(params AuthServiceParams) *AuthService {
	return &AuthService{
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		SystemService: params.SystemService,
		APIKeyService: params.APIKeyService,
		UserService:   params.UserService,
		OIDCService:   params.OIDCService,
		AllowNoAuth:   params.AllowNoAuth,
		signInLimiter: params.SignInLimiter,
	}
}

type AuthService struct {
	*AbstractService

	SystemService *SystemService
	APIKeyService *APIKeyService
	UserService   *UserService
	OIDCService   *OIDCService
	AllowNoAuth   bool
	signInLimiter *SignInLimiter

	// SessionValidator, when set, can reject a signed and unexpired JWT session, for example one revoked
	// after a password change. authTime is the token's auth_time, zero for tokens that predate the
	// claim. Return an error wrapping ErrInvalidJWT for a rejected session; other errors are server
	// failures. Install it before the server starts serving.
	SessionValidator func(ctx context.Context, userID int, authTime time.Time) error
}

type sessionAuthTimeKey struct{}

// WithSessionAuthTime records the auth_time of the JWT session that authenticated the request.
func WithSessionAuthTime(ctx context.Context, authTime time.Time) context.Context {
	return context.WithValue(ctx, sessionAuthTimeKey{}, authTime)
}

// SessionAuthTime returns the auth_time recorded by WithSessionAuthTime, if any.
func SessionAuthTime(ctx context.Context) (time.Time, bool) {
	authTime, ok := ctx.Value(sessionAuthTimeKey{}).(time.Time)
	return authTime, ok && !authTime.IsZero()
}

// GenerateSecretKey generates a random secret key for JWT.
func GenerateSecretKey() (string, error) {
	bytes := make([]byte, 32) // 256 bits

	_, err := rand.Read(bytes)
	if err != nil {
		return "", fmt.Errorf("failed to generate random bytes: %w", err)
	}

	return hex.EncodeToString(bytes), nil
}

// GenerateJWTToken generates a JWT token for a user.
func (s *AuthService) GenerateJWTToken(ctx context.Context, user *ent.User) (string, error) {
	now := time.Now()
	return s.GenerateJWTTokenAt(ctx, user, now, now)
}

func (s *AuthService) GenerateJWTTokenAt(ctx context.Context, user *ent.User, now, authTime time.Time) (string, error) {
	secretKey, err := authz.RunWithSystemBypass(ctx, "auth-get-secret-key", func(bypassCtx context.Context) (string, error) {
		return s.SystemService.SecretKey(bypassCtx)
	})
	if err != nil {
		return "", fmt.Errorf("failed to get secret key: %w", err)
	}
	expiresAt := now.Add(AdminSessionIdle)
	maximumExpiresAt := authTime.Add(AdminSessionMaximum)
	if expiresAt.After(maximumExpiresAt) {
		expiresAt = maximumExpiresAt
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":   user.ID,
		"iat":       now.Unix(),
		"auth_time": authTime.Unix(),
		"exp":       expiresAt.Unix(),
	})

	tokenString, err := token.SignedString([]byte(secretKey))
	if err != nil {
		return "", fmt.Errorf("failed to generate token: %w", err)
	}

	return tokenString, nil
}

// AuthenticateUser authenticates a user with email and password.
func (s *AuthService) AuthenticateUser(
	ctx context.Context,
	email, password string,
) (*ent.User, error) {
	u, err := authz.RunWithSystemBypass(ctx, "auth-lookup", func(bypassCtx context.Context) (*ent.User, error) {
		client := s.entFromContext(bypassCtx)

		u, err := client.User.Query().
			Where(user.EmailEQ(email)).
			Where(user.StatusEQ(user.StatusActivated)).
			WithRoles().
			Only(bypassCtx)
		if !ent.IsNotFound(err) {
			return u, err
		}

		// Commercial sign-up and password reset store emails in lower case. Accept another casing
		// only when it names exactly one active account, so legacy mixed-case duplicates stay exact.
		matches, foldErr := client.User.Query().
			Where(user.EmailEqualFold(email)).
			Where(user.StatusEQ(user.StatusActivated)).
			WithRoles().
			Limit(2).
			All(bypassCtx)
		if foldErr != nil {
			return nil, foldErr
		}
		if len(matches) == 1 {
			return matches[0], nil
		}

		return nil, err
	})
	if err != nil {
		if ent.IsNotFound(err) {
			// Do a real account's bcrypt work so response time does not tell which emails exist.
			_ = bcrypt.CompareHashAndPassword(unknownUserPasswordHash(), []byte(password))
			return nil, fmt.Errorf("invalid email or password: %w", ErrInvalidPassword)
		}

		log.Error(ctx, "failed to get user", log.Cause(err))

		return nil, ErrInternal
	}

	// OIDC-only accounts have no password to check; the same bcrypt work keeps them as slow as the rest.
	if s.OIDCService != nil && s.OIDCService.IsUserRestrictedToOIDC(ctx, u) {
		_ = bcrypt.CompareHashAndPassword(unknownUserPasswordHash(), []byte(password))
		return nil, ErrOIDCLoginRequired
	}

	err = VerifyPassword(u.Password, password)
	if err != nil {
		if errors.Is(err, ErrOIDCLoginRequired) {
			_ = bcrypt.CompareHashAndPassword(unknownUserPasswordHash(), []byte(password))
		}
		return nil, fmt.Errorf("invalid email or password %w", ErrInvalidPassword)
	}

	log.Debug(ctx, "user authenticated", log.Int("user_id", u.ID))

	return u, nil
}

// ErrTooManyPasswordAttempts reports that an account's password checks are locked for a while.
var ErrTooManyPasswordAttempts = errors.New("too many password attempts, please try again later")

// VerifyAccountPassword checks a signed-in user's current password, for example before a password
// change. Failures count per account against the sign-in budget, so a stolen session cannot be used
// to guess the password; once over it, ErrTooManyPasswordAttempts is returned without checking.
func (s *AuthService) VerifyAccountPassword(ctx context.Context, u *ent.User, password string) error {
	attempt, wait := s.signInLimiter.BeginAccount(ctx, u.ID)
	if wait > 0 {
		return fmt.Errorf("%w: retry in %s", ErrTooManyPasswordAttempts, wait.Round(time.Second))
	}
	if err := VerifyPassword(u.Password, password); err != nil {
		return err
	}
	attempt.Succeeded(ctx)
	return nil
}

// ClearSignInLockout clears sign-in rate limit counters for email (and optional trusted-network IP pair).
func (s *AuthService) ClearSignInLockout(ctx context.Context, email, clientIP string) {
	if s.signInLimiter != nil {
		s.signInLimiter.ClearEmail(ctx, email, clientIP)
	}
}

// AuthenticateJWTToken validates a JWT token and returns the user.
func (s *AuthService) AuthenticateJWTToken(ctx context.Context, tokenString string) (*ent.User, error) {
	u, _, err := s.AuthenticateJWTSession(ctx, tokenString)
	return u, err
}

// AuthenticateJWTSession validates a JWT token and returns the user and the session's auth_time, which
// is zero for tokens that predate the claim.
func (s *AuthService) AuthenticateJWTSession(ctx context.Context, tokenString string) (*ent.User, time.Time, error) {
	claims, err := s.parseJWTClaims(ctx, tokenString)
	if err != nil {
		return nil, time.Time{}, err
	}
	authTime, ok := jwtTimeClaim(claims, "auth_time")
	if ok && !time.Now().Before(authTime.Add(AdminSessionMaximum)) {
		return nil, time.Time{}, fmt.Errorf("%w: maximum session age exceeded", ErrInvalidJWT)
	}

	userID, ok := claims["user_id"].(float64)
	if !ok {
		return nil, time.Time{}, fmt.Errorf("%w: invalid token claims", ErrInvalidJWT)
	}

	u, err := authz.RunWithSystemBypass(ctx, "auth-lookup", func(bypassCtx context.Context) (*ent.User, error) {
		return s.UserService.GetUserByID(bypassCtx, int(userID))
	})
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%w: failed to get user: %w", ErrInvalidJWT, err)
	}
	if u.Status != user.StatusActivated {
		return nil, time.Time{}, fmt.Errorf("%w: user not activated", ErrInvalidJWT)
	}
	if s.SessionValidator != nil {
		if err := s.SessionValidator(ctx, u.ID, authTime); err != nil {
			return nil, time.Time{}, err
		}
	}
	return u, authTime, nil
}

func (s *AuthService) parseJWTClaims(ctx context.Context, tokenString string) (jwt.MapClaims, error) {
	secretKey, err := authz.RunWithSystemBypass(ctx, "auth-get-secret-key", func(bypassCtx context.Context) (string, error) {
		return s.SystemService.SecretKey(bypassCtx)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get secret key: %w", err)
	}

	token, err := jwt.Parse(tokenString, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("%w: unexpected signing method: %v", ErrInvalidJWT, token.Header["alg"])
		}

		return []byte(secretKey), nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: failed to parse jwt token: %w", ErrInvalidJWT, err)
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("%w: invalid token", ErrInvalidJWT)
	}
	return claims, nil
}

func (s *AuthService) RefreshJWTToken(ctx context.Context, tokenString string, now time.Time) (string, bool, error) {
	claims, err := s.parseJWTClaims(ctx, tokenString)
	if err != nil {
		return "", false, err
	}
	expiresAt, ok := jwtTimeClaim(claims, "exp")
	if !ok || expiresAt.Sub(now) >= AdminSessionRenewal {
		return "", false, nil
	}
	authTime, ok := jwtTimeClaim(claims, "auth_time")
	if !ok {
		return "", false, nil
	}
	if !now.Before(authTime.Add(AdminSessionMaximum)) {
		return "", false, fmt.Errorf("%w: maximum session age exceeded", ErrInvalidJWT)
	}
	if !now.Add(AdminSessionIdle).Before(authTime.Add(AdminSessionMaximum)) && !expiresAt.Before(authTime.Add(AdminSessionMaximum)) {
		return "", false, nil
	}
	userID, ok := claims["user_id"].(float64)
	if !ok {
		return "", false, fmt.Errorf("%w: invalid token claims", ErrInvalidJWT)
	}
	authenticatedUser, err := authz.RunWithSystemBypass(ctx, "auth-lookup", func(bypassCtx context.Context) (*ent.User, error) {
		return s.UserService.GetUserByID(bypassCtx, int(userID))
	})
	if err != nil {
		if ent.IsNotFound(err) {
			return "", false, fmt.Errorf("%w: failed to get user: %w", ErrInvalidJWT, err)
		}
		return "", false, fmt.Errorf("failed to get user: %w", err)
	}
	if authenticatedUser.Status != user.StatusActivated {
		return "", false, fmt.Errorf("%w: user not activated", ErrInvalidJWT)
	}
	if s.SessionValidator != nil {
		if err := s.SessionValidator(ctx, authenticatedUser.ID, authTime); err != nil {
			return "", false, err
		}
	}
	refreshed, err := s.GenerateJWTTokenAt(ctx, authenticatedUser, now, authTime)
	if err != nil {
		return "", false, err
	}
	return refreshed, true, nil
}

func jwtTimeClaim(claims jwt.MapClaims, name string) (time.Time, bool) {
	value, ok := claims[name].(float64)
	if !ok || value <= 0 {
		return time.Time{}, false
	}
	return time.Unix(int64(value), 0), true
}

func (s *AuthService) AuthenticateAPIKey(ctx context.Context, key string) (*ent.APIKey, error) {
	apiKey, err := authz.RunWithSystemBypass(ctx, "auth-lookup", func(bypassCtx context.Context) (*ent.APIKey, error) {
		return s.APIKeyService.GetAPIKey(bypassCtx, key)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get api key: %w", err)
	}

	if apiKey.Status != apikey.StatusEnabled {
		return nil, fmt.Errorf("api key not enabled: %w", ErrInvalidAPIKey)
	}

	proj, err := apiKey.Project(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get api key project: %w", err)
	}

	if proj == nil || proj.Status != project.StatusActive {
		return nil, fmt.Errorf("api key project not valid: %w", ErrInvalidAPIKey)
	}

	if apiKey.Type == apikey.TypeNoauth {
		return nil, fmt.Errorf("noauth api key is only available when api auth is disabled: %w", ErrInvalidAPIKey)
	}

	return apiKey, nil
}

func (s *AuthService) AuthenticateNoAuth(ctx context.Context) (*ent.APIKey, error) {
	if !s.AllowNoAuth {
		return nil, fmt.Errorf("%w: API key required", ErrInvalidAPIKey)
	}

	apiKey, err := authz.RunWithSystemBypass(ctx, "auth-noauth", func(bypassCtx context.Context) (*ent.APIKey, error) {
		return s.APIKeyService.EnsureNoAuthAPIKey(bypassCtx)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to ensure noauth api key: %w", err)
	}

	if apiKey.Status != apikey.StatusEnabled {
		return nil, fmt.Errorf("api key not enabled: %w", ErrInvalidAPIKey)
	}

	proj, err := apiKey.Project(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get api key project: %w", err)
	}

	if proj == nil || proj.Status != project.StatusActive {
		return nil, fmt.Errorf("api key project not valid: %w", ErrInvalidAPIKey)
	}

	return apiKey, nil
}
