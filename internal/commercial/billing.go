// 职责: 实现网关 API (含 Playground/Realtime/Codex) 前置余额准入、套餐模型白名单检查、在途原子预扣中间件，以及 UsageLog 落库后的精准实扣与毛利结算钩子。
// 关联文件:
//   internal/commercial/billing_reserve.go
//   internal/commercial/billing_percall.go
//   internal/commercial/reservation.go
//   internal/commercial/store_settlement.go
//   internal/server/biz/usage_log.go
// 注意事项:
//   GET /models 与只读元数据接口不拦截计费；Realtime 与 WebSocket 升级请求始终计费且在连接关闭时释放预扣槽位。
//   预扣额按模型价格估算（billing_reserve.go），同一用户的在途请求数受 max_inflight_per_user 限制，超限返回 429。
//   图片、音频、视频、审核、搜索端点按次计费（billing_percall.go）：预扣按次价格，响应 2xx 后才扣费，预扣留到扣费之后再释放。
//   中间件通过 contexts.WithRequestRecordObserver 拿到 orchestrator 持久化的请求 ID，作为请求级扣费的幂等键。
//   2xx 结束却没有用量结算的请求按估算记待扣（billing_estimate.go），准入时可用额度要减去待扣估算。
//   准入顺序：识别计费用户 → Owner 豁免 → 付款人已停用则 403 account_disabled → 读一次请求体 → 内容审核（moderation.go，被拦的请求不计 RPM、不预扣）
//   → default_rpm_per_user 限流 → 钱包为负（欠费）则 402 wallet_in_debt，套餐额度再多也不放行 → 预扣；
//   余额在预扣之前读取：读之前已在途的请求可能在这期间结算并释放预扣，预扣后剩余空间不足以覆盖它们时，要重读余额再核对一次。
//   每日消费上限（billing_limits.go）的余量约束预扣，超限返回 429；余额与套餐额度不够返回 402。
//   无论请求正常完成、上游失败还是流式中断，defer 与结算钩子通过 atomic.Bool 并发安全、幂等地释放预扣槽位。
//   准入依赖（设置、计费用户、钱包、取价、预扣存储）出错一律 503，不放行未计量的请求；结算时查不到付款人只告警，不猜。
//   取价与套餐白名单都按用户请求的模型经 API Key 映射后的名字（即路由用的模型），结算沿用同一个名字，不用渠道映射后的 ModelID。

package commercial

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/orchestrator"
)

type billingCtxKey struct{}

type inflightBillingState struct {
	userID         int
	isOwner        bool
	projectID      int
	requestID      string // reservation and correlation ID the middleware generated
	model          string // requested model after the API key's model mapping; "" when unknown
	req            billingRequest
	currency       string // system currency usage is priced in
	perCall        *perCallCharge
	keepUntilClose bool
	ttl            time.Duration
	cancel         context.CancelFunc
	stopRenew      context.CancelFunc
	released       atomic.Bool
	record         atomic.Int64 // AxonHub request ID of this HTTP request, once persisted
	settled        atomic.Bool  // a usage log of this request settled
}

func (st *inflightBillingState) recordID() int { return int(st.record.Load()) }

// chargeKey is the idempotency key of a charge for this request.
func (st *inflightBillingState) chargeKey() string {
	return requestChargeKey(st.recordID(), st.requestID)
}

func withBillingState(ctx context.Context, st *inflightBillingState) context.Context {
	return context.WithValue(ctx, billingCtxKey{}, st)
}

func getBillingState(ctx context.Context) *inflightBillingState {
	v, _ := ctx.Value(billingCtxKey{}).(*inflightBillingState)
	return v
}

// isBillableRequest skips read-only metadata endpoints like GET /v1/models and DELETE task cleanup,
// while always billing inference POSTs, Realtime endpoints, and WebSocket upgrades.
func isBillableRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	p := r.URL.Path
	switch r.Method {
	case http.MethodDelete, http.MethodHead, http.MethodOptions:
		return false
	case http.MethodGet:
		if strings.HasSuffix(p, "/models") || strings.Contains(p, "/models/") {
			return false
		}
		// Realtime endpoints (/v1/realtime, /v1/realtime/translations, /qwen/v1/realtime) are always billable.
		if strings.Contains(p, "/realtime") {
			return true
		}
		// Allow non-websocket metadata GETs (e.g., GET /v1/videos/:id, /codex/.../whoami).
		return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	default:
		return true
	}
}

