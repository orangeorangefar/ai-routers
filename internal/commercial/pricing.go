// 职责: 计费取价：读取系统货币（短缓存）并把上游成本换算成微美元，按结算口径列出模型在各条路由上的价格。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/service_public.go
//   internal/server/biz/commercial_price.go
//   internal/server/biz/usage_log.go
//   internal/server/orchestrator/candidates.go
// 注意事项:
//   渠道模型价按系统货币录入，模型库价（Models 菜单，$/M）恒为美元；usage_log.cost_price_reference_id 以 model_library: 开头时成本是美元。
//   只支持 USD 和 CNY（除以 cny_per_usd），其他系统货币一律返回 ErrUnsupportedCurrency，不猜汇率。
//   路由沿用 orchestrator.DefaultSelector 的结构匹配（启用模型的关联，模型不存在时退到渠道直连），不看 When 条件与端点过滤，
//   只会比实际可选的路由多、不会少；候选选择逻辑变化时要同步这里。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
)

// ErrUnsupportedCurrency means the system currency cannot be converted to USD.
var ErrUnsupportedCurrency = errors.New("billing does not support the system currency")

const (
	pricingCacheTTL     = 30 * time.Second
	maxCachedModelIDLen = 256
)

// routePrice is the price usage is billed at on one route: an enabled channel and the model it sends upstream.
type routePrice struct {
	price   *objects.ModelPrice // nil: neither the channel nor the model library prices the model
	library bool                // model library price, in USD; channel prices are in the system currency
}

// routePricer lists the routes a request model can take; it is empty when no enabled channel serves the model.
type routePricer func(ctx context.Context, requestModel string) ([]routePrice, error)

type cachedRoutes struct {
	routes  []routePrice
	expires time.Time
}

// pricingState holds the Service's price sources. Without a pricer (unit tests) no model has routes.
type pricingState struct {
	pricer routePricer

	routesMu sync.Mutex
	routes   map[string]cachedRoutes

	currencyMu sync.Mutex
	currency   string
	currencyAt time.Time
}

// systemCurrency returns the system currency (Settings > General) channel prices are entered in, cached for
// 30 seconds. When a refresh fails, the last code read keeps serving until the next refresh.
func (s *Service) systemCurrency(ctx context.Context) (string, error) {
	p := &s.pricing
	p.currencyMu.Lock()
	defer p.currencyMu.Unlock()
	if p.currency != "" && time.Since(p.currencyAt) < pricingCacheTTL {
		return p.currency, nil
	}
	if s.systemService == nil {
		return "USD", nil
	}
	gs, err := authz.RunWithSystemBypass(ctx, "commercial-system-currency", func(bctx context.Context) (*biz.SystemGeneralSettings, error) {
		return s.systemService.GeneralSettings(bctx)
	})
	if err != nil {
		if p.currency == "" {
			return "", fmt.Errorf("read system currency: %w", err)
		}
		log.Warn(ctx, "commercial billing keeps the last system currency after a read failure", log.Cause(err))
	} else {
		p.currency = strings.ToUpper(strings.TrimSpace(gs.CurrencyCode))
	}
	p.currencyAt = time.Now()
	return p.currency, nil
}

// unitsPerUSD returns how many units of currency make one US dollar.
func unitsPerUSD(currency string, cnyPerUSD float64) (float64, error) {
	switch strings.ToUpper(strings.TrimSpace(currency)) {
	case "USD":
		return 1, nil
	case "CNY":
		if cnyPerUSD > 0 && !math.IsInf(cnyPerUSD, 0) {
			return cnyPerUSD, nil
		}
		return 0, fmt.Errorf("%w: cny_per_usd must be a positive number", ErrUnsupportedCurrency)
	default:
		return 0, fmt.Errorf("%w: %q", ErrUnsupportedCurrency, currency)
	}
}

// costMicroUSD converts an upstream cost in currency to micro-USD.
func costMicroUSD(cost float64, currency string, cnyPerUSD float64) (int64, error) {
	rate, err := unitsPerUSD(currency, cnyPerUSD)
	if err != nil || !(cost > 0) {
		return 0, err
	}
	return USDToMicro(cost / rate), nil
}

// routeCurrency is the currency a route's price is entered in.
func routeCurrency(r routePrice, systemCurrency string) string {
	if r.library {
		return "USD"
	}
	return systemCurrency
}

