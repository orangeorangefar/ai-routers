// 职责: 处理管理员读取（脱敏）与更新商业运行时设置的接口。
// 关联文件:
//   internal/commercial/service_settings.go
//   internal/commercial/handlers.go
// 注意事项:
//   响应在设置字段之外带 locked_by_server：被服务器配置锁定的 JSON 路径，管理端应显示为只读。
//   校验失败的 400 在能指出字段时带 field（JSON 路径，如 payment.wechat_mch_id）。

package commercial

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) registerSettingsRoutes(_, m *gin.RouterGroup) {
	m.GET("/settings", h.AdminGetSettings)
	m.PUT("/settings", h.AdminUpdateSettings)
}

// adminSettingsResponse is the masked settings plus the JSON paths the server config locks (read-only in the UI).
type adminSettingsResponse struct {
	*RuntimeSettings

	LockedByServer []string `json:"locked_by_server"`
}

func (h *Handlers) AdminGetSettings(c *gin.Context) {
	rs, err := h.svc.GetMaskedSettings(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, adminSettingsResponse{rs, h.svc.LockedByServer()})
}

func (h *Handlers) AdminUpdateSettings(c *gin.Context) {
	var req RuntimeSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	updated, err := h.svc.UpdateSettings(c.Request.Context(), req)
	if err != nil {
		if errors.Is(err, ErrInvalidInput) {
			body := gin.H{"error": err.Error()}
			if se, ok := errors.AsType[*settingError](err); ok {
				body["field"] = se.Field
			}
			c.JSON(http.StatusBadRequest, body)
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, adminSettingsResponse{updated, h.svc.LockedByServer()})
}