// computeReserveMicro dynamically scales the pre-request atomic reservation for clearly high-cost
// endpoints (video/image/realtime) or large payloads (>100KB) to reduce single-request negative-balance exposure.
func computeReserveMicro(baseReserve int64, r *http.Request) int64 {
	if baseReserve <= 0 {
		baseReserve = 10_000 // $0.01 minimum atomic guard
	}
	if r == nil {
		return baseReserve
	}
	p := strings.ToLower(r.URL.Path)
	mult := int64(1)
	switch {
	case strings.Contains(p, "/videos") || strings.Contains(p, "/contents/generations/tasks"):
		mult = 10
	case strings.Contains(p, "/images/") || strings.Contains(p, "/realtime"):
		mult = 5
	}
	// Large payloads (>100KB) or chunked transfers of unknown length (ContentLength < 0)
	// on billable non-GET requests use a 5x reserve guard to limit single-request overdraft exposure.
	if (r.ContentLength > 100*1024 || (r.ContentLength < 0 && r.Method != http.MethodGet)) && mult < 5 {
		mult = 5
	}
	return baseReserve * mult
}

// PlaygroundChannelGuardMiddleware restricts Playground channel overrides (channel_id / X-Channel-ID)
// to holders of system read_channels (Owner, direct scope or system role) so self-registered tenants
// cannot probe or force routing to specific internal upstream channels.
func PlaygroundChannelGuardMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Query("channel_id") == "" && c.GetHeader("X-Channel-ID") == "" {
			c.Next()
			return
		}
		if scopes.UserHasScope(c.Request.Context(), scopes.ScopeReadChannels) {
			c.Next()
			return
		}
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"error": gin.H{
				"code":    http.StatusForbidden,
				"message": "specifying channel_id in playground requires owner or channel administrator permissions",
			},
		})
	}
}

// ChannelAdminGuardMiddleware restricts upstream channel credential/OAuth/SSO helper routes
// (/admin/{codex,xai,claudecode,antigravity,copilot}/*) to holders of system write_channels (Owner,
// direct scope or system role) so self-registered tenants cannot abuse outbound proxy parameters (SSRF)
// or flood OAuth state caches.
func ChannelAdminGuardMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if scopes.UserHasScope(c.Request.Context(), scopes.ScopeWriteChannels) {
			c.Next()
			return
		}
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "channel administrator permission required"})
	}
}

// InvitationCreateGuardMiddleware keeps closed registration closed (allow_self_registration=false or
// registration_mode=closed): every self-registered user owns a personal project, so while registration
// is closed only system user administrators
// (write_users from Owner, direct scope or system role) may create invitations. While it is open,
// project user administrators, project Owners included, may invite to the X-Project-ID project as
// upstream allows; registration through invitations stays rate limited per IP.
func InvitationCreateGuardMiddleware(svc *Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		if svc == nil || !svc.cfg.Enabled || scopes.UserHasScope(ctx, scopes.ScopeWriteUsers) {
			c.Next()
			return
		}
		// Same project check as upstream's canInvite, answered here before the settings lookup.
		u, _ := contexts.GetUser(ctx)
		projectID, ok := contexts.GetProjectID(ctx)
		if !ok || !scopes.EffectiveProjectScope(ctx, u, projectID, scopes.ScopeWriteUsers) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "write_users permission required to create invitations"})
			return
		}
		rs, err := svc.GetSettings(ctx)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "failed to load commercial settings"})
			return
		}
		if svc.registrationMode(rs) != RegistrationOpen {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "self-registration is restricted: only system user administrators can create invitations"})
			return
		}
		c.Next()
	}
}

// InvitationRegisterGuardMiddleware enforces per-IP registration rate limiting on public invitation sign-ups.
func InvitationRegisterGuardMiddleware(svc *Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		if svc == nil || !svc.cfg.Enabled {
			c.Next()
			return
		}
		allowed, retryAfter, err := svc.CheckRegisterRateLimit(c.Request.Context(), c.ClientIP())
		if err != nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": ErrRateLimiterUnavailable.Error()})
			return
		}
		if !allowed {
			secs := int(retryAfter.Seconds())
			if secs < 1 {
				secs = 60
			}
			c.Header("Retry-After", strconv.Itoa(secs))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": ErrRateLimited.Error()})
			return
		}
		c.Next()
	}
}

