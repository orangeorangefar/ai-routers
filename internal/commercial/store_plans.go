// 职责: 实现套餐增删改查与默认套餐种子数据，以及钱包购买套餐、开通订阅与订阅剩余额度计算。
// 关联文件:
//   internal/commercial/store.go
//   internal/commercial/store_orders.go
//   internal/commercial/store_settlement.go
//   internal/commercial/handlers_plans.go

package commercial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

var (
	ErrPlanUnavailable = errors.New("subscription plan not available")
	ErrPlanInUse       = errors.New("subscription plan has active subscribers or pending orders; disable it instead of deleting")
	ErrPlanSlugExists  = errors.New("another plan already uses this slug")
)

// planSlugFree fails with ErrPlanSlugExists when a plan other than exceptID uses slug.
func (s *Store) planSlugFree(ctx context.Context, slug string, exceptID int64) error {
	var n int
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_plans WHERE slug = ? AND id <> ?`), slug, exceptID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrPlanSlugExists
	}
	return nil
}

// SeedDefaultPlans adds example plans to a database without any, disabled: their quotas are worth more than their
// prices at the default sell multiplier, so an operator has to price them before selling. Existing plans stay as they are.
func (s *Store) SeedDefaultPlans(ctx context.Context) error {
	var count int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM commercial_plans`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	defaults := []Plan{
		{
			Slug:              "starter-30d",
			NameZh:            "开发者入门套餐（30 天）",
			NameEn:            "Developer Starter (30 days)",
			DescZh:            "适合个人开发者日常编程与轻量 Agent 调试。有效期 30 天，每日额度在配额时区零点刷新，超出额度的用量从钱包余额扣费。",
			DescEn:            "For solo developers and daily coding. Valid for 30 days; the daily quota refreshes at midnight in the quota time zone, and usage beyond it is charged to the wallet.",
			PriceMicro:        9_900_000, // $9.90
			DurationDays:      30,
			DailyQuotaMicro:   600_000,    // $0.60 a day
			MonthlyQuotaMicro: 15_000_000, // $15.00 over the 30 days
			AllowedModels:     []string{},
			SortOrder:         1,
			Enabled:           false,
		},
		{
			Slug:              "pro-coding-30d",
			NameZh:            "专业编程主力套餐（30 天）",
			NameEn:            "Pro Coding (30 days)",
			DescZh:            "面向 Claude Code、Codex、Cursor 高频开发者。有效期 30 天，含每日额度与 30 天总额度，超出额度的用量从钱包余额扣费。",
			DescEn:            "For heavy Claude Code, Codex and Cursor users. Valid for 30 days with a daily quota and a 30-day total quota; usage beyond them is charged to the wallet.",
			PriceMicro:        29_900_000, // $29.90
			DurationDays:      30,
			DailyQuotaMicro:   2_500_000,  // $2.50 a day
			MonthlyQuotaMicro: 50_000_000, // $50.00 over the 30 days
			AllowedModels:     []string{},
			SortOrder:         2,
			Enabled:           false,
		},
		{
			Slug:              "team-scale-30d",
			NameZh:            "团队旗舰套餐（30 天）",
			NameEn:            "Team Scale (30 days)",
			DescZh:            "面向小团队与自动化 Agent。有效期 30 天，30 天总额度覆盖全部已启用模型，超出额度的用量从钱包余额扣费。",
			DescEn:            "For teams and autonomous agents. Valid for 30 days; the 30-day total quota covers every enabled model, and usage beyond it is charged to the wallet.",
			PriceMicro:        99_000_000, // $99.00
			DurationDays:      30,
			DailyQuotaMicro:   10_000_000,  // $10.00 a day
			MonthlyQuotaMicro: 180_000_000, // $180.00 over the 30 days
			AllowedModels:     []string{},
			SortOrder:         3,
			Enabled:           false,
		},
	}

	for _, p := range defaults {
		if _, err := s.CreatePlan(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreatePlan(ctx context.Context, p Plan) (*Plan, error) {
	if err := s.planSlugFree(ctx, p.Slug, 0); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	allowedJSON, _ := json.Marshal(p.AllowedModels)
	if len(p.AllowedModels) == 0 {
		allowedJSON = []byte("[]")
	}

	if s.dialect == "postgres" {
		err := s.db.QueryRowContext(ctx, s.rebind(`
			INSERT INTO commercial_plans
			(slug, name_zh, name_en, desc_zh, desc_en, price_micro, duration_days, daily_quota_micro, monthly_quota_micro, allowed_models_json, sort_order, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id
		`), p.Slug, p.NameZh, p.NameEn, p.DescZh, p.DescEn, p.PriceMicro, p.DurationDays, p.DailyQuotaMicro, p.MonthlyQuotaMicro, string(allowedJSON), p.SortOrder, p.Enabled, now, now).Scan(&p.ID)
		if err != nil {
			return nil, err
		}
	} else {
		res, err := s.db.ExecContext(ctx, s.rebind(`
			INSERT INTO commercial_plans
			(slug, name_zh, name_en, desc_zh, desc_en, price_micro, duration_days, daily_quota_micro, monthly_quota_micro, allowed_models_json, sort_order, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`), p.Slug, p.NameZh, p.NameEn, p.DescZh, p.DescEn, p.PriceMicro, p.DurationDays, p.DailyQuotaMicro, p.MonthlyQuotaMicro, string(allowedJSON), p.SortOrder, p.Enabled, now, now)
		if err != nil {
			return nil, err
		}
		p.ID, _ = res.LastInsertId()
	}
	p.CreatedAt = now
	p.UpdatedAt = now
	p.syncPeriod()
	return &p, nil
}

func (s *Store) UpdatePlan(ctx context.Context, p Plan) (*Plan, error) {
	if err := s.planSlugFree(ctx, p.Slug, p.ID); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	allowedJSON, _ := json.Marshal(p.AllowedModels)
	if len(p.AllowedModels) == 0 {
		allowedJSON = []byte("[]")
	}
	res, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_plans
		SET slug = ?, name_zh = ?, name_en = ?, desc_zh = ?, desc_en = ?,
		    price_micro = ?, duration_days = ?, daily_quota_micro = ?, monthly_quota_micro = ?,
		    allowed_models_json = ?, sort_order = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`), p.Slug, p.NameZh, p.NameEn, p.DescZh, p.DescEn, p.PriceMicro, p.DurationDays, p.DailyQuotaMicro, p.MonthlyQuotaMicro, string(allowedJSON), p.SortOrder, p.Enabled, now, p.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetPlan(ctx, p.ID)
}

func (s *Store) DeletePlan(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	var activeSubs int64
	if err := tx.QueryRowContext(ctx, s.rebind(`
		SELECT COUNT(*) FROM commercial_user_subscriptions
		WHERE plan_id = ? AND status = ? AND expires_at > ?
	`), id, SubStatusActive, now).Scan(&activeSubs); err != nil {
		return err
	}
	if activeSubs > 0 {
		return ErrPlanInUse
	}

	var pendingOrders int64
	if err := tx.QueryRowContext(ctx, s.rebind(`
		SELECT COUNT(*) FROM commercial_orders
		WHERE plan_id = ? AND status = ?
	`), id, OrderStatusPending).Scan(&pendingOrders); err != nil {
		return err
	}
	if pendingOrders > 0 {
		return ErrPlanInUse
	}

	res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM commercial_plans WHERE id = ?`), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (s *Store) GetPlan(ctx context.Context, id int64) (*Plan, error) {
	return s.getPlanQuery(ctx, s.db, id)
}

const planColumns = `id, slug, name_zh, name_en, desc_zh, desc_en, price_micro, duration_days,
	daily_quota_micro, monthly_quota_micro, allowed_models_json, sort_order, enabled, created_at, updated_at`

func scanPlan(sc interface{ Scan(dest ...any) error }) (*Plan, error) {
	var p Plan
	var allowedRaw string
	if err := sc.Scan(
		&p.ID, &p.Slug, &p.NameZh, &p.NameEn, &p.DescZh, &p.DescEn,
		&p.PriceMicro, &p.DurationDays, &p.DailyQuotaMicro, &p.MonthlyQuotaMicro,
		&allowedRaw, &p.SortOrder, &p.Enabled, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(allowedRaw), &p.AllowedModels)
	if p.AllowedModels == nil {
		p.AllowedModels = []string{}
	}
	p.syncPeriod()
	return &p, nil
}

// syncPeriod fills the day-based names of the period fields for responses.
func (p *Plan) syncPeriod() {
	p.PeriodDays = p.DurationDays
	p.PeriodQuotaMicro = p.MonthlyQuotaMicro
}

func (s *Store) getPlanQuery(ctx context.Context, qr queryRower, id int64) (*Plan, error) {
	p, err := scanPlan(qr.QueryRowContext(ctx, s.rebind(`SELECT `+planColumns+` FROM commercial_plans WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

func (s *Store) ListPlans(ctx context.Context, onlyEnabled bool) ([]Plan, error) {
	q := `SELECT ` + planColumns + ` FROM commercial_plans`
	if onlyEnabled {
		q += ` WHERE enabled = TRUE`
	}
	q += ` ORDER BY sort_order ASC, id ASC`

	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var plans []Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		plans = append(plans, *p)
	}
	return plans, rows.Err()
}

func (s *Store) GetActiveSubscription(ctx context.Context, userID int) (*UserSubscription, error) {
	now := time.Now().UTC()
	var (
		sub        UserSubscription
		allowedRaw string
	)
	err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT s.id, s.user_id, s.plan_id, p.slug, p.name_zh, p.name_en,
		       p.daily_quota_micro, p.monthly_quota_micro, p.allowed_models_json,
		       s.status, s.started_at, s.expires_at, s.daily_used_micro, s.daily_reset_at, s.period_used_micro,
		       s.created_at, s.updated_at
		FROM commercial_user_subscriptions s
		JOIN commercial_plans p ON p.id = s.plan_id
		WHERE s.user_id = ? AND s.status = ? AND s.expires_at > ?
		ORDER BY s.expires_at DESC LIMIT 1
	`), userID, SubStatusActive, now).Scan(
		&sub.ID, &sub.UserID, &sub.PlanID, &sub.PlanSlug, &sub.PlanNameZh, &sub.PlanNameEn,
		&sub.DailyQuotaMicro, &sub.MonthlyQuotaMicro, &allowedRaw,
		&sub.Status, &sub.StartedAt, &sub.ExpiresAt, &sub.DailyUsedMicro, &sub.DailyResetAt, &sub.PeriodUsedMicro,
		&sub.CreatedAt, &sub.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(allowedRaw), &sub.AllowedModels)
	if sub.AllowedModels == nil {
		sub.AllowedModels = []string{}
	}
	// Reset daily usage virtually if past reset boundary.
	if !sub.DailyResetAt.After(now) {
		sub.DailyUsedMicro = 0
	}
	return &sub, nil
}

// SubscriptionRemainingMicro returns remaining usable subscription quota at the current moment.
func SubscriptionRemainingMicro(sub *UserSubscription) int64 {
	if sub == nil || sub.Status != SubStatusActive || !sub.ExpiresAt.After(time.Now().UTC()) {
		return 0
	}
	var rem int64 = math.MaxInt64
	hasCap := false
	if sub.MonthlyQuotaMicro > 0 {
		hasCap = true
		m := sub.MonthlyQuotaMicro - sub.PeriodUsedMicro
		if m < 0 {
			m = 0
		}
		if m < rem {
			rem = m
		}
	}
	if sub.DailyQuotaMicro > 0 {
		hasCap = true
		dailyUsed := sub.DailyUsedMicro
		if !sub.DailyResetAt.After(time.Now().UTC()) {
			dailyUsed = 0
		}
		d := sub.DailyQuotaMicro - dailyUsed
		if d < 0 {
			d = 0
		}
		if d < rem {
			rem = d
		}
	}
	if !hasCap {
		return 0
	}
	return rem
}

// SubscribeFromWallet atomically debits wallet balance and activates a subscription plan.
func (s *Store) SubscribeFromWallet(ctx context.Context, userID int, planID int64) (*UserSubscription, *Wallet, error) {
	if _, err := s.EnsureWallet(ctx, userID, 0, nil); err != nil {
		return nil, nil, err
	}

	plan, err := s.GetPlan(ctx, planID)
	if err != nil {
		return nil, nil, err
	}
	if !plan.Enabled {
		return nil, nil, ErrPlanUnavailable
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_wallets
		SET balance_micro = balance_micro - ?,
		    total_consumed_micro = total_consumed_micro + ?,
		    updated_at = ?
		WHERE user_id = ? AND balance_micro >= ?
	`), plan.PriceMicro, plan.PriceMicro, now, userID, plan.PriceMicro)
	if err != nil {
		return nil, nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, nil, ErrInsufficientBalance
	}

	wallet, err := s.getWalletTx(ctx, tx, userID)
	if err != nil {
		return nil, nil, err
	}

	sub, err := s.activateSubscriptionTx(ctx, tx, userID, plan, now)
	if err != nil {
		return nil, nil, err
	}

	if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID:            userID,
		EntryType:         LedgerTypePlanPurchase,
		DeltaMicro:        -plan.PriceMicro,
		BalanceAfterMicro: wallet.BalanceMicro,
		RetailChargeMicro: plan.PriceMicro,
		Currency:          "USD",
		RefID:             fmt.Sprintf("sub:%d", sub.ID),
		Note:              fmt.Sprintf("Subscribed to plan %s (%dd)", plan.Slug, plan.DurationDays),
		CreatedAt:         now,
	}); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return sub, wallet, nil
}

func (s *Store) activateSubscriptionTx(ctx context.Context, tx *sql.Tx, userID int, plan *Plan, now time.Time) (*UserSubscription, error) {
	// Mark existing active subscriptions superseded.
	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_user_subscriptions SET status = ?, updated_at = ?
		WHERE user_id = ? AND status = ?
	`), SubStatusExpired, now, userID, SubStatusActive); err != nil {
		return nil, err
	}

	duration := plan.DurationDays
	if duration <= 0 {
		duration = 30
	}
	expiresAt := now.Add(time.Duration(duration) * 24 * time.Hour)
	dailyResetAt := now.Truncate(24 * time.Hour).Add(24 * time.Hour)

	sub := UserSubscription{
		UserID:            userID,
		PlanID:            plan.ID,
		PlanSlug:          plan.Slug,
		PlanNameZh:        plan.NameZh,
		PlanNameEn:        plan.NameEn,
		DailyQuotaMicro:   plan.DailyQuotaMicro,
		MonthlyQuotaMicro: plan.MonthlyQuotaMicro,
		Status:            SubStatusActive,
		StartedAt:         now,
		ExpiresAt:         expiresAt,
		DailyUsedMicro:    0,
		DailyResetAt:      dailyResetAt,
		PeriodUsedMicro:   0,
		CreatedAt:         now,
		UpdatedAt:         now,
	}

	if s.dialect == "postgres" {
		err := tx.QueryRowContext(ctx, s.rebind(`
			INSERT INTO commercial_user_subscriptions
			(user_id, plan_id, status, started_at, expires_at, daily_used_micro, daily_reset_at, period_used_micro, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, 0, ?, ?) RETURNING id
		`), sub.UserID, sub.PlanID, sub.Status, sub.StartedAt, sub.ExpiresAt, sub.DailyResetAt, now, now).Scan(&sub.ID)
		if err != nil {
			return nil, err
		}
	} else {
		res, err := tx.ExecContext(ctx, s.rebind(`
			INSERT INTO commercial_user_subscriptions
			(user_id, plan_id, status, started_at, expires_at, daily_used_micro, daily_reset_at, period_used_micro, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, 0, ?, ?)
		`), sub.UserID, sub.PlanID, sub.Status, sub.StartedAt, sub.ExpiresAt, sub.DailyResetAt, now, now)
		if err != nil {
			return nil, err
		}
		sub.ID, _ = res.LastInsertId()
	}
	return &sub, nil
}
