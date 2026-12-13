// 职责: 处理公开自助注册接口，超出 IP 限流时返回 429 与 Retry-After，限流器不可用时返回 503。
// 关联文件:
//   internal/commercial/service_register.go
//   internal/commercial/handlers.go

package commercial

import (
	"errors"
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
		c.JSON(http.StatusTooManyRequests, gin.H{"error": ErrRateLimited.Error()})
		return
	}

	var req RegisterInput
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	res, err := h.svc.RegisterUser(c.Request.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, ErrRegistrationDisabled):
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		case errors.Is(err, ErrEmailAlreadyExists):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		}
		return
	}
	c.JSON(http.StatusCreated, res)
}