// BillingMiddleware enforces commercial balance/subscription admission and acquires an atomic
// inflight balance reservation before forwarding to upstream AI providers.
// Supports both API-Key-authenticated gateway endpoints and JWT-authenticated Playground endpoints.
func BillingMiddleware(svc *Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		if svc == nil || !svc.cfg.Enabled || !isBillableRequest(c.Request) {
			c.Next()
			return
		}

		ctx := c.Request.Context()
		rs, err := svc.GetSettings(ctx)
		if err != nil {
			log.Error(ctx, "commercial billing load settings failed; failing closed", log.Cause(err))
			abortBillingUnavailable(c)
			return
		}
		if !rs.EnforceBilling {
			c.Next()
			return
		}

		projID, _ := contexts.GetProjectID(ctx)
		apiKey, _ := contexts.GetAPIKey(ctx)
		userID, isOwner, skip, ok := svc.resolveAdmissionPayer(c, rs, projID, apiKey)
		if skip {
			c.Next()
			return
		}
		if !ok {
			return
		}

		// The body is read once, here: moderation and pricing both look at it.
		breq, body, err := inspectBillingRequest(c)
		if err != nil {
			abortBilling(c, http.StatusBadRequest, "invalid_request_error", "invalid_request_body", "Failed to read the request body.")
			return
		}
		// Before anything counts or holds money for the request: a blocked one is neither rate counted nor reserved.
		if svc.moderateRequest(c, rs, userID, isOwner, body) {
			return
		}
		if !svc.checkAdmissionRPM(c, rs, userID) {
			return
		}
		currency, ok := svc.resolveAdmissionCurrency(c, rs)
		if !ok {
			return
		}

		if breq.model != "" {
			// Price and check the plan whitelist against what the gateway routes: the API key's model mapping applied.
			breq.model = orchestrator.NewModelMapper().MapModel(ctx, apiKey, breq.model)
		}

		state, ok := svc.admitAndReserve(c, rs, breq, currency, projID, userID, isOwner)
		if !ok {
			return
		}

		reqCtx := ctx
		var wsCancel context.CancelFunc
		if state.keepUntilClose {
			reqCtx, wsCancel = context.WithCancel(ctx)
			state.cancel = wsCancel
			svc.registerActiveWS(state.userID, state.requestID, wsCancel)
		}
		// The orchestrator reports the request row it persists: charges for this request are keyed by its ID.
		reqCtx = contexts.WithRequestRecordObserver(reqCtx, func(id int) { state.record.Store(int64(id)) })
		c.Request = c.Request.WithContext(withBillingState(reqCtx, state))
		svc.startReservationRenew(state)

		defer func() {
			if wsCancel != nil {
				svc.unregisterActiveWS(state.userID, state.requestID)
				wsCancel()
			}
			svc.releaseReservation(state)
		}()

		c.Next()

		switch {
		case state.perCall != nil:
			svc.chargePerCall(c, state)
		case !state.keepUntilClose:
			svc.estimateUnsettled(c, state)
		}
	}
}

func (s *Service) resolveAdmissionPayer(c *gin.Context, rs *RuntimeSettings, projID int, apiKey *ent.APIKey) (int, bool, bool, bool) {
	ctx := c.Request.Context()
	var (
		userID  int
		isOwner bool
		active  = true // JWT sessions: upstream checks the user's status on every request
	)
	if apiKey != nil {
		if apiKey.Type == apikey.TypeNoauth {
			return 0, false, true, false
		}
		payer, err := s.resolveKeyPayer(ctx, apiKey, projID)
		if err != nil {
			log.Error(ctx, "commercial billing resolve api key owner failed; failing closed", log.Cause(err))
			abortBillingUnavailable(c)
			return 0, false, false, false
		}
		if payer.userID <= 0 {
			log.Warn(ctx, "commercial billing could not resolve api key owner; failing closed")
			abortInsufficientBalance(c)
			return 0, false, false, false
		}
		userID, isOwner, active = payer.userID, payer.isOwner, payer.active
	} else if u, ok := contexts.GetUser(ctx); ok && u != nil {
		// JWT-authenticated inference route (e.g. POST /admin/playground/chat).
		userID = u.ID
		isOwner = u.IsOwner
	} else {
		return 0, false, true, false
	}
	if isOwner && !rs.EnforceForOwners {
		return 0, false, true, false
	}
	// Upstream API key auth does not check who created the key: a deactivated account's keys stop here.
	if !active {
		abortBilling(c, http.StatusForbidden, "permission_error", "account_disabled",
			"This account has been disabled. Please contact the administrator.")
		return 0, false, false, false
	}
	return userID, isOwner, false, true
}

func (s *Service) checkAdmissionRPM(c *gin.Context, rs *RuntimeSettings, userID int) bool {
	limit := rs.DefaultRPMPerUser
	if limit <= 0 {
		return true
	}
	ctx := c.Request.Context()
	allowed, retryAfter, err := s.rateLimiter.Allow(ctx, "rpm:user:"+strconv.Itoa(userID), limit, time.Minute)
	if err != nil {
		log.Error(ctx, "commercial billing rate limiter failed; failing closed", log.Cause(err))
		s.alerter.Notify(ctx, "rate_limiter_unavailable", "rpm", map[string]any{"user_id": userID, "error": err.Error()})
		abortBillingUnavailable(c)
		return false
	}
	if !allowed {
		c.Header("Retry-After", strconv.Itoa(max(int(retryAfter.Seconds()+0.999), 1)))
		abortBilling(c, http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded",
			"Too many requests per minute for this account. Retry later.")
		return false
	}
	return true
}

