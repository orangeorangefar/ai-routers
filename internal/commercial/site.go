// 职责: 实现页脚站点信息（客服链接与邮箱、ICP 与公安备案号）与站内公告：公告表迁移与增删改查（管理端写操作记审计），以及公开接口返回站点信息和当前生效的公告。
// 关联文件:
//   internal/commercial/handlers_accounts.go
//   internal/commercial/service_settings.go
//   internal/commercial/service_audit.go
//   internal/commercial/migrations.go
// 注意事项:
//   GET /commercial/public/site 无需登录、每次打开页面都会调用：生效公告在进程内缓存 10 秒，本进程的写操作立即失效，其他副本最多晚 10 秒。
//   starts_at、ends_at 必须早于 2038-01-19：MySQL 的 TIMESTAMP 列存不下更晚的时间。
//   标题与正文按纯文本或 Markdown 原样返回，前端不能当 HTML 渲染。

package commercial

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

const (
	AnnouncementInfo     = "info"
	AnnouncementWarning  = "warning"
	AnnouncementCritical = "critical"

	announcementCacheTTL  = 10 * time.Second
	announcementPublicMax = 20
	announcementTitleMax  = 200
	announcementBodyMax   = 10_000
	siteFilingNumberMax   = 64
)

// mysqlTimestampLimit is the first instant a MySQL TIMESTAMP column cannot hold.
var mysqlTimestampLimit = time.Date(2038, 1, 19, 0, 0, 0, 0, time.UTC)

// Announcement is a bilingual notice for the announcement bar, shown while enabled and inside its
// optional [starts_at, ends_at) window.
type Announcement struct {
	ID        int64      `json:"id"`
	TitleZh   string     `json:"title_zh"`
	TitleEn   string     `json:"title_en"`
	BodyZh    string     `json:"body_zh"`
	BodyEn    string     `json:"body_en"`
	Level     string     `json:"level"` // info | warning | critical
	Pinned    bool       `json:"pinned"`
	StartsAt  *time.Time `json:"starts_at"`
	EndsAt    *time.Time `json:"ends_at"`
	Enabled   bool       `json:"enabled"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// PublicSiteInfo is returned by GET /commercial/public/site for the footer and the announcement bar.
// Unset fields are left out.
type PublicSiteInfo struct {
	SupportURL         string         `json:"support_url,omitempty"`
	SupportEmail       string         `json:"support_email,omitempty"`
	ICPNumber          string         `json:"icp_number,omitempty"`
	PoliceRecordNumber string         `json:"police_record_number,omitempty"`
	PoliceRecordURL    string         `json:"police_record_url,omitempty"`
	Announcements      []Announcement `json:"announcements"`
}

type announcementCache struct {
	mu       sync.Mutex
	loadedAt time.Time
	items    []Announcement // nil until loaded or after a write
}

func migrateAnnouncements(ctx context.Context, tx *sql.Tx, d dialect) error {
	// updated_at is the first TIMESTAMP column: MySQL without explicit_defaults_for_timestamp adds
	// ON UPDATE CURRENT_TIMESTAMP to it, which must not hit created_at or the display window.
	_, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS commercial_announcements (
			id %s,
			updated_at TIMESTAMP NOT NULL,
			created_at TIMESTAMP NOT NULL,
			title_zh %s NOT NULL,
			title_en %s NOT NULL,
			body_zh TEXT NOT NULL,
			body_en TEXT NOT NULL,
			level %s NOT NULL,
			starts_at TIMESTAMP NULL,
			ends_at TIMESTAMP NULL,
			enabled BOOLEAN NOT NULL
		)`, d.autoIncPK(), d.varchar(255), d.varchar(255), d.varchar(16)))
	return err
}

