// 职责: 订阅的套餐条款快照：迁移加列并按现有套餐回填，读取当前有效订阅（结算时加行锁），按快照计算剩余额度与零售倍率折算。
// 关联文件:
//   internal/commercial/store_plans.go
//   internal/commercial/store_settlement.go
//   internal/commercial/billing.go
//   internal/commercial/models.go
// 遵循的 Rules:
//   .agents/rules/database-indexes.md
//   .agents/rules/biz-services.md
// 注意事项:
//   price_micro 为 NULL 表示该行没有快照（旧版本在滚动发布期间写入），读取时回退到套餐当前条款。
//   sell_multiplier_ppm 为 NULL 表示按当前售价倍率消耗额度：迁移前的订阅不知道购买时的倍率。
//   结算加锁只锁订阅行，不 JOIN 套餐表：MySQL 的 FOR UPDATE 会连带锁住套餐行，让同套餐的所有用户串行结算。

package commercial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"math/bits"
	"strings"
	"time"
)

// migrateSubscriptionPlanSnapshot adds the plan terms a subscription keeps from its purchase, and fills them for
// existing subscriptions from their plans as they are now.
func migrateSubscriptionPlanSnapshot(ctx context.Context, tx *sql.Tx, d dialect) error {
	columns := []struct{ name, ddl, from string }{
		{"plan_slug", d.varchar(64) + " NULL", "slug"},
		{"plan_name_zh", d.varchar(128) + " NULL", "name_zh"},
		{"plan_name_en", d.varchar(128) + " NULL", "name_en"},
		{"price_micro", "BIGINT NULL", "price_micro"},
		{"paid_micro", "BIGINT NULL", "price_micro"},
		{"duration_days", "INTEGER NULL", "duration_days"},
		{"daily_quota_micro", "BIGINT NULL", "daily_quota_micro"},
		{"period_quota_micro", "BIGINT NULL", "monthly_quota_micro"},
		{"allowed_models_json", "TEXT NULL", "allowed_models_json"},
		{"sell_multiplier_ppm", "BIGINT NULL", ""},
	}
	var sets []string
	for _, c := range columns {
		if err := addColumnIfNotExists(ctx, tx, d, "commercial_user_subscriptions", c.name, map[dialect]string{anyDialect: c.ddl}); err != nil {
			return err
		}
		if c.from != "" {
			sets = append(sets, c.name+" = (SELECT p."+c.from+" FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id)")
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE commercial_user_subscriptions SET `+strings.Join(sets, ", ")+` WHERE price_micro IS NULL`)
	return err
}

const subscriptionColumns = `s.id, s.user_id, s.plan_id, s.status, s.started_at, s.expires_at,
	s.daily_used_micro, s.daily_reset_at, s.period_used_micro, s.created_at, s.updated_at,
	s.plan_slug, s.plan_name_zh, s.plan_name_en, s.price_micro, s.paid_micro, s.duration_days,
	s.daily_quota_micro, s.period_quota_micro, s.allowed_models_json, s.sell_multiplier_ppm`

// scanSubscription scans subscriptionColumns. snapshot reports whether the row carries its plan terms.
func scanSubscription(sc interface{ Scan(dest ...any) error }) (sub *UserSubscription, snapshot bool, err error) {
	var (
		u                                    UserSubscription
		slug, nameZh, nameEn, allowed        sql.NullString
		price, paid, daily, period, multiple sql.NullInt64
		days                                 sql.NullInt32
	)
	if err := sc.Scan(&u.ID, &u.UserID, &u.PlanID, &u.Status, &u.StartedAt, &u.ExpiresAt,
		&u.DailyUsedMicro, &u.DailyResetAt, &u.PeriodUsedMicro, &u.CreatedAt, &u.UpdatedAt,
		&slug, &nameZh, &nameEn, &price, &paid, &days, &daily, &period, &allowed, &multiple); err != nil {
		return nil, false, err
	}
	u.PlanSlug, u.PlanNameZh, u.PlanNameEn = slug.String, nameZh.String, nameEn.String
	u.PriceMicro, u.PaidMicro, u.PeriodDays = price.Int64, paid.Int64, int(days.Int32)
	u.DailyQuotaMicro, u.MonthlyQuotaMicro, u.PeriodQuotaMicro = daily.Int64, period.Int64, period.Int64
	u.SellMultiplierPPM = multiple.Int64
	u.AllowedModels = parseAllowedModels(allowed.String)
	return &u, price.Valid, nil
}

func parseAllowedModels(raw string) []string {
	var models []string
	_ = json.Unmarshal([]byte(raw), &models)
	if models == nil {
		models = []string{}
	}
	return models
}

// applyPlanTerms gives a subscription without a snapshot the terms of its plan as it is now.
func (sub *UserSubscription) applyPlanTerms(p *Plan) {
	sub.PlanSlug, sub.PlanNameZh, sub.PlanNameEn = p.Slug, p.NameZh, p.NameEn
	sub.PriceMicro, sub.PaidMicro, sub.PeriodDays = p.PriceMicro, p.PriceMicro, p.DurationDays
	sub.DailyQuotaMicro, sub.MonthlyQuotaMicro, sub.PeriodQuotaMicro = p.DailyQuotaMicro, p.MonthlyQuotaMicro, p.MonthlyQuotaMicro
	sub.AllowedModels = p.AllowedModels
}

// loadActiveSubscription loads the subscription of userID active at now, nil when there is none. lock takes the
// row lock a charge needs, inside the caller's transaction.
func (s *Store) loadActiveSubscription(ctx context.Context, qr queryRower, userID int, now time.Time, lock bool) (*UserSubscription, error) {
	q := `SELECT ` + subscriptionColumns + ` FROM commercial_user_subscriptions s
		WHERE s.user_id = ? AND s.status = ? AND s.expires_at > ?
		ORDER BY s.expires_at DESC LIMIT 1`
	if lock && s.dialect != "sqlite3" {
		q += ` FOR UPDATE`
	}
	sub, snapshot, err := scanSubscription(qr.QueryRowContext(ctx, s.rebind(q), userID, SubStatusActive, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !snapshot {
		plan, err := s.getPlanQuery(ctx, qr, sub.PlanID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if plan != nil {
			sub.applyPlanTerms(plan)
		}
	}
	return sub, nil
}

// remainingAt is the plan quota left at now: the smaller of the daily and the period quota left, counting the
// daily usage as reset once its reset time passed. It is 0 for a plan without either quota.
func (sub *UserSubscription) remainingAt(now time.Time) int64 {
	if sub == nil || sub.Status != SubStatusActive || !sub.ExpiresAt.After(now) {
		return 0
	}
	rem, capped := int64(math.MaxInt64), false
	if sub.PeriodQuotaMicro > 0 {
		rem, capped = min(rem, max(sub.PeriodQuotaMicro-sub.PeriodUsedMicro, 0)), true
	}
	if sub.DailyQuotaMicro > 0 {
		dailyUsed := sub.DailyUsedMicro
		if !sub.DailyResetAt.After(now) {
			dailyUsed = 0
		}
		rem, capped = min(rem, max(sub.DailyQuotaMicro-dailyUsed, 0)), true
	}
	if !capped {
		return 0
	}
	return rem
}

// retailCovered is the retail micro-USD, at sell multiplier curPPM, that quota of this plan pays for: a plan spends
// its quota at the multiplier it was bought under.
func (sub *UserSubscription) retailCovered(quota, curPPM int64) int64 {
	if sub == nil || sub.SellMultiplierPPM <= 0 || curPPM <= 0 || sub.SellMultiplierPPM == curPPM {
		return quota
	}
	return mulDiv(quota, curPPM, sub.SellMultiplierPPM)
}

// multiplierPPM is the sell multiplier in millionths, the unit subscriptions keep it in; 0 without settings.
func multiplierPPM(rs *RuntimeSettings) int64 {
	if rs == nil {
		return 0
	}
	return int64(math.Round(sellMultiplier(rs) * 1e6))
}

// mulDiv returns a*b/c rounded down for non-negative a and b and positive c, multiplying in 128 bits; a quotient
// past int64 saturates.
func mulDiv(a, b, c int64) int64 {
	if a <= 0 || b <= 0 || c <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	if hi >= uint64(c) {
		return math.MaxInt64
	}
	q, _ := bits.Div64(hi, lo, uint64(c))
	return int64(min(q, math.MaxInt64))
}