func (s *Service) resolveAdmissionCurrency(c *gin.Context, rs *RuntimeSettings) (string, bool) {
	ctx := c.Request.Context()
	// Usage cost is in the system currency; refuse to meter what cannot be converted to USD.
	currency, err := s.systemCurrency(ctx)
	if err != nil {
		log.Error(ctx, "commercial billing read system currency failed; failing closed", log.Cause(err))
		abortBillingUnavailable(c)
		return "", false
	}
	if _, err := unitsPerUSD(currency, rs.CNYPerUSD); err != nil {
		s.alerter.Notify(ctx, "billing_currency_unsupported", "system_currency", map[string]any{"currency": currency, "error": err.Error()})
		abortBilling(c, http.StatusServiceUnavailable, "billing_unavailable", "billing_currency_unsupported",
			"Billing does not support the configured system currency. Please contact the administrator.")
		return "", false
	}
	return currency, true
}

func (s *Service) quoteAdmissionReserve(c *gin.Context, rs *RuntimeSettings, breq billingRequest, currency string, userID int) (*perCallCharge, int64, bool) {
	ctx := c.Request.Context()
	// Endpoints without reliable token usage reserve and charge their per-call price; the rest quote by tokens.
	var (
		perCall      *perCallCharge
		reserveMicro int64
		err          error
	)
	if isPerCallEndpoint(c.Request) {
		var priced bool
		perCall, priced, err = s.perCallQuote(ctx, c.Request.URL.Path, breq)
		if err == nil && !priced {
			err = ErrModelNotPriced
		}
		reserveMicro = perCall.retailMicro()
	} else {
		var quote int64
		quote, err = s.quoteReserveMicro(ctx, breq, currency, rs)
		reserveMicro = max(quote, computeReserveMicro(rs.MinReserveMicroUSD, c.Request))
	}
	if errors.Is(err, ErrModelNotPriced) {
		s.alerter.Notify(ctx, "model_not_priced", breq.model, map[string]any{"model": breq.model, "user_id": userID})
		abortBilling(c, http.StatusForbidden, "permission_error", "model_not_priced",
			"This model has no price configured, so it cannot be billed. Please contact the administrator.")
		return nil, 0, false
	}
	if err != nil {
		log.Error(ctx, "commercial billing price the request failed; failing closed", log.Cause(err))
		abortBillingUnavailable(c)
		return nil, 0, false
	}
	if capMicro := rs.maxChargePerCallMicro(); capMicro > 0 && reserveMicro > capMicro {
		abortBilling(c, http.StatusBadRequest, "invalid_request_error", "max_charge_per_call_exceeded",
			fmt.Sprintf("Estimated charge %s exceeds the per-call limit of %s. Reduce max_tokens or n, or contact the administrator.", microUSD(reserveMicro), microUSD(capMicro)))
		return nil, 0, false
	}
	return perCall, reserveMicro, true
}

func (s *Service) admitAndReserve(c *gin.Context, rs *RuntimeSettings, breq billingRequest, currency string, projID, userID int, isOwner bool) (*inflightBillingState, bool) {
	ctx := c.Request.Context()
	// What the user has in flight before the funds are read; see the second look after the reservation.
	inflightBefore, err := s.Reservations().ActiveSum(ctx, userID)
	if err != nil {
		inflightBefore = math.MaxInt64 // not knowing means looking again; reserving fails closed if the store is down
	}
	now := time.Now()
	perCallEndpoint := isPerCallEndpoint(c.Request)
	funds, err := s.admissionFunds(ctx, rs, userID, breq.model, perCallEndpoint, now)
	if err != nil {
		log.Error(ctx, "commercial billing read the funds failed; failing closed", log.Cause(err))
		abortBillingUnavailable(c)
		return nil, false
	}
	// A debt is paid off before anything else runs, plan quota left or not; a plan with the wallet at 0 runs.
	if funds.balanceMicro < 0 {
		abortWalletInDebt(c)
		return nil, false
	}

	perCall, reserveMicro, ok := s.quoteAdmissionReserve(c, rs, breq, currency, userID)
	if !ok {
		return nil, false
	}
	ttl := s.cfg.InflightTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	keepUntilClose := strings.EqualFold(c.GetHeader("Upgrade"), "websocket") || strings.Contains(c.Request.URL.Path, "/realtime")
	if keepUntilClose && ttl < 30*time.Minute {
		ttl = 30 * time.Minute
	}

	reqID := uuid.NewString()
	allowed, activeInflight, err := s.Reservations().ReserveCapped(ctx, userID, reqID, reserveMicro, funds.availableMicro, rs.maxInflightOrDefault(), ttl)
	if errors.Is(err, ErrTooManyInflight) {
		c.Header("Retry-After", "1")
		abortBilling(c, http.StatusTooManyRequests, "rate_limit_error", "too_many_inflight",
			"Too many concurrent requests for this account. Retry after a running request finishes.")
		return nil, false
	}
	if err != nil {
		// Without the reservation store nothing bounds concurrent spending: fail closed.
		log.Error(ctx, "commercial inflight reserve failed; failing closed", log.Cause(err))
		s.alerter.Notify(ctx, "billing_unavailable", "reservation_store", map[string]any{"user_id": userID, "error": err.Error()})
		abortBillingUnavailable(c)
		return nil, false
	}
	// A request of the user that settled while the funds were read has let go of its reservation, yet its charge
	// may be missing from them. Only what was in flight before can have settled: unless the room left covers all
	// of it, look again now that this request holds its reservation.
	if allowed && funds.availableMicro-activeInflight-reserveMicro < inflightBefore {
		funds, allowed, ok = s.recheckSettledAdmission(c, rs, userID, reqID, breq.model, perCallEndpoint, activeInflight, reserveMicro, now)
		if !ok {
			return nil, false
		}
	}
	if !allowed {
		s.abortAdmissionDenied(c, rs, userID, funds, activeInflight, reserveMicro, now)
		return nil, false
	}
	return &inflightBillingState{
		userID:         userID,
		isOwner:        isOwner,
		projectID:      projID,
		requestID:      reqID,
		model:          breq.model,
		req:            breq,
		currency:       currency,
		perCall:        perCall,
		keepUntilClose: keepUntilClose,
		ttl:            ttl,
	}, true
}

