// 职责: 定义 commercial_refunds 表与订单退款列的迁移（含旧套餐订单 subscription_id 的回填），以及退款的落账事务：发起时扣钱包、按比例回滚返佣、累计订单已退金额，渠道确认后收回套餐，渠道拒绝时整笔撤销。
// 关联文件:
//   internal/commercial/service_refunds.go
//   internal/commercial/store_orders.go
//   internal/commercial/store_rebates.go
//   internal/commercial/migrations.go
// 遵循的 Rules:
//   .agents/rules/database-indexes.md
// 注意事项:
//   退款先落账再调渠道：BeginRefund 在一个事务里扣钱包、回滚返佣、累计 refunded_micro 并插入 pending 退款，余额在钱出去之前就被占住；
//   渠道明确拒绝时 FailRefund 整笔撤销，结果未知时保持 pending，由查询或回调定夺。套餐要等退款成功（CompleteRefund）才收回。
//   收回只收该订单买的那一段：订阅还有其他付款（续费，包括退款发起后才付的）时，按该订单占订阅已付总额的比例扣减到期时间
//   和周期额度，扣完已到期才取消；没有其他付款才整个取消。比例按金额算，各次付款单价相同时正好是该订单买的天数。
//   加锁顺序与 CompleteOrderPaid 一致：订单行 → 付款人钱包 → 订阅 → 邀请人钱包；先用 UPDATE 锁行再读，PostgreSQL/MySQL 用 READ COMMITTED。
//   只为锁行的 UPDATE 不能用 RowsAffected 判断行是否存在：MySQL 只数值真正变化的行，要读回来判断。
//   钱包必须先于订阅：开通、续费套餐和用量扣费都先锁钱包再锁订阅，反过来会在 PostgreSQL/MySQL 上死锁。
//   套餐已被管理员按剩余天数退到钱包（plan_refund 流水，store_subscriptions.go）时，其订单不再网关退款；
//   这个检查在锁住付款人钱包之后做，与取消套餐串行，两种退款不会叠加。
//   MySQL 的 UPDATE SET 从左到右求值、后面的表达式看到新值，所以 status 的 CASE 必须写在改 refunded_micro 之前。
//   渠道退款金额按累计比例算（累计应退 − 已发出），多次部分退款的分加起来正好等于实付，不会因逐笔取整多退或少退。
//   返佣按累计比例回滚，邀请人余额不够时只扣到 0，差额记在 rebate_shortfall_micro，以后不再追扣。

package commercial

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	OrderStatusPartiallyRefunded = "partially_refunded"

	RefundStatusPending   = "pending"   // sent, or about to be sent, to the gateway; its effects are already booked
	RefundStatusSucceeded = "succeeded" // the money went back to the buyer
	RefundStatusFailed    = "failed"    // the gateway refused it; its effects were undone

	LedgerTypeRebateReversal = "rebate_reversal"
)

var (
	ErrRefundConflict     = errors.New("refund_no is already used by a different refund")
	ErrOrderNotRefundable = errors.New("order cannot be refunded: it is not paid or already fully refunded")
)

// refundPollDelays are the waits before each query of a pending refund, the last repeating until
// refundPollWindow is over.
var refundPollDelays = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour}

const refundPollWindow = 7 * 24 * time.Hour

