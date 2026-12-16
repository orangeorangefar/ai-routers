// 职责: 订阅的套餐条款快照（迁移加列并回填、读取有效订阅、按快照算剩余额度与倍率折算），以及开通、同套餐续费、
//   换套餐拦截、套餐订单履约和管理员取消（可选按剩余天数退款）。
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
//   开通、续费、取消与扣费同序加锁：先钱包行，再订阅行。
//   续费：到期时间加套餐当前 duration_days，周期额度加套餐当前周期额度（任一方不限周期额度则续费后不限），已付累加；
//   日额度、白名单与倍率保持购买时的快照。持有其他有效套餐时拒绝购买，付款后才发现冲突的订单金额转入钱包。
//   到期时间不能到 2038-01-19（MySQL TIMESTAMP 的上限）：开通或续费会越过它时拒绝（ErrPlanExpiryTooLate），已付款的订单转入钱包。
//   按剩余天数退款与网关退款（store_refunds.go）只能用一种：背后订单已有网关退款的订阅不再按天退到钱包，反之亦然。

package commercial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"time"
)

// migrateSubscriptionPlanSnapshot adds the plan terms a subscription keeps from its purchase, and fills them for
// existing subscriptions from their plans as they are now.
func migrateSubscriptionPlanSnapshot(ctx context.Context, tx *sql.Tx, d dialect) error {
	columns := []struct{ name, ddl string }{
		{"plan_slug", d.varchar(64) + " NULL"},
		{"plan_name_zh", d.varchar(128) + " NULL"},
		{"plan_name_en", d.varchar(128) + " NULL"},
		{"price_micro", "BIGINT NULL"},
		{"paid_micro", "BIGINT NULL"},
		{"duration_days", "INTEGER NULL"},
		{"daily_quota_micro", "BIGINT NULL"},
		{"period_quota_micro", "BIGINT NULL"},
		{"allowed_models_json", "TEXT NULL"},
		{"sell_multiplier_ppm", "BIGINT NULL"},
	}
	for _, c := range columns {
		if err := addColumnIfNotExists(ctx, tx, d, "commercial_user_subscriptions", c.name, map[dialect]string{anyDialect: c.ddl}); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE commercial_user_subscriptions SET
		plan_slug = (SELECT p.slug FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id),
		plan_name_zh = (SELECT p.name_zh FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id),
		plan_name_en = (SELECT p.name_en FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id),
		price_micro = (SELECT p.price_micro FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id),
		paid_micro = (SELECT p.price_micro FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id),
		duration_days = (SELECT p.duration_days FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id),
		daily_quota_micro = (SELECT p.daily_quota_micro FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id),
		period_quota_micro = (SELECT p.monthly_quota_micro FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id),
		allowed_models_json = (SELECT p.allowed_models_json FROM commercial_plans p WHERE p.id = commercial_user_subscriptions.plan_id)
		WHERE price_micro IS NULL`)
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

// ErrPlanExpiryTooLate refuses a purchase that would make a subscription run until 2038-01-19 or later, which a MySQL
// TIMESTAMP column cannot hold.
var ErrPlanExpiryTooLate = errors.New("the plan would run until 2038-01-19 or later, past the latest expiry a subscription can have")

// planExpiry is when a subscription that runs until from ends after days more, as buying a plan extends it.
func planExpiry(from time.Time, days int) (time.Time, error) {
	t := from.Add(time.Duration(days) * 24 * time.Hour)
	if !t.Before(mysqlTimestampLimit) {
		return t, ErrPlanExpiryTooLate
	}
	return t, nil
}

// PlanSwitchBlockedError refuses buying a plan while the user holds another one that is still active: switching would
// void what they paid for. Buying the plan they hold renews it.
type PlanSwitchBlockedError struct {
	Current *UserSubscription
}

func (e *PlanSwitchBlockedError) Error() string {
	return fmt.Sprintf("plan %s is active until %s: buy it again to renew it, or buy another plan after it ends",
		e.Current.PlanSlug, e.Current.ExpiresAt.UTC().Format(time.RFC3339))
}

// lockWalletTx takes the row lock on userID's wallet, which charges take before the subscription's; SQLite
// serializes on its one connection instead.
func (s *Store) lockWalletTx(ctx context.Context, tx *sql.Tx, userID int) error {
	if s.dialect == "sqlite3" {
		return nil
	}
	var balance int64
	return tx.QueryRowContext(ctx, s.rebind(`SELECT balance_micro FROM commercial_wallets WHERE user_id = ? FOR UPDATE`), userID).Scan(&balance)
}

// subscribeTx gives userID plan, paid paid. An active subscription to the same plan is renewed: it lasts the plan's
// duration_days longer and gains its period quota, keeping the daily quota, whitelist and sell multiplier bought.
// Another active plan refuses with *PlanSwitchBlockedError. Otherwise a subscription starts with the plan's terms
// and the sell multiplier of rs (none when nil); its daily quota resets at midnight in the quota time zone.
func (s *Store) subscribeTx(ctx context.Context, tx *sql.Tx, userID int, plan *Plan, paid int64, rs *RuntimeSettings, now time.Time) (*UserSubscription, error) {
	if err := s.lockWalletTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	cur, err := s.loadActiveSubscription(ctx, tx, userID, now, true)
	if err != nil {
		return nil, err
	}
	duration := plan.days()
	from := now
	if cur != nil {
		if cur.PlanID != plan.ID {
			return nil, &PlanSwitchBlockedError{Current: cur}
		}
		from = cur.ExpiresAt
	}
	expires, err := planExpiry(from, duration)
	if err != nil {
		return nil, err
	}
	if cur != nil {
		return cur, s.renewSubscriptionTx(ctx, tx, cur, plan, expires, paid, now)
	}

	// Subscriptions that ran out stay marked active until another starts.
	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_user_subscriptions SET status = ?, updated_at = ?
		WHERE user_id = ? AND status = ? AND expires_at <= ?
	`), SubStatusExpired, now, userID, SubStatusActive, now); err != nil {
		return nil, err
	}
	sub := UserSubscription{
		UserID:            userID,
		PlanID:            plan.ID,
		PlanSlug:          plan.Slug,
		PlanNameZh:        plan.NameZh,
		PlanNameEn:        plan.NameEn,
		DailyQuotaMicro:   plan.DailyQuotaMicro,
		MonthlyQuotaMicro: plan.MonthlyQuotaMicro,
		AllowedModels:     plan.AllowedModels,
		Status:            SubStatusActive,
		StartedAt:         now,
		ExpiresAt:         expires,
		DailyResetAt:      nextQuotaReset(quotaLocation(rs), now),
		CreatedAt:         now,
		UpdatedAt:         now,
		PriceMicro:        plan.PriceMicro,
		PaidMicro:         paid,
		PeriodDays:        duration,
		PeriodQuotaMicro:  plan.MonthlyQuotaMicro,
		SellMultiplierPPM: multiplierPPM(rs),
	}
	if sub.AllowedModels == nil {
		sub.AllowedModels = []string{}
	}
	allowedJSON, err := json.Marshal(sub.AllowedModels)
	if err != nil {
		return nil, err
	}
	multiple := sql.NullInt64{Int64: sub.SellMultiplierPPM, Valid: sub.SellMultiplierPPM > 0}
	sub.ID, err = s.insertReturningID(ctx, tx, `
		INSERT INTO commercial_user_subscriptions
		(user_id, plan_id, status, started_at, expires_at, daily_used_micro, daily_reset_at, period_used_micro, created_at, updated_at,
		 plan_slug, plan_name_zh, plan_name_en, price_micro, paid_micro, duration_days,
		 daily_quota_micro, period_quota_micro, allowed_models_json, sell_multiplier_ppm)
		VALUES (?, ?, ?, ?, ?, 0, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sub.UserID, sub.PlanID, sub.Status, sub.StartedAt, sub.ExpiresAt, sub.DailyResetAt, now, now,
		sub.PlanSlug, sub.PlanNameZh, sub.PlanNameEn, sub.PriceMicro, sub.PaidMicro, sub.PeriodDays,
		sub.DailyQuotaMicro, sub.PeriodQuotaMicro, string(allowedJSON), multiple)
	if err != nil {
		return nil, err
	}
	// Return the timestamps actually stored. PostgreSQL keeps microseconds and MySQL
	// may round to seconds, so the in-memory expiry can disagree with the next read.
	saved, _, err := scanSubscription(tx.QueryRowContext(ctx, s.rebind(
		"SELECT "+subscriptionColumns+" FROM commercial_user_subscriptions s WHERE s.id = ?",
	), sub.ID))
	return saved, err
}

// renewSubscriptionTx extends sub until expires with the period quota of plan, paid paid. It writes the whole
// snapshot, so a row an older release left without one keeps the terms it was loaded with.
func (s *Store) renewSubscriptionTx(ctx context.Context, tx *sql.Tx, sub *UserSubscription, plan *Plan, expires time.Time, paid int64, now time.Time) error {
	sub.ExpiresAt = expires
	switch {
	case sub.PeriodQuotaMicro == 0: // no period cap, and stays none
	case plan.MonthlyQuotaMicro == 0:
		sub.PeriodQuotaMicro = 0 // the plan is sold without a period cap now
	default:
		sub.PeriodQuotaMicro += plan.MonthlyQuotaMicro
	}
	sub.MonthlyQuotaMicro = sub.PeriodQuotaMicro
	sub.PaidMicro += paid
	sub.UpdatedAt = now
	sub.Renewed = true
	allowedJSON, err := json.Marshal(sub.AllowedModels)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_user_subscriptions
		SET expires_at = ?, updated_at = ?, plan_slug = ?, plan_name_zh = ?, plan_name_en = ?, price_micro = ?, paid_micro = ?,
		    duration_days = ?, daily_quota_micro = ?, period_quota_micro = ?, allowed_models_json = ?
		WHERE id = ?`), sub.ExpiresAt, now, sub.PlanSlug, sub.PlanNameZh, sub.PlanNameEn, sub.PriceMicro, sub.PaidMicro,
		sub.PeriodDays, sub.DailyQuotaMicro, sub.PeriodQuotaMicro, string(allowedJSON), sub.ID)
	return err
}

