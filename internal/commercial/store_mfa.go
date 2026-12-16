// 职责: 定义 commercial_user_mfa 建表迁移，以及两步验证记录的读取、开通、启用、消耗验证码与恢复码、替换恢复码和删除。
// 关联文件:
//   internal/commercial/service_mfa.go
//   internal/commercial/migrations.go
//   internal/commercial/totp.go
// 注意事项:
//   消耗验证码和恢复码都是条件更新：last_used_step 只能变大，恢复码按旧 JSON 比对，同一个码并发提交只有一个成功。
//   MySQL 的 RowsAffected 只数值真正变化的行；这里每个条件更新都会改动被比对的列，不受影响。

package commercial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// UserMFA is a user's TOTP enrollment. EnabledAt is nil while setup waits for the first code.
type UserMFA struct {
	UserID        int
	SecretEnc     string
	EnabledAt     *time.Time
	RecoveryCodes []recoveryCode
	recoveryJSON  string // the stored JSON, compared when a recovery code is consumed
	LastUsedStep  int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func migrateUserMFA(ctx context.Context, tx *sql.Tx, _ dialect) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS commercial_user_mfa (
		user_id BIGINT PRIMARY KEY,
		secret_enc TEXT NOT NULL,
		recovery_codes_json TEXT NOT NULL,
		last_used_step BIGINT NOT NULL DEFAULT 0,
		created_at TIMESTAMP NOT NULL,
		updated_at TIMESTAMP NOT NULL,
		enabled_at TIMESTAMP NULL
	)`)
	return err
}

// GetUserMFA returns ErrNotFound when the user never started setup.
func (s *Store) GetUserMFA(ctx context.Context, userID int) (*UserMFA, error) {
	var (
		m       UserMFA
		enabled sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT user_id, secret_enc, enabled_at, recovery_codes_json, last_used_step, created_at, updated_at
		FROM commercial_user_mfa WHERE user_id = ?
	`), userID).Scan(&m.UserID, &m.SecretEnc, &enabled, &m.recoveryJSON, &m.LastUsedStep, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if enabled.Valid {
		m.EnabledAt = &enabled.Time
	}
	if err := json.Unmarshal([]byte(m.recoveryJSON), &m.RecoveryCodes); err != nil {
		return nil, err
	}
	return &m, nil
}

// SaveUserMFASetup stores a new pending secret, replacing an earlier pending one. It returns false
// when the user has MFA enabled, which only disable may replace.
func (s *Store) SaveUserMFASetup(ctx context.Context, userID int, secretEnc string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_user_mfa SET secret_enc = ?, recovery_codes_json = '[]', last_used_step = 0, updated_at = ?
		WHERE user_id = ? AND enabled_at IS NULL
	`), secretEnc, now, userID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return n > 0, err
	}
	if _, err := s.GetUserMFA(ctx, userID); err == nil {
		return false, nil // the row exists, so it is enabled
	} else if !errors.Is(err, ErrNotFound) {
		return false, err
	}
	_, err = s.db.ExecContext(ctx, s.rebind(`
		INSERT INTO commercial_user_mfa (user_id, secret_enc, recovery_codes_json, last_used_step, created_at, updated_at)
		VALUES (?, ?, '[]', 0, ?, ?)
	`), userID, secretEnc, now, now)
	return err == nil, err
}

// EnableUserMFA turns a pending setup on, provided its secret is still secretEnc and step is fresh.
func (s *Store) EnableUserMFA(ctx context.Context, userID int, secretEnc string, step int64, codes []recoveryCode, now time.Time) (bool, error) {
	raw, err := json.Marshal(codes)
	if err != nil {
		return false, err
	}
	return affectedOne(s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_user_mfa SET enabled_at = ?, last_used_step = ?, recovery_codes_json = ?, updated_at = ?
		WHERE user_id = ? AND enabled_at IS NULL AND secret_enc = ? AND last_used_step < ?
	`), now, step, string(raw), now, userID, secretEnc, step))
}

// ConsumeTOTPStep records step as used; false means it, or a later one, was already used.
func (s *Store) ConsumeTOTPStep(ctx context.Context, userID int, step int64, now time.Time) (bool, error) {
	return affectedOne(s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_user_mfa SET last_used_step = ?, updated_at = ?
		WHERE user_id = ? AND enabled_at IS NOT NULL AND last_used_step < ?
	`), step, now, userID, step))
}

// ConsumeRecoveryCode stores codes, with one more marked used, unless m's codes changed since m was read.
func (s *Store) ConsumeRecoveryCode(ctx context.Context, m *UserMFA, codes []recoveryCode, now time.Time) (bool, error) {
	raw, err := json.Marshal(codes)
	if err != nil {
		return false, err
	}
	return affectedOne(s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_user_mfa SET recovery_codes_json = ?, updated_at = ?
		WHERE user_id = ? AND enabled_at IS NOT NULL AND recovery_codes_json = ?
	`), string(raw), now, m.UserID, m.recoveryJSON))
}

// ReplaceRecoveryCodes swaps in a new set of codes for an enabled user.
func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID int, codes []recoveryCode, now time.Time) (bool, error) {
	raw, err := json.Marshal(codes)
	if err != nil {
		return false, err
	}
	return affectedOne(s.db.ExecContext(ctx, s.rebind(`
		UPDATE commercial_user_mfa SET recovery_codes_json = ?, updated_at = ?
		WHERE user_id = ? AND enabled_at IS NOT NULL
	`), string(raw), now, userID))
}

// DeleteUserMFA removes the user's enrollment, enabled or pending, and reports whether there was one.
func (s *Store) DeleteUserMFA(ctx context.Context, userID int) (bool, error) {
	return affectedOne(s.db.ExecContext(ctx, s.rebind(`DELETE FROM commercial_user_mfa WHERE user_id = ?`), userID))
}

func affectedOne(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
