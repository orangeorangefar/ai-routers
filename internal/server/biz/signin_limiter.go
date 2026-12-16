// 职责: 登录防爆破：按邮箱和客户端 IP 统计失败的登录，按账号统计会话内的旧密码校验，超过阈值后在一段时间内拒绝；登录成功过的网络对该邮箱有单独的预算。
// 关联文件:
//   internal/server/api/auth.go
//   internal/server/biz/auth.go
//   internal/pkg/xredis/client.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
//   .agents/rules/biz-services.md
// 注意事项:
//   校验密码前先占一次计数，并发猜测不会越过阈值；成功清空邮箱计数并退还 IP 计数，与密码无关的错误两边都退还。
//   是否锁定只看计数，不查用户，邮箱存不存在得到的响应一样。
//   某个 IP（IPv6 按 /64）登录某邮箱成功后 30 天内，它对该邮箱单独计 5 次，别处的失败锁不住它；其他来源共用邮箱的 5 次。
//   cache.mode 为 redis 或 two-level 且配置了 Redis 时多副本共享计数；Redis 出错时退回进程内计数。
//   客户端 IP 来自 gin ClientIP：部署在反向代理后必须配置 server.trusted_proxies，否则所有人共用代理 IP 的计数。

package biz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xredis"
)

const (
	signInEmailLimit = 5
	signInIPLimit    = 20
	// signInWindow is both the counting window, from the first failure, and the lock duration, from
	// the failure that reaches the limit.
	signInWindow    = 15 * time.Minute
	signInKeyPrefix = "axonhub:signin:"
	// signInTrustedFor is how long a network that signed in to an account keeps a budget of its own for it.
	signInTrustedFor = 30 * 24 * time.Hour
)

// signInReserveScript returns 0 after counting an attempt, or the lock's remaining milliseconds.
var signInReserveScript = redis.NewScript(`
local limit, window = tonumber(ARGV[1]), tonumber(ARGV[2])
if tonumber(redis.call('GET', KEYS[1]) or '0') >= limit then
  local ttl = redis.call('PTTL', KEYS[1])
  if ttl > 0 then return ttl end
  redis.call('PEXPIRE', KEYS[1], window)
  return window
end
local n = redis.call('INCR', KEYS[1])
if n == limit or redis.call('PTTL', KEYS[1]) < 0 then
  redis.call('PEXPIRE', KEYS[1], window)
end
return 0
`)

// signInReleaseScript returns one counted attempt; an expired counter stays gone.
var signInReleaseScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 and redis.call('DECR', KEYS[1]) <= 0 then
  redis.call('DEL', KEYS[1])
