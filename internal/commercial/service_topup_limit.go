// 职责: 注册不满 new_account_days 天的账号，单笔订单金额不能超过 new_account_max_topup_micro，用来降低盗刷和拒付风险；并校验这两个设置。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/handlers_orders.go
//   internal/commercial/models.go
// 注意事项:
//   两个设置是指针：旧设置 JSON 和旧前端都不带这些键，nil 按默认 7 天、$200 处理；0 表示不限。
//   注册时间取上下文当前用户的 created_at 与钱包 created_at 中较早的那个：钱包可能比账号晚建（启用商业化之前就有的账号），但不会更早。
//   只限单笔金额，充值和套餐订单都算，不累计多笔。

package commercial

import (
	"context"
	"fmt"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/contexts"
)

const (
	defaultNewAccountDays          = 7
	defaultNewAccountMaxTopupMicro = 200_000_000 // $200
)

func (rs *RuntimeSettings) newAccountDays() int {
	return lo.FromPtrOr(rs.NewAccountDays, defaultNewAccountDays)
}

func (rs *RuntimeSettings) newAccountMaxTopupMicro() int64 {
	return lo.FromPtrOr(rs.NewAccountMaxTopupMicro, defaultNewAccountMaxTopupMicro)
}

// validateTopupLimitSettings refuses negative new-account limits; 0 turns the limit off.
func validateTopupLimitSettings(rs *RuntimeSettings) error {
	if lo.FromPtr(rs.NewAccountDays) < 0 {
		return &settingError{"new_account_days", "must not be negative; 0 turns the limit off"}
	}
	if lo.FromPtr(rs.NewAccountMaxTopupMicro) < 0 {
		return &settingError{"new_account_max_topup_micro", "must not be negative; 0 turns the limit off"}
	}
	return nil
}

// TopupLimitError refuses an order larger than a new account may pay at once.
type TopupLimitError struct {
	MaxMicro int64     // the most the account may pay in one order
	Until    time.Time // when the account stops counting as new
}

func (e *TopupLimitError) Error() string {
	return fmt.Sprintf("a new account can pay at most $%d.%02d per order until %s",
		e.MaxMicro/1_000_000, e.MaxMicro%1_000_000/10_000, e.Until.Format(time.RFC3339))
}

// checkNewAccountTopup refuses an order of amountMicro above new_account_max_topup_micro while the account is
// younger than new_account_days.
func (s *Service) checkNewAccountTopup(ctx context.Context, rs *RuntimeSettings, w *Wallet, amountMicro int64) error {
	days, maxMicro := rs.newAccountDays(), rs.newAccountMaxTopupMicro()
	if days <= 0 || maxMicro <= 0 || amountMicro <= maxMicro {
		return nil
	}
	registered := w.CreatedAt
	if u, ok := contexts.GetUser(ctx); ok && u.ID == w.UserID && !u.CreatedAt.IsZero() && u.CreatedAt.Before(registered) {
		registered = u.CreatedAt
	}
	if until := registered.AddDate(0, 0, days); time.Now().Before(until) {
		return &TopupLimitError{MaxMicro: maxMicro, Until: until.UTC()}
	}
	return nil
}
