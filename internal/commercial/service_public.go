// 职责: 提供无需登录的品牌信息，以及公开模型价格表（与结算同口径的路由价换算成美元再乘零售倍率）与在售套餐。
// 关联文件:
//   internal/commercial/service_settings.go
//   internal/commercial/handlers_public.go
//   internal/commercial/pricing.go
//   internal/server/biz/system.go
// 注意事项:
//   价格表不能返回零售倍率或上游成本，否则可以倒推成本价。
//   只展示价格的基础条目，不含按时段生效的覆盖价；分档价展示最高一档。
//   品牌信息的 API 地址只取配置，不取请求的 Host：没配置时返回空，前端用自己的 origin；否则按路径缓存的 CDN 可被改了 Host 的请求投毒。

package commercial

import (
	"context"
	"math"
	"strings"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/objects"
)

// GetPublicBrand returns unauthenticated white-label brand info for the portal, login, and title sync. The API base
// is configured or empty, never the request's Host.
func (s *Service) GetPublicBrand(ctx context.Context) (*PublicBrandInfo, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	apiBase := strings.TrimRight(strings.TrimSpace(rs.PublicAPIBaseURL), "/")
	if apiBase == "" {
		apiBase = strings.TrimRight(strings.TrimSpace(rs.PublicWebBaseURL), "/")
	}

	brandName := strings.TrimSpace(rs.BrandName)
	brandLogo := strings.TrimSpace(rs.BrandLogoURL)
	if s.systemService != nil && (brandName == "" || brandLogo == "") {
		_ = authz.RunWithSystemBypassVoid(ctx, "commercial-read-brand", func(bctx context.Context) error {
			if brandName == "" {
				if bn, err := s.systemService.BrandName(bctx); err == nil && strings.TrimSpace(bn) != "" && bn != "AxonHub" {
					brandName = bn
				}
			}
			if brandLogo == "" {
				if bl, err := s.systemService.BrandLogo(bctx); err == nil && strings.TrimSpace(bl) != "" {
					brandLogo = bl
				}
			}
			return nil
		})
	}

	return &PublicBrandInfo{
		BrandName:             brandName,
		BrandNameZh:           rs.BrandNameZh,
		BrandTagline:          rs.BrandTagline,
		BrandTaglineZh:        rs.BrandTaglineZh,
		BrandDescription:      rs.BrandDescription,
		BrandDescriptionZh:    rs.BrandDescriptionZh,
		BrandLogoURL:          brandLogo,
		SupportEmail:          rs.SupportEmail,
		DocsURL:               strings.TrimSpace(rs.DocsURL),
		PublicAPIBaseURL:      apiBase,
		AllowSelfRegistration: s.registrationMode(rs) != RegistrationClosed,
		DefaultCurrency:       rs.DefaultCurrency,
		CNYPerUSD:             rs.CNYPerUSD,
		WelcomeCreditUSD:      MicroToUSD(rs.WelcomeCreditMicroUSD),
	}, nil
}

