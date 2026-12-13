// 职责: 按次价格表的增删改查，以及没有 usage_log 可结算的请求级扣费：按幂等键只扣一次，先扣套餐再扣钱包并写流水。
// 关联文件:
//   internal/commercial/store_settlement.go
//   internal/commercial/billing_percall.go
//   internal/commercial/handlers_billing.go
//   internal/commercial/models.go
// 注意事项:
//   commercial_request_charges.charge_key 唯一：有 AxonHub 请求 ID 时用 req:<id>，没有时用中间件生成的关联 ID corr:<uuid>。
//   扣费沿用 deductTx（先套餐后钱包，钱包无下限）；账变 entry_type 仍是 usage，ref_id 为 <kind>:<charge_key>。
//   按次价格 price_micro 就是零售价（不再乘零售倍率），model 按网关路由用的模型名（经 API Key 映射后）精确匹配。
//   这张表里的收入不在 commercial_usage_settlements 里，统计收入和毛利时两张表要一起算。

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
	chargeKindPerCall = "per_call"

	chargeStatusCharged = "charged"

	maxCallPriceMicro    = 1_000_000_000 // $1,000 per call
	maxCallPriceModelLen = 128           // the ledger's model_id is VARCHAR(128) on MySQL
)

// ErrCallPriceExists means another per-call price already names the model.
var ErrCallPriceExists = errors.New("a per-call price for this model already exists")

// CallPrice is the retail price of one call to a model on an endpoint billed per call.
type CallPrice struct {
	ID         int64     `json:"id"`
	Model      string    `json:"model"`
	PriceMicro int64     `json:"price_micro"`
	Enabled    bool      `json:"enabled"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// RequestCharge is a charge for a request that has no usage log to settle it by. Key makes it idempotent.
type RequestCharge struct {
	Key               string
	Kind              string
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
	BalanceAfterMicro   int64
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
	return nil
}

func (s *Store) ListCallPrices(ctx context.Context) ([]CallPrice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, model, price_micro, enabled, updated_at FROM commercial_model_call_prices ORDER BY model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []CallPrice{}
	for rows.Next() {
		var p CallPrice
		if err := rows.Scan(&p.ID, &p.Model, &p.PriceMicro, &p.Enabled, &p.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

func (s *Store) GetCallPrice(ctx context.Context, id int64) (*CallPrice, error) {
	var p CallPrice
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT id, model, price_micro, enabled, updated_at FROM commercial_model_call_prices WHERE id = ?`), id).
		Scan(&p.ID, &p.Model, &p.PriceMicro, &p.Enabled, &p.UpdatedAt)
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
	const insert = `INSERT INTO commercial_model_call_prices (model, price_micro, enabled, updated_at) VALUES (?, ?, ?, ?)`
	if s.dialect == "postgres" {
		if err := s.db.QueryRowContext(ctx, s.rebind(insert+` RETURNING id`), p.Model, p.PriceMicro, p.Enabled, p.UpdatedAt).Scan(&p.ID); err != nil {
			return nil, err
		}
		return &p, nil
	}
	res, err := s.db.ExecContext(ctx, s.rebind(insert), p.Model, p.PriceMicro, p.Enabled, p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	p.ID, err = res.LastInsertId()
	return &p, err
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
	if _, err := s.db.ExecContext(ctx, s.rebind(`UPDATE commercial_model_call_prices SET model = ?, price_micro = ?, enabled = ?, updated_at = ? WHERE id = ?`),
		p.Model, p.PriceMicro, p.Enabled, time.Now().UTC(), p.ID); err != nil {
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
	if c.SubDeductedMicro, c.WalletDeductedMicro, err = s.deductTx(ctx, tx, c.UserID, c.ModelID, c.RetailChargeMicro, now); err != nil {
		return nil, false, err
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_request_charges
		(charge_key, kind, status, request_id, user_id, project_id, model_id, units, prompt_tokens, completion_tokens,
		 retail_charge_micro, sub_deducted_micro, wallet_deducted_micro, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), c.Key, c.Kind, chargeStatusCharged, c.RequestID, c.UserID, c.ProjectID, c.ModelID, c.Units, c.PromptTokens, c.CompletionTokens,
		c.RetailChargeMicro, c.SubDeductedMicro, c.WalletDeductedMicro, now, now); err != nil {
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
		ModelID:           c.ModelID,
		RequestID:         c.RequestID,
		Note:              c.Note + paidFromNote(c.SubDeductedMicro, c.WalletDeductedMicro),
		CreatedAt:         now,
	})
}

// perCallChargeExistsTx reports whether request requestID was charged per call; its usage logs are then not charged.
func (s *Store) perCallChargeExistsTx(ctx context.Context, tx *sql.Tx, requestID int) (bool, error) {
	if requestID <= 0 {
		return false, nil
	}
	var n int
	err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_request_charges WHERE charge_key = ? AND kind = ?`),
		requestChargeKey(requestID, ""), chargeKindPerCall).Scan(&n)
	return n > 0, err
}

// requestChargeKey is the idempotency key of a request's charge: its AxonHub request ID when it has one, else the
// correlation ID the billing middleware generated.
func requestChargeKey(requestID int, correlationID string) string {
	if requestID > 0 {
		return fmt.Sprintf("req:%d", requestID)
	}
	return "corr:" + correlationID
}