func (s *Service) recheckSettledAdmission(c *gin.Context, rs *RuntimeSettings, userID int, reqID, model string, perCall bool, activeInflight, reserveMicro int64, now time.Time) (admissionFunds, bool, bool) {
	ctx := c.Request.Context()
	funds, err := s.admissionFunds(ctx, rs, userID, model, perCall, now)
	allowed := true
	if err != nil || funds.balanceMicro < 0 || funds.availableMicro-activeInflight < reserveMicro {
		_ = s.Reservations().Release(ctx, userID, reqID)
		allowed = false
	}
	switch {
	case err != nil:
		log.Error(ctx, "commercial billing read the funds failed; failing closed", log.Cause(err))
		abortBillingUnavailable(c)
		return funds, false, false
	case funds.balanceMicro < 0:
		abortWalletInDebt(c)
		return funds, false, false
	}
	return funds, allowed, true
}

func (s *Service) abortAdmissionDenied(c *gin.Context, rs *RuntimeSettings, userID int, funds admissionFunds, activeInflight, reserveMicro int64, now time.Time) {
	if funds.capBinds {
		if funds.capLeftMicro <= 0 {
			c.Header("Retry-After", strconv.Itoa(max(int(untilNextQuotaDay(rs, now).Seconds()), 1)))
		}
		abortBilling(c, http.StatusTooManyRequests, "insufficient_quota", "daily_spend_cap_exceeded",
			"This request would exceed the account's daily spending limit, which resets at midnight.")
		return
	}
	log.Info(
		c.Request.Context(), "commercial request rejected due to insufficient balance",
		log.Int("user_id", userID),
		log.Int64("balance_micro", funds.balanceMicro),
		log.Int64("sub_remain_micro", funds.subRemainMicro),
		log.Int64("inflight_micro", activeInflight),
		log.Int64("reserve_micro", reserveMicro),
	)
	abortInsufficientBalance(c)
}

// startReservationRenew keeps a long-running request's reservation alive until released or finished.
func (s *Service) startReservationRenew(state *inflightBillingState) {
	if state == nil || state.ttl <= 0 {
		return
	}
	interval := max(state.ttl/2, time.Second)
	renewCtx, cancel := context.WithCancel(context.Background())
	state.stopRenew = cancel
	store := s.Reservations()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error(context.Background(), "commercial reservation renew panicked", log.Any("panic", r))
			}
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C:
				if state.released.Load() {
					return
				}
				callCtx, callCancel := context.WithTimeout(renewCtx, 3*time.Second)
				err := store.Renew(callCtx, state.userID, state.requestID, state.ttl)
				callCancel()
				if err != nil && renewCtx.Err() == nil {
					log.Warn(context.Background(), "commercial renew inflight reservation failed",
						log.Int("user_id", state.userID), log.Cause(err))
				}
			}
		}
	}()
}

// registerActiveWS tracks a long-lived WebSocket/Realtime stream so deactivation or revocation can cancel it.
func (s *Service) registerActiveWS(userID int, requestID string, cancel context.CancelFunc) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if s.activeWS == nil {
		s.activeWS = make(map[int]map[string]context.CancelFunc)
	}
	if s.activeWS[userID] == nil {
		s.activeWS[userID] = make(map[string]context.CancelFunc)
	}
	s.activeWS[userID][requestID] = cancel
}

func (s *Service) unregisterActiveWS(userID int, requestID string) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if m := s.activeWS[userID]; m != nil {
		delete(m, requestID)
		if len(m) == 0 {
			delete(s.activeWS, userID)
		}
	}
}

// CancelUserStreams terminates all active WebSocket/Realtime streams belonging to userID on this instance.
func (s *Service) CancelUserStreams(userID int) {
	s.wsMu.Lock()
	m := s.activeWS[userID]
	delete(s.activeWS, userID)
	s.wsMu.Unlock()
	for _, cancel := range m {
		cancel()
	}
}

