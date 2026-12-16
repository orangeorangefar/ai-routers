// 职责: 挂载账户线的接口（SMTP 测试邮件、登录注册页配置、邮箱验证码、找回密码、会话吊销、站点公告、法律文档、数据导出与注销、审核记录），并把账户错误统一映射为 HTTP 状态码与 {"error","code"} 响应。
// 关联文件:
//   internal/commercial/handlers.go
//   internal/commercial/mailer.go
//   internal/commercial/service_accounts.go
// 注意事项:
//   code 字段是给前端做中英文案映射的稳定标识，改名属于接口变更。
//   未识别的错误只记日志，对外统一返回 internal_error，不把数据库错误原文给匿名调用方。

package commercial

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/log"
)

// registerAccountPublicRoutes mounts the unauthenticated account endpoints under /commercial.
func (h *Handlers) registerAccountPublicRoutes(c *gin.RouterGroup) {
	c.GET("/public/auth-config", h.GetAuthConfig)
	c.POST("/public/email-code", h.RequestEmailCode)
	c.POST("/auth/reset-password", h.ResetPassword)
	c.GET("/public/site", h.GetPublicSite)
	c.GET("/public/legal/:slug", h.GetPublicLegalDoc)
}

func (h *Handlers) registerAccountRoutes(u, m *gin.RouterGroup) {
	u.POST("/sessions/logout-all", h.LogoutAllSessions)
	m.POST("/smtp/test", h.AdminSendTestEmail)
	m.POST("/users/:userId/sessions/revoke", h.AdminRevokeUserSessions)
	m.POST("/sessions/revoke-all", h.AdminRevokeAllSessions)
	m.GET("/announcements", h.AdminListAnnouncements)
	m.POST("/announcements", h.AdminCreateAnnouncement)
	m.PUT("/announcements/:id", h.AdminUpdateAnnouncement)
	m.DELETE("/announcements/:id", h.AdminDeleteAnnouncement)
	m.GET("/legal-docs", h.AdminListLegalDocs)
	m.PUT("/legal-docs/:slug/:locale", h.AdminUpdateLegalDoc)
	u.GET("/account/export", h.ExportMyData)
	u.POST("/account/delete", h.DeleteMyAccount)
	m.GET("/moderation/hits", h.AdminListModerationHits)
}

// RequestEmailCode emails a verification code. The answer is the same whether or not the email has an account.
func (h *Handlers) RequestEmailCode(c *gin.Context) {
	var req EmailCodeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_input"})
		return
	}
	if err := h.svc.RequestEmailCode(c.Request.Context(), req, c.ClientIP(), c.GetHeader("Accept-Language")); err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":                   true,
		"expires_in_seconds":   int(emailCodeTTL.Seconds()),
		"resend_after_seconds": int(emailCodeResendInterval.Seconds()),
	})
}

// accountErrors maps account errors to a status and a stable code; the first match wins.
// A non-empty msg replaces the error text.
var accountErrors = []struct {
	err    error
	status int
	code   string
	msg    string
}{
	{ErrInvalidInput, http.StatusBadRequest, "invalid_input", ""},
	{ErrCommercialDisabled, http.StatusForbidden, "commercial_disabled", ""},
	{ErrRegistrationDisabled, http.StatusForbidden, "registration_closed", ""},
	{ErrInviteCodeRequired, http.StatusBadRequest, "invite_code_required", ""},
	{ErrInvalidInviteCode, http.StatusBadRequest, "invalid_invite_code", ""},
	{ErrEmailVerificationDisabled, http.StatusBadRequest, "email_verification_disabled", ""},
	{ErrInvalidEmailCode, http.StatusBadRequest, "invalid_email_code", ""},
	{ErrCaptchaFailed, http.StatusBadRequest, "captcha_failed", ""},
	{ErrCaptchaUnavailable, http.StatusServiceUnavailable, "captcha_unavailable", ErrCaptchaUnavailable.Error()},
	{ErrRateLimiterUnavailable, http.StatusServiceUnavailable, "rate_limiter_unavailable", "rate limiter unavailable, please try again later"},
	// Same answer as any other failed sign-up, so the endpoint does not confirm that an account exists.
	{
		ErrEmailAlreadyExists, http.StatusBadRequest, "registration_failed",
		"registration failed: check your details, or sign in or reset your password if you already have an account",
	},
	{ErrNotFound, http.StatusNotFound, "not_found", ""},
	{ErrLegalOutdated, http.StatusConflict, "legal_outdated", ""},
	{ErrLegalDocConflict, http.StatusConflict, "legal_doc_conflict", ""},
	{ErrEmailNotConfigured, http.StatusServiceUnavailable, "email_not_configured", ""},
	{ErrEmailSendFailed, http.StatusBadGateway, "email_send_failed", ""},
	{ErrInvalidPassword, http.StatusBadRequest, "invalid_password", ""},
	{ErrPasswordNotSet, http.StatusBadRequest, "password_not_set", ""},
	{ErrOwnerAccount, http.StatusForbidden, "owner_account", ""},
}

