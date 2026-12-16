// 职责: 向商业计费层暴露渠道模型价与模型库兜底价的只读查询，取价顺序与 computeUsageCost 相同。
// 关联文件:
//   internal/server/biz/usage_log.go
//   internal/server/biz/channel_price.go
//   internal/commercial/pricing.go
// 注意事项:
//   只读访问器，不改变上游计价行为；computeUsageCost 调整取价顺序时要同步这里。
//   模型库价（Models 菜单，$/M）是美元，渠道模型价按系统货币录入。

package biz

import (
	"context"

	"github.com/looplj/axonhub/internal/objects"
)

// ModelLibraryPriceReferencePrefix starts the usage-log price reference id when the cost came from the model
// library price, which is in USD.
const ModelLibraryPriceReferencePrefix = modelLibraryPriceReferencePrefix

// ModelPrice returns the channel's own price for modelID, which usage cost uses before the model library price.
func (ch *Channel) ModelPrice(modelID string) (objects.ModelPrice, bool) {
	p, ok := ch.cachedModelPrices[modelID]
	if !ok || p == nil {
		return objects.ModelPrice{}, false
	}

	return p.Price, true
}

// ModelLibraryPrice returns the model library price usage cost falls back to when a channel has no price for
// modelID. Unlike the billing path it reports lookup errors, so callers can tell a missing price from an outage.
func (svc *ChannelService) ModelLibraryPrice(ctx context.Context, modelID string) (*objects.ModelPrice, bool, error) {
	if modelID == "" {
		return nil, false, nil
	}

	return svc.lookupModelLibraryPrice(ctx, modelID)
}
