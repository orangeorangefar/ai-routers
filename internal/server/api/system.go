package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/build"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/assets"
	"github.com/looplj/axonhub/internal/server/biz"
)

type SystemHandlersParams struct {
	fx.In

	Lifecycle     fx.Lifecycle `optional:"true"`
	SystemService *biz.SystemService
	InitToken     string `name:"init_token" optional:"true"`
}

func NewSystemHandlers(params SystemHandlersParams) *SystemHandlers {
	h := &SystemHandlers{
		SystemService: params.SystemService,
		initToken:     params.InitToken,
	}
	if params.Lifecycle != nil {
		params.Lifecycle.Append(fx.Hook{OnStart: func(ctx context.Context) error {
			if initialized, err := h.SystemService.IsInitialized(ctx); err == nil && !initialized {
				h.initTokenValue(ctx)
			}
			return nil
		}})
	}
	return h
}

type SystemHandlers struct {
	SystemService *biz.SystemService

	initToken     string
	initTokenOnce sync.Once
	// initMu serializes initialization in this process; InitializeOnce's claim covers replicas.
	initMu sync.Mutex
}

// initTokenValue returns server.init_token, or a random token generated once per process and logged
// at WARN, the only place an operator can read it.
func (h *SystemHandlers) initTokenValue(ctx context.Context) string {
	h.initTokenOnce.Do(func() {
		if h.initToken != "" {
			return
		}
		h.initToken = rand.Text()
		log.Warn(ctx, "system is not initialized: POST /admin/system/initialize requires this init token in the X-Init-Token header; "+
			"set server.init_token (AXONHUB_SERVER_INIT_TOKEN) to choose it, with one value for every replica",
			log.String("init_token", h.initToken))
	})
	return h.initToken
}

func (h *SystemHandlers) validInitToken(ctx context.Context, provided string) bool {
	want := sha256.Sum256([]byte(h.initTokenValue(ctx)))
	got := sha256.Sum256([]byte(provided))
	return provided != "" && subtle.ConstantTimeCompare(want[:], got[:]) == 1
}

// SystemStatusResponse 系统状态响应.
type SystemStatusResponse struct {
	IsInitialized bool `json:"isInitialized"`
}

// HealthResponse 健康检查响应.
type HealthResponse struct {
	Status    string     `json:"status"`
	Timestamp time.Time  `json:"timestamp"`
	Version   string     `json:"version"`
	Build     build.Info `json:"build"`
	Uptime    string     `json:"uptime"`
}

// InitializeSystemRequest 系统初始化请求.
type InitializeSystemRequest struct {
	OwnerEmail     string `json:"ownerEmail"     binding:"required,email"`
	OwnerPassword  string `json:"ownerPassword"  binding:"required,min=6"`
	OwnerFirstName string `json:"ownerFirstName" binding:"required"`
	OwnerLastName  string `json:"ownerLastName"  binding:"required"`
	BrandName      string `json:"brandName"      binding:"required"`
	PreferLanguage string `json:"preferLanguage,omitempty"`
	// InitToken may also come in the X-Init-Token header, which takes precedence.
	InitToken string `json:"init_token,omitempty"`
}

// InitializeSystemResponse 系统初始化响应.
type InitializeSystemResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

type WebhookDebugResponse struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Query   map[string][]string `json:"query"`
	Headers map[string][]string `json:"headers"`
	Body    json.RawMessage     `json:"body"`
}

// GetSystemStatus returns the system initialization status.
func (h *SystemHandlers) GetSystemStatus(c *gin.Context) {
	isInitialized, err := h.SystemService.IsInitialized(c.Request.Context())
	if err != nil {
		log.Error(c.Request.Context(), "Failed to check system status", log.Cause(err))
		JSONError(c, http.StatusInternalServerError, errors.New("Failed to check system status"))
		return
	}

	c.JSON(http.StatusOK, SystemStatusResponse{
		IsInitialized: isInitialized,
	})
}

// Health returns the application health status and build information.
func (h *SystemHandlers) Health(c *gin.Context) {
	buildInfo := build.GetBuildInfo()

	c.JSON(http.StatusOK, HealthResponse{
		Status:    "healthy",
		Timestamp: time.Now(),
		Version:   build.Version,
		Build:     buildInfo,
		Uptime:    buildInfo.Uptime,
	})
}

// WebhookEcho echos inbound webhook requests for validation.
func (h *SystemHandlers) WebhookEcho(c *gin.Context) {
	bodyBytes, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		JSONError(c, http.StatusBadRequest, errors.New("failed to read request body"))
		return
	}

	resp := WebhookDebugResponse{
		Method:  c.Request.Method,
		Path:    c.Request.URL.Path,
		Query:   c.Request.URL.Query(),
		Headers: c.Request.Header,
		Body:    json.RawMessage(bodyBytes),
	}

	log.Info(c.Request.Context(), "received webhook debug request",
		log.String("method", resp.Method),
		log.String("path", resp.Path),
		log.Any("query", resp.Query),
		log.Any("headers", resp.Headers),
		log.Any("body", resp.Body),
	)

	c.Header("Content-Type", "application/json")
	c.Status(http.StatusOK)
	_ = json.NewEncoder(c.Writer).Encode(resp)
}

