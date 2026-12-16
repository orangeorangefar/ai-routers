// 职责: 按次计费：识别不产生可靠 token 用量的端点（图片、音频、视频、审核、搜索），准入时按按次价格预扣、没有价格就拒绝，
//   请求成功（2xx）后按次扣费。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/store_charges.go
//   internal/commercial/billing_reserve.go
//   internal/server/routes.go
// 注意事项:
//   这些端点的上游响应要么不带用量（TTS、STT、视频提交、审核、搜索、多数图片模型），要么只有不能可靠计价的图片 token，
//   所以只按按次价格收费；同一请求写了 usage_log 时只记上游成本，零售额记 0，不重复收费。
//   按次价格 price_micro 是零售价，不乘零售倍率；图片端点按请求的 n（张数）计，其他端点按 1 次计；
//   没有启用的按次价格时一律 403 model_not_priced，allow_unpriced_models 不放行这些端点。

package commercial

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/log"
)

// perCallPathSuffixes are the endpoints billed per call, matched on the request path so /v1, /codex and the
// Doubao task group are all covered.
var perCallPathSuffixes = []string{
	"/images/generations", "/images/edits",
	"/videos", "/contents/generations/tasks",
	"/audio/speech", "/audio/transcriptions", "/audio/translations",
	"/moderations", "/alpha/search",
}

func isPerCallEndpoint(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost {
		return false
	}
	p := strings.ToLower(strings.TrimRight(r.URL.Path, "/"))
	for _, suffix := range perCallPathSuffixes {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

// perCallCharge is what a per-call request costs: units calls at priceMicro each.
type perCallCharge struct {
	priceMicro int64
	units      int64
}

func (p *perCallCharge) retailMicro() int64 {
	if p == nil {
		return 0
	}
	return p.priceMicro * p.units
}

func isImagePerCallPath(path string) bool {
	p := strings.ToLower(strings.TrimRight(path, "/"))
	return strings.HasSuffix(p, "/images/generations") || strings.HasSuffix(p, "/images/edits")
}

// perCallQuote prices a per-call request; ok is false when model has no enabled per-call price.
func (s *Service) perCallQuote(ctx context.Context, path string, req billingRequest) (*perCallCharge, bool, error) {
	price, ok, err := s.store.EnabledCallPrice(ctx, req.model)
	if err != nil || !ok {
		return nil, false, err
	}
	units := int64(1)
	if isImagePerCallPath(path) {
		units = max(req.choices, 1)
	}
	return &perCallCharge{priceMicro: price, units: units}, true, nil
}

// chargePerCall charges a per-call request whose response succeeded, once per request.
func (s *Service) chargePerCall(c *gin.Context, state *inflightBillingState) {
	if status := c.Writer.Status(); !c.Writer.Written() || status < 200 || status >= 300 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()

	day, zone := "", (*time.Location)(nil)
	if rs, err := s.GetSettings(ctx); err == nil {
		day, zone = quotaDay(rs, time.Now()), quotaLocation(rs)
	}
	charge := RequestCharge{
		Key:               state.chargeKey(),
		Kind:              chargeKindPerCall,
		RequestID:         state.recordID(),
		UserID:            state.userID,
		ProjectID:         state.projectID,
		ModelID:           state.model,
		Units:             state.perCall.units,
		RetailChargeMicro: state.perCall.retailMicro(),
		Note:              fmt.Sprintf("Per-call %s x%d", state.model, state.perCall.units),
		SpendDay:          day,
		QuotaZone:         zone,
	}
	res, _, err := s.store.ChargeRequest(ctx, charge)
	if err != nil {
		log.Error(ctx, "commercial per-call charge failed", log.Int("user_id", state.userID), log.String("charge_key", charge.Key), log.Cause(err))
		s.alerter.Notify(ctx, "settlement_failed", "per_call_charge", map[string]any{
			"user_id": state.userID, "model": state.model, "charge_key": charge.Key,
			"retail_charge_micro": charge.RetailChargeMicro, "error": err.Error(),
		})
		return
	}
	if res != nil && res.WalletDeductedMicro > 0 && res.BalanceAfterMicro < 0 {
		s.alerter.Notify(ctx, "wallet_negative", "balance_below_zero", map[string]any{"user_id": state.userID, "balance_micro": res.BalanceAfterMicro})
	}
}
