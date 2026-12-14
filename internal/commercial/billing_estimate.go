// 职责: 估算结算：请求成功结束却没有用量结算（流被客户端中断、上游不返回 usage）时记一笔待扣估算，宽限期后仍没有结算才扣费；
//   之后到达的真实 usage 由结算按差额多退少补。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/store_charges.go
//   internal/commercial/store_settlement.go
//   internal/commercial/billing_reserve.go
// 注意事项:
//   估算输入 = 请求体字节 / 3，输出 = 已写给客户端的字节 / 4（含 SSE 与 JSON 包装，偏高），输出不超过准入预扣用的输出上限，
//   按准入时同一模型的最高价路由计价；估算为 0 不记。
//   等待期间估算额以 pending 行计入准入占用与当日消费（dailyUsage），不占在途请求数；进程重启丢失的定时器由对账任务补扣。
//   按次计费的请求、WebSocket 与 Realtime 长连接不做估算；只有 2xx 且已写出响应的请求才估算。

package commercial

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/log"
)

// estimateUnsettled records an estimated charge for a request that succeeded without its usage settling, to charge
// after the grace period unless the usage settles first.
func (s *Service) estimateUnsettled(c *gin.Context, state *inflightBillingState) {
	if state.settled.Load() {
		return
	}
	if status := c.Writer.Status(); !c.Writer.Written() || status < 200 || status >= 300 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()

	rs, err := s.GetSettings(ctx)
	if err != nil {
		s.alerter.Notify(ctx, "settlement_failed", "estimate", map[string]any{"user_id": state.userID, "error": err.Error()})
		return
	}
	if !rs.EnforceBilling || (state.isOwner && !rs.EnforceForOwners) {
		return
	}
	prompt := state.req.promptTokens()
	completion := min(max(int64(c.Writer.Size()), 0)/4, state.req.outputCap(rs))
	retail, err := s.quoteTokensMicro(ctx, state.model, prompt, completion, state.currency, rs)
	if err != nil {
		s.alerter.Notify(ctx, "settlement_failed", "estimate", map[string]any{"user_id": state.userID, "model": state.model, "error": err.Error()})
		return
	}
	grace := s.settlementGrace()
	id, inserted, err := s.store.InsertPendingEstimate(ctx, RequestCharge{
		Key:               state.chargeKey(),
		RequestID:         state.recordID(),
		UserID:            state.userID,
		ProjectID:         state.projectID,
		ModelID:           state.model,
		PromptTokens:      prompt,
		CompletionTokens:  completion,
		RetailChargeMicro: retail,
	}, time.Now().Add(grace))
	if err != nil {
		log.Error(ctx, "commercial record estimated charge failed", log.Int("user_id", state.userID), log.Cause(err))
		s.alerter.Notify(ctx, "settlement_failed", "estimate", map[string]any{"user_id": state.userID, "model": state.model, "error": err.Error()})
		return
	}
	if inserted {
		time.AfterFunc(grace, func() {
			if s.background.enter() { // after shutdown began, the reconcile job charges it on the next start
				defer s.background.leave()
				s.chargeDueEstimate(context.Background(), id)
			}
		})
	}
}

func (s *Service) settlementGrace() time.Duration {
	if s.cfg.SettlementGrace > 0 {
		return s.cfg.SettlementGrace
	}
	return 2 * time.Minute
}

// chargeDueEstimate charges a pending estimate whose grace period is over; a failure leaves it to the reconcile job.
func (s *Service) chargeDueEstimate(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rs, err := s.GetSettings(ctx)
	if err != nil {
		s.alerter.Notify(ctx, "settlement_failed", "estimate_charge", map[string]any{"charge_id": id, "error": err.Error()})
		return
	}
	res, charged, err := s.store.ChargeDueEstimate(ctx, id, quotaDay(rs, time.Now()), quotaLocation(rs))
	if err != nil {
		log.Error(ctx, "commercial estimated charge failed", log.Int64("charge_id", id), log.Cause(err))
		s.alerter.Notify(ctx, "settlement_failed", "estimate_charge", map[string]any{"charge_id": id, "error": err.Error()})
		return
	}
	if charged && res.WalletDeductedMicro > 0 && res.BalanceAfterMicro < 0 {
		s.alerter.Notify(ctx, "wallet_negative", "balance_below_zero", map[string]any{"user_id": res.UserID, "balance_micro": res.BalanceAfterMicro})
	}
}
