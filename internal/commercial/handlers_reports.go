// 职责: 处理管理员毛利对账看板接口。
// 关联文件:
//   internal/commercial/store_reports.go
//   internal/commercial/handlers.go

package commercial

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) registerReportRoutes(_, m *gin.RouterGroup) {
	m.GET("/overview", h.AdminOverview)
}

func (h *Handlers) AdminOverview(c *gin.Context) {
	days, _ := strconv.Atoi(c.DefaultQuery("days", "14"))
	ov, err := h.svc.Store().GetProfitOverview(c.Request.Context(), days)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, ov)
}
