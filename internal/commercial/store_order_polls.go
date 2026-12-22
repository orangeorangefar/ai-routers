// 职责: 记录订单查单轮询的次数与下次时间，按退避节奏挑出到期要查单的订单，并逐单认领以免多副本重复查单。
// 关联文件:
//   internal/commercial/service_order_jobs.go
//   internal/commercial/store_orders.go
//   internal/commercial/migrations.go
// 注意事项:
//   认领是带 poll_attempts 旧值条件的 UPDATE，影响 1 行才算本副本拿到这一次查单；查单本身不在事务里。

package commercial

import (
	"context"
	"database/sql"
	"time"
)

// orderPollDelays are the waits before each poll of an unpaid order: the first a minute after it is
// placed, the last repeating until orderPollWindow is over.
var orderPollDelays = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute}

const orderPollWindow = 2 * time.Hour

func migrateOrderPolls(ctx context.Context, tx *sql.Tx, d dialect) error {
	if err := addColumnIfNotExists(ctx, tx, d, "commercial_orders", "poll_attempts",
		map[dialect]string{anyDialect: "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	return addColumnIfNotExists(ctx, tx, d, "commercial_orders", "next_poll_at", map[dialect]string{anyDialect: "TIMESTAMP NULL"})
}

// orderPoll is an order whose next gateway query is due, with the polls done so far.
type orderPoll struct {
	OrderNo  string
	Attempts int
}

// DueOrderPolls lists up to limit unpaid (pending, expired or cancelled) orders handed to a real gateway in
// the last orderPollWindow whose next poll is due. Cancelled ones too: some gateways cannot close an order.
func (s *Store) DueOrderPolls(ctx context.Context, now time.Time, limit int) ([]orderPoll, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT order_no, poll_attempts FROM commercial_orders
		WHERE status IN (?, ?, ?) AND provider NOT IN (?, ?) AND created_at > ? AND (pay_url <> '' OR qr_code <> '')
		  AND (next_poll_at <= ? OR (next_poll_at IS NULL AND created_at <= ?))
		ORDER BY id LIMIT ?
	`), OrderStatusPending, OrderStatusExpired, OrderStatusCancelled, "sandbox", "nowpayments", now.Add(-orderPollWindow), now, now.Add(-orderPollDelays[0]), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []orderPoll
	for rows.Next() {
		var p orderPoll
		if err := rows.Scan(&p.OrderNo, &p.Attempts); err != nil {
			return nil, err
		}
		due = append(due, p)
	}
	return due, rows.Err()
}

// ClaimOrderPoll takes poll number attempts+1 of an order for this replica and schedules the one after.
// It reports false when another replica took it first or the order got paid meanwhile.
func (s *Store) ClaimOrderPoll(ctx context.Context, orderNo string, attempts int, now time.Time) (bool, error) {
	next := now.Add(orderPollDelays[min(attempts+1, len(orderPollDelays)-1)])
	res, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_orders SET poll_attempts = ?, next_poll_at = ?
		WHERE order_no = ? AND poll_attempts = ? AND status IN (?, ?, ?)
	`), attempts+1, next, orderNo, attempts, OrderStatusPending, OrderStatusExpired, OrderStatusCancelled)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
