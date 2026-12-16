// 职责: 读写 commercial_settings 中以 JSON 整体保存的商业运行时设置。
// 关联文件:
//   internal/commercial/service_settings.go
//   internal/commercial/models.go

package commercial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const runtimeSettingsKey = "runtime_settings_v1"

func (s *Store) LoadRuntimeSettings(ctx context.Context) (*RuntimeSettings, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT setting_value FROM commercial_settings WHERE setting_key = ?`), runtimeSettingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rs RuntimeSettings
	if err := json.Unmarshal([]byte(raw), &rs); err != nil {
		return nil, err
	}
	return &rs, nil
}

func (s *Store) SaveRuntimeSettings(ctx context.Context, rs *RuntimeSettings) error {
	b, err := json.Marshal(rs)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	var query string
	switch s.dialect {
	case "mysql":
		query = `INSERT INTO commercial_settings (setting_key, setting_value, updated_at) VALUES (?, ?, ?)
			ON DUPLICATE KEY UPDATE setting_value = VALUES(setting_value), updated_at = VALUES(updated_at)`
	default:
		query = s.rebind(`INSERT INTO commercial_settings (setting_key, setting_value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(setting_key) DO UPDATE SET setting_value = excluded.setting_value, updated_at = excluded.updated_at`)
	}
	_, err = s.db.ExecContext(ctx, query, runtimeSettingsKey, string(b), now)
	return err
}
