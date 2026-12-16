// 职责: 每日消费上限：按 quota_timezone 定义“今天”，记录每人每天被扣的零售额供准入算余量，以及读取、设置或清除单个用户的上限。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/store_settlement.go
//   internal/commercial/handlers_billing.go
//   internal/commercial/models.go
// 注意事项:
//   当日消费 = 当天（quota_timezone）扣的零售额，含套餐额度支付的部分：结算计入 usage_log 创建的那天，按次与估算计入扣费那天；
//   被真实用量取代的估算从该用量那天扣回，不低于 0。
//   准入时上限减当日消费和待扣估算后的余量，和余额一样约束在途预扣；预扣按最坏情况估，实际扣费只会更少。
//   commercial_wallets.daily_spend_cap_micro 为 NULL 时用 default_daily_spend_cap_micro；0 表示不限，用户级 0 可以覆盖默认上限。
//   quota_timezone 为空时是 Asia/Shanghai；套餐日额度复用同一个“今天”，在该时区零点重置。
//   日界在 Go 里按时区算成 UTC 时刻再写库和比较，不依赖数据库会话时区。

package commercial

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

const defaultQuotaTimezone = "Asia/Shanghai"

var quotaLocations sync.Map // time zone name -> *time.Location

// quotaLocation is the time zone that decides what "today" is for daily limits; nil settings give the default.
func quotaLocation(rs *RuntimeSettings) *time.Location {
	name := defaultQuotaTimezone
	if rs != nil {
		name = cmp.Or(rs.QuotaTimezone, name)
	}
	if loc, ok := quotaLocations.Load(name); ok {
		if typed, ok := loc.(*time.Location); ok {
			return typed
		}
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		// Settings only save loadable zones and the binary embeds tzdata; keep Asia/Shanghai's offset if not.
		loc = time.FixedZone(defaultQuotaTimezone, 8*60*60)
	}
	quotaLocations.Store(name, loc)
	return loc
}

// quotaDay is the day t falls on in the quota time zone, as YYYY-MM-DD.
func quotaDay(rs *RuntimeSettings, t time.Time) string {
	return t.In(quotaLocation(rs)).Format(time.DateOnly)
}

// untilNextQuotaDay is how long until the next day starts in the quota time zone.
func untilNextQuotaDay(rs *RuntimeSettings, t time.Time) time.Duration {
	return nextQuotaReset(quotaLocation(rs), t).Sub(t)
}

// nextQuotaReset is the instant, in UTC, the day after t's starts in zone: when plan daily quotas reset. A nil
// zone is the default quota time zone.
func nextQuotaReset(zone *time.Location, t time.Time) time.Time {
	if zone == nil {
		zone = quotaLocation(nil)
	}
	y, m, d := t.In(zone).Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, zone).UTC()
}

