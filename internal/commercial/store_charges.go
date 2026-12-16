// 职责: 按次价格表的增删改查，以及没有 usage_log 可结算的请求级扣费（按次扣费、缺用量时的估算扣费）：
//   按幂等键只扣一次，先扣套餐再扣钱包并写流水。
// 关联文件:
//   internal/commercial/store_settlement.go
//   internal/commercial/billing_percall.go
//   internal/commercial/billing_estimate.go
//   internal/commercial/handlers_billing.go
// 注意事项:
//   commercial_request_charges.charge_key 唯一，一个请求最多一行：有 AxonHub 请求 ID 时用 req:<id>，没有时用中间件的关联 ID corr:<uuid>。
//   扣费沿用 deductTx（先套餐后钱包，钱包无下限）；账变 entry_type 仍是 usage，ref_id 为 <kind>:<charge_key>。
//   加锁顺序是 request_charges 行 → 钱包 → 订阅，与结算一致：先插入或锁住扣费行，再调用 deductTx，避免 MySQL 间隙锁死锁。
//   退回被取代的估算时也先锁钱包，即使它只扣了套餐，否则会和结算、开通套餐在 PostgreSQL/MySQL 上互相死锁。
//   估算行 pending → charged | void；被真实 usage 结算取代后 usage_log_id 记那条 usage_log，pending 的估算额计入准入时的在途占用（dailyUsage）。
//   按次价格 price_micro 就是零售价（不再乘零售倍率），model 按网关路由用的模型名（经 API Key 映射后）精确匹配。
//   这张表里的收入不在 commercial_usage_settlements 里，统计收入和毛利时两张表要一起算（usage_log_id > 0 的估算行已被结算取代，不计）。

package commercial

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	chargeKindPerCall  = "per_call"
	chargeKindEstimate = "estimate"

	chargeStatusPending = "pending"
	chargeStatusCharged = "charged"
	chargeStatusVoid    = "void"

	maxCallPriceMicro    = 1_000_000_000 // $1,000 per call
	maxCallPriceModelLen = 128           // the ledger's model_id is VARCHAR(128) on MySQL
	maxCallPriceDescLen  = 512
)

// ErrCallPriceExists means another per-call price already names the model.
var ErrCallPriceExists = errors.New("a per-call price for this model already exists")

// CallPrice is the retail price of one call to a model on an endpoint billed per call.
type CallPrice struct {
	ID          int64     `json:"id"`
	Model       string    `json:"model"`
	PriceMicro  int64     `json:"price_micro"`
	Description string    `json:"description"`
	Enabled     bool      `json:"enabled"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// RequestCharge is a charge for a request that has no usage log to settle it by. Key makes it idempotent.
type RequestCharge struct {
	ID                int64
	Key               string
	Kind              string
	Status            string
	RequestID         int
	UserID            int
	ProjectID         int
	ModelID           string // requested model after the API key's mapping; plan whitelists check it
	Units             int64
	PromptTokens      int64
	CompletionTokens  int64
	RetailChargeMicro int64
	Note              string // ledger note

	SubDeductedMicro    int64
	WalletDeductedMicro int64
	SubscriptionID      int64 // the subscription SubDeductedMicro came from
	UsageLogID          int   // the usage log whose settlement replaced this estimate
	BalanceAfterMicro   int64
	SpendDay            string         // quota-time-zone day the charge counts toward daily spend caps on; "": not counted
	QuotaZone           *time.Location // quota time zone, whose midnight resets plan daily quotas; nil: the default
}

func migrateModelCallPrices(ctx context.Context, tx *sql.Tx, d dialect) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_model_call_prices (
		id %s,
		model %s NOT NULL,
		price_micro BIGINT NOT NULL,
		enabled BOOLEAN NOT NULL DEFAULT TRUE,
		updated_at TIMESTAMP NOT NULL
	)`, d.autoIncPK(), d.varchar(maxCallPriceModelLen))); err != nil {
		return err
	}
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_model_call_prices_model", "commercial_model_call_prices", "model", true)
}

func migrateCallPriceDescription(ctx context.Context, tx *sql.Tx, d dialect) error {
	return addColumnIfNotExists(ctx, tx, d, "commercial_model_call_prices", "description", map[dialect]string{
		anyDialect: d.varchar(maxCallPriceDescLen) + " NOT NULL DEFAULT ''",
	})
}

