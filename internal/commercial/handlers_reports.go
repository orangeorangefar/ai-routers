// 职责: 处理管理员毛利对账看板与逐笔明细 CSV 导出接口，按 quota_timezone 解析报表日期范围。
// 关联文件:
//   internal/commercial/store_reports.go
//   internal/commercial/store_report_export.go
//   internal/commercial/handlers.go
// 注意事项:
//   导出边查边写，响应头发出后出错无法再改状态码：末尾写一行 error 标记，并在审计里记 complete=false。

package commercial

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/log"
)

func (h *Handlers) registerReportRoutes(_, m *gin.RouterGroup) {
	m.GET("/overview", h.AdminOverview)
	m.GET("/reports/export", h.AdminExportReport)
}

// reportRange reads the days a report covers from the query: from and to as YYYY-MM-DD in the quota time zone, or
// the requested number of days ending with to (today by default), 30 when neither from nor days is given.
func (h *Handlers) reportRange(c *gin.Context) (reportRange, bool) {
	days := 0
	if v := c.Query("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "days must be a positive number of days"})
			return reportRange{}, false
		}
		days = n
	}
	rs, err := h.svc.GetSettings(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return reportRange{}, false
	}
	r, err := newReportRange(quotaLocation(rs), c.Query("from"), c.Query("to"), days, time.Now())
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return reportRange{}, false
	}
	return r, true
}

func (h *Handlers) AdminOverview(c *gin.Context) {
	r, ok := h.reportRange(c)
	if !ok {
		return
	}
	ov, err := h.svc.Store().GetProfitOverview(c.Request.Context(), r)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, ov)
}

// AdminExportReport streams every money event of the report's days as CSV.
func (h *Handlers) AdminExportReport(c *gin.Context) {
	r, ok := h.reportRange(c)
	if !ok {
		return
	}
	var userID *int
	if raw := c.Query("user_id"); raw != "" {
		uid, err := strconv.Atoi(raw)
		if err != nil || uid <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "user_id must be a positive integer"})
			return
		}
		userID = &uid
	}
	ctx := c.Request.Context()
	from, to := r.day(0), r.day(r.days()-1)
	c.Header("Content-Type", "text/csv; charset=utf-8")
	filename := fmt.Sprintf("ai-routers-report-%s-%s.csv", from, to)
	if userID != nil {
		filename = fmt.Sprintf("ai-routers-report-user-%d-%s-%s.csv", *userID, from, to)
	}
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	c.Header("Cache-Control", "no-store")
	c.Status(http.StatusOK)

	w := csv.NewWriter(c.Writer)
	_, _ = c.Writer.WriteString("\uFEFF") // Excel reads UTF-8 by its BOM
	_ = w.Write(exportHeader)
	rows := 0
	err := h.svc.Store().exportReport(ctx, r, userID, func(e exportRow) error {
		rows++
		if err := w.Write(e.csv(r.zone)); err != nil {
			return err
		}
		if rows%exportBatch == 0 {
			w.Flush()
			c.Writer.Flush()
		}
		return w.Error()
	})
	if err != nil {
		log.Error(ctx, "commercial report export failed", log.Cause(err))
		_ = w.Write([]string{"error", "export incomplete"})
	}
	w.Flush()
	auditDetail := gin.H{"from": from, "to": to, "rows": rows, "complete": err == nil}
	if userID != nil {
		auditDetail["user_id"] = *userID
	}
	h.svc.Audit(ctx, "report.export", "report", from+".."+to, auditDetail)
}
