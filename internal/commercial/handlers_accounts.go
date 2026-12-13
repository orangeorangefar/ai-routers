// 职责: 挂载账户相关接口（SMTP 测试邮件等），并把账户错误统一映射为 HTTP 状态码与 {"error","code"} 响应。
// 关联文件:
//   internal/commercial/handlers.go
//   internal/commercial/mailer.go
// 注意事项:
//   code 字段是给前端做中英文案映射的稳定标识，改名属于接口变更。

package commercial

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) registerAccountRoutes(_, m *gin.RouterGroup) {
	m.POST("/smtp/test", h.AdminSendTestEmail)
}

// accountErrors maps account errors to a status and a stable code; the first match wins.
var accountErrors = []struct {
	err    error
	status int
	code   string
}{
	{ErrInvalidInput, http.StatusBadRequest, "invalid_input"},
	{ErrEmailNotConfigured, http.StatusServiceUnavailable, "email_not_configured"},
	{ErrEmailSendFailed, http.StatusBadGateway, "email_send_failed"},
}

func writeAccountError(c *gin.Context, err error) {
	for _, e := range accountErrors {
		if errors.Is(err, e.err) {
			c.JSON(e.status, gin.H{"error": err.Error(), "code": e.code})
			return
		}
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error(), "code": "internal_error"})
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
