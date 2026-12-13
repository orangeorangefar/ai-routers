// 职责: 在上游 scheduler 上注册商业订单后台任务：每 30 秒把超时未付的订单标记为 expired。
// 关联文件:
//   internal/commercial/store_orders.go
//   internal/commercial/fx_module.go
//   internal/server/scheduler/scheduler.go
// 注意事项:
//   同一进程内上一轮没跑完就跳过本轮；过期是一条幂等 UPDATE，多副本同时执行也安全。
//   商业模块未启用（commercial.enabled=false）时不注册任务。

package commercial

import (
	"context"
	"sync"
	"time"

	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/scheduler"
)

const orderJobsInterval = 30 * time.Second

// registerOrderJobs schedules runOrderJobs on the shared scheduler when the commercial layer is enabled.
func registerOrderJobs(lc fx.Lifecycle, sched *scheduler.Scheduler, svc *Service) {
	if !svc.cfg.Enabled {
		return
	}
	var running sync.Mutex
	lc.Append(fx.Hook{OnStart: func(ctx context.Context) error {
		return sched.Register(ctx, scheduler.TaskSpec{
			Name:        "commercial-orders",
			Description: "Expire unpaid commercial orders",
			FixRate:     orderJobsInterval,
		}, func(ctx context.Context) {
			if !running.TryLock() {
				return // the previous pass is still running
			}
			defer running.Unlock()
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
}