// CancelAllStreams terminates all active WebSocket/Realtime streams on this instance.
func (s *Service) CancelAllStreams() {
	s.wsMu.Lock()
	all := s.activeWS
	s.activeWS = nil
	s.wsMu.Unlock()
	for _, m := range all {
		for _, cancel := range m {
			cancel()
		}
	}
}

// HandleUserDeactivated runs after an account is deactivated or deleted: drop cached API key owner
// entries for the user and cancel their active WebSocket/Realtime streams.
func (s *Service) HandleUserDeactivated(_ context.Context, userID int) {
	s.InvalidateOwnerCacheForUser(userID)
	s.CancelUserStreams(userID)
}

// releaseReservation frees the request's in-flight reservation, once.
func (s *Service) releaseReservation(state *inflightBillingState) {
	if !state.released.CompareAndSwap(false, true) {
		return
	}
	if state.stopRenew != nil {
		state.stopRenew()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.reservations.Release(ctx, state.userID, state.requestID); err != nil {
		log.Warn(ctx, "commercial release inflight reservation failed", log.Cause(err))
	}
}

// admissionFunds is what a request may reserve against: the wallet and the plan quota, less the estimates waiting
// to be charged, bounded by what the daily spend cap leaves.
type admissionFunds struct {
	balanceMicro, subRemainMicro, availableMicro, capLeftMicro int64
	capBinds                                                   bool
}

// admissionFunds reads the funds of userID for a request of model; the wallet is created if missing.
func (s *Service) admissionFunds(ctx context.Context, rs *RuntimeSettings, userID int, model string, perCall bool, now time.Time) (admissionFunds, error) {
	wallet, err := s.store.EnsureWallet(ctx, userID, 0, nil)
	if err != nil {
		return admissionFunds{}, fmt.Errorf("ensure wallet: %w", err)
	}
	// A plan pays only for models its whitelist covers; a whitelist does not cover an unknown model.
	sub, err := s.store.GetActiveSubscription(ctx, userID, quotaLocation(rs))
	if err != nil {
		log.Warn(ctx, "commercial billing load subscription failed", log.Cause(err))
	}
	subRemain := SubscriptionRemainingMicro(sub)
	if sub != nil && !PlanAllowsModel(sub.AllowedModels, model) {
		subRemain = 0
	}
	if !perCall {
		subRemain = sub.retailCovered(subRemain, multiplierPPM(rs)) // token prices follow the sell multiplier
	}
	// Estimates waiting for their grace period hold their amount like in-flight reservations, and count
	// toward today's spend with what was charged.
	usage, err := s.store.dailyUsage(ctx, userID, quotaDay(rs, now))
	if err != nil {
		return admissionFunds{}, fmt.Errorf("load daily usage: %w", err)
	}
	f := admissionFunds{balanceMicro: wallet.BalanceMicro, subRemainMicro: subRemain}
	f.availableMicro = wallet.BalanceMicro + subRemain - usage.pendingMicro
	// A daily spend cap bounds what in-flight requests may reserve, as the balance does.
	f.capLeftMicro = usage.capMicro(rs) - usage.spentMicro - usage.pendingMicro
	if f.capBinds = usage.capMicro(rs) > 0 && f.capLeftMicro < f.availableMicro; f.capBinds {
		f.availableMicro = f.capLeftMicro
	}
	return f, nil
}

func abortWalletInDebt(c *gin.Context) {
	abortBilling(c, http.StatusPaymentRequired, "insufficient_quota", "wallet_in_debt",
		"This account's wallet balance is negative (in debt). Please top up to clear the debt before sending more requests.")
}

func abortBilling(c *gin.Context, status int, errType, code, message string) {
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"type": errType, "code": code, "message": message}})
}

func abortBillingUnavailable(c *gin.Context) {
	c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
		"error": gin.H{
			"type":    "billing_unavailable",
			"code":    "service_unavailable",
			"message": "Billing verification service is temporarily unavailable. Please retry shortly.",
		},
	})
}

func abortInsufficientBalance(c *gin.Context) {
	c.AbortWithStatusJSON(http.StatusPaymentRequired, gin.H{
		"error": gin.H{
			"type":    "insufficient_quota",
			"code":    "insufficient_balance",
			"message": "Insufficient account balance or active plan quota. Please top up in the Billing Console.",
		},
	})
}

// HandleUsageLogRecorded is invoked via UsageLogService.OnUsageLogRecorded whenever an LLM request
// (standard HTTP, streaming, Playground, Codex, or Realtime) completes.
// It settles actual retail usage (upstream cost * sell multiplier) against subscription quota & wallet
// and releases the in-flight reservation for single-shot requests.
func (s *Service) HandleUsageLogRecorded(ctx context.Context, ul *ent.UsageLog) {
	if s == nil || !s.cfg.Enabled || ul == nil {
		return
	}
	_ = s.settleUsageLog(ctx, ul)
}