// migrateRequestCharges creates the charges of requests settled without a usage log. status is charged for per-call
// charges; estimates (charged when a request ends without usage) go pending -> charged | void, and usage_log_id
// names the usage log whose settlement later replaced a charged estimate.
func migrateRequestCharges(ctx context.Context, tx *sql.Tx, d dialect) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_request_charges (
		id %s,
		charge_key %s NOT NULL,
		kind %s NOT NULL,
		status %s NOT NULL DEFAULT 'charged',
		request_id BIGINT NOT NULL DEFAULT 0,
		user_id BIGINT NOT NULL,
		project_id BIGINT NOT NULL DEFAULT 0,
		model_id %s NOT NULL DEFAULT '',
		units BIGINT NOT NULL DEFAULT 0,
		prompt_tokens BIGINT NOT NULL DEFAULT 0,
		completion_tokens BIGINT NOT NULL DEFAULT 0,
		retail_charge_micro BIGINT NOT NULL,
		sub_deducted_micro BIGINT NOT NULL DEFAULT 0,
		wallet_deducted_micro BIGINT NOT NULL DEFAULT 0,
		subscription_id BIGINT NOT NULL DEFAULT 0,
		usage_log_id BIGINT NOT NULL DEFAULT 0,
		due_at TIMESTAMP NULL,
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`, d.autoIncPK(), d.varchar(80), d.varchar(16), d.varchar(16), d.varchar(255))); err != nil {
		return err
	}
	for _, idx := range [][3]string{
		{"idx_commercial_request_charges_key", "charge_key", "unique"},
		{"idx_commercial_request_charges_request", "request_id", ""},
		{"idx_commercial_request_charges_due", "status, due_at", ""},
		{"idx_commercial_request_charges_user", "user_id, status", ""},
	} {
		if err := createIndexIfNotExists(ctx, tx, d, idx[0], "commercial_request_charges", idx[1], idx[2] == "unique"); err != nil {
			return err
		}
	}
	return nil
}

// validateCallPrice normalizes p for saving; errors wrap ErrInvalidInput.
func validateCallPrice(p *CallPrice) error {
	p.Model = strings.TrimSpace(p.Model)
	if p.Model == "" || len(p.Model) > maxCallPriceModelLen {
		return fmt.Errorf("%w: model must be 1 to %d characters", ErrInvalidInput, maxCallPriceModelLen)
	}
	if p.PriceMicro < 0 || p.PriceMicro > maxCallPriceMicro {
		return fmt.Errorf("%w: price_micro must be between 0 and %d", ErrInvalidInput, maxCallPriceMicro)
	}
	p.Description = strings.TrimSpace(p.Description)
	if len([]rune(p.Description)) > maxCallPriceDescLen {
		return fmt.Errorf("%w: description must be at most %d characters", ErrInvalidInput, maxCallPriceDescLen)
	}
	return nil
}

func (s *Store) ListCallPrices(ctx context.Context) ([]CallPrice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, model, price_micro, description, enabled, updated_at FROM commercial_model_call_prices ORDER BY model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []CallPrice{}
	for rows.Next() {
		var p CallPrice
		if err := rows.Scan(&p.ID, &p.Model, &p.PriceMicro, &p.Description, &p.Enabled, &p.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

func (s *Store) GetCallPrice(ctx context.Context, id int64) (*CallPrice, error) {
	var p CallPrice
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT id, model, price_micro, description, enabled, updated_at FROM commercial_model_call_prices WHERE id = ?`), id).
		Scan(&p.ID, &p.Model, &p.PriceMicro, &p.Description, &p.Enabled, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// EnabledCallPrice returns the per-call price of model; ok is false when it has none or the price is disabled.
func (s *Store) EnabledCallPrice(ctx context.Context, model string) (priceMicro int64, ok bool, err error) {
	if model == "" {
		return 0, false, nil
	}
	err = s.db.QueryRowContext(ctx, s.rebind(`SELECT price_micro FROM commercial_model_call_prices WHERE model = ? AND enabled = ?`), model, true).
		Scan(&priceMicro)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return priceMicro, err == nil, err
}

// callPriceModelFree fails with ErrCallPriceExists when a per-call price other than exceptID names model.
func (s *Store) callPriceModelFree(ctx context.Context, model string, exceptID int64) error {
	var n int
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_model_call_prices WHERE model = ? AND id <> ?`), model, exceptID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrCallPriceExists
	}
	return nil
}

func (s *Store) CreateCallPrice(ctx context.Context, p CallPrice) (*CallPrice, error) {
	if err := validateCallPrice(&p); err != nil {
		return nil, err
	}
	if err := s.callPriceModelFree(ctx, p.Model, 0); err != nil {
		return nil, err
	}
	p.UpdatedAt = time.Now().UTC()
	id, err := s.insertReturningID(ctx, s.db, `INSERT INTO commercial_model_call_prices (model, price_micro, description, enabled, updated_at) VALUES (?, ?, ?, ?, ?)`,
		p.Model, p.PriceMicro, p.Description, p.Enabled, p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	p.ID = id
	return &p, nil
}

type sqlExecQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// insertReturningID runs an INSERT and returns the new row's id: RETURNING on PostgreSQL, LastInsertId elsewhere.
func (s *Store) insertReturningID(ctx context.Context, q sqlExecQuerier, insert string, args ...any) (int64, error) {
	if s.dialect == "postgres" {
		var id int64
		err := q.QueryRowContext(ctx, s.rebind(insert+` RETURNING id`), args...).Scan(&id)
		return id, err
	}
	res, err := q.ExecContext(ctx, s.rebind(insert), args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateCallPrice(ctx context.Context, p CallPrice) (*CallPrice, error) {
	if err := validateCallPrice(&p); err != nil {
		return nil, err
	}
	if _, err := s.GetCallPrice(ctx, p.ID); err != nil {
		return nil, err
	}
	if err := s.callPriceModelFree(ctx, p.Model, p.ID); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, s.rebind(`UPDATE commercial_model_call_prices SET model = ?, price_micro = ?, description = ?, enabled = ?, updated_at = ? WHERE id = ?`),
		p.Model, p.PriceMicro, p.Description, p.Enabled, time.Now().UTC(), p.ID); err != nil {
		return nil, err
	}
	return s.GetCallPrice(ctx, p.ID)
}

func (s *Store) DeleteCallPrice(ctx context.Context, id int64) error {
	if _, err := s.GetCallPrice(ctx, id); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM commercial_model_call_prices WHERE id = ?`), id)
	return err
}