// Refund is one refund of a paid order, in full or in part.
type Refund struct {
	ID                   int64  `json:"id"`
	OrderNo              string `json:"order_no"`
	RefundNo             string `json:"refund_no"`
	Provider             string `json:"provider"`
	AmountMicro          int64  `json:"amount_micro"`     // credits taken back
	AmountCNYCents       int64  `json:"amount_cny_cents"` // money returned on a CNY order
	AmountUSDCents       int64  `json:"amount_usd_cents"` // money returned on a USD order
	Status               string `json:"status"`
	ProviderRefundID     string `json:"provider_refund_id"`
	Reason               string `json:"reason"`
	FailureReason        string `json:"failure_reason"`
	Offline              bool   `json:"offline"` // refunded outside the gateway API and only registered here
	WalletDeductedMicro  int64  `json:"wallet_deducted_micro"`
	RebateReversedMicro  int64  `json:"rebate_reversed_micro"`
	RebateShortfallMicro int64  `json:"rebate_shortfall_micro"` // rebate the inviter had already spent
	// CancelSubscriptionID is the plan subscription a full refund of a plan order takes back what it bought of once
	// it succeeds: all of it, unless other payments renewed it.
	CancelSubscriptionID *int64    `json:"cancel_subscription_id,omitempty"`
	CreatedBy            int       `json:"created_by"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// gatewayCents is the refund in the order's minor unit; only one of the two amounts is set.
func (r *Refund) gatewayCents() int64 { return r.AmountCNYCents + r.AmountUSDCents }

func migrateRefunds(ctx context.Context, tx *sql.Tx, d dialect) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_refunds (
			id %s,
			order_no %s NOT NULL,
			refund_no %s NOT NULL,
			provider %s NOT NULL,
			amount_micro BIGINT NOT NULL,
			amount_cny_cents BIGINT NOT NULL DEFAULT 0,
			amount_usd_cents BIGINT NOT NULL DEFAULT 0,
			status %s NOT NULL,
			provider_refund_id %s NOT NULL DEFAULT '',
			reason TEXT NOT NULL,
			failure_reason TEXT NOT NULL,
			offline BOOLEAN NOT NULL DEFAULT FALSE,
			wallet_deducted_micro BIGINT NOT NULL DEFAULT 0,
			rebate_reversed_micro BIGINT NOT NULL DEFAULT 0,
			rebate_shortfall_micro BIGINT NOT NULL DEFAULT 0,
			cancel_subscription_id BIGINT NULL,
			created_by BIGINT NOT NULL DEFAULT 0,
			poll_attempts INTEGER NOT NULL DEFAULT 0,
			next_poll_at TIMESTAMP NULL,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`, d.autoIncPK(), d.varchar(64), d.varchar(64), d.varchar(64), d.varchar(32), d.varchar(128))); err != nil {
		return err
	}
	for _, idx := range []struct {
		name, columns string
		unique        bool
	}{
		{"idx_commercial_refunds_refund_no", "refund_no", true},
		{"idx_commercial_refunds_order", "order_no", false},
		{"idx_commercial_refunds_status", "status, created_at", false},
	} {
		if err := createIndexIfNotExists(ctx, tx, d, idx.name, "commercial_refunds", idx.columns, idx.unique); err != nil {
			return err
		}
	}
	return nil
}