// InitializeSystem initializes the system with owner credentials.
func (h *SystemHandlers) InitializeSystem(c *gin.Context) {
	var req InitializeSystemRequest

	err := c.ShouldBindJSON(&req)
	if err != nil {
		c.JSON(http.StatusBadRequest, InitializeSystemResponse{
			Success: false,
			Message: "Invalid request format",
		})

		return
	}

	h.initMu.Lock()
	defer h.initMu.Unlock()

	// Check if system is already initialized
	isInitialized, err := h.SystemService.IsInitialized(c.Request.Context())
	if err != nil {
		JSONError(c, http.StatusInternalServerError, errors.New("Failed to check initialization status"))
		return
	}

	if isInitialized {
		respondAlreadyInitialized(c)
		return
	}

	token := c.GetHeader("X-Init-Token")
	if token == "" {
		token = req.InitToken
	}
	if !h.validInitToken(c.Request.Context(), token) {
		log.Warn(c.Request.Context(), "rejected system initialization without a valid init token", log.String("client_ip", c.ClientIP()))
		c.JSON(http.StatusForbidden, InitializeSystemResponse{
			Success: false,
			Message: "Invalid init token",
		})

		return
	}

	// Initialize system
	err = h.SystemService.InitializeOnce(c.Request.Context(), &biz.InitializeSystemParams{
		OwnerEmail:     req.OwnerEmail,
		OwnerPassword:  req.OwnerPassword,
		OwnerFirstName: req.OwnerFirstName,
		OwnerLastName:  req.OwnerLastName,
		BrandName:      req.BrandName,
		PreferLanguage: req.PreferLanguage,
	})
	if errors.Is(err, biz.ErrSystemAlreadyInitialized) {
		respondAlreadyInitialized(c)
		return
	}
	if err != nil {
		_ = c.Error(err)
		c.JSON(http.StatusInternalServerError, InitializeSystemResponse{
			Success: false,
			Message: fmt.Sprintf("Failed to initialize system: %v", err),
		})

		return
	}

	c.JSON(http.StatusOK, InitializeSystemResponse{
		Success: true,
		Message: "System initialized successfully",
	})
}

func respondAlreadyInitialized(c *gin.Context) {
	c.JSON(http.StatusBadRequest, InitializeSystemResponse{
		Success: false,
		Message: "System is already initialized",
	})
}

// GetFavicon returns the system brand logo as favicon.
func (h *SystemHandlers) GetFavicon(c *gin.Context) {
	ctx := c.Request.Context()

	brandLogo, err := h.SystemService.BrandLogo(ctx)
	if err != nil {
		log.Error(ctx, "Failed to get brand logo", log.Cause(err))
	}

	// 如果没有设置品牌标识，返回默认 favicon
	if brandLogo == "" {
		defaultFaviconData, err := assets.Favicon.ReadFile("favicon.ico")
		if err != nil {
			JSONError(c, http.StatusInternalServerError, errors.New("Failed to read default favicon"))
			return
		}

		c.Header("Content-Type", "image/x-icon")
		c.Header("Cache-Control", "public, max-age=3600")
		c.Data(http.StatusOK, "image/x-icon", defaultFaviconData)

		return
	}

	// 解析 base64 编码的图片数据
	// 假设格式为 "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAA..."
	if !strings.HasPrefix(brandLogo, "data:") {
		JSONError(c, http.StatusBadRequest, errors.New("Invalid brand logo format"))
		return
	}

	// 提取 MIME 类型和 base64 数据
	parts := strings.Split(brandLogo, ",")
	if len(parts) != 2 {
		JSONError(c, http.StatusBadRequest, errors.New("Invalid brand logo format"))
		return
	}

	// 提取 MIME 类型
	headerPart := parts[0] // "data:image/png;base64"
	mimeStart := strings.Index(headerPart, ":")

	mimeEnd := strings.Index(headerPart, ";")
	if mimeStart == -1 || mimeEnd == -1 {
		JSONError(c, http.StatusBadRequest, errors.New("Invalid brand logo format"))
		return
	}

	mimeType := headerPart[mimeStart+1 : mimeEnd]

	// 解码 base64 数据
	imageData, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		JSONError(c, http.StatusBadRequest, errors.New("Failed to decode brand logo"))
		return
	}

	// 设置响应头
	c.Header("Content-Type", mimeType)
	c.Header("Cache-Control", "public, max-age=3600") // 缓存 1 小时
	c.Header("Content-Length", fmt.Sprintf("%d", len(imageData)))

	// 返回图片数据
	c.Data(http.StatusOK, mimeType, imageData)
}
