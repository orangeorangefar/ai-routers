// 职责: 实现内存滑动窗口与 Redis Lua 固定窗口限流器，用于防止公开自助注册、验证码发送与 API 请求被恶意刷取。
// 关联文件:
//   internal/commercial/handlers_register.go
//   internal/commercial/service_register.go
//   internal/commercial/fx_module.go
// 注意事项:
//   多副本生产部署配置 Redis 时自动切换为跨实例共享的 Redis 限流，单机 SQLite 模式回退至内存滑动窗口。

package commercial

import (
	"context"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// RateLimiter enforces per-key request budgets over a time window.
type RateLimiter interface {
	Allow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, retryAfter time.Duration, err error)
}

type memRateBucket struct {
	ts        []time.Time
	expiresAt time.Time
}

// MemoryRateLimiter is an in-process sliding-window rate limiter safe for concurrent use.
type MemoryRateLimiter struct {
	mu      sync.Mutex
	buckets map[string]memRateBucket
}

func NewMemoryRateLimiter() *MemoryRateLimiter {
	return &MemoryRateLimiter{
		buckets: make(map[string]memRateBucket),
	}
}

func (m *MemoryRateLimiter) Allow(_ context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	if limit <= 0 || window <= 0 {
		return true, 0, nil
	}
	now := time.Now()
	cutoff := now.Add(-window)

	m.mu.Lock()
	defer m.mu.Unlock()

	// Periodically prune expired keys using each bucket's own expiration so short windows
	// (e.g. 1m RPM) cannot prematurely evict longer buckets (e.g. 1h registration).
	if len(m.buckets) > 1024 {
		for k, b := range m.buckets {
			if len(b.ts) == 0 || !now.Before(b.expiresAt) {
				delete(m.buckets, k)
			}
		}
	}

	b := m.buckets[key]
	pruned := b.ts[:0]
	for _, t := range b.ts {
		if t.After(cutoff) {
			pruned = append(pruned, t)
		}
	}

	if len(pruned) >= limit {
		m.buckets[key] = memRateBucket{ts: pruned, expiresAt: pruned[len(pruned)-1].Add(window)}
		retry := max(pruned[0].Add(window).Sub(now), time.Second)
		return false, retry, nil
	}

	pruned = append(pruned, now)
	m.buckets[key] = memRateBucket{ts: pruned, expiresAt: now.Add(window)}
	return true, 0, nil
}

// RedisRateLimiter uses an atomic Lua script for cluster-wide rate limiting.
type RedisRateLimiter struct {
	client    redis.UniversalClient
	keyPrefix string
}

var redisRateLimitLua = redis.NewScript(`
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local window_ms = tonumber(ARGV[2])

local current = redis.call('INCR', key)
if current == 1 then
  redis.call('PEXPIRE', key, window_ms)
end

local pttl = redis.call('PTTL', key)
if pttl < 0 then
  redis.call('PEXPIRE', key, window_ms)
  pttl = window_ms
end

if current > limit then
  return {0, pttl}
end
return {1, pttl}
`)

func NewRedisRateLimiter(client redis.UniversalClient) *RedisRateLimiter {
	return &RedisRateLimiter{
		client:    client,
		keyPrefix: "commercial:rl:",
	}
}

func (r *RedisRateLimiter) Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	if limit <= 0 || window <= 0 {
		return true, 0, nil
	}
	res, err := redisRateLimitLua.Run(ctx, r.client, []string{r.keyPrefix + key}, limit, window.Milliseconds()).Int64Slice()
	if err != nil {
		return false, 0, err
	}
	if len(res) < 2 {
		return false, 0, nil
	}
	allowed := res[0] == 1
	retryAfter := time.Duration(res[1]) * time.Millisecond
	if !allowed && retryAfter < time.Second {
		retryAfter = time.Second
	}
	return allowed, retryAfter, nil
}
