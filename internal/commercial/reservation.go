// 职责: 实现高并发防刷穿的原子在途余额预扣引擎，支持 Redis Lua 分布式模式与单机内存模式。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/fx_module.go
//   internal/pkg/xredis/client.go
// 注意事项:
//   预扣与释放均按 (userID, requestID) 幂等，过期条目会在下一次预扣或查询时自动清理。
//   在途请求数上限与余额检查在同一次原子操作里完成，超限返回 ErrTooManyInflight。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrTooManyInflight means the user already has the maximum number of requests in flight.
var ErrTooManyInflight = errors.New("too many requests in flight")

// ReservationStore tracks active in-flight estimated charges per user so concurrent requests
// cannot overdraw a wallet before upstream streams complete and settle.
type ReservationStore interface {
	// Reserve atomically prunes expired entries, verifies availableMicro - activeSum >= reserveMicro,
	// and registers requestID with ttl. Returns (allowed, activeBeforeReserve, err).
	Reserve(ctx context.Context, userID int, requestID string, reserveMicro, availableMicro int64, ttl time.Duration) (bool, int64, error)
	// ReserveCapped is Reserve that also fails with ErrTooManyInflight when the user already holds maxInflight
	// other unexpired reservations. maxInflight <= 0 means no cap.
	ReserveCapped(ctx context.Context, userID int, requestID string, reserveMicro, availableMicro int64, maxInflight int, ttl time.Duration) (bool, int64, error)
	// Release idempotently removes an active reservation for (userID, requestID).
	Release(ctx context.Context, userID int, requestID string) error
	// Renew extends the expiry of an existing reservation for (userID, requestID) by ttl. It is a no-op if already released.
	Renew(ctx context.Context, userID int, requestID string, ttl time.Duration) error
	// ActiveSum returns the current unexpired in-flight reserved micro-USD total for userID.
	ActiveSum(ctx context.Context, userID int) (int64, error)
}

// ---------- In-Memory Atomic Implementation (Single-Node / Local Dev) ----------

type memEntry struct {
	amountMicro int64
	expiresAt   time.Time
}

type MemoryReservationStore struct {
	mu      sync.Mutex
	entries map[int]map[string]memEntry
	nowFunc func() time.Time
}

func NewMemoryReservationStore() *MemoryReservationStore {
	return &MemoryReservationStore{
		entries: make(map[int]map[string]memEntry),
		nowFunc: time.Now,
	}
}

func (m *MemoryReservationStore) Reserve(ctx context.Context, userID int, requestID string, reserveMicro, availableMicro int64, ttl time.Duration) (bool, int64, error) {
	return m.ReserveCapped(ctx, userID, requestID, reserveMicro, availableMicro, 0, ttl)
}

func (m *MemoryReservationStore) ReserveCapped(_ context.Context, userID int, requestID string, reserveMicro, availableMicro int64, maxInflight int, ttl time.Duration) (bool, int64, error) {
	if reserveMicro <= 0 && maxInflight <= 0 {
		return availableMicro >= 0, 0, nil
	}
	reserveMicro = max(reserveMicro, 0)
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.nowFunc()
	userMap := m.entries[userID]
	var activeSum int64
	active := 0
	for reqID, entry := range userMap {
		if !entry.expiresAt.After(now) {
			delete(userMap, reqID)
			continue
		}
		if reqID == requestID {
			// Idempotent re-reservation for same request ID.
			continue
		}
		activeSum += entry.amountMicro
		active++
	}

	if maxInflight > 0 && active >= maxInflight {
		return false, activeSum, ErrTooManyInflight
	}
	if availableMicro-activeSum < reserveMicro {
		return false, activeSum, nil
	}

	if userMap == nil {
		userMap = make(map[string]memEntry)
		m.entries[userID] = userMap
	}
	userMap[requestID] = memEntry{
		amountMicro: reserveMicro,
		expiresAt:   now.Add(ttl),
	}
	return true, activeSum, nil
}

