// 职责: 测试 commercial_user_mfa 的条件更新：开通只替换未启用的记录，同一步长和同一恢复码并发提交只有一个成功。
// 关联文件:
//   internal/commercial/store_mfa.go

package commercial

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUserMFAStoreConditionalUpdates(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	_, err := store.GetUserMFA(ctx, 7)
	require.ErrorIs(t, err, ErrNotFound)

	saved, err := store.SaveUserMFASetup(ctx, 7, "secret-1", now)
	require.NoError(t, err)
	require.True(t, saved)
	saved, err = store.SaveUserMFASetup(ctx, 7, "secret-2", now)
	require.NoError(t, err)
	require.True(t, saved, "a pending setup can be restarted")

	_, codes, err := newRecoveryCodes()
	require.NoError(t, err)
	enabled, err := store.EnableUserMFA(ctx, 7, "secret-1", 100, codes, now)
	require.NoError(t, err)
	require.False(t, enabled, "enable must verify against the secret that is still stored")
	enabled, err = store.EnableUserMFA(ctx, 7, "secret-2", 100, codes, now)
	require.NoError(t, err)
	require.True(t, enabled)

	saved, err = store.SaveUserMFASetup(ctx, 7, "secret-3", now)
	require.NoError(t, err)
	require.False(t, saved, "setup must not replace an enabled secret")
	m, err := store.GetUserMFA(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, "secret-2", m.SecretEnc)
	require.NotNil(t, m.EnabledAt)
	require.EqualValues(t, 100, m.LastUsedStep)
	require.Len(t, m.RecoveryCodes, recoveryCodeCount)

	t.Run("a step is used once even under concurrency", func(t *testing.T) {
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				ok, err := store.ConsumeTOTPStep(ctx, 7, 101, now)
				assert.NoError(t, err)
				if ok {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		require.EqualValues(t, 1, wins.Load())
		ok, err := store.ConsumeTOTPStep(ctx, 7, 100, now)
		require.NoError(t, err)
		require.False(t, ok, "an older step is a replay")
	})

	t.Run("a recovery code is used once even under concurrency", func(t *testing.T) {
		m, err := store.GetUserMFA(ctx, 7)
		require.NoError(t, err)
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				updated := slices.Clone(m.RecoveryCodes)
				updated[0].Used = true
				ok, err := store.ConsumeRecoveryCode(ctx, m, updated, now)
				assert.NoError(t, err)
				if ok {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		require.EqualValues(t, 1, wins.Load())
		m, err = store.GetUserMFA(ctx, 7)
		require.NoError(t, err)
		require.True(t, m.RecoveryCodes[0].Used)
	})

	deleted, err := store.DeleteUserMFA(ctx, 7)
	require.NoError(t, err)
	require.True(t, deleted)
	deleted, err = store.DeleteUserMFA(ctx, 7)
	require.NoError(t, err)
	require.False(t, deleted)
	ok, err := store.ConsumeTOTPStep(ctx, 7, 500, now)
	require.NoError(t, err)
	require.False(t, ok, "nothing to consume once disabled")
}
