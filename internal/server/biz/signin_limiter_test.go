// 职责: 验证登录防爆破的计数规则（含登录成功过的网络单独计数）在进程内存和 Redis 两种后端下一致，以及 Redis 故障时退回进程内计数。
// 关联文件:
//   internal/server/biz/signin_limiter.go

package biz

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xredis"
)

type signInLimiterBackend func(t *testing.T) (limiter *SignInLimiter, advance func(time.Duration))

var signInLimiterBackends = map[string]signInLimiterBackend{
	"memory": func(t *testing.T) (*SignInLimiter, func(time.Duration)) {
		limiter, err := NewSignInLimiter(SignInLimiterParams{})
		require.NoError(t, err)
		require.Nil(t, limiter.redis)
		now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
		limiter.now = func() time.Time { return now }
		return limiter, func(d time.Duration) { now = now.Add(d) }
	},
	"redis": func(t *testing.T) (*SignInLimiter, func(time.Duration)) {
		mr := miniredis.RunT(t)
		limiter, err := NewSignInLimiter(SignInLimiterParams{CacheConfig: xcache.Config{
			Mode: xcache.ModeTwoLevel, Redis: xredis.Config{Addr: mr.Addr()},
		}})
		require.NoError(t, err)
		require.NotNil(t, limiter.redis)
		t.Cleanup(func() { _ = limiter.redis.Close() })
		// Only Redis keeps state, so an unchanged process clock proves it.
		limiter.now = func() time.Time { return time.Time{} }
		return limiter, mr.FastForward
	},
}

func TestSignInLimiter(t *testing.T) {
	for name, backend := range signInLimiterBackends {
		t.Run(name, func(t *testing.T) {
			t.Run("email locks after five failures", func(t *testing.T) {
				limiter, advance := backend(t)
				for i := range signInEmailLimit {
					attempt, wait := limiter.Begin(t.Context(), fmt.Sprintf("192.0.2.%d", i), "Victim@Example.com")
					require.NotNil(t, attempt)
					require.Zero(t, wait)
				}

				attempt, wait := limiter.Begin(t.Context(), "198.51.100.1", " victim@example.com")
				require.Nil(t, attempt)
				require.Equal(t, signInWindow, wait, "case and spacing variants share the counter")

				for range signInIPLimit {
					_, wait = limiter.Begin(t.Context(), "198.51.100.1", "victim@example.com")
					require.Positive(t, wait)
				}
				attempt, wait = limiter.Begin(t.Context(), "198.51.100.1", "other@example.com")
				require.NotNil(t, attempt, "other emails stay open, and attempts rejected for the email did not count against the IP")
				require.Zero(t, wait)

				advance(signInWindow - time.Minute)
				_, wait = limiter.Begin(t.Context(), "198.51.100.1", "victim@example.com")
				require.Equal(t, time.Minute, wait)

				advance(time.Minute)
				attempt, _ = limiter.Begin(t.Context(), "198.51.100.1", "victim@example.com")
				require.NotNil(t, attempt, "the lock lasts one window")
			})

			t.Run("a network that signed in before keeps a budget of its own", func(t *testing.T) {
				limiter, _ := backend(t)
				attempt, _ := limiter.Begin(t.Context(), "2001:db8:1::1", "owner@example.com")
				require.NotNil(t, attempt)
				attempt.Succeeded(t.Context())

				for i := range signInEmailLimit {
					attempt, _ := limiter.Begin(t.Context(), fmt.Sprintf("198.51.100.%d", i), "owner@example.com")
					require.NotNil(t, attempt)
				}
				_, wait := limiter.Begin(t.Context(), "198.51.100.99", "owner@example.com")
				require.Positive(t, wait, "other networks share the account's budget")

				for range signInEmailLimit {
					attempt, wait := limiter.Begin(t.Context(), "2001:db8:1::2", "Owner@example.com")
					require.NotNil(t, attempt, "failures from elsewhere do not lock the owner's network")
					require.Zero(t, wait)
				}
				_, wait = limiter.Begin(t.Context(), "2001:db8:1::3", "owner@example.com")
				require.Equal(t, signInWindow, wait, "which is still limited")
			})

			t.Run("success clears the email counter", func(t *testing.T) {
				limiter, _ := backend(t)
				for range 3 {
					for range signInEmailLimit - 1 {
						attempt, _ := limiter.Begin(t.Context(), "192.0.2.1", "user@example.com")
						require.NotNil(t, attempt)
					}
					attempt, _ := limiter.Begin(t.Context(), "192.0.2.1", "user@example.com")
					require.NotNil(t, attempt)
					attempt.Succeeded(t.Context())
				}
			})

			t.Run("ip locks after twenty failures", func(t *testing.T) {
				limiter, _ := backend(t)
				for i := range signInIPLimit {
					attempt, _ := limiter.Begin(t.Context(), fmt.Sprintf("2001:db8::%x", i+1), fmt.Sprintf("u%d@example.com", i))
					require.NotNil(t, attempt)
				}

				for range signInEmailLimit {
					attempt, wait := limiter.Begin(t.Context(), "2001:db8::ffff", "fresh@example.com")
					require.Nil(t, attempt, "IPv6 clients count per /64")
					require.Equal(t, signInWindow, wait)
				}

				attempt, _ := limiter.Begin(t.Context(), "2001:db8:0:1::1", "fresh@example.com")
				require.NotNil(t, attempt, "another /64 stays open, and attempts rejected for the IP did not count against the email")
			})

			t.Run("successes and cancels do not use the ip budget", func(t *testing.T) {
				limiter, _ := backend(t)
				for i := range 3 * signInIPLimit {
					attempt, _ := limiter.Begin(t.Context(), "::ffff:192.0.2.9", "staff@example.com")
					require.NotNil(t, attempt, "attempt %d", i)
					if i%2 == 0 {
						attempt.Succeeded(t.Context())
					} else {
						attempt.Cancel(t.Context())
					}
				}
			})

			t.Run("concurrent guesses cannot pass the limit", func(t *testing.T) {
				limiter, _ := backend(t)
				var admitted atomic.Int32
				var wg sync.WaitGroup
				for i := range 40 {
					wg.Go(func() {
						if attempt, _ := limiter.Begin(t.Context(), fmt.Sprintf("203.0.113.%d", i), "victim@example.com"); attempt != nil {
							admitted.Add(1)
						}
					})
				}
				wg.Wait()
				require.EqualValues(t, signInEmailLimit, admitted.Load())
			})
		})
	}
}

