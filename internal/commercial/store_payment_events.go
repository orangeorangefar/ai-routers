// 职责: 定义 commercial_payment_events 建表迁移，以及支付事件（回调、查单、退款、人工操作）的写入与按订单号分页查询。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/handlers_orders.go
//   internal/commercial/migrations.go
// 注意事项:
//   detail_json 原样返回给管理端：只放渠道交易号、金额、状态和错误摘要，不能放密钥、证书或回调原文。
//   验签失败的回调 verified=false，order_no 是回调自称的订单号，未经验证。

package commercial

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// PaymentEvent records one interaction with a payment gateway about an order.
type PaymentEvent struct {
	ID        int64           `json:"id"`
	OrderNo   string          `json:"order_no"`
	Provider  string          `json:"provider"`
	EventType string          `json:"event_type"` // callback | query | sandbox_pay | close | manual | refund | refund_query
	Verified  bool            `json:"verified"`   // the gateway's answer was authenticated (signature or TLS call)
	Result    string          `json:"result"`     // credited | already_paid | unpaid | rejected | error | cancelled | failed | dispute | refunded | refund_pending | refund_failed
	Detail    json.RawMessage `json:"detail"`
	CreatedAt time.Time       `json:"created_at"`
}

func migratePaymentEvents(ctx context.Context, tx *sql.Tx, d dialect) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_payment_events (
			id %s,
			order_no %s NOT NULL DEFAULT '',
			provider %s NOT NULL,
			event_type %s NOT NULL,
			verified BOOLEAN NOT NULL DEFAULT FALSE,
			result %s NOT NULL,
			detail_json TEXT NOT NULL,
			created_at TIMESTAMP NOT NULL
		)`, d.autoIncPK(), d.varchar(64), d.varchar(64), d.varchar(32), d.varchar(32))); err != nil {
		return err
	}
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_payment_events_order", "commercial_payment_events", "order_no", false)
}

func (s *Store) InsertPaymentEvent(ctx context.Context, e *PaymentEvent) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_payment_events (order_no, provider, event_type, verified, result, detail_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`), e.OrderNo, e.Provider, e.EventType, e.Verified, e.Result, string(e.Detail), e.CreatedAt)
	return err
}

// ListPaymentEvents returns the newest events first; an empty orderNo lists the events of every order.
func (s *Store) ListPaymentEvents(ctx context.Context, orderNo string, limit, offset int) ([]PaymentEvent, int64, error) {
	where, args := "", []any{}
	if orderNo != "" {
		where, args = " WHERE order_no = ?", append(args, orderNo)
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_payment_events`+where), args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT id, order_no, provider, event_type, verified, result, detail_json, created_at
		FROM commercial_payment_events`+where+` ORDER BY id DESC LIMIT ? OFFSET ?
	`), append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	list := []PaymentEvent{}
	for rows.Next() {
		var e PaymentEvent
		var detail string
		if err := rows.Scan(&e.ID, &e.OrderNo, &e.Provider, &e.EventType, &e.Verified, &e.Result, &detail, &e.CreatedAt); err != nil {
			return nil, 0, err
		}
		e.Detail = json.RawMessage(detail)
		list = append(list, e)
	}
	return list, total, rows.Err()
}
