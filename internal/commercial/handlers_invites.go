// 职责: 处理用户邀请码、邀请人数与返佣记录查询接口。
// 关联文件:
//   internal/commercial/store_invites.go
//   internal/commercial/service_users.go
//   internal/commercial/handlers.go
// 注意事项:
//   邀请人看到的被邀请人邮箱要打码（a***@example.com），只有系统 Owner 看到完整邮箱。

package commercial

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/log"
)

func (h *Handlers) registerInviteRoutes(u, _ *gin.RouterGroup) {
	u.GET("/invites", h.GetMyInvites)
}

func (h *Handlers) GetMyInvites(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	rs, err := h.svc.GetSettings(c.Request.Context())
	if err != nil {
		log.Error(c.Request.Context(), "commercial get invites settings failed", log.Int("user_id", u.ID), log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	wallet, err := h.svc.Store().EnsureWallet(c.Request.Context(), u.ID, 0, nil)
	if err != nil {
		log.Error(c.Request.Context(), "commercial get invites wallet failed", log.Int("user_id", u.ID), log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	limit, offset := parsePage(c)
	if c.Query("limit") == "" {
		limit = 50
	}
	invitedCount, totalRebateMicro, recordsTotal, records, err := h.svc.Store().GetInviteStatsPage(c.Request.Context(), u.ID, limit, offset)
	if err != nil {
		log.Error(c.Request.Context(), "commercial get invite stats failed", log.Int("user_id", u.ID), log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	records = h.svc.EnrichRebates(c.Request.Context(), records)
	if !u.IsOwner {
		for i := range records {
			records[i].InviteeEmail = maskEmail(records[i].InviteeEmail)
		}
	}
	if records == nil {
		records = []RebateRecord{}
	}
	c.JSON(http.StatusOK, gin.H{
		"invite_code":        wallet.InviteCode,
		"invited_count":      invitedCount,
		"total_rebate_micro": totalRebateMicro, // net of what refunds took back
		"rebate_enabled":     rs.InviteRebateEnabled,
		"rebate_mode":        rs.InviteRebateMode,
		"rebate_percent":     rs.InviteRebatePercent,
		"rebate_fixed_micro": rs.InviteRebateFixed,
		// The caps payRebateTx applies, so the page can state the rules instead of hedging.
		"rebate_first_order_only":      rs.rebateFirstOrderOnly(),
		"rebate_max_per_invitee_micro": rs.RebateMaxPerInviteeMicro,
		"rebate_fixed_cap_micro":       rs.RebateFixedCapMicro,
		"records":                      records,
		"records_total":                recordsTotal,
	})
}

// maskEmail keeps the first character and the domain: alice@example.com becomes a***@example.com.
func maskEmail(email string) string {
	at := strings.LastIndexByte(email, '@')
	if at <= 0 {
		if email == "" {
			return ""
		}
		return "***"
	}
	first, _ := utf8.DecodeRuneInString(email)
	return string(first) + "***" + email[at:]
}