// usageCostMicro converts a usage log's cost to micro-USD; priced is false when the usage had no price.
func (s *Service) usageCostMicro(ctx context.Context, ul *ent.UsageLog, cnyPerUSD float64) (micro int64, priced bool, err error) {
	if ul.TotalCost == nil {
		return 0, false, nil
	}
	currency := "USD"
	if !strings.HasPrefix(ul.CostPriceReferenceID, biz.ModelLibraryPriceReferencePrefix) {
		if currency, err = s.systemCurrency(ctx); err != nil {
			return 0, false, err
		}
	}
	micro, err = costMicroUSD(*ul.TotalCost, currency, cnyPerUSD)
	return micro, err == nil, err
}

// fallbackRetailMicro is the retail charge for tokens of usage that has no price: per1K micro-USD per 1K tokens,
// at least 1 micro-USD.
func fallbackRetailMicro(tokens, per1K int64) int64 {
	if tokens <= 0 || per1K <= 0 {
		return 0
	}
	return max(mulDiv(tokens, per1K, 1000), 1)
}

// sellMultiplier is the retail multiplier applied to upstream cost.
func sellMultiplier(rs *RuntimeSettings) float64 {
	if rs.SellPriceMultiplier > 0 {
		return rs.SellPriceMultiplier
	}
	return 1
}

// routePrices lists the price of each route requestModel can take, cached for 30 seconds.
func (s *Service) routePrices(ctx context.Context, requestModel string) ([]routePrice, error) {
	p := &s.pricing
	if p.pricer == nil || requestModel == "" {
		return nil, nil
	}
	p.routesMu.Lock()
	c, ok := p.routes[requestModel]
	p.routesMu.Unlock()
	if ok && time.Now().Before(c.expires) {
		return c.routes, nil
	}
	routes, err := p.pricer(ctx, requestModel)
	if err != nil {
		return nil, err
	}
	if len(requestModel) <= maxCachedModelIDLen { // model ids come from tenants: keep oversized keys out of memory
		p.routesMu.Lock()
		// ponytail: clearing the whole map at 10k models; use an LRU if tenants churn model names.
		if p.routes == nil || len(p.routes) >= 10_000 {
			p.routes = make(map[string]cachedRoutes)
		}
		p.routes[requestModel] = cachedRoutes{routes: routes, expires: time.Now().Add(pricingCacheTTL)}
		p.routesMu.Unlock()
	}
	return routes, nil
}

// newRoutePricer resolves routes like orchestrator.DefaultSelector does structurally: the associations of the
// enabled AxonHub model, or every enabled channel serving the model directly when no such model exists. Each
// route is priced like computeUsageCost: the channel price of the actual model, else its model library price.
func newRoutePricer(channels *biz.ChannelService, models *biz.ModelService) routePricer {
	return func(ctx context.Context, requestModel string) ([]routePrice, error) {
		return authz.RunWithSystemBypass(ctx, "commercial-route-prices", func(bctx context.Context) ([]routePrice, error) {
			type route struct {
				ch     *biz.Channel
				target string
			}
			enabled := channels.GetEnabledChannels()
			var found []route
			m, err := models.GetModelByModelID(bctx, requestModel, model.StatusEnabled)
			switch {
			case err == nil:
				byID := make(map[int]*biz.Channel, len(enabled))
				for _, ch := range enabled {
					byID[ch.ID] = ch
				}
				assocs := biz.EffectiveModelAssociations(channels.SystemService.ModelSettingsOrDefault(bctx), m)
				for _, match := range biz.MatchAssociations(assocs, enabled) {
					for _, conn := range match.Connections {
						ch := byID[conn.Channel.ID]
						if ch == nil {
							continue
						}
						for _, e := range conn.Models {
							found = append(found, route{ch: ch, target: e.ActualModel})
						}
					}
				}
			case ent.IsNotFound(err):
				for _, ch := range enabled {
					if e, ok := ch.GetModelEntries()[requestModel]; ok {
						found = append(found, route{ch: ch, target: e.ActualModel})
					}
				}
			default:
				return nil, fmt.Errorf("resolve model %q: %w", requestModel, err)
			}

			out := make([]routePrice, 0, len(found))
			for _, r := range found {
				if p, ok := r.ch.ModelPrice(r.target); ok {
					out = append(out, routePrice{price: &p})
					continue
				}
				lib, ok, err := channels.ModelLibraryPrice(bctx, r.target)
				if err != nil {
					return nil, err
				}
				if !ok {
					lib = nil
				}
				out = append(out, routePrice{price: lib, library: ok})
			}
			return out, nil
		})
	}
}
