// 职责: 定义 commercial_audit_logs 建表迁移与审计记录的写入、按动作过滤的分页查询。
// 关联文件:
//   internal/commercial/service_audit.go
//   internal/commercial/handlers_audit.go
//   internal/commercial/migrations.go

package commercial

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// AuditLog is one admin write recorded by Service.Audit.
type AuditLog struct {
	ID          int64           `json:"id"`
	ActorUserID int             `json:"actor_user_id"`
	Action      string          `json:"action"`
	TargetType  string          `json:"target_type"`
	TargetID    string          `json:"target_id"`
	Detail      json.RawMessage `json:"detail"`
	IP          string          `json:"ip"`
	CreatedAt   time.Time       `json:"created_at"`
}

func migrateAuditLogs(ctx context.Context, tx *sql.Tx, d dialect) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_audit_logs (
			id %s,
			actor_user_id BIGINT NOT NULL DEFAULT 0,
			action %s NOT NULL,
			target_type %s NOT NULL DEFAULT '',
			target_id %s NOT NULL DEFAULT '',
			detail_json TEXT NOT NULL,
			ip %s NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL
		)`, d.autoIncPK(), d.varchar(64), d.varchar(64), d.varchar(128), d.varchar(64))); err != nil {
		return err
	}
	if err := createIndexIfNotExists(ctx, tx, d, "idx_commercial_audit_created", "commercial_audit_logs", "created_at", false); err != nil {
		return err
	}
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_audit_action", "commercial_audit_logs", "action, created_at", false)
}

func (s *Store) InsertAuditLog(ctx context.Context, e *AuditLog) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_audit_logs (actor_user_id, action, target_type, target_id, detail_json, ip, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`), e.ActorUserID, e.Action, e.TargetType, e.TargetID, string(e.Detail), e.IP, e.CreatedAt)
	return err
}

// ListAuditLogs returns the newest entries first; an empty action matches all actions.
func (s *Store) ListAuditLogs(ctx context.Context, action string, limit, offset int) ([]AuditLog, int64, error) {
	return s.ListAuditLogsRange(ctx, action, nil, nil, limit, offset)
}

// ListAuditLogsRange returns the newest entries first, optionally filtered by action and [from, to) in UTC.
func (s *Store) ListAuditLogsRange(ctx context.Context, action string, from, to *time.Time, limit, offset int) ([]AuditLog, int64, error) {
	var (
		clauses []string
		args    []any
	)
	if action != "" {
		clauses = append(clauses, "action = ?")
		args = append(args, action)
	}
	if from != nil {
		clauses = append(clauses, "created_at >= ?")
		args = append(args, from.UTC())
	}
	if to != nil {
		clauses = append(clauses, "created_at < ?")
		args = append(args, to.UTC())
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM commercial_audit_logs`+where), args...).Scan(&total); err != nil { //nolint:gosec // static predicate clauses with bound parameters
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT id, actor_user_id, action, target_type, target_id, detail_json, ip, created_at
		FROM commercial_audit_logs`+where+` ORDER BY id DESC LIMIT ? OFFSET ?
	`), append(args, limit, offset)...) //nolint:gosec // static predicate clauses with bound parameters
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []AuditLog
	for rows.Next() {
		var e AuditLog
		var detail string
		if err := rows.Scan(&e.ID, &e.ActorUserID, &e.Action, &e.TargetType, &e.TargetID, &detail, &e.IP, &e.CreatedAt); err != nil {
			return nil, 0, err
		}
		e.Detail = json.RawMessage(detail)
		list = append(list, e)
	}
	return list, total, rows.Err()
}
