// 职责: 订单后台任务（标记过期未付订单、按退避向渠道查单补单、查询待定退款）与管理员手动同步单个订单。
// 关联文件:
//   internal/commercial/store_order_polls.go
//   internal/commercial/store_orders.go
//   internal/commercial/service_orders.go
//   internal/commercial/fx_module.go
//   internal/server/scheduler/scheduler.go
// 注意事项:
//   同一进程内上一轮没跑完就跳过本轮；过期是幂等 UPDATE，多副本同时执行也安全；查单前逐单认领（ClaimOrderPoll），每次查单只有一个副本发出。
//   查单与回调一样只看已保存的密钥、不看渠道开关；查到已付走 applyPaymentResult，金额币种不符同样拒绝入账。
//   商业模块未启用（commercial.enabled=false）时不注册任务。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/commercial/payment"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/scheduler"
)

const (
	orderJobsInterval       = 30 * time.Second
	orderPollBatch          = 50
	moderationPruneJob      = "moderation_prune"
	moderationPruneInterval = time.Hour
)

// ErrGatewayQuery marks an order query that got no usable answer from the gateway.
var ErrGatewayQuery = errors.New("payment gateway query failed")

// registerOrderJobs schedules runOrderJobs on the shared scheduler when the commercial layer is enabled.
func registerOrderJobs(lc fx.Lifecycle, sched *scheduler.Scheduler, svc *Service) {
	if !svc.cfg.Enabled {
		return
	}
	var running sync.Mutex
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		return sched.Register(ctx, scheduler.TaskSpec{
			Name:        "commercial-orders",
			Description: "Expire unpaid commercial orders and query gateways about recent ones",
			FixRate:     orderJobsInterval,
		}, func(ctx context.Context) {
			if !running.TryLock() {
				return // the previous pass is still running
			}
			defer running.Unlock()
			if !svc.background.enter() {
				return // shutting down: the scheduler stops after the database closes
			}
			defer svc.background.leave()
			svc.runOrderJobs(ctx)
		})
	}})
}

// runOrderJobs is one pass of the order jobs.
func (s *Service) runOrderJobs(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if n, err := s.store.ExpireOrders(ctx, time.Now().UTC()); err != nil {
		log.Error(ctx, "commercial order expiry failed", log.Cause(err))
	} else if n > 0 {
		log.Info(ctx, "commercial orders expired", log.Int64("count", n))
	}
	s.pollOrders(ctx)
	s.pollRefunds(ctx)
	s.maybePruneModerationHits(ctx)
}

func (s *Service) maybePruneModerationHits(ctx context.Context) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		log.Warn(ctx, "commercial moderation hit cleanup skipped: settings unavailable", log.Cause(err))
		return
	}
	days := rs.moderationHitRetentionDays()
	if days <= 0 {
		return
	}
	now := time.Now().UTC()
	// Fresh holder UUID ensures the same process also waits for the full hourly lease interval.
	_, ok, err := s.store.acquireJobLease(ctx, moderationPruneJob, uuid.NewString(), now, now.Add(moderationPruneInterval))
	if err != nil {
		log.Warn(ctx, "commercial moderation hit cleanup lease failed", log.Cause(err))
		return
	}
	if !ok {
		return
	}
	cutoff := now.AddDate(0, 0, -days)
	if n, err := s.store.PruneModerationHits(ctx, cutoff); err != nil {
		log.Error(ctx, "commercial moderation hit cleanup failed", log.Cause(err))
	} else if n > 0 {
		log.Info(ctx, "commercial moderation hits pruned", log.Int64("count", n), log.Int("retention_days", days))
	}
}

// pollOrders queries the gateways about unpaid orders whose next poll is due, in case their callback got
// lost, and settles those paid.
func (s *Service) pollOrders(ctx context.Context) {
	now := time.Now().UTC()
	due, err := s.store.DueOrderPolls(ctx, now, orderPollBatch)
	if err != nil {
		log.Error(ctx, "commercial order poll failed", log.Cause(err))
		return
	}
	if len(due) == 0 {
		return
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		log.Error(ctx, "commercial order poll skipped: settings unavailable", log.Cause(err))
		return
	}
	for _, p := range due {
		if ctx.Err() != nil {
			return
		}
		if claimed, err := s.store.ClaimOrderPoll(ctx, p.OrderNo, p.Attempts, now); err != nil || !claimed {
			if err != nil {
				log.Error(ctx, "commercial order poll claim failed", log.String("order_no", p.OrderNo), log.Cause(err))
			}
			continue
		}
		ord, err := s.store.GetOrderByNo(ctx, p.OrderNo)
		if err == nil {
			_, _, err = s.syncOrder(ctx, rs, ord, map[string]any{"trigger": "poll", "attempt": p.Attempts + 1})
		}
		if err != nil {
			log.Warn(ctx, "commercial order poll failed", log.String("order_no", p.OrderNo), log.Cause(err))
		}
		if errors.Is(err, ErrGatewayQuery) {
			s.alerter.Notify(ctx, "payment_query_failed", ord.Provider, map[string]any{"order_no": ord.OrderNo, "error": errText(err)})
		}
	}
}

// SyncOrder is the Owner's "sync order status": it asks the gateway about one order now and settles it
// if paid. It returns the order as it stands afterwards, the event result and the gateway's trade status.
func (s *Service) SyncOrder(ctx context.Context, actorUserID int, orderNo string) (*Order, string, string, error) {
	ord, err := s.store.GetOrderByNo(ctx, orderNo)
	if err != nil {
		return nil, "", "", err
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, "", "", err
	}
	result, tradeStatus, err := s.syncOrder(ctx, rs, ord, map[string]any{"trigger": "admin", "actor_user_id": actorUserID})
	audit := map[string]any{"result": result, "trade_status": tradeStatus}
	if err != nil {
		audit["error"] = errText(err)
	}
	s.Audit(ctx, "order.sync", "order", orderNo, audit)
	if err != nil {
		return nil, result, tradeStatus, err
	}
	ord, err = s.store.GetOrderByNo(ctx, orderNo)
	return ord, result, tradeStatus, err
}

// syncOrder asks the order's gateway about it and settles a paid answer the way a callback would. Every
// answer, and every failed query, is filed as a query event carrying detail.
func (s *Service) syncOrder(ctx context.Context, rs *RuntimeSettings, ord *Order, detail map[string]any) (string, string, error) {
	// Like callbacks, queries use the saved keys whatever the enabled switch says.
	provider, err := paymentProvider(rs, ord.Provider)
	if err != nil {
		return "", "", err
	}
	res, err := provider.QueryOrder(ctx, ord.OrderNo, ord.ProviderTradeNo)
	if err != nil {
		if errors.Is(err, payment.ErrQueryNotSupported) {
			return "", "", err
		}
		detail["error"] = errText(err)
		s.recordPaymentEvent(ctx, PaymentEvent{OrderNo: ord.OrderNo, Provider: ord.Provider, EventType: paymentEventQuery, Result: paymentResultError}, detail)
		return paymentResultError, "", fmt.Errorf("%w: %w", ErrGatewayQuery, err)
	}
	result, err := s.applyPaymentResult(ctx, rs, ord.Provider, paymentEventQuery, res, detail)
	if result == paymentResultCredited {
		// Paid but only found by asking: the callback never arrived or was turned away.
		s.alerter.Notify(ctx, "payment_callback_missed", ord.Provider, map[string]any{"order_no": ord.OrderNo, "trigger": detail["trigger"]})
	}
	return result, res.TradeStatus, err
}