func (m *MemoryReservationStore) Release(_ context.Context, userID int, requestID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	userMap := m.entries[userID]
	if userMap == nil {
		return nil
	}
	delete(userMap, requestID)
	if len(userMap) == 0 {
		delete(m.entries, userID)
	}
	return nil
}

func (m *MemoryReservationStore) Renew(_ context.Context, userID int, requestID string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	userMap := m.entries[userID]
	entry, ok := userMap[requestID]
	if !ok {
		return nil
	}
	entry.expiresAt = m.nowFunc().Add(ttl)
	userMap[requestID] = entry
	return nil
}

func (m *MemoryReservationStore) ActiveSum(_ context.Context, userID int) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.nowFunc()
	userMap := m.entries[userID]
	if userMap == nil {
		return 0, nil
	}
	var sum int64
	for reqID, entry := range userMap {
		if !entry.expiresAt.After(now) {
			delete(userMap, reqID)
			continue
		}
		sum += entry.amountMicro
	}
	if len(userMap) == 0 {
		delete(m.entries, userID)
	}
	return sum, nil
}

// ---------- Redis Lua Atomic Implementation (Multi-Node Production) ----------

// redisReserveLua atomically prunes expired fields in a per-user hash, sums active
// reservations, checks balance headroom, and stores "<amount>:<expiresUnixMs>".
// KEYS[1] = commercial:inflight:<userID>
// ARGV[1] = requestID
// ARGV[2] = reserveMicro
// ARGV[3] = availableMicro
// ARGV[4] = nowMs
// ARGV[5] = expiresMs
// ARGV[6] = keyTTLSeconds
// ARGV[7] = maxInflight (0: no cap)
// Returns {1, activeSum} when reserved, {0, activeSum} on insufficient balance, {2, activeSum} when at the cap.
var redisReserveLua = redis.NewScript(`
local key = KEYS[1]
local reqId = ARGV[1]
local reserve = tonumber(ARGV[2])
local available = tonumber(ARGV[3])
local nowMs = tonumber(ARGV[4])
local expiresMs = tonumber(ARGV[5])
local ttlSec = tonumber(ARGV[6])
local maxInflight = tonumber(ARGV[7]) or 0

local fields = redis.call('HGETALL', key)
local activeSum = 0
local activeCount = 0
local expired = {}

for i = 1, #fields, 2 do
  local fid = fields[i]
  local val = fields[i + 1]
  local sep = string.find(val, ':', 1, true)
  if not sep then
    table.insert(expired, fid)
  else
    local amt = tonumber(string.sub(val, 1, sep - 1)) or 0
    local exp = tonumber(string.sub(val, sep + 1)) or 0
    if exp <= nowMs then
      table.insert(expired, fid)
    elseif fid ~= reqId then
      activeSum = activeSum + amt
      activeCount = activeCount + 1
    end -- expiry check
  end -- separator check
end -- field loop

if #expired > 0 then
  redis.call('HDEL', key, unpack(expired))
end

if maxInflight > 0 and activeCount >= maxInflight then
  return {2, activeSum}
end
if (available - activeSum) < reserve then
  return {0, activeSum}
end

redis.call('HSET', key, reqId, tostring(reserve) .. ':' .. tostring(expiresMs))
local currentTTL = redis.call('TTL', key)
if currentTTL < ttlSec then
  redis.call('EXPIRE', key, ttlSec)
end
return {1, activeSum}
`)

var redisActiveSumLua = redis.NewScript(`
local key = KEYS[1]
local nowMs = tonumber(ARGV[1])
local fields = redis.call('HGETALL', key)
local activeSum = 0
local expired = {}

for i = 1, #fields, 2 do
  local fid = fields[i]
  local val = fields[i + 1]
  local sep = string.find(val, ':', 1, true)
  if not sep then
    table.insert(expired, fid)
  else
    local amt = tonumber(string.sub(val, 1, sep - 1)) or 0
    local exp = tonumber(string.sub(val, sep + 1)) or 0
    if exp <= nowMs then
      table.insert(expired, fid)
    else
      activeSum = activeSum + amt
    end -- expiry check
  end -- separator check
end -- field loop

if #expired > 0 then
  redis.call('HDEL', key, unpack(expired))
end

return activeSum
`)

