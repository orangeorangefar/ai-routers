// 职责: 组装用户钱包看板（余额、在途预扣、有效套餐余量），并为管理端按邮箱、用户 ID 或邀请码检索钱包。
// 关联文件:
//   internal/commercial/store_wallet.go
//   internal/commercial/reservation.go
//   internal/commercial/handlers_wallet.go

package commercial

import (
	"context"
	"strconv"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/user"
)

type WalletDashboard struct {
	Wallet          *Wallet           `json:"wallet"`
	Subscription    *UserSubscription `json:"subscription"`
	SubRemainMicro  int64             `json:"subscription_remaining_micro"`
	Currency        string            `json:"currency"`
	CNYPerUSD       float64           `json:"cny_per_usd"`
	InviteRebatePct float64           `json:"invite_rebate_percent"`
}

func (s *Service) GetUserWalletDashboard(ctx context.Context, userID int) (*WalletDashboard, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	wallet, err := s.store.EnsureWallet(ctx, userID, 0, nil)
	if err != nil {
		return nil, err
	}
	inflight, _ := s.reservations.ActiveSum(ctx, userID)
	wallet.InflightMicro = inflight
	wallet.AvailableMicro = wallet.BalanceMicro - inflight
	if wallet.AvailableMicro < 0 {
		wallet.AvailableMicro = 0
	}

	sub, err := s.store.GetActiveSubscription(ctx, userID, quotaLocation(rs))
	if err != nil {
		return nil, err
	}
	return &WalletDashboard{
		Wallet:          wallet,
		Subscription:    sub,
		SubRemainMicro:  SubscriptionRemainingMicro(sub),
		Currency:        rs.DefaultCurrency,
		CNYPerUSD:       rs.CNYPerUSD,
		InviteRebatePct: rs.InviteRebatePercent,
	}, nil
}

// SearchWallets queries wallets across the entire store with optional email/userID/inviteCode filtering.
func (s *Service) SearchWallets(ctx context.Context, query string, limit, offset int) ([]Wallet, int64, error) {
	q := strings.TrimSpace(query)
	var matchedIDs []int
	if q != "" {
		if id, err := strconv.Atoi(q); err == nil && id > 0 {
			matchedIDs = append(matchedIDs, id)
		}
		if s.entClient != nil {
			users, err := authz.RunWithSystemBypass(ctx, "commercial-search-users", func(bctx context.Context) ([]*ent.User, error) {
				return s.entClient.User.Query().
					Where(user.EmailContainsFold(q)).
					Limit(200).
					All(bctx)
			})
			if err == nil {
				for _, u := range users {
					matchedIDs = append(matchedIDs, u.ID)
				}
			}
		}
		matchedIDs = lo.Uniq(matchedIDs)
	}
	items, total, err := s.store.ListWalletsFiltered(ctx, q, matchedIDs, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	return s.EnrichWallets(ctx, items), total, nil
}

func (s *Service) EnrichWallets(ctx context.Context, wallets []Wallet) []Wallet {
	ids := make([]int, 0, len(wallets))
	for _, w := range wallets {
		ids = append(ids, w.UserID)
	}
	emails := s.lookupEmails(ctx, ids)
	for i := range wallets {
		wallets[i].UserEmail = emails[wallets[i].UserID]
		inflight, _ := s.reservations.ActiveSum(ctx, wallets[i].UserID)
		wallets[i].InflightMicro = inflight
		wallets[i].AvailableMicro = wallets[i].BalanceMicro - inflight
		if wallets[i].AvailableMicro < 0 {
			wallets[i].AvailableMicro = 0
		}
	}
	return wallets
}
