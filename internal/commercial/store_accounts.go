// 职责: 定义账户线的建表迁移，以及邮箱验证码的签发与一次性校验。
// 关联文件:
//   internal/commercial/migrations.go
//   internal/commercial/service_accounts.go
// 注意事项:
//   只有 (email, purpose) 下最新的一条验证码有效，重新发送即作废旧码。
//   校验先用条件 UPDATE 占用一次 attempts 再比对，并发猜码也不会超过上限；库里只存 SHA-256(purpose:email:code)。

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

// CreateEmailCode stores a new random 6-digit code for (email, purpose) and returns it.
func (s *Store) CreateEmailCode(ctx context.Context, email, purpose, ip string, ttl time.Duration) (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	code := fmt.Sprintf("%06d", n.Int64())
	now := time.Now().UTC()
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