func migrateDailySpend(ctx context.Context, tx *sql.Tx, d dialect) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS commercial_daily_spend (
		user_id BIGINT NOT NULL,
		day `+d.varchar(10)+` NOT NULL,
		spent_micro BIGINT NOT NULL DEFAULT 0,
		updated_at TIMESTAMP NOT NULL,
		PRIMARY KEY (user_id, day)
	)`)
	return err
}

func migrateWalletDailySpendCap(ctx context.Context, tx *sql.Tx, d dialect) error {
	return addColumnIfNotExists(ctx, tx, d, "commercial_wallets", "daily_spend_cap_micro", map[dialect]string{anyDialect: "BIGINT NULL"})
}

// addDailySpendTx adds delta micro-USD to userID's spend on day, never below 0; an empty day records nothing.
func (s *Store) addDailySpendTx(ctx context.Context, tx *sql.Tx, userID int, day string, delta int64, now time.Time) error {
	if day == "" || delta == 0 {
		return nil
	}
	q := s.rebind(`INSERT INTO commercial_daily_spend (user_id, day, spent_micro, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, day) DO UPDATE SET
			spent_micro = CASE WHEN commercial_daily_spend.spent_micro + ? < 0 THEN 0 ELSE commercial_daily_spend.spent_micro + ? END,
			updated_at = excluded.updated_at`)
	args := []any{userID, day, max(delta, 0), now, delta, delta}
	if s.dialect == "mysql" {
		q = `INSERT INTO commercial_daily_spend (user_id, day, spent_micro, updated_at) VALUES (?, ?, ?, ?)
			ON DUPLICATE KEY UPDATE spent_micro = GREATEST(spent_micro + ?, 0), updated_at = VALUES(updated_at)`
		args = args[:5]
	}
	_, err := tx.ExecContext(ctx, q, args...)
	return err
}

// dailyUsage is what admission checks against the daily spend cap.
type dailyUsage struct {
	capOverride  *int64 // userID's own cap; nil: the default applies
	spentMicro   int64  // charged on the day
	pendingMicro int64  // estimates waiting for their grace period
}

func (u dailyUsage) capMicro(rs *RuntimeSettings) int64 {
	if u.capOverride != nil {
		return *u.capOverride
	}
	return rs.DefaultDailySpendCapMicro
}

func (s *Store) dailyUsage(ctx context.Context, userID int, day string) (dailyUsage, error) {
	var (
		u      dailyUsage
		capCol sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT w.daily_spend_cap_micro,
		       COALESCE((SELECT d.spent_micro FROM commercial_daily_spend d WHERE d.user_id = w.user_id AND d.day = ?), 0),
		       COALESCE((SELECT SUM(r.retail_charge_micro) FROM commercial_request_charges r WHERE r.user_id = w.user_id AND r.status = ?), 0)
		FROM commercial_wallets w WHERE w.user_id = ?`), day, chargeStatusPending, userID).Scan(&capCol, &u.spentMicro, &u.pendingMicro)
	if errors.Is(err, sql.ErrNoRows) {
		return u, nil
	}
	if capCol.Valid {
		u.capOverride = &capCol.Int64
	}
	return u, err
}

// SetDailySpendCap sets userID's own daily spend cap; nil clears it so the default applies.
func (s *Store) SetDailySpendCap(ctx context.Context, userID int, capMicro *int64) error {
	if _, err := s.EnsureWallet(ctx, userID, 0, nil); err != nil {
		return err
	}
	var v any // NULL clears the cap
	if capMicro != nil {
		v = *capMicro
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`UPDATE commercial_wallets SET daily_spend_cap_micro = ?, updated_at = ? WHERE user_id = ?`),
		v, time.Now().UTC(), userID)
	return err
}

// DailySpendCap is a user's daily spend cap and what they were charged today.
type DailySpendCap struct {
	UserID                      int    `json:"user_id"`
	DailySpendCapMicro          *int64 `json:"daily_spend_cap_micro"` // the user's own cap; null: the default applies
	DefaultDailySpendCapMicro   int64  `json:"default_daily_spend_cap_micro"`
	EffectiveDailySpendCapMicro int64  `json:"effective_daily_spend_cap_micro"` // 0: unlimited
	Day                         string `json:"day"`
	QuotaTimezone               string `json:"quota_timezone"`
	SpentMicro                  int64  `json:"spent_micro"`
	PendingEstimateMicro        int64  `json:"pending_estimate_micro"`
}

func (s *Service) DailySpendCap(ctx context.Context, userID int) (*DailySpendCap, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	day := quotaDay(rs, time.Now())
	u, err := s.store.dailyUsage(ctx, userID, day)
	if err != nil {
		return nil, err
	}
	return &DailySpendCap{
		UserID:                      userID,
		DailySpendCapMicro:          u.capOverride,
		DefaultDailySpendCapMicro:   rs.DefaultDailySpendCapMicro,
		EffectiveDailySpendCapMicro: u.capMicro(rs),
		Day:                         day,
		QuotaTimezone:               cmp.Or(rs.QuotaTimezone, defaultQuotaTimezone),
		SpentMicro:                  u.spentMicro,
		PendingEstimateMicro:        u.pendingMicro,
	}, nil
}