var redisRenewLua = redis.NewScript(`
local key = KEYS[1]
local reqId = ARGV[1]
local expiresMs = ARGV[2]
local ttlSec = tonumber(ARGV[3])
local val = redis.call('HGET', key, reqId)
if not val then
  return 0
end
local sep = string.find(val, ':', 1, true)
if not sep then
  return 0
end
local amt = string.sub(val, 1, sep - 1)
redis.call('HSET', key, reqId, amt .. ':' .. expiresMs)
local currentTTL = redis.call('TTL', key)
if currentTTL < ttlSec then
  redis.call('EXPIRE', key, ttlSec)
end
return 1
`)

type RedisReservationStore struct {
	client redis.UniversalClient
	prefix string
}

func NewRedisReservationStore(client redis.UniversalClient) *RedisReservationStore {
	return &RedisReservationStore{
		client: client,
		prefix: "commercial:inflight:",
	}
}

func (r *RedisReservationStore) key(userID int) string {
	return r.prefix + strconv.Itoa(userID)
}

func (r *RedisReservationStore) Reserve(ctx context.Context, userID int, requestID string, reserveMicro, availableMicro int64, ttl time.Duration) (bool, int64, error) {
	return r.ReserveCapped(ctx, userID, requestID, reserveMicro, availableMicro, 0, ttl)
}

func (r *RedisReservationStore) ReserveCapped(ctx context.Context, userID int, requestID string, reserveMicro, availableMicro int64, maxInflight int, ttl time.Duration) (bool, int64, error) {
	if reserveMicro <= 0 && maxInflight <= 0 {
		return availableMicro >= 0, 0, nil
	}
	reserveMicro = max(reserveMicro, 0)
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}

	now := time.Now()
	nowMs := now.UnixMilli()
	expiresMs := now.Add(ttl).UnixMilli()
	ttlSec := max(int64(ttl.Seconds())+60, 60)

	res, err := redisReserveLua.Run(ctx, r.client, []string{r.key(userID)},
		requestID, reserveMicro, availableMicro, nowMs, expiresMs, ttlSec, max(maxInflight, 0),
	).Slice()
	if err != nil {
		return false, 0, fmt.Errorf("redis reserve inflight balance: %w", err)
	}
	if len(res) < 2 {
		return false, 0, fmt.Errorf("unexpected redis reserve script result")
	}

	allowed, _ := toInt64(res[0])
	activeSum, _ := toInt64(res[1])
	if allowed == 2 {
		return false, activeSum, ErrTooManyInflight
	}
	return allowed == 1, activeSum, nil
}

func (r *RedisReservationStore) Release(ctx context.Context, userID int, requestID string) error {
	return r.client.HDel(ctx, r.key(userID), requestID).Err()
}

func (r *RedisReservationStore) Renew(ctx context.Context, userID int, requestID string, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	expiresMs := time.Now().Add(ttl).UnixMilli()
	ttlSec := max(int64(ttl.Seconds())+60, 60)
	if err := redisRenewLua.Run(ctx, r.client, []string{r.key(userID)}, requestID, expiresMs, ttlSec).Err(); err != nil {
		return fmt.Errorf("redis renew inflight reservation: %w", err)
	}
	return nil
}

func (r *RedisReservationStore) ActiveSum(ctx context.Context, userID int) (int64, error) {
	nowMs := time.Now().UnixMilli()
	val, err := redisActiveSumLua.Run(ctx, r.client, []string{r.key(userID)}, nowMs).Int64()
	if err != nil {
		return 0, fmt.Errorf("redis active inflight sum: %w", err)
	}
	return val, nil
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case string:
		p, err := strconv.ParseInt(n, 10, 64)
		return p, err == nil
	default:
		return 0, false
	}
}
