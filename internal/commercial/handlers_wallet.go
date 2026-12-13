// 职责: 处理用户钱包看板与账变流水查询，以及管理员钱包检索和手动调账接口。
// 关联文件:
//   internal/commercial/service_wallet.go
//   internal/commercial/store_wallet.go
//   internal/commercial/handlers.go

package commercial

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) registerWalletRoutes(u, m *gin.RouterGroup) {
	u.GET("/wallet", h.GetWallet)
	u.GET("/ledger", h.ListLedger)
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
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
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
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if items == nil {
		items = []LedgerEntry{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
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
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if math.IsNaN(req.DeltaUSD) || math.IsInf(req.DeltaUSD, 0) || req.DeltaUSD == 0 || math.Abs(req.DeltaUSD) > 1_000_000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "delta_usd must be a finite non-zero amount within ±1,000,000 USD"})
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
	w, err := h.svc.Store().AdjustWallet(c.Request.Context(), targetUserID, deltaMicro, LedgerTypeAdminAdjust, refID, note, false, deltaMicro > 0)
	if err != nil {
		if errors.Is(err, ErrInsufficientBalance) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.svc.Audit(c.Request.Context(), "wallet.adjust", "user", strconv.Itoa(targetUserID),
		gin.H{"delta_micro": deltaMicro, "balance_after_micro": w.BalanceMicro, "note": note})
	c.JSON(http.StatusOK, w)
}