// migrateOrderRefunds adds the refunded total and, for plan orders, the subscription settling started.
func migrateOrderRefunds(ctx context.Context, tx *sql.Tx, d dialect) error {
	if err := addColumnIfNotExists(ctx, tx, d, "commercial_orders", "refunded_micro",
		map[dialect]string{anyDialect: "BIGINT NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	return addColumnIfNotExists(ctx, tx, d, "commercial_orders", "subscription_id", map[dialect]string{anyDialect: "BIGINT NULL"})
}

// planPurchaseSubNote finds the subscription a plan order started in the note of its plan_purchase ledger entry.
var planPurchaseSubNote = regexp.MustCompile(`\(sub #(\d+)\)`)

// migratePlanOrderSubscriptions records the subscription on plan orders settled before orders kept it, as the note of
// their plan_purchase ledger entry names it, so a full refund takes their plan back and a prorated cancellation sees
// the refund. Orders whose payment went to the wallet have a top-up entry instead and keep none.
func migratePlanOrderSubscriptions(ctx context.Context, tx *sql.Tx, d dialect) error {
	rows, err := tx.QueryContext(ctx, d.rebind(`
		SELECT o.order_no, l.note FROM commercial_orders o
		JOIN commercial_ledger_entries l ON l.ref_id = o.order_no AND l.user_id = o.user_id AND l.entry_type = ?
		WHERE o.order_type = ? AND o.subscription_id IS NULL`), LedgerTypePlanPurchase, OrderTypePlan)
	if err != nil {
		return err
	}
	subs := map[string]int64{}
	for rows.Next() {
		var orderNo, note string
		if err := rows.Scan(&orderNo, &note); err != nil {
			return errors.Join(err, rows.Close())
		}
		if m := planPurchaseSubNote.FindStringSubmatch(note); m != nil {
			if id, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				subs[orderNo] = id
			}
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for orderNo, subID := range subs {
		if _, err := tx.ExecContext(ctx, d.rebind(`
			UPDATE commercial_orders SET subscription_id = ?
			WHERE order_no = ? AND subscription_id IS NULL
			  AND user_id = (SELECT s.user_id FROM commercial_user_subscriptions s WHERE s.id = ?)
		`), subID, orderNo, subID); err != nil {
			return err
		}
	}
	return nil
}

const refundColumns = `id, order_no, refund_no, provider, amount_micro, amount_cny_cents, amount_usd_cents, status,
	provider_refund_id, reason, failure_reason, offline, wallet_deducted_micro, rebate_reversed_micro,
	rebate_shortfall_micro, cancel_subscription_id, created_by, created_at, updated_at`

func scanRefund(row interface{ Scan(...any) error }) (*Refund, error) {
	var r Refund
	var sub sql.NullInt64
	if err := row.Scan(&r.ID, &r.OrderNo, &r.RefundNo, &r.Provider, &r.AmountMicro, &r.AmountCNYCents, &r.AmountUSDCents,
		&r.Status, &r.ProviderRefundID, &r.Reason, &r.FailureReason, &r.Offline, &r.WalletDeductedMicro,
		&r.RebateReversedMicro, &r.RebateShortfallMicro, &sub, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	if sub.Valid {
		r.CancelSubscriptionID = &sub.Int64
	}
	return &r, nil
}

func (s *Store) GetRefund(ctx context.Context, refundNo string) (*Refund, error) {
	return s.getRefundQuery(ctx, s.db, refundNo)
}

func (s *Store) getRefundQuery(ctx context.Context, qr queryRower, refundNo string) (*Refund, error) {
	r, err := scanRefund(qr.QueryRowContext(ctx, s.rebind(`SELECT `+refundColumns+` FROM commercial_refunds WHERE refund_no = ?`), refundNo))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// ListRefunds returns an order's refunds oldest first.
func (s *Store) ListRefunds(ctx context.Context, orderNo string) ([]Refund, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT `+refundColumns+` FROM commercial_refunds WHERE order_no = ? ORDER BY id`), orderNo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Refund{}
	for rows.Next() {
		r, err := scanRefund(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *r)
	}
	return list, rows.Err()
}

// refundStart is an Owner's request to refund an order, checked by the service.
type refundStart struct {
	OrderNo          string
	RefundNo         string
	AmountMicro      int64 // 0 refunds all not refunded yet
	Reason           string
	Force            bool // deduct the wallet even into a negative balance
	Offline          bool // the money went back outside the gateway API: book it as succeeded
	ProviderRefundID string
	CreatedBy        int
}

// readCommitted is the isolation for money transactions that read sums after locking rows: each statement
// must see the latest commits, which MySQL's default REPEATABLE READ may not. SQLite runs one at a time.
func (s *Store) readCommitted() *sql.TxOptions {
	if s.dialect == "sqlite3" {
		return nil
	}
	return &sql.TxOptions{Isolation: sql.LevelReadCommitted}
}

// BeginRefund books a refund before the money goes back: it takes the credits out of the buyer's wallet
// (refused when the balance is short unless Force), takes back the order's share of the inviter's rebate,
// adds the amount to the order's refunded total and files the refund, pending unless Offline. A refund_no
// filed before answers with that refund and true, or ErrRefundConflict when it was for something else.
func (s *Store) BeginRefund(ctx context.Context, in refundStart) (*Refund, bool, error) {
	if r, err := s.GetRefund(ctx, in.RefundNo); err == nil {
		return replayRefund(r, in)
	} else if !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}
	r, err := s.beginRefund(ctx, in)
	if err != nil {
		// A concurrent request with the same refund_no may have won: answer as its replay.
		if prior, getErr := s.GetRefund(ctx, in.RefundNo); getErr == nil {
			return replayRefund(prior, in)
		}
		return nil, false, err
	}
	return r, false, nil
}

func replayRefund(r *Refund, in refundStart) (*Refund, bool, error) {
	if r.OrderNo != in.OrderNo || (in.AmountMicro != 0 && in.AmountMicro != r.AmountMicro) {
		return nil, false, fmt.Errorf("%w: %s refunds %d micro of order %s", ErrRefundConflict, r.RefundNo, r.AmountMicro, r.OrderNo)
	}
	return r, true, nil
}

func (s *Store) beginRefund(ctx context.Context, in refundStart) (*Refund, error) {
	tx, err := s.db.BeginTx(ctx, s.readCommitted())
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	// Lock the order row before reading it, so refunds of one order run one after another.
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE commercial_orders SET updated_at = ? WHERE order_no = ?`), now, in.OrderNo); err != nil {
		return nil, err
	}
	ord, err := s.getOrderQuery(ctx, tx, in.OrderNo)
	if err != nil {
		return nil, err
	}
	if ord.Status != OrderStatusPaid && ord.Status != OrderStatusPartiallyRefunded {
		return nil, ErrOrderNotRefundable
	}
	remaining := ord.AmountMicro - ord.RefundedMicro
	amount := in.AmountMicro
	if amount == 0 {
		amount = remaining
	}
	if amount <= 0 || amount > remaining {
		return nil, fmt.Errorf("%w: amount_micro must be between 1 and the %d micro not refunded yet", ErrInvalidInput, remaining)
	}
	cumulative := ord.RefundedMicro + amount
	full := cumulative == ord.AmountMicro

	var sentCents, rebateDone int64
	if err := tx.QueryRowContext(ctx, s.rebind(`
		SELECT COALESCE(SUM(amount_cny_cents + amount_usd_cents), 0), COALESCE(SUM(rebate_reversed_micro + rebate_shortfall_micro), 0)
		FROM commercial_refunds WHERE order_no = ? AND status <> ?
	`), ord.OrderNo, RefundStatusFailed).Scan(&sentCents, &rebateDone); err != nil {
		return nil, err
	}
	cents := mulDiv(cumulative, ord.paidCents(), ord.AmountMicro) - sentCents
	if cents <= 0 {
		return nil, fmt.Errorf("%w: %d micro is less than one cent of the payment", ErrInvalidInput, amount)
	}

	res, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_orders
		SET status = CASE WHEN refunded_micro + ? >= amount_micro THEN ? ELSE ? END,
		    refunded_micro = refunded_micro + ?, updated_at = ?
		WHERE order_no = ? AND status IN (?, ?) AND refunded_micro + ? <= amount_micro
	`), amount, OrderStatusRefunded, OrderStatusPartiallyRefunded, amount, now,
		ord.OrderNo, OrderStatusPaid, OrderStatusPartiallyRefunded, amount)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return nil, errors.Join(ErrOrderNotRefundable, err)
	}

	toWallet, err := s.creditedWalletTx(ctx, tx, ord)
	if err != nil {
		return nil, err
	}
	r := &Refund{
		OrderNo: ord.OrderNo, RefundNo: in.RefundNo, Provider: ord.Provider, AmountMicro: amount,
		Status: RefundStatusPending, ProviderRefundID: in.ProviderRefundID, Reason: in.Reason,
		Offline: in.Offline, CreatedBy: in.CreatedBy, CreatedAt: now, UpdatedAt: now,
	}
	if strings.EqualFold(ord.Currency, "USD") {
		r.AmountUSDCents = cents
	} else {
		r.AmountCNYCents = cents
	}
	if full && !toWallet && ord.SubscriptionID != nil {
		r.CancelSubscriptionID = ord.SubscriptionID
	}
	if in.Offline {
		r.Status = RefundStatusSucceeded
	}

	if toWallet {
		r.WalletDeductedMicro = amount
	}
	if err := s.deductRefundTx(ctx, tx, ord, r, in.Force, now); err != nil {
		return nil, err
	}
	// A plan cancelled with a prorated refund to the wallet was paid back already. Asked with the buyer's wallet
	// locked, which the cancellation also locks, so one that ran meanwhile has committed.
	if ord.SubscriptionID != nil {
		var n int
		if err := tx.QueryRowContext(ctx, s.rebind(`
			SELECT COUNT(*) FROM commercial_ledger_entries WHERE user_id = ? AND entry_type = ? AND ref_id = ?
		`), ord.UserID, LedgerTypePlanRefund, planRefundRef(*ord.SubscriptionID)).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, fmt.Errorf("%w: its plan was cancelled with a prorated refund to the wallet", ErrOrderNotRefundable)
		}
	}
	// Wallets before subscriptions, as plan purchases, renewals and usage charges lock them.
	if in.Offline {
		if err := s.endRefundedPlanTx(ctx, tx, r, now); err != nil {
			return nil, err
		}
	}

	var inviterID int
	var rebate int64
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT inviter_user_id, rebate_amount_micro FROM commercial_rebates WHERE order_id = ?`), ord.ID).
		Scan(&inviterID, &rebate)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if due := mulDiv(rebate, cumulative, ord.AmountMicro) - rebateDone; due > 0 {
		if r.RebateReversedMicro, err = s.reverseRebateTx(ctx, tx, inviterID, due, ord, r.RefundNo, now); err != nil {
			return nil, err
		}
		r.RebateShortfallMicro = due - r.RebateReversedMicro
	}

	if err := s.insertRefundTx(ctx, tx, r, now.Add(refundPollDelays[0])); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return r, nil
}

// settled reports whether the order was paid, whether or not refunded since.
func (o *Order) settled() bool {
	return o.Status == OrderStatusPaid || o.Status == OrderStatusPartiallyRefunded || o.Status == OrderStatusRefunded
}

// paidCents is what the buyer paid in the order's minor unit, as settlement checked it.
func (o *Order) paidCents() int64 {
	if strings.EqualFold(o.Currency, "USD") {
		return MicroUSDToUSDCents(o.AmountMicro)
	}
	return o.PayAmountCNYCent
}

// creditedWalletTx reports whether settling ord put its credits in the buyer's wallet rather than starting a
// plan: a top-up, or a plan order whose plan was deleted before the payment arrived.
func (s *Store) creditedWalletTx(ctx context.Context, tx *sql.Tx, ord *Order) (bool, error) {
	if ord.OrderType != OrderTypePlan {
		return true, nil
	}
	if ord.SubscriptionID != nil {
		return false, nil
	}
	// Settled before orders recorded their subscription, or the plan was gone: the ledger tells which.
	// ponytail: scans the buyer's ledger rows (no ref_id index), fine for a rare Owner action.
	var n int
	err := tx.QueryRowContext(ctx, s.rebind(`
		SELECT COUNT(*) FROM commercial_ledger_entries WHERE user_id = ? AND ref_id = ? AND entry_type = ?
	`), ord.UserID, ord.OrderNo, LedgerTypeTopup).Scan(&n)
	return n > 0, err
}

// deductRefundTx takes r.WalletDeductedMicro from the buyer's balance and r.AmountMicro from what they
// recharged in all, and files the ledger entry. Without force a short balance is ErrInsufficientBalance.
func (s *Store) deductRefundTx(ctx context.Context, tx *sql.Tx, ord *Order, r *Refund, force bool, now time.Time) error {
	q := `UPDATE commercial_wallets
		SET balance_micro = balance_micro - ?, total_recharged_micro = total_recharged_micro - ?, updated_at = ?
		WHERE user_id = ?`
	args := []any{r.WalletDeductedMicro, r.AmountMicro, now, ord.UserID}
	if !force && r.WalletDeductedMicro > 0 {
		q += ` AND balance_micro >= ?`
		args = append(args, r.WalletDeductedMicro)
	}
	res, err := tx.ExecContext(ctx, s.rebind(q), args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	switch {
	case err != nil:
		return err
	case n == 1:
	case !force && r.WalletDeductedMicro > 0:
		return ErrInsufficientBalance
	default:
		return fmt.Errorf("refund of order %s: user #%d has no wallet", ord.OrderNo, ord.UserID)
	}
	w, err := s.getWalletTx(ctx, tx, ord.UserID)
	if err != nil {
		return err
	}
	note := fmt.Sprintf("Refund %s of order %s", r.RefundNo, ord.OrderNo)
	if r.WalletDeductedMicro == 0 {
		note += ": plan order, balance unchanged"
	}
	return s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID: ord.UserID, EntryType: LedgerTypeRefund, DeltaMicro: -r.WalletDeductedMicro, BalanceAfterMicro: w.BalanceMicro,
		Currency: ord.Currency, RefID: r.RefundNo, Note: note, CreatedAt: now,
	})
}

