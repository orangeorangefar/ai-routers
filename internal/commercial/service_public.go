// 职责: 提供无需登录的品牌信息，以及公开模型价格表（上游成本乘零售倍率）与在售套餐。
// 关联文件:
//   internal/commercial/service_settings.go
//   internal/commercial/handlers_public.go
//   internal/server/biz/system.go

package commercial

import (
	"context"
	"math"
	"strings"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/model"
)

// GetPublicBrand returns unauthenticated white-label brand info for the portal, login, and title sync.
func (s *Service) GetPublicBrand(ctx context.Context, requestOrigin string) (*PublicBrandInfo, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	apiBase := strings.TrimRight(strings.TrimSpace(rs.PublicAPIBaseURL), "/")
	if apiBase == "" {
		apiBase = strings.TrimRight(strings.TrimSpace(rs.PublicWebBaseURL), "/")
	}
	if apiBase == "" {
		apiBase = strings.TrimRight(strings.TrimSpace(requestOrigin), "/")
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
		PublicAPIBaseURL:      apiBase,
		AllowSelfRegistration: s.registrationMode(rs) != RegistrationClosed,
		DefaultCurrency:       rs.DefaultCurrency,
		CNYPerUSD:             rs.CNYPerUSD,
		WelcomeCreditUSD:      MicroToUSD(rs.WelcomeCreditMicroUSD),
	}, nil
}

// GetPublicPricing returns all enabled AxonHub models with retail pricing (upstream cost * SellPriceMultiplier) and active plans.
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
	if s.entClient != nil {
		rows, err := authz.RunWithSystemBypass(ctx, "commercial-public-models", func(bctx context.Context) ([]*ent.Model, error) {
			return s.entClient.Model.Query().
				Where(model.StatusEQ(model.StatusEnabled)).
				Order(ent.Asc(model.FieldDeveloper), ent.Asc(model.FieldName)).
				All(bctx)
		})
		if err == nil {
			mult := rs.SellPriceMultiplier
			if mult <= 0 {
				mult = 1.0
			}
			round4 := func(v float64) float64 {
				return math.Round(v*10000) / 10000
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
					item.InputPer1MUSD = round4(m.ModelCard.Cost.Input * mult)
					item.OutputPer1MUSD = round4(m.ModelCard.Cost.Output * mult)
					item.CacheReadPer1M = round4(m.ModelCard.Cost.CacheRead * mult)
					item.CacheWritePer1M = round4(m.ModelCard.Cost.CacheWrite * mult)
					item.ContextWindow = m.ModelCard.Limit.Context
					item.MaxOutputTokens = m.ModelCard.Limit.Output
					item.Reasoning = m.ModelCard.Reasoning.Supported
					item.Vision = m.ModelCard.Vision
					item.ToolCall = m.ModelCard.ToolCall
					item.ModalitiesInput = m.ModelCard.Modalities.Input
					item.ModalitiesOutput = m.ModelCard.Modalities.Output
				}
				models = append(models, item)
			}
		}
	}
	return models, plans, rs, nil
}
