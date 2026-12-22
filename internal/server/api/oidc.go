package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

type OIDCHandlers struct {
	oidc          *biz.OIDCService
	auth          *biz.AuthService
	signInLimiter *biz.SignInLimiter
	secondFactor  biz.SignInSecondFactor
	publicURL     string
}

var errOIDCPublicURLRequired = errors.New("server.public_url must be configured when OIDC is enabled")

type OIDCHandlerParams struct {
	fx.In

	OIDCService   *biz.OIDCService
	AuthService   *biz.AuthService
	SignInLimiter *biz.SignInLimiter     `optional:"true"`
	SecondFactor  biz.SignInSecondFactor `name:"signin_second_factor" optional:"true"`
	PublicURL     string                 `name:"public_url"`
}

func NewOIDCHandlers(params OIDCHandlerParams) *OIDCHandlers {
	if params.OIDCService.CountProviders() > 0 && params.PublicURL == "" {
		log.Warn(contexts.WithUser(context.Background(), &ent.User{IsOwner: true}), "OIDC is enabled but server.public_url is not configured. This is insecure and can lead to Host header injection attacks in production.")
	}

	return &OIDCHandlers{
		oidc:          params.OIDCService,
		auth:          params.AuthService,
		signInLimiter: params.SignInLimiter,
		secondFactor:  params.SecondFactor,
		publicURL:     params.PublicURL,
	}
}

func (h *OIDCHandlers) RegisterRoutes(r gin.IRouter) {
	group := r.Group("/oidc")
	group.GET("/providers", h.GetProviders)
	group.GET("/authorize/:provider", h.GetAuthorizeURL)
	group.GET("/callback", h.Callback)
	group.GET("/callback/:provider", h.Callback)
	group.POST("/exchange", h.Exchange)
}

func (h *OIDCHandlers) GetProviders(c *gin.Context) {
	ctx := c.Request.Context()

	// Try to extract user from Authorization header if present for is_linked check
	authHeader := c.GetHeader("Authorization")
	if token, ok := strings.CutPrefix(authHeader, "Bearer "); ok {
		if u, err := h.auth.AuthenticateJWTToken(ctx, token); err == nil {
			ctx = contexts.WithUser(ctx, u)
		}
	}

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"data": h.oidc.GetProviders(ctx),
	})
}

func (h *OIDCHandlers) GetAuthorizeURL(c *gin.Context) {
	provider := c.Param("provider")
	if provider == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Provider is required"})
		return
	}

	baseURL, err := h.getBaseURL(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	authURL, state, err := h.oidc.GetAuthorizeURL(c.Request.Context(), provider, baseURL)
	if err != nil {
		log.Error(c.Request.Context(), "oidc authorize url failed", log.String("provider", provider), log.Cause(err))
		_ = c.Error(err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
		return
	}

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"data": gin.H{
			"url":   authURL,
			"state": state,
		},
	})
}

func (h *OIDCHandlers) GetLinkAuthorizeURL(c *gin.Context) {
	provider := c.Param("provider")
	if provider == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Provider is required"})
		return
	}

	// This assumes the route is protected by AuthMiddleware so contexts.GetUser should succeed.
	user, ok := contexts.GetUser(c.Request.Context())
	if !ok || user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	userID := user.ID

	baseURL, err := h.getBaseURL(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	authURL, state, err := h.oidc.GetLinkAuthorizeURL(c.Request.Context(), provider, baseURL, userID)
	if err != nil {
		log.Error(c.Request.Context(), "oidc link authorize url failed", log.String("provider", provider), log.Cause(err))
		_ = c.Error(err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
		return
	}

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"data": gin.H{
			"url":   authURL,
			"state": state,
		},
	})
}

func (h *OIDCHandlers) Callback(c *gin.Context) {
	provider := c.Param("provider")
	if provider == "" {
		if h.oidc.CountProviders() == 1 {
			// If only one provider, we don't need the parameter
			providers := h.oidc.GetProviders(c.Request.Context())
			if len(providers) > 0 {
				provider = providers[0].ID
			}
		}

		if provider == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Provider is required"})
			return
		}
	}

	code := c.Query("code")
	state := c.Query("state")
	errorDesc := c.Query("error")

	if errorDesc != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": c.Query("error_description")})
		return
	}

	if code == "" || state == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Code and state are required"})
		return
	}

	baseURL, err := h.getBaseURL(c.Request.Context())
	if err != nil {
		log.Error(c.Request.Context(), "oidc callback base url invalid", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "OIDC public URL is not configured"})
		return
	}

	exchangeCode, intent, err := h.oidc.Callback(c.Request.Context(), provider, code, state, baseURL)
	if err != nil {
		log.Warn(c.Request.Context(), "oidc callback failed", log.String("provider", provider), log.Cause(err))
		desc := err.Error()
		if strings.Contains(desc, "database error") || strings.Contains(desc, "failed to cache") || strings.Contains(desc, "failed to link") || strings.Contains(desc, "failed to create user") {
			desc = "Authentication failed"
		}
		c.Redirect(http.StatusFound, fmt.Sprintf("%s/oauth/oidc/idp-callback?error=auth_failed&error_description=%s", baseURL, url.QueryEscape(desc)))

		return
	}

	if intent == "link" {
		c.Redirect(http.StatusFound, baseURL+"/settings/profile?oidc_link=success")
		return
	}

	c.Redirect(http.StatusFound, baseURL+"/oauth/oidc/idp-callback?code="+exchangeCode)
}