// usagePayer resolves who pays for ul: the admission state's user, else the API key's owner, else the Playground
// user the request records, else the user in ctx. userID is 0 when nobody can be identified.
func (s *Service) usagePayer(ctx context.Context, state *inflightBillingState, ul *ent.UsageLog) (userID int, isOwner bool, err error) {
	if state != nil && state.userID > 0 {
		return state.userID, state.isOwner, nil
	}
	keyEntity, _ := contexts.GetAPIKey(ctx)
	if keyEntity == nil && ul.APIKeyID > 0 && s.entClient != nil {
		k, err := authz.RunWithSystemBypass(ctx, "commercial-usage-apikey", func(bctx context.Context) (*ent.APIKey, error) {
			return s.entClient.APIKey.Get(schematype.SkipSoftDelete(bctx), ul.APIKeyID) // a key deleted since still names its user
		})
		if err != nil && !ent.IsNotFound(err) {
			return 0, false, err
		}
		keyEntity = k
	}
	if keyEntity == nil && ul.APIKeyID == 0 {
		if userID, isOwner, err = s.requestUser(ctx, ul.RequestID); err != nil || userID > 0 {
			return userID, isOwner, err
		}
	}
	// Never guess the payer on errors: billing the project owner could exempt the usage.
	if userID, isOwner, err = s.ResolveAPIKeyOwner(ctx, keyEntity, ul.ProjectID); err != nil || userID > 0 {
		return userID, isOwner, err
	}
	if u, ok := contexts.GetUser(ctx); ok && u != nil {
		return u.ID, u.IsOwner, nil
	}
	return 0, false, nil
}

// requestUser is the Playground user request requestID records; 0 when it records none.
func (s *Service) requestUser(ctx context.Context, requestID int) (userID int, isOwner bool, err error) {
	if requestID <= 0 || s.entClient == nil {
		return 0, false, nil
	}
	u, err := authz.RunWithSystemBypass(ctx, "commercial-request-user", func(bctx context.Context) (*ent.User, error) {
		req, err := s.entClient.Request.Query().Where(request.ID(requestID)).Select(request.FieldUserID).Only(bctx)
		if err != nil || req.UserID == nil {
			return nil, err
		}
		return s.entClient.User.Get(bctx, *req.UserID)
	})
	if err != nil && !ent.IsNotFound(err) {
		return 0, false, err
	}
	if u == nil {
		return 0, false, nil
	}
	return u.ID, u.IsOwner, nil
}