end
return 0
`)

type SignInLimiterParams struct {
	fx.In

	Lifecycle   fx.Lifecycle `optional:"true"`
	CacheConfig xcache.Config
}

// SignInLimiter locks an email after 5 failed sign-ins and a client IP after 20 within 15 minutes. A network
// that signed in to an account before gets 5 attempts of its own for it, so failures from elsewhere cannot
// lock the account's owner out.
type SignInLimiter struct {
	redis redis.UniversalClient
	mem   *memorySignInCounters
	now   func() time.Time
}

func NewSignInLimiter(params SignInLimiterParams) (*SignInLimiter, error) {
	l := &SignInLimiter{mem: &memorySignInCounters{entries: map[string]memorySignInCounter{}, trusted: map[string]time.Time{}}, now: time.Now}
	cfg := params.CacheConfig
	if (cfg.Mode == xcache.ModeRedis || cfg.Mode == xcache.ModeTwoLevel) && (cfg.Redis.URL != "" || cfg.Redis.Addr != "" || len(cfg.Redis.Addrs) > 0) {
		client, err := xredis.NewClient(cfg.Redis)
		if err != nil {
			return nil, fmt.Errorf("sign-in limiter redis: %w", err)
		}
		l.redis = client
		if params.Lifecycle != nil {
			params.Lifecycle.Append(fx.StopHook(client.Close))
		}
	}
	return l, nil
}

// SignInAttempt is an attempt counted by Begin. It stays counted as a failure unless Succeeded or
// Cancel is called.
type SignInAttempt struct {
	limiter  *SignInLimiter
	ipKey    string
	emailKey string
	trustKey string // marks the network as one the account signs in from; empty for BeginAccount
}

// Begin counts an attempt against the client IP and email before the password is checked. A
// positive duration means one of them is locked for that long, and the attempt is nil. A nil
// limiter allows everything.
func (l *SignInLimiter) Begin(ctx context.Context, clientIP, email string) (*SignInAttempt, time.Duration) {
	if l == nil {
		return nil, 0
	}
	ipKey, emailKey := signInIPKey(clientIP), signInEmailKey(email)
	pairKey := emailKey + "|" + strings.TrimPrefix(ipKey, signInKeyPrefix)
	trustKey := pairKey + "|trusted"
	if l.trusted(ctx, trustKey) {
		emailKey = pairKey
	}
	if wait := l.reserve(ctx, ipKey, signInIPLimit); wait > 0 {
		return nil, wait
	}
	if wait := l.reserve(ctx, emailKey, signInEmailLimit); wait > 0 {
		l.release(ctx, ipKey)
		return nil, wait
	}
	return &SignInAttempt{limiter: l, ipKey: ipKey, emailKey: emailKey, trustKey: trustKey}, 0
}

// ClearEmail resets failed sign-in attempt counters for email (and, when clientIP is non-empty,
// the caller's trusted-network pair counter) — for example after a verified password reset.
func (l *SignInLimiter) ClearEmail(ctx context.Context, email, clientIP string) {
	if l == nil {
		return
	}
	bctx := context.WithoutCancel(ctx)
	emailKey := signInEmailKey(email)
	l.reset(bctx, emailKey)
	if strings.TrimSpace(clientIP) != "" {
		pairKey := emailKey + "|" + strings.TrimPrefix(signInIPKey(clientIP), signInKeyPrefix)
		l.reset(bctx, pairKey)
	}
}

// BeginAccount counts a password check made inside a signed-in session, such as confirming the
// old password, under the per-email budget but keyed by the account: the session already names
// it, and no IP is counted.
func (l *SignInLimiter) BeginAccount(ctx context.Context, userID int) (*SignInAttempt, time.Duration) {
	if l == nil {
		return nil, 0
	}
	key := signInKeyPrefix + "user:" + strconv.Itoa(userID)
	if wait := l.reserve(ctx, key, signInEmailLimit); wait > 0 {
		return nil, wait
	}
	return &SignInAttempt{limiter: l, emailKey: key}, 0
}

// Succeeded clears the email's failures, returns the IP's count and trusts the network for the account.
func (a *SignInAttempt) Succeeded(ctx context.Context) {
	if a == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	a.limiter.reset(ctx, a.emailKey)
	if a.ipKey != "" {
		a.limiter.release(ctx, a.ipKey)
	}
	if a.trustKey != "" {
		a.limiter.trust(ctx, a.trustKey)
	}
}

// Cancel returns the attempt to both counters, for outcomes that say nothing about the password.
func (a *SignInAttempt) Cancel(ctx context.Context) {
	if a == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	a.limiter.release(ctx, a.emailKey)
	if a.ipKey != "" {
		a.limiter.release(ctx, a.ipKey)
	}
}

func (l *SignInLimiter) reserve(ctx context.Context, key string, limit int) time.Duration {
	if l.redis != nil {
		wait, err := signInReserveScript.Run(ctx, l.redis, []string{key}, limit, signInWindow.Milliseconds()).Int64()
		if err == nil {
			return time.Duration(wait) * time.Millisecond
		}
		log.Warn(ctx, "sign-in limiter: redis failed, counting in process memory", log.Cause(err))
	}
	return l.mem.reserve(key, limit, l.now())
}

func (l *SignInLimiter) release(ctx context.Context, key string) {
	if l.redis != nil {
		err := signInReleaseScript.Run(ctx, l.redis, []string{key}).Err()
		if err == nil {
			return
		}
		log.Warn(ctx, "sign-in limiter: redis failed, counting in process memory", log.Cause(err))
	}
	l.mem.release(key, l.now())
}

func (l *SignInLimiter) reset(ctx context.Context, key string) {
	if l.redis != nil {
		err := l.redis.Del(ctx, key).Err()
		if err == nil {
			return
		}
		log.Warn(ctx, "sign-in limiter: redis failed, counting in process memory", log.Cause(err))
	}
	l.mem.reset(key)
}

func (l *SignInLimiter) trusted(ctx context.Context, key string) bool {
	if l.redis != nil {
		n, err := l.redis.Exists(ctx, key).Result()
		if err == nil {
			return n > 0
		}
		log.Warn(ctx, "sign-in limiter: redis failed, counting in process memory", log.Cause(err))
	}
	return l.mem.has(key, l.now())
}

func (l *SignInLimiter) trust(ctx context.Context, key string) {
	if l.redis != nil {
		err := l.redis.Set(ctx, key, 1, signInTrustedFor).Err()
		if err == nil {
			return
		}
		log.Warn(ctx, "sign-in limiter: redis failed, counting in process memory", log.Cause(err))
	}
	l.mem.set(key, l.now().Add(signInTrustedFor))
}

// signInEmailKey hashes the email, so Redis holds no addresses, and folds case, so variants of one
// address share a counter.
func signInEmailKey(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return signInKeyPrefix + "email:" + hex.EncodeToString(sum[:])
}

func signInIPKey(clientIP string) string { return signInKeyPrefix + "ip:" + ClientIPBucket(clientIP) }

// ClientIPBucket is what a per-IP limit counts clientIP as: the address, or for IPv6 its /64, the block a single
// subscriber usually holds and can rotate addresses within.
func ClientIPBucket(clientIP string) string {
	addr, err := netip.ParseAddr(clientIP)
	if err != nil {
		return clientIP
	}
	if addr = addr.Unmap(); addr.Is6() {
		prefix, _ := addr.Prefix(64)
		return prefix.String()
	}
	return addr.String()
}

type memorySignInCounters struct {
	mu               sync.Mutex
	entries          map[string]memorySignInCounter
	trusted          map[string]time.Time
	nextSweep        time.Time
	nextTrustedSweep time.Time
}

type memorySignInCounter struct {
	count   int
	expires time.Time
}

const (
	maxMemorySignInCounters = 10000
	maxMemoryTrustedEntries = 10000
)

func (m *memorySignInCounters) reserve(key string, limit int, now time.Time) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if now.After(m.nextSweep) || len(m.entries) >= maxMemorySignInCounters {
		maps.DeleteFunc(m.entries, func(_ string, c memorySignInCounter) bool { return !now.Before(c.expires) })
		m.nextSweep = now.Add(time.Minute)
	}
	c, ok := m.entries[key]
	if !ok && len(m.entries) >= maxMemorySignInCounters {
		// Fail closed for brand-new keys rather than clearing active lockouts globally.
		return signInWindow
	}
	if !ok || !now.Before(c.expires) {
		c = memorySignInCounter{expires: now.Add(signInWindow)}
	}
	if c.count >= limit {
		return c.expires.Sub(now)
	}
	c.count++
	if c.count == limit {
		c.expires = now.Add(signInWindow)
	}
	m.entries[key] = c
	return 0
}

func (m *memorySignInCounters) release(key string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.entries[key]
	switch {
	case !ok:
	case c.count <= 1 || !now.Before(c.expires):
		delete(m.entries, key)
	default:
		c.count--
		m.entries[key] = c
	}
}

func (m *memorySignInCounters) has(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.trusted[key]
	return ok && now.Before(exp)
}

func (m *memorySignInCounters) set(key string, expires time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.trusted == nil {
		m.trusted = map[string]time.Time{}
	}
	now := time.Now()
	if now.After(m.nextTrustedSweep) || len(m.trusted) >= maxMemoryTrustedEntries {
		maps.DeleteFunc(m.trusted, func(_ string, exp time.Time) bool { return !now.Before(exp) })
		m.nextTrustedSweep = now.Add(time.Hour)
	}
	if _, exists := m.trusted[key]; !exists && len(m.trusted) >= maxMemoryTrustedEntries {
		return
	}
	m.trusted[key] = expires
}

func (m *memorySignInCounters) reset(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, key)
}