func writeAccountError(c *gin.Context, err error) {
	if rl, ok := errors.AsType[*RateLimitError](err); ok {
		c.Header("Retry-After", strconv.Itoa(max(1, int(math.Ceil(rl.RetryAfter.Seconds())))))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": err.Error(), "code": "rate_limited"})
		return
	}
	if br, ok := errors.AsType[*BalanceRemainingError](err); ok {
		c.JSON(http.StatusConflict, gin.H{
			"error": err.Error(), "code": "balance_remaining",
			"balance_micro": br.BalanceMicro, "active_subscription": br.ActiveSubscription,
		})
		return
	}
	for _, e := range accountErrors {
		if errors.Is(err, e.err) {
			msg := e.msg
			if msg == "" {
				msg = err.Error()
			}
			c.JSON(e.status, gin.H{"error": msg, "code": e.code})
			return
		}
	}
	log.Error(c.Request.Context(), "commercial account request failed", log.Cause(err))
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error", "code": "internal_error"})
}

// AdminSendTestEmail sends the SMTP test email to "to", or to the caller's own address when "to" is empty.
func (h *Handlers) AdminSendTestEmail(c *gin.Context) {
	var req struct {
		To string `json:"to"`
	}
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_input"})
			return
		}
	}
	to, lang := strings.TrimSpace(req.To), mailLang(c.GetHeader("Accept-Language"))
	if u, ok := currentUser(c); ok {
		if to == "" {
			to = u.Email
		}
		lang = mailLang(u.PreferLanguage, c.GetHeader("Accept-Language"))
	}
	if err := h.svc.SendTestEmail(c.Request.Context(), to, lang); err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "to": to})
}

// ResetPassword sets a new password with a code from POST /commercial/public/email-code (purpose reset_password).
func (h *Handlers) ResetPassword(c *gin.Context) {
	var req ResetPasswordInput
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_input"})
		return
	}
	if err := h.svc.ResetPassword(c.Request.Context(), req); err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// GetAuthConfig tells the sign-up, sign-in and reset pages which steps to show, and the web app whether commercial
// mode is on.
func (h *Handlers) GetAuthConfig(c *gin.Context) {
	cfg, err := h.svc.GetAuthConfig(c.Request.Context())
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, cfg)
}

// LogoutAllSessions signs the caller out on every device, this one included.
func (h *Handlers) LogoutAllSessions(c *gin.Context) {
	user, ok := currentUser(c)
	if !ok || user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized", "code": "unauthorized"})
		return
	}
	if err := h.svc.LogoutAllSessions(c.Request.Context(), user.ID); err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *Handlers) AdminRevokeUserSessions(c *gin.Context) {
	userID, err := strconv.Atoi(c.Param("userId"))
	if err != nil || userID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id", "code": "invalid_input"})
		return
	}
	if err := h.svc.AdminRevokeUserSessions(c.Request.Context(), userID); err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *Handlers) AdminRevokeAllSessions(c *gin.Context) {
	if err := h.svc.AdminRevokeAllSessions(c.Request.Context()); err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