// GetPublicPricing returns the enabled AxonHub models priced from the same sources settlement uses, and the active plans.
func (s *Service) GetPublicPricing(ctx context.Context) ([]PublicModelPricing, []Plan, *RuntimeSettings, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	plans, err := s.store.ListPlans(ctx, true)
	if err != nil {
		return nil, nil, nil, err
	}

	models := make([]PublicModelPricing, 0)
	if s.entClient == nil {
		return models, plans, rs, nil
	}
	rows, err := authz.RunWithSystemBypass(ctx, "commercial-public-models", func(bctx context.Context) ([]*ent.Model, error) {
		return s.entClient.Model.Query().
			Where(model.StatusEQ(model.StatusEnabled)).
			Order(ent.Asc(model.FieldDeveloper), ent.Asc(model.FieldName)).
			All(bctx)
	})
	if err != nil {
		return nil, nil, nil, err
	}
	currency, err := s.systemCurrency(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, m := range rows {
		item := PublicModelPricing{
			ModelID:   m.ModelID,
			Name:      m.Name,
			Developer: m.Developer,
			Type:      string(m.Type),
			Group:     m.Group,
		}
		if m.ModelCard != nil {
			item.ContextWindow = m.ModelCard.Limit.Context
			item.MaxOutputTokens = m.ModelCard.Limit.Output
			item.Reasoning = m.ModelCard.Reasoning.Supported
			item.Vision = m.ModelCard.Vision
			item.ToolCall = m.ModelCard.ToolCall
			item.ModalitiesInput = m.ModelCard.Modalities.Input
			item.ModalitiesOutput = m.ModelCard.Modalities.Output
		}
		routes, err := s.routePrices(ctx, m.ModelID)
		if err != nil {
			return nil, nil, nil, err
		}
		if err := setRetailPrices(&item, routes, currency, rs); err != nil {
			return nil, nil, nil, err
		}
		models = append(models, item)
	}
	return models, plans, rs, nil
}

// setRetailPrices fills item's prices from its routes: per item the highest price across routes, converted to
// USD and multiplied by the sell multiplier. A model is priced only when it has routes and every route has a price.
func setRetailPrices(item *PublicModelPricing, routes []routePrice, systemCurrency string, rs *RuntimeSettings) error {
	item.Priced = len(routes) > 0
	pricedRoutes := 0
	for _, r := range routes {
		if r.price == nil {
			item.Priced = false
			continue
		}
		rate, err := unitsPerUSD(routeCurrency(r, systemCurrency), rs.CNYPerUSD)
		if err != nil {
			return err
		}
		pricedRoutes++
		if !r.library {
			item.PriceSource = "channel"
		} else if item.PriceSource == "" {
			item.PriceSource = "model_library"
		}
		k := sellMultiplier(rs) / rate
		u := baseUnitPrices(*r.price)
		item.InputPer1MUSD = max(item.InputPer1MUSD, round4(u.input*k))
		item.OutputPer1MUSD = max(item.OutputPer1MUSD, round4(u.output*k))
		item.CacheReadPer1M = max(item.CacheReadPer1M, round4(u.cacheRead*k))
		item.CacheWritePer1M = max(item.CacheWritePer1M, round4(u.cacheWrite*k))
		item.PerRequestUSD = max(item.PerRequestUSD, round4(u.perRequest*k))
	}
	item.HighestOfChannel = pricedRoutes > 1
	return nil
}

func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

// unitPrices are a price's rates per 1M tokens in the price's currency, plus flat fees charged per request.
type unitPrices struct{ input, output, cacheRead, cacheWrite, perRequest float64 }

// baseUnitPrices reads the unscheduled items of p; tiered items report their highest tier.
func baseUnitPrices(p objects.ModelPrice) unitPrices {
	var u unitPrices
	for _, it := range p.Items {
		var rate *float64
		switch it.ItemCode {
		case objects.PriceItemCodeUsage:
			rate = &u.input
		case objects.PriceItemCodeCompletion:
			rate = &u.output
		case objects.PriceItemCodePromptCachedToken:
			rate = &u.cacheRead
		case objects.PriceItemCodeWriteCachedTokens:
			rate = &u.cacheWrite
		default:
			continue // Realtime rates are not listed here
		}
		pricings := []objects.Pricing{it.Pricing}
		for _, v := range it.PromptWriteCacheVariants {
			pricings = append(pricings, v.Pricing)
		}
		for _, pr := range pricings {
			switch pr.Mode {
			case objects.PricingModeUsagePerUnit:
				if pr.UsagePerUnit != nil {
					*rate = max(*rate, pr.UsagePerUnit.InexactFloat64())
				}
			case objects.PricingModeTiered, objects.PricingModeVolume:
				if pr.UsageTiered != nil {
					for _, t := range pr.UsageTiered.Tiers {
						*rate = max(*rate, t.PricePerUnit.InexactFloat64())
					}
				}
			case objects.PricingModeFlatFee:
				if pr.FlatFee != nil {
					u.perRequest += pr.FlatFee.InexactFloat64()
				}
			}
		}
	}
	return u
}
