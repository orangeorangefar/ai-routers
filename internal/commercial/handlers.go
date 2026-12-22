// 职责: 定义商业化 Gin 处理器入口：公开路由与 /admin/commercial 路由注册、System Owner 守卫和共用请求辅助。
// 关联文件:
//   internal/server/routes.go
//   internal/commercial/service.go
// 注意事项:
//   /admin/commercial/manage/* 所有接口强制校验 System Owner 权限，防止普通用户越权访问商业后台。
//   各领域的 register*Routes(u, m) 挂载自己的路由：u 为登录用户组，m 为 Owner 专属组，管理接口只能挂在 m 上。

package commercial

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

type Handlers struct {
	svc *Service
}

func NewHandlers(svc *Service) *Handlers {
	return &Handlers{svc: svc}
}

// RegisterPublicRoutes mounts unauthenticated commercial endpoints (brand, pricing, self-registration, payment webhooks).
func (h *Handlers) RegisterPublicRoutes(group *gin.RouterGroup) {
	c := group.Group("/commercial", captureClientIP)
	{
		c.GET("/public/brand", h.GetPublicBrand)
		c.GET("/public/pricing", h.GetPublicPricing)
		c.POST("/auth/register", h.Register)
		c.GET("/payments/webhook/:provider", h.PaymentWebhook)
		c.POST("/payments/webhook/:provider", h.PaymentWebhook)

		// Work-stream regions: each stream appends only under its own heading.
		// billing

		// payments

		// security

		// accounts
		h.registerAccountPublicRoutes(c)
	}
}

// RegisterAdminRoutes mounts JWT-authenticated user billing routes and Owner-only commercial admin routes under /admin.
// Each handlers_*.go file mounts its own routes: u is the logged-in user group, m the System Owner-only group.
func (h *Handlers) RegisterAdminRoutes(adminGroup *gin.RouterGroup) {
	u := adminGroup.Group("/commercial", captureClientIP)
	m := u.Group("/manage", h.requireOwner())

	h.registerWalletRoutes(u, m)
	h.registerPlanRoutes(u, m)
	h.registerOrderRoutes(u, m)
	h.registerRedeemRoutes(u, m)
	h.registerInviteRoutes(u, m)
	h.registerSettingsRoutes(u, m)
	h.registerReportRoutes(u, m)
	h.registerAuditRoutes(u, m)

	// Work-stream regions: each stream appends only under its own heading.
	// billing
	h.registerBillingRoutes(u, m)

	// payments
	h.registerRefundRoutes(m)

	// security
	h.registerMFARoutes(u, m)

	// accounts
	h.registerAccountRoutes(u, m)
}

func (h *Handlers) requireOwner() gin.HandlerFunc {
	return func(c *gin.Context) {
		u, ok := contexts.GetUser(c.Request.Context())
		if !ok || u == nil || !u.IsOwner {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "system owner permission required"})
			return
		}
		c.Next()
	}
}

func currentUser(c *gin.Context) (*ent.User, bool) {
	return contexts.GetUser(c.Request.Context())
}

func requestOrigin(c *gin.Context) string {
	scheme := "http"
	// Only trust X-Forwarded-Proto when Gin verified the peer is in server.trusted_proxies.
	trustedProxy := c.ClientIP() != c.RemoteIP()
	if c.Request.TLS != nil || (trustedProxy && strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")) {
		scheme = "https"
	}
	// Never trust unvalidated X-Forwarded-Host from arbitrary clients; rely on Host (or configured public_web_base_url).
	host := strings.TrimSpace(c.Request.Host)
	if host == "" || strings.ContainsAny(host, " \t\r\n/@\\") {
		return ""
	}
	return scheme + "://" + host
}

func parsePage(c *gin.Context) (int, int) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "30"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}
