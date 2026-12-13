// 职责: 测试默认套餐种子：只在没有套餐的库里创建且一律下架，已有套餐不受影响。
// 关联文件:
//   internal/commercial/store_plans.go
//   internal/commercial/fx_module.go

package commercial

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSeedDefaultPlans_SeedsDisabledPlansOnlyIntoAnEmptyTable(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	require.NoError(t, store.SeedDefaultPlans(ctx))
	plans, err := store.ListPlans(ctx, false)
	require.NoError(t, err)
	require.Len(t, plans, 3)
	for _, p := range plans {
		require.False(t, p.Enabled, "%s: the default prices lose money, so seeds wait for an operator", p.Slug)
	}
	onSale, err := store.ListPlans(ctx, true)
	require.NoError(t, err)
	require.Empty(t, onSale)


	t.Run("a database with plans keeps them as they are", func(t *testing.T) {
		store := newTestStore(t) // a database of its own: the name follows the subtest
		own, err := store.CreatePlan(ctx, Plan{Slug: "own", NameEn: "Own", PriceMicro: 1, DurationDays: 7, DailyQuotaMicro: 1, Enabled: true})
		require.NoError(t, err)
		require.NoError(t, store.SeedDefaultPlans(ctx))
		plans, err := store.ListPlans(ctx, false)
		require.NoError(t, err)
		require.Len(t, plans, 1)
		require.Equal(t, own.ID, plans[0].ID)
		require.True(t, plans[0].Enabled)
	})
}
