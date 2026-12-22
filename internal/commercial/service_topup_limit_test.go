// 职责: 测试新账号单笔限额：默认 7 天内单笔不超过 $200（充值和套餐都算）、接口返回 topup_limit_new_account、按较早的注册时间计算，以及设置的开关与校验。
// 关联文件:
//   internal/commercial/service_topup_limit.go
//   internal/commercial/service_orders.go
//   internal/commercial/handlers_orders.go

package commercial

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

// topupAs places an EasyPay top-up of usd dollars for userID.
func topupAs(ctx context.Context, svc *Service, userID int, usd float64) error {
	_, err := svc.CreateOrder(ctx, userID, CreateOrderInput{AmountUSD: usd, Provider: "easypay", PayChannel: "alipay"}, "https://gw.example.com", "1.2.3.4")
	return err
}

func TestNewAccountTopupLimit(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := newEasyPayService(t, store, "")

	require.NoError(t, topupAs(ctx, svc, 91, 200), "up to $200 at once by default")
	var limit *TopupLimitError
	require.ErrorAs(t, topupAs(ctx, svc, 91, 200.01), &limit)
	require.Equal(t, int64(200_000_000), limit.MaxMicro)
	w, err := store.GetWallet(ctx, 91)
	require.NoError(t, err)
	require.WithinDuration(t, w.CreatedAt.AddDate(0, 0, 7), limit.Until, time.Second)

	code, body := paymentsCall(t, paymentsRouterAs(svc, &ent.User{ID: 91}), http.MethodPost, "/admin/commercial/orders",
		`{"amount_usd":250,"provider":"easypay","pay_channel":"alipay"}`)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "topup_limit_new_account", body["code"])
	require.Equal(t, float64(200_000_000), body["max_amount_micro"])
	lifts, err := time.Parse(time.RFC3339, body["limit_lifts_at"].(string))
	require.NoError(t, err)
	require.WithinDuration(t, limit.Until, lifts, time.Second)

	// Seven days on, the account is no longer new.
	_, err = store.db.ExecContext(ctx, store.rebind(`UPDATE commercial_wallets SET created_at = ? WHERE user_id = ?`), time.Now().UTC().AddDate(0, 0, -8), 91)
	require.NoError(t, err)
	require.NoError(t, topupAs(ctx, svc, 91, 250))

	// An account older than its wallet (made before commercial was on) counts from its own registration.
	old := contexts.WithUser(ctx, &ent.User{ID: 92, CreatedAt: time.Now().AddDate(0, 0, -30)})
	require.NoError(t, topupAs(old, svc, 92, 250))
	young := contexts.WithUser(ctx, &ent.User{ID: 93, CreatedAt: time.Now().Add(-time.Hour)})
	require.ErrorAs(t, topupAs(young, svc, 93, 250), &limit)

	// A plan bought outright is a payment like a top-up.
	plan, err := store.CreatePlan(ctx, Plan{Slug: "team", NameZh: "团队版", NameEn: "Team", PriceMicro: 300_000_000, DurationDays: 30, Enabled: true})
	require.NoError(t, err)
	_, err = svc.CreateOrder(ctx, 94, CreateOrderInput{OrderType: OrderTypePlan, PlanID: &plan.ID, Provider: "easypay", PayChannel: "alipay"}, "https://gw.example.com", "1.2.3.4")
	require.ErrorAs(t, err, &limit)
}

func TestNewAccountTopupLimitSettings(t *testing.T) {
	ctx := context.Background()
	svc := newEasyPayService(t, newTestStore(t), "")
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Nil(t, rs.NewAccountDays, "unset reads as the default")

	set := func(days *int, maxMicro *int64) {
		t.Helper()
		in := *rs
		in.NewAccountDays, in.NewAccountMaxTopupMicro = days, maxMicro
		code, body := putSettings(t, svc, in)
		require.Equal(t, http.StatusOK, code, body)
	}
	set(lo.ToPtr(0), nil)
	require.NoError(t, topupAs(ctx, svc, 95, 500), "0 days: no account counts as new")
	set(nil, lo.ToPtr(int64(0)))
	require.NoError(t, topupAs(ctx, svc, 96, 500), "a 0 limit is no limit")
	set(lo.ToPtr(30), lo.ToPtr(int64(50_000_000)))
	require.NoError(t, topupAs(ctx, svc, 97, 50))
	var limit *TopupLimitError
	require.ErrorAs(t, topupAs(ctx, svc, 97, 60), &limit)
	require.Equal(t, int64(50_000_000), limit.MaxMicro)

	for field, edit := range map[string]func(rs *RuntimeSettings){
		"new_account_days":            func(rs *RuntimeSettings) { rs.NewAccountDays = lo.ToPtr(-1) },
		"new_account_max_topup_micro": func(rs *RuntimeSettings) { rs.NewAccountMaxTopupMicro = lo.ToPtr(int64(-1)) },
	} {
		in := *rs
		edit(&in)
		code, body := putSettings(t, svc, in)
		require.Equal(t, http.StatusBadRequest, code, field)
		require.Equal(t, field, body["field"])
	}
}