// fulfillPlanOrderTx gives a paid plan order its plan: a new subscription or a renewal, which it returns. When the
// user holds another plan by now, or the plan would run too long, the payment goes to the wallet instead and it
// returns no subscription: the payment is final, and switching would void the other plan. Either way the payer's
// wallet row ends up locked.
func (s *Store) fulfillPlanOrderTx(ctx context.Context, tx *sql.Tx, order *Order, plan *Plan, rs *RuntimeSettings, now time.Time) (*UserSubscription, error) {
	sub, err := s.subscribeTx(ctx, tx, order.UserID, plan, order.AmountMicro, rs, now)
	if blocked, ok := errors.AsType[*PlanSwitchBlockedError](err); ok {
		return nil, s.creditBlockedPlanOrderTx(ctx, tx, order, fmt.Sprintf("Paid order %s for plan %s credited to the wallet: plan %s is active until %s",
			order.OrderNo, plan.Slug, blocked.Current.PlanSlug, blocked.Current.ExpiresAt.Format(time.DateOnly)), now)
	}
	if errors.Is(err, ErrPlanExpiryTooLate) {
		return nil, s.creditBlockedPlanOrderTx(ctx, tx, order, fmt.Sprintf("Paid order %s for plan %s credited to the wallet: %v",
			order.OrderNo, plan.Slug, err), now)
	}
	if err != nil {
		return nil, err
	}
	// Record topup total for revenue tracking without adding extra spendable wallet balance.
	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_wallets SET total_recharged_micro = total_recharged_micro + ?, updated_at = ?
		WHERE user_id = ?
	`), order.AmountMicro, now, order.UserID); err != nil {
		return nil, err
	}
	w, err := s.getWalletTx(ctx, tx, order.UserID)
	if err != nil {
		return nil, err
	}
	note := fmt.Sprintf("Paid order %s activated plan %s (sub #%d)", order.OrderNo, plan.Slug, sub.ID)
	if sub.Renewed {
		note = fmt.Sprintf("Paid order %s renewed plan %s (sub #%d) until %s", order.OrderNo, plan.Slug, sub.ID, sub.ExpiresAt.Format(time.DateOnly))
	}
	return sub, s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID:            order.UserID,
		EntryType:         LedgerTypePlanPurchase,
		DeltaMicro:        0,
		BalanceAfterMicro: w.BalanceMicro,
		RetailChargeMicro: order.AmountMicro,
		Currency:          order.Currency,
		RefID:             order.OrderNo,
		Note:              note,
		CreatedAt:         now,
	})
}

func (s *Store) creditBlockedPlanOrderTx(ctx context.Context, tx *sql.Tx, order *Order, note string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_wallets
		SET balance_micro = balance_micro + ?, total_recharged_micro = total_recharged_micro + ?, updated_at = ?
		WHERE user_id = ?
	`), order.AmountMicro, order.AmountMicro, now, order.UserID); err != nil {
		return err
	}
	w, err := s.getWalletTx(ctx, tx, order.UserID)
	if err != nil {
		return err
	}
	return s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID:            order.UserID,
		EntryType:         LedgerTypeTopup,
		DeltaMicro:        order.AmountMicro,
		BalanceAfterMicro: w.BalanceMicro,
		Currency:          order.Currency,
		RefID:             order.OrderNo,
		Note:              note,
		CreatedAt:         now,
	})
}