// reverseRebateTx takes up to due back from the inviter's balance, never below zero, and returns how much
// it took. An inviter without a wallet gives nothing back.
func (s *Store) reverseRebateTx(ctx context.Context, tx *sql.Tx, inviterID int, due int64, ord *Order, refundNo string, now time.Time) (int64, error) {
	// The UPDATE locks the row. Whether it exists comes from reading it back: MySQL counts changed rows only, and
	// a wallet already updated within this second does not change.
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE commercial_wallets SET updated_at = ? WHERE user_id = ?`), now, inviterID); err != nil {
		return 0, err
	}
	w, err := s.getWalletTx(ctx, tx, inviterID)
	if errors.Is(err, ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	take := min(due, max(w.BalanceMicro, 0))
	if take == 0 {
		return 0, nil
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_wallets SET balance_micro = balance_micro - ?, total_bonus_micro = total_bonus_micro - ?, updated_at = ?
		WHERE user_id = ?
	`), take, take, now, inviterID); err != nil {
		return 0, err
	}
	return take, s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID: inviterID, EntryType: LedgerTypeRebateReversal, DeltaMicro: -take, BalanceAfterMicro: w.BalanceMicro - take,
		RefID: refundNo, Note: fmt.Sprintf("Referral rebate of user #%d order %s taken back: refund %s", ord.UserID, ord.OrderNo, refundNo),
		CreatedAt: now,
	})
}