// ChargeRequest deducts c once per c.Key, the active plan first and the rest from the wallet, and records it with
// a ledger entry. charged is false when the key was charged before; the earlier charge stands.
func (s *Store) ChargeRequest(ctx context.Context, c RequestCharge) (res *RequestCharge, charged bool, err error) {
	if c.UserID <= 0 || c.Key == "" {
		return nil, false, nil
	}
	if _, err := s.EnsureWallet(ctx, c.UserID, 0, nil); err != nil {
		return nil, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var n int
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_request_charges WHERE charge_key = ?`), c.Key).Scan(&n); err != nil {
		return nil, false, err
	}
	if n > 0 {
		return &c, false, nil
	}

	now := time.Now().UTC()
	c.Status = chargeStatusCharged
	if c.ID, err = s.insertChargeTx(ctx, tx, &c, nil, now); err != nil {
		_ = tx.Rollback()
		var existingID int64
		if qErr := s.db.QueryRowContext(ctx, s.rebind(`SELECT id FROM commercial_request_charges WHERE charge_key = ?`), c.Key).Scan(&existingID); qErr == nil && existingID > 0 {
			c.ID = existingID
			return &c, false, nil
		}
		return nil, false, err
	}
	if err := s.deductChargeTx(ctx, tx, &c, now); err != nil {
		return nil, false, err
	}
	if err := s.recordChargeLedgerTx(ctx, tx, &c, now); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return &c, true, nil
}

func (s *Store) insertChargeTx(ctx context.Context, tx *sql.Tx, c *RequestCharge, dueAt *time.Time, now time.Time) (int64, error) {
	var due any // NULL unless the charge waits for a grace period
	if dueAt != nil {
		due = dueAt.UTC()
	}
	return s.insertReturningID(ctx, tx, `
		INSERT INTO commercial_request_charges
		(charge_key, kind, status, request_id, user_id, project_id, model_id, units, prompt_tokens, completion_tokens,
		 retail_charge_micro, due_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.Key, c.Kind, c.Status, c.RequestID, c.UserID, c.ProjectID, truncateModel(c.ModelID), c.Units, c.PromptTokens, c.CompletionTokens,
		c.RetailChargeMicro, due, now, now)
}

// deductChargeTx deducts the charge c from the plan and wallet, and records what each paid on its row.
func (s *Store) deductChargeTx(ctx context.Context, tx *sql.Tx, c *RequestCharge, now time.Time) (err error) {
	// Per-call prices and estimates are flat rates: a plan pays them at face value.
	d := deduction{userID: c.UserID, requestModel: c.ModelID, retail: c.RetailChargeMicro, day: c.SpendDay, zone: c.QuotaZone}
	if c.SubDeductedMicro, c.WalletDeductedMicro, c.SubscriptionID, err = s.deductTx(ctx, tx, d, now); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_request_charges
		SET status = ?, sub_deducted_micro = ?, wallet_deducted_micro = ?, subscription_id = ?, updated_at = ?
		WHERE id = ?`), chargeStatusCharged, c.SubDeductedMicro, c.WalletDeductedMicro, c.SubscriptionID, now, c.ID)
	c.Status = chargeStatusCharged
	return err
}

// truncateModel fits a model name in the ledger's model_id, VARCHAR(128) on MySQL.
func truncateModel(model string) string {
	if len(model) <= maxCallPriceModelLen {
		return model
	}
	return strings.ToValidUTF8(model[:maxCallPriceModelLen], "") // never split a multi-byte rune
}

// recordChargeLedgerTx writes the ledger entry of a request charge that moved money, and notes the balance after it.
func (s *Store) recordChargeLedgerTx(ctx context.Context, tx *sql.Tx, c *RequestCharge, now time.Time) error {
	if c.SubDeductedMicro <= 0 && c.WalletDeductedMicro <= 0 {
		return nil
	}
	w, err := s.getWalletTx(ctx, tx, c.UserID)
	if err != nil {
		return err
	}
	c.BalanceAfterMicro = w.BalanceMicro
	return s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID:            c.UserID,
		EntryType:         LedgerTypeUsage,
		DeltaMicro:        -c.WalletDeductedMicro,
		BalanceAfterMicro: w.BalanceMicro,
		RetailChargeMicro: c.RetailChargeMicro,
		RefID:             c.Kind + ":" + c.Key,
		ModelID:           truncateModel(c.ModelID),
		RequestID:         c.RequestID,
		Note:              c.Note + paidFromNote(c.SubDeductedMicro, c.WalletDeductedMicro),
		CreatedAt:         now,
	})
}

// lockRequestChargeTx loads and locks the charge of request requestID; nil when it has none.
func (s *Store) lockRequestChargeTx(ctx context.Context, tx *sql.Tx, requestID int) (*RequestCharge, error) {
	if requestID <= 0 {
		return nil, nil
	}
	return s.lockChargeTx(ctx, tx, `charge_key = ?`, requestChargeKey(requestID, ""))
}

// lockChargeTx loads the request charge matching where and locks its row (SQLite serializes on its one connection).
func (s *Store) lockChargeTx(ctx context.Context, tx *sql.Tx, where string, args ...any) (*RequestCharge, error) {
	q := `SELECT id, charge_key, kind, status, request_id, user_id, project_id, model_id, units, prompt_tokens, completion_tokens,
		retail_charge_micro, sub_deducted_micro, wallet_deducted_micro, subscription_id, usage_log_id
		FROM commercial_request_charges WHERE ` + where
	if s.dialect != "sqlite3" {
		q += ` FOR UPDATE`
	}
	var c RequestCharge
	err := tx.QueryRowContext(ctx, s.rebind(q), args...).Scan(&c.ID, &c.Key, &c.Kind, &c.Status, &c.RequestID, &c.UserID, &c.ProjectID,
		&c.ModelID, &c.Units, &c.PromptTokens, &c.CompletionTokens, &c.RetailChargeMicro, &c.SubDeductedMicro, &c.WalletDeductedMicro,
		&c.SubscriptionID, &c.UsageLogID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// InsertPendingEstimate records the estimated charge c of a request whose usage did not settle, to charge at dueAt
// unless the usage settles first. inserted is false when the request already has a charge.
func (s *Store) InsertPendingEstimate(ctx context.Context, c RequestCharge, dueAt time.Time) (id int64, inserted bool, err error) {
	if c.UserID <= 0 || c.Key == "" || c.RetailChargeMicro <= 0 {
		return 0, false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_request_charges WHERE charge_key = ?`), c.Key).Scan(&n); err != nil {
		return 0, false, err
	}
	if n > 0 {
		return 0, false, nil
	}
	c.Kind, c.Status = chargeKindEstimate, chargeStatusPending
	dueAt = dueAt.UTC() // the zone the reconcile sweep compares in, whatever the driver does with zones
	if id, err = s.insertChargeTx(ctx, tx, &c, &dueAt, time.Now().UTC()); err != nil {
		_ = tx.Rollback()
		var existingID int64
		if qErr := s.db.QueryRowContext(ctx, s.rebind(`SELECT id FROM commercial_request_charges WHERE charge_key = ?`), c.Key).Scan(&existingID); qErr == nil && existingID > 0 {
			return existingID, false, nil
		}
		return 0, false, err
	}
	return id, true, tx.Commit()
}

