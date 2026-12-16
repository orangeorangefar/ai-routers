package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
)

type AuthHandlersParams struct {
	fx.In

	AuthService   *biz.AuthService
	SignInLimiter *biz.SignInLimiter
	// SecondFactor is provided by the commercial module; nil keeps sign-in password-only.
	SecondFactor biz.SignInSecondFactor `name:"signin_second_factor" optional:"true"`
	// Captcha is provided by the commercial module; nil skips captcha verification.
	Captcha biz.SignInCaptcha `name:"signin_captcha" optional:"true"`
}

func NewAuthHandlers(params AuthHandlersParams) *AuthHandlers {
	return &AuthHandlers{
		AuthService:   params.AuthService,
		SignInLimiter: params.SignInLimiter,
		SecondFactor:  params.SecondFactor,
		Captcha:       params.Captcha,
	}
}

type AuthHandlers struct {
	AuthService   *biz.AuthService
	SignInLimiter *biz.SignInLimiter
	SecondFactor  biz.SignInSecondFactor
	Captcha       biz.SignInCaptcha
}

// SignInRequest 登录请求.
type SignInRequest struct {
	Email    string `json:"email"    binding:"required,email"`
	Password string `json:"password" binding:"required"`
	// TOTPCode or RecoveryCode answers the second factor when the account has one.
	TOTPCode       string `json:"totp_code,omitempty"`
	RecoveryCode   string `json:"recovery_code,omitempty"`
	TurnstileToken string `json:"turnstile_token,omitempty"`
}

// SignInResponse 登录响应.
type SignInResponse struct {
	User  *objects.UserInfo `json:"user"`
	Token string            `json:"token"`
}

type RefreshResponse struct {
	Token string `json:"token"`
}

// SignIn handles user authentication.
func (h *AuthHandlers) SignIn(c *gin.Context) {
	var (
		ctx = c.Request.Context()
		req SignInRequest
	)

	err := c.ShouldBindJSON(&req)
	if err != nil {
		JSONError(c, http.StatusBadRequest, errors.New("Invalid request format"))
		return
	}

	if h.Captcha != nil {
		if err := h.Captcha(ctx, c.ClientIP(), req.TurnstileToken); err != nil {
			if errors.Is(err, biz.ErrCaptchaFailed) {
				jsonErrorCode(c, http.StatusBadRequest, "captcha_failed", errors.New("Please complete the human verification and try again"))
				return
			}
			jsonErrorCode(c, http.StatusServiceUnavailable, "captcha_unavailable", errors.New("Human verification service is temporarily unavailable"))
			return
		}
	}

	attempt, wait := h.SignInLimiter.Begin(ctx, c.ClientIP(), req.Email)
	if wait > 0 {
		c.Header("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
		JSONError(c, http.StatusTooManyRequests, errors.New("Too many sign-in attempts, please try again later"))
		return
	}

	// Authenticate user
	user, err := h.AuthService.AuthenticateUser(ctx, req.Email, req.Password)
	if err != nil {
		// An OIDC-only account answers like a wrong password, so the status does not reveal it exists.
		if errors.Is(err, biz.ErrInvalidPassword) || errors.Is(err, biz.ErrOIDCLoginRequired) {
			JSONError(c, http.StatusUnauthorized, errors.New("Invalid email or password"))
			return
		}

		attempt.Cancel(ctx)
		JSONError(c, http.StatusInternalServerError, errors.New("Internal server error"))

		return
	}

	if h.SecondFactor != nil {
		switch err := h.SecondFactor(ctx, user, req.TOTPCode, req.RecoveryCode); {
		case err == nil:
		case errors.Is(err, biz.ErrSecondFactorRequired):
			// The first step of a two-step sign-in: the attempt stays out of the failure count, while
			// the failures before it stay counted.
			attempt.Cancel(ctx)
			jsonErrorCode(c, http.StatusUnauthorized, "mfa_required", errors.New("Two-factor authentication code required"))
			return
		case errors.Is(err, biz.ErrSecondFactorInvalid):
			jsonErrorCode(c, http.StatusUnauthorized, "mfa_invalid", errors.New("Invalid two-factor authentication code"))
			return
		default:
			attempt.Cancel(ctx)
			JSONError(c, http.StatusInternalServerError, errors.New("Internal server error"))
			return
		}
	}
	attempt.Succeeded(ctx)

	// Generate JWT token
	token, err := h.AuthService.GenerateJWTToken(ctx, user)
	if err != nil {
		JSONError(c, http.StatusInternalServerError, errors.New("Internal server error"))
		return
	}

	response := SignInResponse{
		User:  biz.ConvertUserToUserInfo(ctx, user),
		Token: token,
	}

	c.JSON(http.StatusOK, response)
}

func (h *AuthHandlers) Refresh(c *gin.Context) {
	authorization := c.GetHeader("Authorization")
	token, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok || strings.TrimSpace(token) == "" {
		JSONError(c, http.StatusUnauthorized, errors.New("Invalid authorization token"))
		return
	}

	refreshed, renewed, err := h.AuthService.RefreshJWTToken(c.Request.Context(), strings.TrimSpace(token), time.Now())
	if err != nil {
		if errors.Is(err, biz.ErrInvalidJWT) {
			JSONError(c, http.StatusUnauthorized, errors.New("Invalid authorization token"))
			return
		}

		JSONError(c, http.StatusInternalServerError, errors.New("Internal server error"))
		return
	}
	if !renewed {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, RefreshResponse{Token: refreshed})
}

// jsonErrorCode is JSONError with a machine-readable code next to the message.
func jsonErrorCode(c *gin.Context, status int, code string, err error) {
	_ = c.Error(err)
	c.JSON(status, objects.ErrorResponse{Error: objects.Error{Type: http.StatusText(status), Code: code, Message: err.Error()}})
}