// endRefundedPlanTx takes back what the order of a succeeded full refund bought of its plan subscription, if that is
// still active. Renewed by other payments, the subscription loses the order's share of all it was paid of its days
// and period quota, and ends only when that leaves no time; paid by the order alone, it ends.
func (s *Store) endRefundedPlanTx(ctx context.Context, tx *sql.Tx, r *Refund, now time.Time) error {
	if r.CancelSubscriptionID == nil {
		return nil
	}
	var paid int64
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT amount_micro FROM commercial_orders WHERE order_no = ?`), r.OrderNo).Scan(&paid); err != nil {
		return err
	}
	q := `SELECT ` + subscriptionColumns + ` FROM commercial_user_subscriptions s WHERE s.id = ? AND s.status = ?`
	if s.dialect != "sqlite3" {
		q += ` FOR UPDATE`
	}
	sub, _, err := scanSubscription(tx.QueryRowContext(ctx, s.rebind(q), *r.CancelSubscriptionID, SubStatusActive))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if sub.PaidMicro > paid {
		bought := int64(sub.ExpiresAt.Sub(sub.StartedAt))
		if expires := sub.ExpiresAt.Add(-time.Duration(mulDiv(bought, paid, sub.PaidMicro))); expires.After(now) {
			// A capped period quota keeps a cap: what is left of it is at least 1, as paid < sub.PaidMicro.
			quota := sub.PeriodQuotaMicro - mulDiv(sub.PeriodQuotaMicro, paid, sub.PaidMicro)
			_, err := tx.ExecContext(ctx, s.rebind(`
				UPDATE commercial_user_subscriptions SET expires_at = ?, period_quota_micro = ?, paid_micro = ?, updated_at = ? WHERE id = ?
			`), expires, quota, sub.PaidMicro-paid, now, sub.ID)
			return err
		}
	}
	_, err = tx.ExecContext(ctx, s.rebind(`UPDATE commercial_user_subscriptions SET status = ?, updated_at = ? WHERE id = ?`),
		SubStatusCancelled, now, sub.ID)
	return err
}

func (s *Store) insertRefundTx(ctx context.Context, tx *sql.Tx, r *Refund, nextPoll time.Time) error {
	q := `INSERT INTO commercial_refunds
		(order_no, refund_no, provider, amount_micro, amount_cny_cents, amount_usd_cents, status, provider_refund_id,
		 reason, failure_reason, offline, wallet_deducted_micro, rebate_reversed_micro, rebate_shortfall_micro,
		 cancel_subscription_id, created_by, poll_attempts, next_poll_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?)`
	args := []any{
		r.OrderNo, r.RefundNo, r.Provider, r.AmountMicro, r.AmountCNYCents, r.AmountUSDCents, r.Status, r.ProviderRefundID,
		r.Reason, r.FailureReason, r.Offline, r.WalletDeductedMicro, r.RebateReversedMicro, r.RebateShortfallMicro,
		r.CancelSubscriptionID, r.CreatedBy, nextPoll, r.CreatedAt, r.UpdatedAt,
	}
	if s.dialect == "postgres" {
		return tx.QueryRowContext(ctx, s.rebind(q+" RETURNING id"), args...).Scan(&r.ID)
	}
	res, err := tx.ExecContext(ctx, s.rebind(q), args...)
	if err != nil {
		return err
	}
	r.ID, err = res.LastInsertId()
	return err
}

// CompleteRefund marks a pending refund succeeded, keeping providerRefundID when set, and takes back the plan a
// full refund of a plan order bought (see endRefundedPlanTx). It reports false, changing nothing, when the refund was not pending.
func (s *Store) CompleteRefund(ctx context.Context, refundNo, providerRefundID string) (*Refund, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_refunds
		SET status = ?, provider_refund_id = CASE WHEN ? <> '' THEN ? ELSE provider_refund_id END, updated_at = ?
		WHERE refund_no = ? AND status = ?
	`), RefundStatusSucceeded, providerRefundID, providerRefundID, now, refundNo, RefundStatusPending)
	if err != nil {
		return nil, false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		_ = tx.Rollback()
		if err != nil {
			return nil, false, err
		}
		r, err := s.GetRefund(ctx, refundNo)
		return r, false, err
	}
	r, err := s.getRefundQuery(ctx, tx, refundNo)
	if err != nil {
		return nil, false, err
	}
	if err := s.endRefundedPlanTx(ctx, tx, r, now); err != nil {
		return nil, false, err
	}
	return r, true, tx.Commit()
}

