// 职责: 按 usage_log 幂等结算单次请求：先扣套餐日/周期额度，余数扣钱包，并记录上游成本、零售额与毛利。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/store_plans.go
//   internal/commercial/store_wallet.go
//   internal/commercial/models.go
// 注意事项:
//   幂等依赖 commercial_usage_settlements.usage_log_id 的 UNIQUE 约束与事务内的存在性检查。
//   upstream_cost_unknown=true 的行按兜底费率收费，upstream_cost_micro 记 0 但含义是“未知”，统计成本和毛利时要区分。
//   钱包扣款没有下限：用量已经发生，余额可以变负，由准入拦住后续请求。
//   PostgreSQL 用 FOR UPDATE OF s、MySQL 用 FOR UPDATE 锁订阅行；SQLite 依赖商业连接池单连接串行化。
//   套餐白名单按 RequestModel（用户请求的模型，经 API Key 映射后）判断，不用渠道映射后的 ModelID，与准入同口径。

package commercial

import (
	"context"
	"database/sql"
	"encoding/json"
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

	now := time.Now().UTC()
	var subDeducted, walletDeducted int64
	remainingToCharge := st.RetailChargeMicro

	// 1. Deduct from active subscription quota first, when its whitelist covers the requested model.
	if remainingToCharge > 0 {
		var (
			subID            int64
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
		err := tx.QueryRowContext(ctx, s.rebind(subQuery), st.UserID, SubStatusActive, now).Scan(
			&subID, &dailyQuota, &monthlyQuota, &dailyUsed, &dailyResetAt, &periodUsed, &allowedModelsRaw,
		)
		if err == nil {
			var allowedModels []string
			_ = json.Unmarshal([]byte(allowedModelsRaw), &allowedModels)
			if PlanAllowsModel(allowedModels, st.RequestModel) {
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
							return nil, err
						}
					} else {
						if _, err := tx.ExecContext(ctx, s.rebind(`
							UPDATE commercial_user_subscriptions
							SET daily_used_micro = daily_used_micro + ?, period_used_micro = period_used_micro + ?, updated_at = ?
							WHERE id = ?
						`), subDeducted, subDeducted, now, subID); err != nil {
							return nil, err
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
		`), walletDeducted, walletDeducted, now, st.UserID); err != nil {
			return nil, err
		}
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

	if walletDeducted > 0 || subDeducted > 0 {
		w, err := s.getWalletTx(ctx, tx, st.UserID)
		if err != nil {
			return nil, err
		}
		st.BalanceAfterMicro = w.BalanceMicro
		note := fmt.Sprintf("API usage %s (prompt=%d, completion=%d)", st.ModelID, st.PromptTokens, st.CompletionTokens)
		if subDeducted > 0 && walletDeducted == 0 {
			note += " [plan quota]"
		} else if subDeducted > 0 && walletDeducted > 0 {
			note += " [plan + wallet]"
		}
		if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
			UserID:            st.UserID,
			EntryType:         LedgerTypeUsage,
			DeltaMicro:        -walletDeducted,
			BalanceAfterMicro: w.BalanceMicro,
			UpstreamCostMicro: st.UpstreamCostMicro,
			RetailChargeMicro: st.RetailChargeMicro,
			Currency:          "USD",
			RefID:             fmt.Sprintf("usage:%d", st.UsageLogID),
			ModelID:           st.ModelID,
			RequestID:         st.RequestID,
			UsageLogID:        st.UsageLogID,
			Note:              note,
			CreatedAt:         now,
		}); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &st, nil
}
