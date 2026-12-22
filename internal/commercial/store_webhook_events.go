// 职责: 定义 commercial_webhook_events 建表迁移，并记下已处理的渠道回调事件 ID，让同一事件只处理一次。
// 关联文件:
//   internal/commercial/service_orders.go
//   internal/commercial/migrations.go
// 遵循的 Rules:
//   .agents/rules/database-indexes.md
// 注意事项:
//   事件处理成功之后才记下：处理失败时渠道重发还会再处理。并发的重复投递可能都处理，靠核销、置失败、退款同步各自幂等兜底。

package commercial

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// migrateWebhookEvents creates the table of applied gateway events.
// ponytail: rows are never pruned, about one per paid order; delete those older than a few days (Stripe
// resends an event for up to 3) when the table grows large.
func migrateWebhookEvents(ctx context.Context, tx *sql.Tx, d dialect) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_webhook_events (
			id %s,
			provider %s NOT NULL,
			event_id %s NOT NULL,
			event_type %s NOT NULL,
			created_at TIMESTAMP NOT NULL
		)`, d.autoIncPK(), d.varchar(32), d.varchar(255), d.varchar(128))); err != nil {
		return err
	}
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_webhook_events_event", "commercial_webhook_events", "provider, event_id", true)
}

// WebhookEventSeen reports whether the gateway's event was applied before.
func (s *Store) WebhookEventSeen(ctx context.Context, provider, eventID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_webhook_events WHERE provider = ? AND event_id = ?`),
		provider, eventID).Scan(&n)
	return n > 0, err
}

// MarkWebhookEvent records the gateway's event as applied; recording it again is a no-op.
func (s *Store) MarkWebhookEvent(ctx context.Context, provider, eventID, eventType string) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO commercial_webhook_events (provider, event_id, event_type, created_at) VALUES (?, ?, ?, ?)`),
		provider, eventID, eventType, time.Now().UTC())
	if err != nil {
		if seen, seenErr := s.WebhookEventSeen(ctx, provider, eventID); seenErr == nil && seen {
			return nil // a repeat delivery applied at the same time recorded it first
		}
	}
	return err
}