// proratedRefund is the part of what sub was paid that buys its whole days left at now: paid × days left / days bought.
func (sub *UserSubscription) proratedRefund(now time.Time) int64 {
	day := 24 * time.Hour
	bought, left := int64(sub.ExpiresAt.Sub(sub.StartedAt)/day), int64(sub.ExpiresAt.Sub(now)/day)
	if bought <= 0 || left <= 0 {
		return 0
	}
	return mulDiv(sub.PaidMicro, min(left, bought), bought)
}

// ErrPlanPaymentRefunded refuses a prorated refund of a plan that a gateway refund of one of its orders paid back.
var ErrPlanPaymentRefunded = errors.New("a payment for this plan was refunded through the payment gateway: cancel it without a prorated refund")

// planRefundRef is the ref_id of the plan_refund ledger entry of a prorated cancellation of subscription subID.
func planRefundRef(subID int64) string { return fmt.Sprintf("sub:%d", subID) }

// CancelSubscription ends userID's active subscription now. With refund, the wallet gets back the part of what was
// paid that buys its whole days left. It fails with ErrNotFound when the user has none, and with
// ErrPlanPaymentRefunded for a refund of a plan an order of which was refunded through the gateway.
func (s *Store) CancelSubscription(ctx context.Context, userID int, refund bool) (sub *UserSubscription, refundMicro int64, wallet *Wallet, err error) {
	if _, err := s.EnsureWallet(ctx, userID, 0, nil); err != nil {
		return nil, 0, nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	if err := s.lockWalletTx(ctx, tx, userID); err != nil {
		return nil, 0, nil, err
	}
	if sub, err = s.loadActiveSubscription(ctx, tx, userID, now, true); err != nil {
		return nil, 0, nil, err
	}
	if sub == nil {
		return nil, 0, nil, ErrNotFound
	}
	if refund {
		// Gateway refunds book refunded_micro before they reach the gateway, so pending ones count too.
		var gatewayRefunded int64
		if err := tx.QueryRowContext(ctx, s.rebind(`
			SELECT COALESCE(SUM(refunded_micro), 0) FROM commercial_orders WHERE user_id = ? AND subscription_id = ?
		`), userID, sub.ID).Scan(&gatewayRefunded); err != nil {
			return nil, 0, nil, err
		}
		if gatewayRefunded > 0 {
			return nil, 0, nil, ErrPlanPaymentRefunded
		}
		refundMicro = sub.proratedRefund(now)
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE commercial_user_subscriptions SET status = ?, updated_at = ? WHERE id = ?`),
		SubStatusCancelled, now, sub.ID); err != nil {
		return nil, 0, nil, err
	}
	sub.Status, sub.UpdatedAt = SubStatusCancelled, now
	if refundMicro > 0 {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE commercial_wallets SET balance_micro = balance_micro + ?, updated_at = ? WHERE user_id = ?`),
			refundMicro, now, userID); err != nil {
			return nil, 0, nil, err
		}
	}
	if wallet, err = s.getWalletTx(ctx, tx, userID); err != nil {
		return nil, 0, nil, err
	}
	if refundMicro > 0 {
		if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
			UserID:            userID,
			EntryType:         LedgerTypePlanRefund,
			DeltaMicro:        refundMicro,
			BalanceAfterMicro: wallet.BalanceMicro,
			Currency:          "USD",
			RefID:             planRefundRef(sub.ID),
			Note: fmt.Sprintf("Cancelled plan %s (sub #%d): refunded %s for %d of %d days", sub.PlanSlug, sub.ID,
				microUSD(refundMicro), int64(sub.ExpiresAt.Sub(now)/(24*time.Hour)), int64(sub.ExpiresAt.Sub(sub.StartedAt)/(24*time.Hour))),
			CreatedAt: now,
		}); err != nil {
			return nil, 0, nil, err
		}
	}
	return sub, refundMicro, wallet, tx.Commit()
}