// ChargeDueEstimate charges the pending estimate id toward the spend of day in quota time zone zone, or voids it
// when its request's usage settled after all. charged is false when it was not pending any more or got voided.
func (s *Store) ChargeDueEstimate(ctx context.Context, id int64, day string, zone *time.Location) (res *RequestCharge, charged bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	c, err := s.lockChargeTx(ctx, tx, `id = ? AND status = ?`, id, chargeStatusPending)
	if err != nil || c == nil {
		return nil, false, err
	}
	now := time.Now().UTC()

	// The request's usage may have settled before its estimate was recorded: the settlement stands.
	if c.RequestID > 0 {
		var usageLogID int
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT usage_log_id FROM commercial_usage_settlements WHERE request_id = ? LIMIT 1`), c.RequestID).Scan(&usageLogID)
		if err == nil {
			if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE commercial_request_charges SET status = ?, usage_log_id = ?, updated_at = ? WHERE id = ?`),
				chargeStatusVoid, usageLogID, now, c.ID); err != nil {
				return nil, false, err
			}
			return c, false, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, false, err
		}
	}

	c.SpendDay, c.QuotaZone = day, zone
	if err := s.deductChargeTx(ctx, tx, c, now); err != nil {
		return nil, false, err
	}
	c.Note = fmt.Sprintf("Estimated charge %s (no usage reported; prompt~%d, completion~%d tokens)", c.ModelID, c.PromptTokens, c.CompletionTokens)
	if err := s.recordChargeLedgerTx(ctx, tx, c, now); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return c, true, nil
}