func TestSignInLimiterFallsBackToMemoryWhenRedisFails(t *testing.T) {
	limiter, _ := signInLimiterBackends["redis"](t)
	require.NoError(t, limiter.redis.Close())

	for range signInEmailLimit {
		attempt, _ := limiter.Begin(t.Context(), "192.0.2.1", "victim@example.com")
		require.NotNil(t, attempt)
	}
	attempt, wait := limiter.Begin(t.Context(), "192.0.2.1", "victim@example.com")
	require.Nil(t, attempt)
	require.Equal(t, signInWindow, wait)
}

func TestSignInLimiterClearEmailAndCapacity(t *testing.T) {
	limiter, _ := signInLimiterBackends["memory"](t)
	ctx := t.Context()

	// Establish a trusted network for the user, then exhaust its pair budget.
	attempt, wait := limiter.Begin(ctx, "2001:db8:2::1", "owner@example.com")
	require.NotNil(t, attempt)
	require.Zero(t, wait)
	attempt.Succeeded(ctx)

	for range signInEmailLimit {
		a, _ := limiter.Begin(ctx, "2001:db8:2::1", "owner@example.com")
		require.NotNil(t, a)
	}
	a, wait := limiter.Begin(ctx, "2001:db8:2::1", "owner@example.com")
	require.Nil(t, a)
	require.Positive(t, wait)

	limiter.ClearEmail(ctx, "owner@example.com", "2001:db8:2::1")
	a, wait = limiter.Begin(ctx, "2001:db8:2::1", "owner@example.com")
	require.NotNil(t, a, "ClearEmail should also clear the caller's trusted-network pair counter")
	require.Zero(t, wait)

	// Fill memory counters to capacity; new keys must fail closed instead of clearing existing lockouts.
	now := limiter.now()
	for i := len(limiter.mem.entries); i < maxMemorySignInCounters; i++ {
		limiter.mem.entries[fmt.Sprintf("fill-%d", i)] = memorySignInCounter{count: 1, expires: now.Add(signInWindow)}
	}
	locked, wait := limiter.Begin(ctx, "203.0.113.77", "fresh@example.com")
	require.Nil(t, locked)
	require.Equal(t, signInWindow, wait)
	require.GreaterOrEqual(t, len(limiter.mem.entries), maxMemorySignInCounters)
}
