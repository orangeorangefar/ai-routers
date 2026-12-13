// 职责: 按 usage_log 幂等结算单次请求：先扣套餐日/周期额度，余数扣钱包，并记录上游成本、零售额与毛利。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/store_plans.go
//   internal/commercial/store_wallet.go
//   internal/commercial/store_charges.go
//   internal/commercial/models.go
// 注意事项:
//   幂等依赖 commercial_usage_settlements.usage_log_id 的 UNIQUE 约束与事务内的存在性检查。
//   upstream_cost_unknown=true 的行按兜底费率收费，upstream_cost_micro 记 0 但含义是“未知”，统计成本和毛利时要区分。
//   钱包扣款没有下限：用量已经发生，余额可以变负，由准入拦住后续请求。
//   扣费（deductTx）先锁钱包行再锁订阅行，与 SubscribeFromWallet 同序：PostgreSQL 用 FOR UPDATE OF s、MySQL 用 FOR UPDATE；
//   SQLite 依赖商业连接池单连接串行化。
//   套餐白名单按 RequestModel（用户请求的模型，经 API Key 映射后）判断，不用渠道映射后的 ModelID，与准入同口径。
//   请求已按次扣费（commercial_request_charges 有 per_call 行）时，它的 usage_log 零售额记 0，只记上游成本。
//   请求有估算行时，第一条结算的 usage_log 取代估算：pending 作废；已扣的先退回原处再按实际扣费，账变只记一条差额。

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

// migrateSettlementCostUnknown adds the flag for settlements charged at the fallback rate, whose upstream cost
// is unknown rather than 0.
func migrateSettlementCostUnknown(ctx context.Context, tx *sql.Tx, d dialect) error {
	return addColumnIfNotExists(ctx, tx, d, "commercial_usage_settlements", "upstream_cost_unknown",
		map[dialect]string{anyDialect: "BOOLEAN NOT NULL DEFAULT FALSE"})
}

// migrateSettlementRequestIndex indexes settlements by request: estimated charges check whether theirs settled.
func migrateSettlementRequestIndex(ctx context.Context, tx *sql.Tx, d dialect) error {
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_settlements_request", "commercial_usage_settlements", "request_id", false)
}