// supersedeEstimateTx lets the settlement of usage log usageLogID replace estimate c of the same request: a pending
// estimate is voided, a charged one refunded to where it was paid from and taken off the spend of day, so the
// settlement charges the actual cost.
func (s *Store) supersedeEstimateTx(ctx context.Context, tx *sql.Tx, c *RequestCharge, usageLogID int, day string, now time.Time) error {
	status := c.Status
	if status == chargeStatusPending {
		status = chargeStatusVoid
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE commercial_request_charges SET status = ?, usage_log_id = ?, updated_at = ? WHERE id = ?`),
		status, usageLogID, now, c.ID); err != nil {
		return err
	}
	if c.Status != chargeStatusCharged {
		return nil
	}
	// Refund in the order deductTx locks: the wallet, then the subscription. An estimate the plan paid in full
	// touches no wallet row, so lock it first anyway.
	if err := s.lockWalletTx(ctx, tx, c.UserID); err != nil {
		return err
	}
	if c.WalletDeductedMicro > 0 {
		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE commercial_wallets
			SET balance_micro = balance_micro + ?, total_consumed_micro = total_consumed_micro - ?, updated_at = ?
			WHERE user_id = ?`), c.WalletDeductedMicro, c.WalletDeductedMicro, now, c.UserID); err != nil {
			return err
		}
	}
	if c.SubDeductedMicro > 0 && c.SubscriptionID > 0 {
		// ponytail: a daily window that reset since the estimate gets the refund too; period usage stays exact.
		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE commercial_user_subscriptions
			SET period_used_micro = CASE WHEN period_used_micro > ? THEN period_used_micro - ? ELSE 0 END,
			    daily_used_micro = CASE WHEN daily_used_micro > ? THEN daily_used_micro - ? ELSE 0 END,
			    updated_at = ?
			WHERE id = ?`), c.SubDeductedMicro, c.SubDeductedMicro, c.SubDeductedMicro, c.SubDeductedMicro, now, c.SubscriptionID); err != nil {
			return err
		}
	}
	return s.addDailySpendTx(ctx, tx, c.UserID, day, -(c.SubDeductedMicro + c.WalletDeductedMicro), now)
}

// microUSD formats micro-USD for ledger notes.
func microUSD(m int64) string {
	sign := ""
	if m < 0 {
		sign, m = "-", -m
	}
	return fmt.Sprintf("%s$%d.%06d", sign, m/1_000_000, m%1_000_000)
}

// requestChargeKey is the idempotency key of a request's charge: its AxonHub request ID when it has one, else the
// correlation ID the billing middleware generated.
func requestChargeKey(requestID int, correlationID string) string {
	if requestID > 0 {
		return fmt.Sprintf("req:%d", requestID)
	}
	return "corr:" + correlationID
}