// settleUsageLog settles ul against its payer. It alerts what goes wrong, and returns an error when ul stays
// unsettled so the reconcile job retries it; usage nobody pays for (no payer, exempt, billing off) returns nil.
func (s *Service) settleUsageLog(ctx context.Context, ul *ent.UsageLog) error {
	state := getBillingState(ctx)
	userID, isOwner, err := s.usagePayer(ctx, state, ul)
	if err != nil {
		s.alerter.Notify(ctx, "settlement_failed", "resolve_user", map[string]any{"usage_log_id": ul.ID, "error": err.Error()})
		return err
	}
	if userID <= 0 {
		return nil
	}

	rs, err := s.GetSettings(ctx)
	if err != nil {
		s.alerter.Notify(ctx, "settlement_failed", "settings_unavailable",
			map[string]any{"usage_log_id": ul.ID, "user_id": userID, "error": err.Error()})
		return err
	}
	if !rs.EnforceBilling || (isOwner && !rs.EnforceForOwners) {
		return nil
	}

	requestModel, err := s.requestModel(ctx, state, ul)
	if err != nil {
		s.alerter.Notify(ctx, "settlement_failed", "request_model",
			map[string]any{"usage_log_id": ul.ID, "user_id": userID, "error": err.Error()})
		return err
	}

	upstreamMicro, priced, err := s.usageCostMicro(ctx, ul, rs.CNYPerUSD)
	if err != nil {
		payload := map[string]any{"usage_log_id": ul.ID, "user_id": userID, "error": err.Error()}
		if errors.Is(err, ErrUnsupportedCurrency) {
			s.alerter.Notify(ctx, "billing_currency_unsupported", "system_currency", payload)
		} else {
			s.alerter.Notify(ctx, "settlement_failed", "system_currency_unavailable", payload)
		}
		return err
	}

	// A price of 0 charges 0; only usage without any price falls back to the per-1K rate, its cost unknown.
	retailMicro := ApplyMultiplier(upstreamMicro, sellMultiplier(rs))
	if !priced {
		retailMicro = fallbackRetailMicro(ul.TotalTokens, rs.FallbackPer1KMicroUSD)
	}
	perCall := state != nil && state.perCall != nil
	if perCall {
		retailMicro = 0 // the per-call price pays for the request; the settlement records the upstream cost
	}

	settlement := UsageSettlement{
		UsageLogID:        ul.ID,
		RequestID:         ul.RequestID,
		UserID:            userID,
		ProjectID:         ul.ProjectID,
		ModelID:           ul.ModelID,
		ChannelID:         ul.ChannelID,
		PromptTokens:      ul.PromptTokens,
		CompletionTokens:  ul.CompletionTokens,
		CachedTokens:      ul.PromptCachedTokens,
		UpstreamCostMicro: upstreamMicro,
		RetailChargeMicro: retailMicro,
		RequestModel:      requestModel,
		SpendDay:          quotaDay(rs, cmp.Or(ul.CreatedAt, time.Now())), // the day the usage happened
		QuotaZone:         quotaLocation(rs),
	}
	settlement.UpstreamCostUnknown = !priced
	if priced && !perCall {
		settlement.RetailMultiplierPPM = multiplierPPM(rs)
	}

	settleCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := s.store.SettleUsage(settleCtx, settlement)
	if err == nil && state != nil {
		if rid := state.recordID(); rid == 0 || rid == ul.RequestID {
			state.settled.Store(true) // no estimate for this request
		}
	}
	if err != nil {
		log.Error(settleCtx, "commercial usage settlement failed",
			log.Int("usage_log_id", ul.ID),
			log.Int("user_id", userID),
			log.Cause(err),
		)
		s.alerter.Notify(settleCtx, "settlement_failed", "settle_usage",
			map[string]any{"usage_log_id": ul.ID, "user_id": userID, "retail_charge_micro": retailMicro, "error": err.Error()})
	} else if !priced && !rs.AllowUnpricedModels && !perCall {
		// Admission rejects unpriced models it can identify; this usage got past it (e.g. a multipart request).
		s.alerter.Notify(settleCtx, "unpriced_usage", ul.ModelID,
			map[string]any{"usage_log_id": ul.ID, "user_id": userID, "model_id": ul.ModelID, "retail_charge_micro": retailMicro})
	}
	if res != nil && res.WalletDeductedMicro > 0 && res.BalanceAfterMicro < 0 {
		s.alerter.Notify(settleCtx, "wallet_negative", "balance_below_zero",
			map[string]any{"user_id": userID, "balance_micro": res.BalanceAfterMicro})
	}
	if capMicro := rs.maxChargePerCallMicro(); res != nil && capMicro > 0 && retailMicro > capMicro {
		s.alerter.Notify(settleCtx, "charge_exceeded_cap", ul.ModelID, map[string]any{
			"usage_log_id": ul.ID, "user_id": userID, "model_id": ul.ModelID,
			"retail_charge_micro": retailMicro, "cap_micro": capMicro,
		})
	}

	if state != nil && state.keepUntilClose && state.cancel != nil {
		// Enforce per-turn balance termination for long-lived WebSocket / Realtime sessions so a
		// single connection cannot continue issuing unbounded turns after exhausting balance & quota,
		// or once the wallet is in debt, as admission refuses new requests then.
		if w, wErr := s.store.GetWallet(settleCtx, userID); wErr == nil && w != nil {
			sub, _ := s.store.GetActiveSubscription(settleCtx, userID, quotaLocation(rs))
			subRemain := SubscriptionRemainingMicro(sub)
			if sub != nil && !PlanAllowsModel(sub.AllowedModels, requestModel) {
				subRemain = 0
			}
			if w.BalanceMicro < 0 || w.BalanceMicro+subRemain <= 0 {
				log.Warn(settleCtx, "terminating long-lived websocket/realtime session after balance exhaustion",
					log.Int("user_id", userID),
					log.Int64("balance_micro", w.BalanceMicro),
					log.Int64("sub_remain_micro", subRemain),
				)
				state.cancel()
			}
		}
	}

	// A per-call request keeps its reservation until the middleware charges it after the response.
	if state != nil && !state.keepUntilClose && !perCall && state.released.CompareAndSwap(false, true) {
		_ = s.reservations.Release(settleCtx, state.userID, state.requestID)
	}
	return err
}

// requestModel is the model the user requested, after their API key's model mapping: what plan whitelists are
// checked against at admission, rather than the model a channel mapped it to (ul.ModelID). It comes from the
// admission state, else from the request record; "" when neither knows it.
func (s *Service) requestModel(ctx context.Context, state *inflightBillingState, ul *ent.UsageLog) (string, error) {
	if state != nil && state.model != "" {
		return state.model, nil
	}
	if ul.RequestID <= 0 || s.entClient == nil {
		return "", nil
	}
	req, err := authz.RunWithSystemBypass(ctx, "commercial-request-model", func(bctx context.Context) (*ent.Request, error) {
		return s.entClient.Request.Query().Where(request.ID(ul.RequestID)).Select(request.FieldModelID).Only(bctx)
	})
	if ent.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return req.ModelID, nil
}