func (h *OIDCHandlers) getBaseURL(ctx context.Context) (string, error) {
	baseURL := strings.TrimSpace(h.publicURL)
	if baseURL == "" {
		return "", errOIDCPublicURLRequired
	}

	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Hostname() == "" || parsed.Scheme == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("invalid server.public_url")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("server.public_url must use http or https")
	}

	baseURL = strings.TrimSuffix(baseURL, "/")
	if path := parsed.EscapedPath(); path == "" || path == "/" {
		baseURL += contexts.GetBasePath(ctx)
	}
	return baseURL, nil
}

func (h *OIDCHandlers) Exchange(c *gin.Context) {
	var req struct {
		Code         string `json:"code"`
		MFAToken     string `json:"mfa_token"`
		TOTPCode     string `json:"totp_code"`
		RecoveryCode string `json:"recovery_code"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	req.Code = strings.TrimSpace(req.Code)
	req.MFAToken = strings.TrimSpace(req.MFAToken)
	if req.Code == "" && req.MFAToken == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "code or mfa_token is required"})
		return
	}

	ctx := c.Request.Context()
	if req.MFAToken != "" {
		u, err := h.oidc.LoadMFAChallenge(ctx, req.MFAToken)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if h.secondFactor != nil {
			attempt, wait := h.signInLimiter.BeginAccount(ctx, u.ID)
			if wait > 0 {
				c.Header("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
				JSONError(c, http.StatusTooManyRequests, errors.New("Too many verification attempts, please try again later"))
				return
			}
			switch err := h.secondFactor(ctx, u, req.TOTPCode, req.RecoveryCode); {
			case err == nil:
				attempt.Succeeded(ctx)
			case errors.Is(err, biz.ErrSecondFactorRequired):
				attempt.Cancel(ctx)
				c.Header("Cache-Control", "no-store")
				c.JSON(http.StatusUnauthorized, gin.H{"error": "Two-factor authentication code required", "code": "mfa_required", "mfa_token": req.MFAToken})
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
		if err := h.oidc.ConsumeMFAChallenge(ctx, req.MFAToken); err != nil {
			JSONError(c, http.StatusInternalServerError, errors.New("Internal server error"))
			return
		}
		h.respondOIDCToken(c, u)
		return
	}

	u, providerID, err := h.oidc.ExchangeCodeWithProvider(ctx, req.Code)
	if err != nil {
		if strings.Contains(err.Error(), "invalid or expired") || strings.Contains(err.Error(), "deactivated") {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		log.Error(ctx, "oidc code exchange failed", log.Cause(err))
		_ = c.Error(err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
		return
	}

	if h.secondFactor != nil && !h.oidc.TrustsIdPMFA(providerID) {
		// Always verify supplied MFA codes on the rate-limited mfa_token branch rather than the code branch.
		switch err := h.secondFactor(ctx, u, "", ""); {
		case err == nil:
		case errors.Is(err, biz.ErrSecondFactorRequired):
			mfaToken, chalErr := h.oidc.CreateMFAChallenge(ctx, u.ID)
			if chalErr != nil {
				JSONError(c, http.StatusInternalServerError, errors.New("Internal server error"))
				return
			}
			c.Header("Cache-Control", "no-store")
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Two-factor authentication code required", "code": "mfa_required", "mfa_token": mfaToken})
			return
		default:
			JSONError(c, http.StatusInternalServerError, errors.New("Internal server error"))
			return
		}
	}

	h.respondOIDCToken(c, u)
}

func (h *OIDCHandlers) respondOIDCToken(c *gin.Context, user *ent.User) {
	token, err := h.auth.GenerateJWTToken(c.Request.Context(), user)
	if err != nil {
		_ = c.Error(err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate token: " + err.Error()})
		return
	}

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"data": gin.H{
			"token": token,
			"user":  user,
		},
	})
}
