// 职责: 用钱包余额购买套餐：扣款前先在在途预扣池中占用套餐价，避免与在途 API 请求重复花费。
// 关联文件:
//   internal/commercial/store_plans.go
//   internal/commercial/reservation.go
//   internal/commercial/handlers_plans.go

package commercial

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// CheckPlanSwitch refuses with *PlanSwitchBlockedError an order for planID while userID holds another active plan:
// paying for it could not switch plans. Fulfillment checks again; this only stops the order up front.
func (s *Service) CheckPlanSwitch(ctx context.Context, userID int, planID int64) error {
	sub, err := s.store.GetActiveSubscription(ctx, userID)
	if err != nil {
		return err
	}
	if sub != nil && sub.PlanID != planID {
		return &PlanSwitchBlockedError{Current: sub}
	}
	return nil
}

// SubscribePlanFromWallet atomically reserves the plan price against active in-flight API calls
// before debiting the wallet in SQL, preventing concurrent in-flight + subscription double-spend.
func (s *Service) SubscribePlanFromWallet(ctx context.Context, userID int, planID int64) (*UserSubscription, *Wallet, error) {
	wallet, err := s.store.EnsureWallet(ctx, userID, 0, nil)
	if err != nil {
		return nil, nil, err
	}
	plan, err := s.store.GetPlan(ctx, planID)
	if err != nil {
		return nil, nil, err
	}
	if !plan.Enabled {
		return nil, nil, ErrPlanUnavailable
	}

	reqID := "sub:" + uuid.NewString()
	allowed, _, err := s.reservations.Reserve(ctx, userID, reqID, plan.PriceMicro, wallet.BalanceMicro, 30*time.Second)
	if err != nil {
		return nil, nil, fmt.Errorf("reserve wallet for subscription: %w", err)
	}
	if !allowed {
		return nil, nil, ErrInsufficientBalance
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.reservations.Release(releaseCtx, userID, reqID)
	}()

	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	return s.store.SubscribeFromWallet(ctx, userID, planID, rs)
}