// normalizeSiteInfo trims the footer settings and rejects values the footer cannot link to.
func normalizeSiteInfo(rs *RuntimeSettings) error {
	for _, f := range []*string{&rs.SupportEmail, &rs.SupportURL, &rs.ICPNumber, &rs.PoliceRecordNumber, &rs.PoliceRecordURL} {
		*f = strings.TrimSpace(*f)
	}
	if rs.SupportEmail != "" {
		if a, err := mail.ParseAddress(rs.SupportEmail); err != nil || a.Address != rs.SupportEmail {
			return errors.New("support_email must be a plain email address such as help@example.com")
		}
	}
	for _, u := range []struct{ name, value string }{{"support_url", rs.SupportURL}, {"police_record_url", rs.PoliceRecordURL}} {
		if err := validateOptionalHTTPURL(u.value, false); err != nil {
			return fmt.Errorf("invalid %s: %w", u.name, err)
		}
	}
	for _, n := range []struct{ name, value string }{{"icp_number", rs.ICPNumber}, {"police_record_number", rs.PoliceRecordNumber}} {
		if utf8.RuneCountInString(n.value) > siteFilingNumberMax {
			return fmt.Errorf("%s must be at most %d characters", n.name, siteFilingNumberMax)
		}
	}
	return nil
}

func normalizeAnnouncement(a *Announcement) error {
	a.TitleZh, a.TitleEn = strings.TrimSpace(a.TitleZh), strings.TrimSpace(a.TitleEn)
	a.BodyZh, a.BodyEn = strings.TrimSpace(a.BodyZh), strings.TrimSpace(a.BodyEn)
	a.Level = strings.ToLower(strings.TrimSpace(a.Level))
	switch {
	case a.TitleZh == "" && a.TitleEn == "":
		return fmt.Errorf("%w: title_zh or title_en is required", ErrInvalidInput)
	case utf8.RuneCountInString(a.TitleZh) > announcementTitleMax || utf8.RuneCountInString(a.TitleEn) > announcementTitleMax:
		return fmt.Errorf("%w: titles must be at most %d characters", ErrInvalidInput, announcementTitleMax)
	case utf8.RuneCountInString(a.BodyZh) > announcementBodyMax || utf8.RuneCountInString(a.BodyEn) > announcementBodyMax:
		return fmt.Errorf("%w: bodies must be at most %d characters", ErrInvalidInput, announcementBodyMax)
	}
	switch a.Level {
	case "":
		a.Level = AnnouncementInfo
	case AnnouncementInfo, AnnouncementWarning, AnnouncementCritical:
	default:
		return fmt.Errorf("%w: level must be info, warning or critical", ErrInvalidInput)
	}
	for _, t := range []*time.Time{a.StartsAt, a.EndsAt} {
		if t != nil {
			*t = t.UTC()
			if !t.Before(mysqlTimestampLimit) || t.Year() < 1971 {
				return fmt.Errorf("%w: starts_at and ends_at must be between 1971 and 2038-01-18", ErrInvalidInput)
			}
		}
	}
	if a.StartsAt != nil && a.EndsAt != nil && !a.EndsAt.After(*a.StartsAt) {
		return fmt.Errorf("%w: ends_at must be after starts_at", ErrInvalidInput)
	}
	return nil
}

const announcementColumns = `id, title_zh, title_en, body_zh, body_en, level, pinned, starts_at, ends_at, enabled, created_at, updated_at`

func migrateAnnouncementPinned(ctx context.Context, tx *sql.Tx, d dialect) error {
	return addColumnIfNotExists(ctx, tx, d, "commercial_announcements", "pinned", map[dialect]string{
		anyDialect: "BOOLEAN NOT NULL DEFAULT FALSE",
	})
}

