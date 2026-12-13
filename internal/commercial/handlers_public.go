// 职责: 处理无需登录的品牌信息与公开价格表接口。
// 关联文件:
//   internal/commercial/service_public.go
//   internal/commercial/handlers.go

package commercial

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) GetPublicBrand(c *gin.Context) {
	info, err := h.svc.GetPublicBrand(c.Request.Context(), requestOrigin(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, info)
}

func (h *Handlers) GetPublicPricing(c *gin.Context) {
	models, plans, rs, err := h.svc.GetPublicPricing(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"models":                models,
		"plans":                 plans,
		"currency":              rs.DefaultCurrency,
		"cny_per_usd":           rs.CNYPerUSD,
		"sell_price_multiplier": rs.SellPriceMultiplier,
	})
}
