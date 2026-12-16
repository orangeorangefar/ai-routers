// 职责: 处理公开自助注册接口，超出 IP 限流时返回 429 与 Retry-After，限流器不可用时返回 503。
// 关联文件:
//   internal/commercial/service_register.go
//   internal/commercial/handlers_accounts.go
//   internal/commercial/handlers.go
// 注意事项:
//   已注册邮箱不能返回 409：映射为与其他失败一致的 400 registration_failed 通用错误，减少账号枚举。

package commercial

import (
	"math"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

func (h *Handlers) Register(c *gin.Context) {
	allowed, retryAfter, rlErr := h.svc.CheckRegisterRateLimit(c.Request.Context(), c.ClientIP())
	if rlErr != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": ErrRateLimiterUnavailable.Error()})
		return
	}
	if !allowed {
		secs := int(math.Ceil(retryAfter.Seconds()))
		if secs < 1 {
			secs = 60
		}
		c.Header("Retry-After", strconv.Itoa(secs))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": ErrRateLimited.Error(), "code": "rate_limited"})
		return
	}

	var req RegisterInput
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_input"})
		return
	}
	res, err := h.svc.RegisterUser(c.Request.Context(), req)
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusCreated, res)
}
