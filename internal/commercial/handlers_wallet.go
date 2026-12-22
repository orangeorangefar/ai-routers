// 职责: 处理用户钱包看板与账变流水查询，以及管理员钱包检索和手动调账接口。
// 关联文件:
//   internal/commercial/service_wallet.go
//   internal/commercial/store_wallet.go
//   internal/commercial/handlers.go
// 注意事项:
//   调账可带 adjust_no：同一个号只记一次账（流水 ref_id 为 admin:<操作人>:<adjust_no>），超时后重试拿到同样的应答；
//   同号换了金额回 409 adjust_no_conflict。不带号的旧调用方照旧每次都记账。

package commercial

import (
	"encoding/csv"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/log"
)

func (h *Handlers) registerWalletRoutes(u, m *gin.RouterGroup) {
	u.GET("/wallet", h.GetWallet)
	u.GET("/ledger", h.ListLedger)
	u.GET("/ledger/export", h.ExportLedger)
	m.GET("/wallets", h.AdminListWallets)
	m.POST("/wallets/:userId/adjust", h.AdminAdjustWallet)
}

func (h *Handlers) GetWallet(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	dash, err := h.svc.GetUserWalletDashboard(c.Request.Context(), u.ID)
	if err != nil {
		log.Error(c.Request.Context(), "commercial get wallet failed", log.Int("user_id", u.ID), log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	c.JSON(http.StatusOK, dash)
}

func (h *Handlers) ListLedger(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	limit, offset := parsePage(c)
	entryType := c.Query("entry_type")
	items, total, err := h.svc.Store().ListLedger(c.Request.Context(), u.ID, entryType, limit, offset)
	if err != nil {
		log.Error(c.Request.Context(), "commercial list ledger failed", log.Int("user_id", u.ID), log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	if items == nil {
		items = []LedgerEntry{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

var ledgerExportHeader = []string{
	"id", "time", "type", "delta_usd", "balance_after_usd", "retail_charge_usd",
	"currency", "ref_id", "model_id", "request_id", "note",
}

// ExportLedger streams the authenticated user's wallet ledger as UTF-8 CSV without upstream cost columns.
func (h *Handlers) ExportLedger(c *gin.Context) {
	u, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	entryType := c.Query("entry_type")
	ctx := c.Request.Context()
	if err := h.svc.checkRateLimits(ctx, rateBudget{"ledger-export:" + strconv.Itoa(u.ID), accountExportLimitPerHour, time.Hour}); err != nil {
		writeAccountError(c, err)
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", `attachment; filename="ai-routers-ledger.csv"`)
	c.Header("Cache-Control", "no-store")
	c.Status(http.StatusOK)

	w := csv.NewWriter(c.Writer)
	_, _ = c.Writer.WriteString("\uFEFF")
	_ = w.Write(ledgerExportHeader)
	rows := 0
	err := h.svc.Store().ExportLedger(ctx, u.ID, entryType, func(e LedgerEntry) error {
		rows++
		reqID := ""
		if e.RequestID != 0 {
			reqID = strconv.Itoa(e.RequestID)
		}
		if err := w.Write([]string{
			strconv.FormatInt(e.ID, 10),
			e.CreatedAt.UTC().Format(time.RFC3339),
			e.EntryType,
			usd(e.DeltaMicro),
			usd(e.BalanceAfterMicro),
			usd(e.RetailChargeMicro),
			csvText(e.Currency),
			csvText(e.RefID),
			csvText(e.ModelID),
			reqID,
			csvText(e.Note),
		}); err != nil {
			return err
		}
		if rows%exportBatch == 0 {
			w.Flush()
			c.Writer.Flush()
		}
		return w.Error()
	})
	if err != nil {
		log.Error(ctx, "commercial ledger export failed", log.Int("user_id", u.ID), log.Cause(err))
		_ = w.Write([]string{"error", "export incomplete"})
	}
	w.Flush()
}

func (h *Handlers) AdminListWallets(c *gin.Context) {
	limit, offset := parsePage(c)
	items, total, err := h.svc.SearchWallets(c.Request.Context(), c.Query("q"), limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if items == nil {
		items = []Wallet{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

func (h *Handlers) AdminAdjustWallet(c *gin.Context) {
	targetUserID, err := strconv.Atoi(c.Param("userId"))
	if err != nil || targetUserID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid userId"})
		return
	}
	var req struct {
		DeltaUSD float64 `json:"delta_usd" binding:"required"`
		Note     string  `json:"note"`
		AdjustNo string  `json:"adjust_no"` // optional: the same number is applied once
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if math.IsNaN(req.DeltaUSD) || math.IsInf(req.DeltaUSD, 0) || req.DeltaUSD == 0 || math.Abs(req.DeltaUSD) > 1_000_000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "delta_usd must be a finite non-zero amount within ±1,000,000 USD"})
		return
	}
	if req.AdjustNo != "" && !refundNoPattern.MatchString(req.AdjustNo) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "adjust_no must be 6 to 64 letters, digits, _ or -"})
		return
	}
	adminUser, _ := currentUser(c)
	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = "Manual admin adjustment"
	}
	refID := "admin:0"
	if adminUser != nil {
		refID = "admin:" + strconv.Itoa(adminUser.ID)
	}
	exists, err := h.svc.UserExists(c.Request.Context(), targetUserID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "target user not found"})
		return
	}
	deltaMicro := USDToMicro(req.DeltaUSD)
	if deltaMicro == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "delta_usd is too small (must be at least $0.000001)"})
		return
	}
	var (
		w        *Wallet
		replayed bool
	)
	if req.AdjustNo != "" {
		w, replayed, err = h.svc.Store().AdjustWalletOnce(c.Request.Context(), targetUserID, deltaMicro, LedgerTypeAdminAdjust,
			refID+":"+req.AdjustNo, note, deltaMicro > 0)
	} else {
		w, err = h.svc.Store().AdjustWallet(c.Request.Context(), targetUserID, deltaMicro, LedgerTypeAdminAdjust, refID, note, false, deltaMicro > 0)
	}
	if err != nil {
		if errors.Is(err, ErrInsufficientBalance) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, ErrAdjustConflict) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "adjust_no_conflict"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if replayed { // applied by the earlier attempt: same answer, nothing new to audit
		c.JSON(http.StatusOK, w)
		return
	}
	detail := gin.H{"delta_micro": deltaMicro, "balance_after_micro": w.BalanceMicro, "note": note}
	if req.AdjustNo != "" {
		detail["adjust_no"] = req.AdjustNo
	}
	h.svc.Audit(c.Request.Context(), "wallet.adjust", "user", strconv.Itoa(targetUserID), detail)
	c.JSON(http.StatusOK, w)
}