func (s *Store) queryAnnouncements(ctx context.Context, tail string, args ...any) ([]Announcement, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT `+announcementColumns+` FROM commercial_announcements `+tail), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Announcement{}
	for rows.Next() {
		var (
			a            Announcement
			starts, ends sql.NullTime
		)
		if err := rows.Scan(&a.ID, &a.TitleZh, &a.TitleEn, &a.BodyZh, &a.BodyEn, &a.Level, &a.Pinned, &starts, &ends,
			&a.Enabled, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		if starts.Valid {
			a.StartsAt = &starts.Time
		}
		if ends.Valid {
			a.EndsAt = &ends.Time
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListAnnouncements pages through every announcement, newest first.
func (s *Store) ListAnnouncements(ctx context.Context, limit, offset int) ([]Announcement, int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM commercial_announcements`).Scan(&total); err != nil {
		return nil, 0, err
	}
	items, err := s.queryAnnouncements(ctx, `ORDER BY pinned DESC, id DESC LIMIT ? OFFSET ?`, limit, offset)
	return items, total, err
}

// ListActiveAnnouncements returns the enabled announcements whose window contains now, newest first.
func (s *Store) ListActiveAnnouncements(ctx context.Context, now time.Time) ([]Announcement, error) {
	return s.queryAnnouncements(ctx, `WHERE enabled = TRUE AND (starts_at IS NULL OR starts_at <= ?)
		AND (ends_at IS NULL OR ends_at > ?) ORDER BY pinned DESC, id DESC LIMIT ?`, now, now, announcementPublicMax)
}

