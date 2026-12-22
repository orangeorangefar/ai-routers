// 职责: 列出用户可购买的套餐及其续费、切换状态；用钱包余额购买套餐：扣款前先在在途预扣池中占用套餐价，避免与在途 API 请求重复花费。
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

// PurchasablePlan is an enabled plan as a user may buy it now: buying the plan they hold renews it, and while
// another plan is active buying is refused with 409 plan_switch_blocked until it expires.
type PurchasablePlan struct {
	Plan

	CanRenew           bool       `json:"can_renew"`            // the user holds this plan: buying extends it
	RenewExpiresAt     *time.Time `json:"renew_expires_at"`     // the expiry a renewal gives
	SwitchBlockedUntil *time.Time `json:"switch_blocked_until"` // another plan is active until then
}

// PurchasablePlans lists the enabled plans as userID may buy them now.
func (s *Service) PurchasablePlans(ctx context.Context, userID int) ([]PurchasablePlan, error) {
	plans, err := s.store.ListPlans(ctx, true)
	if err != nil {
		return nil, err
	}
	sub, err := s.store.GetActiveSubscription(ctx, userID, nil) // its plan and expiry only
	if err != nil {
		return nil, err
	}
	items := make([]PurchasablePlan, len(plans))
	for i, p := range plans {
		items[i].Plan = p
		switch {
		case sub == nil:
		case sub.PlanID == p.ID:
			if renewed, err := planExpiry(sub.ExpiresAt, p.days()); err == nil {
				items[i].CanRenew, items[i].RenewExpiresAt = true, &renewed
			}
		default:
			items[i].SwitchBlockedUntil = &sub.ExpiresAt
		}
	}
	return items, nil
}

// CheckPlanSwitch refuses with *PlanSwitchBlockedError an order for plan while userID holds another active plan:
// paying for it could not switch plans. It refuses with ErrPlanExpiryTooLate an order that would make the plan run
// too long. Fulfillment checks again; this only stops the order up front.
func (s *Service) CheckPlanSwitch(ctx context.Context, userID int, plan *Plan) error {
	sub, err := s.store.GetActiveSubscription(ctx, userID, nil) // its plan and expiry only
	if err != nil {
		return err
	}
	from := time.Now().UTC()
	if sub != nil {
		if sub.PlanID != plan.ID {
			return &PlanSwitchBlockedError{Current: sub}
		}
		from = sub.ExpiresAt
	}
	_, err = planExpiry(from, plan.days())
	return err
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

	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	usage, err := s.store.dailyUsage(ctx, userID, quotaDay(rs, time.Now()))
	if err != nil {
		return nil, nil, err
	}
	available := max(wallet.BalanceMicro-usage.pendingMicro, 0)

	reqID := "sub:" + uuid.NewString()
	allowed, activeBefore, err := s.reservations.Reserve(ctx, userID, reqID, plan.PriceMicro, available, 30*time.Second)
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

	// Re-verify wallet, pending estimates, and plan price while holding the reservation to close
	// the TOCTOU window against concurrent settlements or plan edits between read and Reserve.
	wallet2, err := s.store.EnsureWallet(ctx, userID, 0, nil)
	if err != nil {
		return nil, nil, err
	}
	plan2, err := s.store.GetPlan(ctx, planID)
	if err != nil {
		return nil, nil, err
	}
	if !plan2.Enabled || plan2.PriceMicro > plan.PriceMicro {
		return nil, nil, ErrPlanUnavailable
	}
	usage2, err := s.store.dailyUsage(ctx, userID, quotaDay(rs, time.Now()))
	if err != nil {
		return nil, nil, err
	}
	if wallet2.BalanceMicro-usage2.pendingMicro-activeBefore < plan2.PriceMicro {
		return nil, nil, ErrInsufficientBalance
	}

	return s.store.SubscribeFromWallet(ctx, userID, planID, rs)
}
