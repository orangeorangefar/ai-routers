// 职责: 测试邀请返佣上限：默认只返首单、固定返佣不超过订单金额与单笔上限、每个被邀请人累计上限、返佣写入失败整笔回滚，以及设置的默认值与校验。
// 关联文件:
//   internal/commercial/store_rebates.go
//   internal/commercial/store_orders.go
//   internal/commercial/service_settings.go

package commercial

import (
	"context"
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

// rebateFixture is an inviter (user 1) and the user it invited (user 2).
func rebateFixture(t *testing.T) *Store {
	t.Helper()
	store := newTestStore(t)
	_, err := store.EnsureWallet(context.Background(), 1, 0, nil)
	require.NoError(t, err)
	_, err = store.EnsureWallet(context.Background(), 2, 0, lo.ToPtr(1))
	require.NoError(t, err)
	return store
}

// payInviteeOrders settles one paid order per amount for the invitee and returns the inviter's balance.
func payInviteeOrders(t *testing.T, store *Store, rs *RuntimeSettings, amounts ...int64) int64 {
	t.Helper()
	ctx := context.Background()
	for _, amount := range amounts {
		ord := createTestOrder(t, store, Order{OrderNo: generateCode("ORD-RB-", 6), UserID: 2, Provider: "easypay", AmountMicro: amount, Currency: "CNY"})
		_, already, err := store.CompleteOrderPaid(ctx, ord.OrderNo, "T", rs)
		require.NoError(t, err)
		require.False(t, already)
	}
	w, err := store.GetWallet(ctx, 1)
	require.NoError(t, err)
	return w.BalanceMicro
}

func TestRebateCaps(t *testing.T) {
	percent := func(edit func(rs *RuntimeSettings)) *RuntimeSettings {
		rs := &RuntimeSettings{InviteRebateEnabled: true, InviteRebateMode: "percent", InviteRebatePercent: 10}
		edit(rs)
		return rs
	}
	fixed := func(edit func(rs *RuntimeSettings)) *RuntimeSettings {
		rs := &RuntimeSettings{InviteRebateEnabled: true, InviteRebateMode: "fixed", InviteRebateFixed: 5_000_000}
		edit(rs)
		return rs
	}
	everyOrder := func(rs *RuntimeSettings) { rs.RebateFirstOrderOnly = lo.ToPtr(false) }
	for _, tc := range []struct {
		name    string
		rs      *RuntimeSettings
		amounts []int64
		want    int64 // the inviter's balance afterwards
	}{
		{"first order only by default", percent(func(*RuntimeSettings) {}), []int64{10_000_000, 10_000_000}, 1_000_000},
		{"every order when switched off", percent(everyOrder), []int64{10_000_000, 10_000_000}, 2_000_000},
		{"per-invitee cap", percent(func(rs *RuntimeSettings) {
			everyOrder(rs)
			rs.RebateMaxPerInviteeMicro = 1_500_000
		}), []int64{10_000_000, 10_000_000, 10_000_000}, 1_500_000},
		{"fixed rebate never exceeds the order", fixed(func(*RuntimeSettings) {}), []int64{2_000_000}, 2_000_000},
		{"fixed rebate cap", fixed(func(rs *RuntimeSettings) { rs.RebateFixedCapMicro = 1_000_000 }), []int64{10_000_000}, 1_000_000},
		{"fixed cap and per-invitee cap", fixed(func(rs *RuntimeSettings) {
			everyOrder(rs)
			rs.RebateMaxPerInviteeMicro = 7_000_000
		}), []int64{10_000_000, 10_000_000, 10_000_000}, 7_000_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, payInviteeOrders(t, rebateFixture(t), tc.rs, tc.amounts...))
		})
	}
}

func TestRebateFirstOrderCountsEveryEarlierPayment(t *testing.T) {
	ctx := context.Background()
	store := rebateFixture(t)
	rs := &RuntimeSettings{InviteRebateEnabled: true, InviteRebateMode: "percent", InviteRebatePercent: 10}
	// Paid while rebates were off: it is still the first order, so the next one earns nothing.
	require.Zero(t, payInviteeOrders(t, store, &RuntimeSettings{}, 10_000_000))
	require.Zero(t, payInviteeOrders(t, store, rs, 10_000_000))

	var n int
	require.NoError(t, store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM commercial_rebates`).Scan(&n))
	require.Zero(t, n)
}

func TestRebateWriteFailureRollsBackSettlement(t *testing.T) {
	ctx := context.Background()
	store := rebateFixture(t)
	ord := createTestOrder(t, store, Order{OrderNo: "ORD-RB-FAIL", UserID: 2, Provider: "easypay", AmountMicro: 10_000_000, Currency: "CNY"})
	// A rebate row already holds this order id (UNIQUE): the rebate insert fails.
	_, err := store.db.ExecContext(ctx, store.rebind(`
		INSERT INTO commercial_rebates (inviter_user_id, invitee_user_id, order_id, order_amount_micro, rebate_amount_micro, rebate_mode, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`), 1, 2, ord.ID, 1, 0, "percent", ord.CreatedAt)
	require.NoError(t, err)

	rs := &RuntimeSettings{InviteRebateEnabled: true, InviteRebateMode: "percent", InviteRebatePercent: 10}
	_, _, err = store.CompleteOrderPaid(ctx, ord.OrderNo, "T", rs)
	require.Error(t, err, "a failed rebate write fails the settlement instead of being dropped")
	got, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, got.Status, "and nothing of it is kept")
	w, err := store.GetWallet(ctx, 2)
	require.NoError(t, err)
	require.Zero(t, w.BalanceMicro)
}

func TestRebateSettings(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	// Settings saved without these values (older versions, older admin pages) read as the defaults.
	require.NoError(t, store.SaveRuntimeSettings(ctx, &RuntimeSettings{BrandName: "Old"}))
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Nil(t, rs.RebateFirstOrderOnly)
	require.True(t, rs.rebateFirstOrderOnly())

	in := *rs
	in.RebateFirstOrderOnly = lo.ToPtr(false)
	in.RebateMaxPerInviteeMicro = 50_000_000
	code, body := putSettings(t, svc, in)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, false, body["rebate_first_order_only"])
	require.Equal(t, float64(50_000_000), body["rebate_max_per_invitee_micro"])
	rs, err = svc.GetSettings(ctx)
	require.NoError(t, err)
	require.False(t, rs.rebateFirstOrderOnly())

	for field, edit := range map[string]func(rs *RuntimeSettings){
		"rebate_max_per_invitee_micro": func(rs *RuntimeSettings) { rs.RebateMaxPerInviteeMicro = -1 },
		"rebate_fixed_cap_micro":       func(rs *RuntimeSettings) { rs.RebateFixedCapMicro = -1 },
	} {
		bad := in
		edit(&bad)
		code, body := putSettings(t, svc, bad)
		require.Equal(t, http.StatusBadRequest, code, field)
		require.Equal(t, field, body["field"])
	}
}