// SettleUsage idempotently records per-request upstream cost & retail charge, deducting from active
// subscription quota first and spilling over any remainder to the user's wallet.
func (s *Store) SettleUsage(ctx context.Context, st UsageSettlement) (*UsageSettlement, error) {
	if st.UserID <= 0 {
		return nil, nil
	}
	if _, err := s.EnsureWallet(ctx, st.UserID, 0, nil); err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Idempotency check on usage_log_id.
	if st.UsageLogID > 0 {
		var exists int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_usage_settlements WHERE usage_log_id = ?`), st.UsageLogID).Scan(&exists); err != nil {
			return nil, err
		}
		if exists > 0 {
			return &st, nil
		}
	}

	// A request charged without its usage: per call, its usage logs only record the upstream cost; by estimate, the
	// first usage log to settle replaces the estimate.
	charge, err := s.lockRequestChargeTx(ctx, tx, st.RequestID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var estimate *RequestCharge
	switch {
	case charge == nil:
	case charge.Kind == chargeKindPerCall:
		st.RetailChargeMicro = 0
	case charge.Kind == chargeKindEstimate && charge.Status != chargeStatusVoid && charge.UsageLogID == 0:
		if err := s.supersedeEstimateTx(ctx, tx, charge, st.UsageLogID, st.SpendDay, now); err != nil {
			return nil, err
		}
		if charge.Status == chargeStatusCharged {
			estimate = charge
		}
	}

	subDeducted, walletDeducted, _, err := s.deductTx(ctx, tx, st.UserID, st.RequestModel, st.RetailChargeMicro, st.SpendDay, now)
	if err != nil {
		return nil, err
	}

	st.SubDeductedMicro = subDeducted
	st.WalletDeductedMicro = walletDeducted
	st.ProfitMicro = st.RetailChargeMicro - st.UpstreamCostMicro
	st.CreatedAt = now

	if _, err := tx.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_usage_settlements
		(usage_log_id, request_id, user_id, project_id, model_id, channel_id,
		 prompt_tokens, completion_tokens, cached_tokens,
		 upstream_cost_micro, retail_charge_micro, sub_deducted_micro, wallet_deducted_micro, profit_micro, upstream_cost_unknown, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), st.UsageLogID, st.RequestID, st.UserID, st.ProjectID, st.ModelID, st.ChannelID,
		st.PromptTokens, st.CompletionTokens, st.CachedTokens,
		st.UpstreamCostMicro, st.RetailChargeMicro, st.SubDeductedMicro, st.WalletDeductedMicro, st.ProfitMicro, st.UpstreamCostUnknown, now); err != nil {
		return nil, err
	}

	// One entry nets a replaced estimate against the actual charge, so the ledger adds up to what was paid.
	if walletDeducted > 0 || subDeducted > 0 || estimate != nil {
		w, err := s.getWalletTx(ctx, tx, st.UserID)
		if err != nil {
			return nil, err
		}
		st.BalanceAfterMicro = w.BalanceMicro
		entry := LedgerEntry{
			UserID:            st.UserID,
			EntryType:         LedgerTypeUsage,
			DeltaMicro:        -walletDeducted,
			BalanceAfterMicro: w.BalanceMicro,
			UpstreamCostMicro: st.UpstreamCostMicro,
			RetailChargeMicro: st.RetailChargeMicro,
			RefID:             fmt.Sprintf("usage:%d", st.UsageLogID),
			ModelID:           truncateModel(st.ModelID),
			RequestID:         st.RequestID,
			UsageLogID:        st.UsageLogID,
			Note: fmt.Sprintf("API usage %s (prompt=%d, completion=%d)", st.ModelID, st.PromptTokens, st.CompletionTokens) +
				paidFromNote(subDeducted, walletDeducted),
			CreatedAt: now,
		}
		if estimate != nil {
			entry.DeltaMicro += estimate.WalletDeductedMicro
			entry.RetailChargeMicro -= estimate.RetailChargeMicro
			entry.Note = fmt.Sprintf("Adjusted estimate: %s, actual %s replaces estimated %s", entry.Note,
				microUSD(st.RetailChargeMicro), microUSD(estimate.RetailChargeMicro))
		}
		if err := s.insertLedgerTx(ctx, tx, entry); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &st, nil
}

// paidFromNote tells in a ledger note when the plan paid some of a charge.
func paidFromNote(subDeducted, walletDeducted int64) string {
	switch {
	case subDeducted > 0 && walletDeducted == 0:
		return " [plan quota]"
	case subDeducted > 0:
		return " [plan + wallet]"
	}
	return ""
}

// deductTx charges retail micro-USD to userID inside tx: the active plan first, when its whitelist covers
// requestModel, the rest to the wallet, and counts it toward the user's spend on day. It returns what each paid and
// the plan's subscription; the caller records the charge.
func (s *Store) deductTx(ctx context.Context, tx *sql.Tx, userID int, requestModel string, retail int64, day string, now time.Time) (subDeducted, walletDeducted, subID int64, err error) {
	if retail <= 0 {
		return 0, 0, 0, nil
	}
	// Lock the wallet before the subscription, in the order SubscribeFromWallet takes them.
	if s.dialect != "sqlite3" {
		var balance int64
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT balance_micro FROM commercial_wallets WHERE user_id = ? FOR UPDATE`), userID).Scan(&balance); err != nil {
			return 0, 0, 0, err
		}
	}
	remainingToCharge := retail

	// 1. Deduct from active subscription quota first, when its whitelist covers the requested model.
	if remainingToCharge > 0 {
		var (
			dailyQuota       int64
			monthlyQuota     int64
			dailyUsed        int64
			dailyResetAt     time.Time
			periodUsed       int64
			allowedModelsRaw string
		)
		subQuery := `
			SELECT s.id, p.daily_quota_micro, p.monthly_quota_micro, s.daily_used_micro, s.daily_reset_at, s.period_used_micro, p.allowed_models_json
			FROM commercial_user_subscriptions s
			JOIN commercial_plans p ON p.id = s.plan_id
			WHERE s.user_id = ? AND s.status = ? AND s.expires_at > ?
			ORDER BY s.expires_at DESC LIMIT 1`
		if s.dialect == "postgres" {
			subQuery += ` FOR UPDATE OF s`
		} else if s.dialect == "mysql" {
			subQuery += ` FOR UPDATE`
		}
		err := tx.QueryRowContext(ctx, s.rebind(subQuery), userID, SubStatusActive, now).Scan(
			&subID, &dailyQuota, &monthlyQuota, &dailyUsed, &dailyResetAt, &periodUsed, &allowedModelsRaw,
		)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, 0, err
		}
		if err == nil {
			var allowedModels []string
			_ = json.Unmarshal([]byte(allowedModelsRaw), &allowedModels)
			if PlanAllowsModel(allowedModels, requestModel) {
				wasReset := false
				if !dailyResetAt.After(now) {
					dailyUsed = 0
					dailyResetAt = now.Truncate(24 * time.Hour).Add(24 * time.Hour)
					wasReset = true
				}
				var avail int64 = math.MaxInt64
				hasCap := false
				if monthlyQuota > 0 {
					hasCap = true
					m := monthlyQuota - periodUsed
					if m < 0 {
						m = 0
					}
					if m < avail {
						avail = m
					}
				}
				if dailyQuota > 0 {
					hasCap = true
					d := dailyQuota - dailyUsed
					if d < 0 {
						d = 0
					}
					if d < avail {
						avail = d
					}
				}
				if hasCap && avail > 0 {
					if avail >= remainingToCharge {
						subDeducted = remainingToCharge
					} else {
						subDeducted = avail
					}
					remainingToCharge -= subDeducted
					if wasReset {
						if _, err := tx.ExecContext(ctx, s.rebind(`
							UPDATE commercial_user_subscriptions
							SET daily_used_micro = ?, daily_reset_at = ?, period_used_micro = period_used_micro + ?, updated_at = ?
							WHERE id = ?
						`), subDeducted, dailyResetAt, subDeducted, now, subID); err != nil {
							return 0, 0, 0, err
						}
					} else {
						if _, err := tx.ExecContext(ctx, s.rebind(`
							UPDATE commercial_user_subscriptions
							SET daily_used_micro = daily_used_micro + ?, period_used_micro = period_used_micro + ?, updated_at = ?
							WHERE id = ?
						`), subDeducted, subDeducted, now, subID); err != nil {
							return 0, 0, 0, err
						}
					}
				}
			}
		}
	}

	// 2. Deduct the rest from the wallet with no floor: the usage already happened, so the balance may go negative.
	// Admission then refuses new requests until the wallet is topped up.
	if remainingToCharge > 0 {
		walletDeducted = remainingToCharge
		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE commercial_wallets
			SET balance_micro = balance_micro - ?,
			    total_consumed_micro = total_consumed_micro + ?,
			    updated_at = ?
			WHERE user_id = ?
		`), walletDeducted, walletDeducted, now, userID); err != nil {
			return 0, 0, 0, err
		}
	}
	if subDeducted == 0 {
		subID = 0
	}
	if err := s.addDailySpendTx(ctx, tx, userID, day, subDeducted+walletDeducted, now); err != nil {
		return 0, 0, 0, err
	}
	return subDeducted, walletDeducted, subID, nil
}