// NoteRefundID records the gateway's id of a pending refund.
func (s *Store) NoteRefundID(ctx context.Context, refundNo, providerRefundID string) error {
	if providerRefundID == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_refunds SET provider_refund_id = ?, updated_at = ? WHERE refund_no = ? AND status = ?
	`), providerRefundID, time.Now().UTC(), refundNo, RefundStatusPending)
	return err
}

// FailRefund marks a pending refund failed and undoes what BeginRefund booked: the order's refunded total
// and status, the buyer's deduction and the inviter's reversed rebate. It reports false, changing nothing,
// when the refund was not pending.
func (s *Store) FailRefund(ctx context.Context, refundNo, reason string) (*Refund, bool, error) {
	r, err := s.GetRefund(ctx, refundNo)
	if err != nil || r.Status != RefundStatusPending {
		return r, false, err
	}
	if utf8.RuneCountInString(reason) > 500 {
		reason = string([]rune(reason)[:500])
	}
	tx, err := s.db.BeginTx(ctx, s.readCommitted())
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	// The order row first, as in BeginRefund.
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE commercial_orders SET updated_at = ? WHERE order_no = ?`), now, r.OrderNo); err != nil {
		return nil, false, err
	}
	ord, err := s.getOrderQuery(ctx, tx, r.OrderNo)
	if err != nil {
		return nil, false, err
	}
	res, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_refunds SET status = ?, failure_reason = ?, updated_at = ? WHERE refund_no = ? AND status = ?
	`), RefundStatusFailed, reason, now, refundNo, RefundStatusPending)
	if err != nil {
		return nil, false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		_ = tx.Rollback()
		if err != nil {
			return nil, false, err
		}
		r, err := s.GetRefund(ctx, refundNo)
		return r, false, err
	}

	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_orders
		SET status = CASE WHEN refunded_micro - ? <= 0 THEN ? ELSE ? END,
		    refunded_micro = refunded_micro - ?, updated_at = ?
		WHERE order_no = ? AND refunded_micro >= ?
	`), r.AmountMicro, OrderStatusPaid, OrderStatusPartiallyRefunded, r.AmountMicro, now, r.OrderNo, r.AmountMicro); err != nil {
		return nil, false, err
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE commercial_wallets
		SET balance_micro = balance_micro + ?, total_recharged_micro = total_recharged_micro + ?, updated_at = ?
		WHERE user_id = ?
	`), r.WalletDeductedMicro, r.AmountMicro, now, ord.UserID); err != nil {
		return nil, false, err
	}
	w, err := s.getWalletTx(ctx, tx, ord.UserID)
	if err != nil {
		return nil, false, err
	}
	if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
		UserID: ord.UserID, EntryType: LedgerTypeRefund, DeltaMicro: r.WalletDeductedMicro, BalanceAfterMicro: w.BalanceMicro,
		Currency: ord.Currency, RefID: r.RefundNo, Note: fmt.Sprintf("Refund %s of order %s failed: deduction restored", r.RefundNo, r.OrderNo),
		CreatedAt: now,
	}); err != nil {
		return nil, false, err
	}

	if r.RebateReversedMicro > 0 {
		var inviterID int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT inviter_user_id FROM commercial_rebates WHERE order_id = ?`), ord.ID).Scan(&inviterID); err != nil {
			return nil, false, err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE commercial_wallets SET balance_micro = balance_micro + ?, total_bonus_micro = total_bonus_micro + ?, updated_at = ?
			WHERE user_id = ?
		`), r.RebateReversedMicro, r.RebateReversedMicro, now, inviterID); err != nil {
			return nil, false, err
		}
		inviter, err := s.getWalletTx(ctx, tx, inviterID)
		if err != nil {
			return nil, false, err
		}
		if err := s.insertLedgerTx(ctx, tx, LedgerEntry{
			UserID: inviterID, EntryType: LedgerTypeRebateReversal, DeltaMicro: r.RebateReversedMicro, BalanceAfterMicro: inviter.BalanceMicro,
			RefID: r.RefundNo, Note: fmt.Sprintf("Refund %s of order %s failed: referral rebate restored", r.RefundNo, r.OrderNo),
			CreatedAt: now,
		}); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	r, err = s.GetRefund(ctx, refundNo)
	return r, true, err
}

// refundPoll is a pending refund whose next gateway query is due.
type refundPoll struct {
	RefundNo string
	Attempts int
}

// DueRefundPolls lists up to limit pending refunds of the last refundPollWindow whose next query is due.
// EasyPay has no refund query: its pending refunds wait for an Owner.
func (s *Store) DueRefundPolls(ctx context.Context, now time.Time, limit int) ([]refundPoll, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT refund_no, poll_attempts FROM commercial_refunds
		WHERE status = ? AND provider NOT IN (?, ?) AND created_at > ? AND next_poll_at <= ?
		ORDER BY id LIMIT ?
	`), RefundStatusPending, "easypay", "sandbox", now.Add(-refundPollWindow), now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []refundPoll
	for rows.Next() {
		var p refundPoll
		if err := rows.Scan(&p.RefundNo, &p.Attempts); err != nil {
			return nil, err
		}
		due = append(due, p)
	}
	return due, rows.Err()
}

// ClaimRefundPoll takes query number attempts+1 of a refund for this replica and schedules the next. It
// reports false when another replica took it first or the refund is no longer pending.
func (s *Store) ClaimRefundPoll(ctx context.Context, refundNo string, attempts int, now time.Time) (bool, error) {
	next := now.Add(refundPollDelays[min(attempts+1, len(refundPollDelays)-1)])
	res, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_refunds SET poll_attempts = ?, next_poll_at = ?
		WHERE refund_no = ? AND poll_attempts = ? AND status = ?
	`), attempts+1, next, refundNo, attempts, RefundStatusPending)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
