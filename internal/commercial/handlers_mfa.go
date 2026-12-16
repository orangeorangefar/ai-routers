// 职责: 处理登录用户的两步验证接口（状态、开通、启用、停用、重新生成恢复码，每次校验先扣用户的尝试次数），以及 Owner 为丢失设备的用户重置两步验证。
// 关联文件:
//   internal/commercial/service_mfa.go
//   internal/commercial/handlers.go
// 注意事项:
//   这些接口带着登录会话调用：密码或验证码错误回 400，不能回 401，前端遇到带令牌的 401 会清会话跳登录页。
//   商业关闭时登录不校验两步验证，所以这些接口回 404 mfa_unavailable，避免用户开通了却不生效。

package commercial

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
)

const (
	mfaAttemptLimit  = 10
	mfaAttemptWindow = 15 * time.Minute
)

func (h *Handlers) registerMFARoutes(u, m *gin.RouterGroup) {
	g := u.Group("/mfa", h.requireMFAAvailable())
	g.GET("", h.GetMFAStatus)
	g.POST("/setup", h.SetupMFA)
	g.POST("/enable", h.EnableMFA)
	g.POST("/disable", h.DisableMFA)
	g.POST("/regenerate-recovery-codes", h.RegenerateMFARecoveryCodes)
	m.DELETE("/mfa/:userId", h.AdminResetUserMFA)
}

func (h *Handlers) requireMFAAvailable() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !h.svc.cfg.Enabled {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": errMFAUnavailable.Error(), "code": "mfa_unavailable"})
			return
		}
		c.Next()
	}
}

func (h *Handlers) GetMFAStatus(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	status, err := h.svc.MFAStatus(c.Request.Context(), u.ID)
	if err != nil {
		h.mfaError(c, err)
		return
	}
	c.JSON(http.StatusOK, status)
}

func (h *Handlers) SetupMFA(c *gin.Context) {
	var req struct {
		Password string `json:"password" binding:"required"`
	}
	u, ok := h.mfaRequest(c, &req)
	if !ok {
		return
	}
	setup, err := h.svc.BeginMFASetup(c.Request.Context(), u, req.Password)
	if err != nil {
		h.mfaError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, setup)
}

func (h *Handlers) EnableMFA(c *gin.Context) {
	var req struct {
		TOTPCode string `json:"totp_code" binding:"required"`
	}
	u, ok := h.mfaRequest(c, &req)
	if !ok {
		return
	}
	codes, err := h.svc.EnableMFA(c.Request.Context(), u.ID, req.TOTPCode)
	if err != nil {
		h.mfaError(c, err)
		return
	}
	h.svc.Audit(c.Request.Context(), "mfa.enable", "user", strconv.Itoa(u.ID), nil)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"enabled": true, "recovery_codes": codes})
}

func (h *Handlers) DisableMFA(c *gin.Context) {
	var req struct {
		Password     string `json:"password" binding:"required"`
		TOTPCode     string `json:"totp_code"`
		RecoveryCode string `json:"recovery_code"`
	}
	u, ok := h.mfaRequest(c, &req)
	if !ok {
		return
	}
	if strings.TrimSpace(req.TOTPCode) == "" && strings.TrimSpace(req.RecoveryCode) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "totp_code or recovery_code is required", "code": "invalid_request"})
		return
	}
	method, err := h.svc.DisableMFA(c.Request.Context(), u, req.Password, req.TOTPCode, req.RecoveryCode)
	if err != nil {
		h.mfaError(c, err)
		return
	}
	h.svc.Audit(c.Request.Context(), "mfa.disable", "user", strconv.Itoa(u.ID), gin.H{"method": method})
	c.JSON(http.StatusOK, gin.H{"enabled": false})
}

func (h *Handlers) RegenerateMFARecoveryCodes(c *gin.Context) {
	var req struct {
		TOTPCode string `json:"totp_code" binding:"required"`
	}
	u, ok := h.mfaRequest(c, &req)
	if !ok {
		return
	}
	codes, err := h.svc.RegenerateRecoveryCodes(c.Request.Context(), u.ID, req.TOTPCode)
	if err != nil {
		h.mfaError(c, err)
		return
	}
	h.svc.Audit(c.Request.Context(), "mfa.regenerate_recovery_codes", "user", strconv.Itoa(u.ID), nil)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"recovery_codes": codes})
}

// AdminResetUserMFA turns MFA off for a user who lost their authenticator, so they can sign in with
// the password and enroll again.
func (h *Handlers) AdminResetUserMFA(c *gin.Context) {
	targetUserID, err := strconv.Atoi(c.Param("userId"))
	if err != nil || targetUserID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid userId", "code": "invalid_request"})
		return
	}
	ctx := c.Request.Context()
	exists, err := h.svc.UserExists(ctx, targetUserID)
	if err != nil {
		h.mfaError(c, err)
		return
	}
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "target user not found", "code": "user_not_found"})
		return
	}
	had, err := h.svc.Store().DeleteUserMFA(ctx, targetUserID)
	if err != nil {
		h.mfaError(c, err)
		return
	}
	h.svc.Audit(ctx, "mfa.admin_reset", "user", strconv.Itoa(targetUserID), gin.H{"had_mfa": had})
	c.JSON(http.StatusOK, gin.H{"user_id": targetUserID, "reset": had})
}

// mfaRequest binds req and spends one of the user's verification attempts; false means it already answered.
func (h *Handlers) mfaRequest(c *gin.Context, req any) (*ent.User, bool) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return nil, false
	}
	if err := c.ShouldBindJSON(req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_request"})
		return nil, false
	}
	allowed, retry, err := h.svc.rateLimiter.Allow(c.Request.Context(), "mfa:"+strconv.Itoa(u.ID), mfaAttemptLimit, mfaAttemptWindow)
	if err != nil {
		log.Error(c.Request.Context(), "two-factor attempt limiter failed; failing closed", log.Cause(err))
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "rate limiter unavailable, please try again later", "code": "rate_limiter_unavailable"})
		return nil, false
	} else if !allowed {
		c.Header("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many two-factor attempts, please try again later", "code": "rate_limited"})
		return nil, false
	}
	return u, true
}

func (h *Handlers) mfaError(c *gin.Context, err error) {
	for _, known := range []struct {
		err    error
		status int
		code   string
	}{
		{errMFAInvalidCode, http.StatusBadRequest, "mfa_invalid"},
		{errWrongPassword, http.StatusBadRequest, "invalid_password"},
		{errMFATooManyTries, http.StatusTooManyRequests, "rate_limited"},
		{errSSOOnlyAccount, http.StatusConflict, "sso_only"},
		{errMFAAlreadyEnabled, http.StatusConflict, "mfa_already_enabled"},
		{errMFANotEnabled, http.StatusConflict, "mfa_not_enabled"},
		{errMFASetupRequired, http.StatusConflict, "mfa_setup_required"},
	} {
		if errors.Is(err, known.err) {
			c.JSON(known.status, gin.H{"error": known.err.Error(), "code": known.code})
			return
		}
	}
	log.Error(c.Request.Context(), "two-factor request failed", log.Cause(err))
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error", "code": "internal_error"})
}
