// 职责: 提供 Owner 专属的审计日志查询接口，并把客户端 IP 放进请求上下文供 Service.Audit 记录。
// 关联文件:
//   internal/commercial/service_audit.go
//   internal/commercial/store_audit.go
//   internal/commercial/handlers.go
// 注意事项:
//   客户端 IP 取 gin 的 c.ClientIP()，只在对端属于 server.trusted_proxies 时才采信 X-Forwarded-For。

package commercial

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) registerAuditRoutes(_, m *gin.RouterGroup) {
	m.GET("/audit-logs", h.AdminListAuditLogs)
}

// captureClientIP stores the client IP in the request context so service code can audit without gin.
func captureClientIP(c *gin.Context) {
	c.Request = c.Request.WithContext(withClientIP(c.Request.Context(), c.ClientIP()))
	c.Next()
}

func (h *Handlers) AdminListAuditLogs(c *gin.Context) {
	limit, offset := parsePage(c)
	items, total, err := h.svc.Store().ListAuditLogs(c.Request.Context(), strings.TrimSpace(c.Query("action")), limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if items == nil {
		items = []AuditLog{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}