func (s *Store) GetAnnouncement(ctx context.Context, id int64) (*Announcement, error) {
	items, err := s.queryAnnouncements(ctx, `WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, ErrNotFound
	}
	return &items[0], nil
}

func (s *Store) CreateAnnouncement(ctx context.Context, a Announcement) (*Announcement, error) {
	now := time.Now().UTC()
	const insert = `INSERT INTO commercial_announcements
		(updated_at, created_at, title_zh, title_en, body_zh, body_en, level, pinned, starts_at, ends_at, enabled)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	args := []any{now, now, a.TitleZh, a.TitleEn, a.BodyZh, a.BodyEn, a.Level, a.Pinned, a.StartsAt, a.EndsAt, a.Enabled}
	var id int64
	if s.dialect == "postgres" {
		if err := s.db.QueryRowContext(ctx, s.rebind(insert+` RETURNING id`), args...).Scan(&id); err != nil {
			return nil, err
		}
	} else {
		res, err := s.db.ExecContext(ctx, insert, args...)
		if err != nil {
			return nil, err
		}
		if id, err = res.LastInsertId(); err != nil {
			return nil, err
		}
	}
	return s.GetAnnouncement(ctx, id)
}

// UpdateAnnouncement replaces every editable field of announcement a.ID.
func (s *Store) UpdateAnnouncement(ctx context.Context, a Announcement) (*Announcement, error) {
	// MySQL reports 0 affected rows for an unchanged row, so existence comes from reading it back.
	if _, err := s.db.ExecContext(ctx, s.rebind(`UPDATE commercial_announcements SET updated_at = ?, title_zh = ?,
		title_en = ?, body_zh = ?, body_en = ?, level = ?, pinned = ?, starts_at = ?, ends_at = ?, enabled = ? WHERE id = ?`),
		time.Now().UTC(), a.TitleZh, a.TitleEn, a.BodyZh, a.BodyEn, a.Level, a.Pinned, a.StartsAt, a.EndsAt, a.Enabled, a.ID); err != nil {
		return nil, err
	}
	return s.GetAnnouncement(ctx, a.ID)
}

func (s *Store) DeleteAnnouncement(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM commercial_announcements WHERE id = ?`), id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetPublicSite returns the footer settings and the announcements to show now.
func (s *Service) GetPublicSite(ctx context.Context) (*PublicSiteInfo, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	items, err := s.activeAnnouncements(ctx)
	if err != nil {
		return nil, err
	}
	return &PublicSiteInfo{
		SupportURL:         rs.SupportURL,
		SupportEmail:       rs.SupportEmail,
		ICPNumber:          rs.ICPNumber,
		PoliceRecordNumber: rs.PoliceRecordNumber,
		PoliceRecordURL:    rs.PoliceRecordURL,
		Announcements:      items,
	}, nil
}

func (s *Service) activeAnnouncements(ctx context.Context) ([]Announcement, error) {
	c := &s.acct.announcements
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items != nil && time.Since(c.loadedAt) < announcementCacheTTL {
		return c.items, nil
	}
	items, err := s.store.ListActiveAnnouncements(ctx, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	c.items, c.loadedAt = items, time.Now()
	return items, nil
}

func (s *Service) forgetAnnouncements() {
	c := &s.acct.announcements
	c.mu.Lock()
	c.items = nil
	c.mu.Unlock()
}

func (s *Service) CreateAnnouncement(ctx context.Context, a Announcement) (*Announcement, error) {
	if err := normalizeAnnouncement(&a); err != nil {
		return nil, err
	}
	created, err := s.store.CreateAnnouncement(ctx, a)
	if err != nil {
		return nil, err
	}
	s.forgetAnnouncements()
	s.Audit(ctx, "announcement.create", "announcement", strconv.FormatInt(created.ID, 10), nil)
	return created, nil
}

func (s *Service) UpdateAnnouncement(ctx context.Context, id int64, a Announcement) (*Announcement, error) {
	if err := normalizeAnnouncement(&a); err != nil {
		return nil, err
	}
	before, err := s.store.GetAnnouncement(ctx, id)
	if err != nil {
		return nil, err
	}
	a.ID = id
	updated, err := s.store.UpdateAnnouncement(ctx, a)
	if err != nil {
		return nil, err
	}
	s.forgetAnnouncements()
	changed := slices.DeleteFunc(changedKeys(before, updated), func(k string) bool { return k == "updated_at" })
	s.Audit(ctx, "announcement.update", "announcement", strconv.FormatInt(id, 10), map[string]any{"changed_keys": changed})
	return updated, nil
}

func (s *Service) DeleteAnnouncement(ctx context.Context, id int64) error {
	if err := s.store.DeleteAnnouncement(ctx, id); err != nil {
		return err
	}
	s.forgetAnnouncements()
	s.Audit(ctx, "announcement.delete", "announcement", strconv.FormatInt(id, 10), nil)
	return nil
}

func (h *Handlers) GetPublicSite(c *gin.Context) {
	info, err := h.svc.GetPublicSite(c.Request.Context())
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, info)
}

func (h *Handlers) AdminListAnnouncements(c *gin.Context) {
	limit, offset := parsePage(c)
	items, total, err := h.svc.Store().ListAnnouncements(c.Request.Context(), limit, offset)
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

// bindAnnouncement reads the announcement body; the server sets id and the timestamps.
func bindAnnouncement(c *gin.Context) (Announcement, bool) {
	var a Announcement
	if err := c.ShouldBindJSON(&a); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "invalid_input"})
		return a, false
	}
	return a, true
}

func announcementID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid announcement id", "code": "invalid_input"})
		return 0, false
	}
	return id, true
}

func (h *Handlers) AdminCreateAnnouncement(c *gin.Context) {
	a, ok := bindAnnouncement(c)
	if !ok {
		return
	}
	created, err := h.svc.CreateAnnouncement(c.Request.Context(), a)
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusCreated, created)
}

func (h *Handlers) AdminUpdateAnnouncement(c *gin.Context) {
	id, ok := announcementID(c)
	if !ok {
		return
	}
	a, ok := bindAnnouncement(c)
	if !ok {
		return
	}
	updated, err := h.svc.UpdateAnnouncement(c.Request.Context(), id, a)
	if err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

func (h *Handlers) AdminDeleteAnnouncement(c *gin.Context) {
	id, ok := announcementID(c)
	if !ok {
		return
	}
	if err := h.svc.DeleteAnnouncement(c.Request.Context(), id); err != nil {
		writeAccountError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
