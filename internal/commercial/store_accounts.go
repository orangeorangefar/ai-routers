// 职责: 定义账户线的建表迁移，以及邮箱验证码的签发与一次性校验、会话吊销记录的读写。
// 关联文件:
//   internal/commercial/migrations.go
//   internal/commercial/service_accounts.go
//   internal/commercial/sessions.go
// 注意事项:
//   只有 (email, purpose) 下最新的一条验证码有效，重新发送即作废旧码。
//   校验先用条件 UPDATE 占用一次 attempts 再比对，并发猜码也不会超过上限；库里只存 SHA-256(purpose:email:code)。
//   验证码行带邮箱和 IP：每次签发时顺带删除过期超过 7 天的行，注销账号时删除该邮箱的全部行。

package commercial

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"time"
)

func migrateEmailCodes(ctx context.Context, tx *sql.Tx, d dialect) error {
	// created_at is the first TIMESTAMP column: MySQL without explicit_defaults_for_timestamp would add
	// ON UPDATE CURRENT_TIMESTAMP to it, which must not hit expires_at.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_email_codes (
			id %s,
			email %s NOT NULL,
			purpose %s NOT NULL,
			code_hash %s NOT NULL,
			created_at TIMESTAMP NOT NULL,
			expires_at TIMESTAMP NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			consumed_at TIMESTAMP NULL,
			ip %s NOT NULL DEFAULT ''
		)`, d.autoIncPK(), d.varchar(255), d.varchar(32), d.varchar(64), d.varchar(64))); err != nil {
		return err
	}
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_email_codes_lookup", "commercial_email_codes", "email, purpose", false)
}

func emailCodeHash(email, purpose, code string) string {
	sum := sha256.Sum256([]byte(purpose + ":" + email + ":" + code))
	return hex.EncodeToString(sum[:])
}

// emailCodeRetention is how long a code row, with its email and IP, is kept after it expires.
const emailCodeRetention = 7 * 24 * time.Hour

// CreateEmailCode stores a new random 6-digit code for (email, purpose) and returns it. It also deletes the
// codes that expired more than emailCodeRetention ago.
func (s *Store) CreateEmailCode(ctx context.Context, email, purpose, ip string, ttl time.Duration) (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	code := fmt.Sprintf("%06d", n.Int64())
	now := time.Now().UTC()
	if _, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM commercial_email_codes WHERE expires_at < ?`), now.Add(-emailCodeRetention)); err != nil {
		return "", err
	}
	_, err = s.db.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_email_codes (email, purpose, code_hash, created_at, expires_at, attempts, ip)
		VALUES (?, ?, ?, ?, ?, 0, ?)
	`), email, purpose, emailCodeHash(email, purpose, code), now, now.Add(ttl), ip)
	if err != nil {
		return "", err
	}
	return code, nil
}

// ConsumeEmailCode checks code against the newest code for (email, purpose) and marks it used.
// Every check spends one attempt before comparing; a code allows at most maxAttempts checks.
func (s *Store) ConsumeEmailCode(ctx context.Context, email, purpose, code string, maxAttempts int) error {
	var (
		id         int64
		hash       string
		expiresAt  time.Time
		attempts   int
		consumedAt sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT id, code_hash, expires_at, attempts, consumed_at FROM commercial_email_codes
		WHERE email = ? AND purpose = ? ORDER BY id DESC LIMIT 1
	`), email, purpose).Scan(&id, &hash, &expiresAt, &attempts, &consumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidEmailCode
	}
	if err != nil {
		return err
	}
	if consumedAt.Valid || attempts >= maxAttempts || !expiresAt.After(time.Now()) {
		return ErrInvalidEmailCode
	}

	res, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_email_codes SET attempts = attempts + 1 WHERE id = ? AND attempts < ? AND consumed_at IS NULL
	`), id, maxAttempts)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrInvalidEmailCode
	}
	if subtle.ConstantTimeCompare([]byte(emailCodeHash(email, purpose, code)), []byte(hash)) != 1 {
		return ErrInvalidEmailCode
	}

	res, err = s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_email_codes SET consumed_at = ? WHERE id = ? AND consumed_at IS NULL
	`), time.Now().UTC(), id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrInvalidEmailCode
	}
	return nil
}

// DeleteEmailCodes deletes every code sent to email.
func (s *Store) DeleteEmailCodes(ctx context.Context, email string) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM commercial_email_codes WHERE email = ?`), email)
	return err
}

func migrateSessionRevocations(ctx context.Context, tx *sql.Tx, d dialect) error {
	// user_id 0 is the row for everyone. kept_auth_time is the unix auth_time of the one session that
	// survives the revocation (the one that changed the password), 0 for none.
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS commercial_session_revocations (
			user_id BIGINT NOT NULL PRIMARY KEY,
			updated_at TIMESTAMP NOT NULL,
			revoked_before TIMESTAMP NOT NULL,
			kept_auth_time BIGINT NOT NULL DEFAULT 0
		)`); err != nil {
		return err
	}
	return createIndexIfNotExists(ctx, tx, d, "idx_commercial_session_revocations_before", "commercial_session_revocations", "revoked_before", false)
}

type sessionRevocationRow struct {
	UserID        int
	RevokedBefore time.Time
	KeptAuthTime  int64
}

// RevokeSessions records that userID's sessions (userID 0: everyone's) that signed in before `before`
// are revoked, except the session whose auth_time is keptAuthTime. It replaces the previous record.
func (s *Store) RevokeSessions(ctx context.Context, userID int, before time.Time, keptAuthTime int64) error {
	const insert = `INSERT INTO commercial_session_revocations (user_id, updated_at, revoked_before, kept_auth_time) VALUES (?, ?, ?, ?)`
	query := s.rebind(insert + ` ON CONFLICT(user_id) DO UPDATE SET updated_at = excluded.updated_at,
		revoked_before = excluded.revoked_before, kept_auth_time = excluded.kept_auth_time`)
	if s.dialect == "mysql" {
		query = insert + ` ON DUPLICATE KEY UPDATE updated_at = VALUES(updated_at),
		revoked_before = VALUES(revoked_before), kept_auth_time = VALUES(kept_auth_time)`
	}
	_, err := s.db.ExecContext(ctx, query, userID, time.Now().UTC(), before.UTC(), keptAuthTime)
	return err
}

// ListSessionRevocations returns the revocations newer than since.
func (s *Store) ListSessionRevocations(ctx context.Context, since time.Time) ([]sessionRevocationRow, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT user_id, revoked_before, kept_auth_time FROM commercial_session_revocations WHERE revoked_before > ?
	`), since.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []sessionRevocationRow
	for rows.Next() {
		var r sessionRevocationRow
		if err := rows.Scan(&r.UserID, &r.RevokedBefore, &r.KeptAuthTime); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
