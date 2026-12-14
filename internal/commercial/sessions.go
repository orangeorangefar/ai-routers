// 职责: 实现 JWT 会话吊销：记录吊销点，带 30 秒进程内缓存校验会话，并在改密、找回密码、退出所有设备和 Owner 强制下线时触发。
// 关联文件:
//   internal/server/biz/auth.go
//   internal/server/biz/user.go
//   internal/commercial/store_accounts.go
//   internal/commercial/handlers_accounts.go
//   internal/commercial/fx_module.go
// 注意事项:
//   按秒判定：auth_time 早于 revoked_before（向下取整到秒）的会话失效，与吊销同一秒登录的会话保留。
//   本进程吊销立即生效，其他副本最多晚一个缓存周期（30 秒）。
//   只在 commercial.enabled 时安装钩子；关闭时 JWT 校验和改密流程与上游完全一致。
//   快照在锁内重载，所有 JWT 请求都等它：重载不用触发请求自己的 ctx（客户端断开不能让重载失败），限时 2 秒；
//   首次加载失败后 1 秒内的请求直接拒绝，不再逐个查库。

package commercial

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

const (
	sessionRevocationTTL         = 30 * time.Second
	sessionRevocationLoadTimeout = 2 * time.Second
	sessionRevocationRetry       = time.Second // before the first snapshot loads, between attempts
)

// ErrSessionRevoked wraps biz.ErrInvalidJWT so the auth middleware answers 401.
var ErrSessionRevoked = fmt.Errorf("%w: session revoked", biz.ErrInvalidJWT)

// sessionRevocation ends the sessions that signed in before `before`, except the one whose auth_time is kept.
type sessionRevocation struct {
	before time.Time
	kept   int64 // unix auth_time of the session that survives; 0 for none
}

func (r sessionRevocation) revokes(authTime time.Time) bool {
	return authTime.Before(r.before) && (r.kept == 0 || authTime.Unix() != r.kept)
}

// revocationCache is a snapshot of the revocations that can still match a live token.
type revocationCache struct {
	mu       sync.Mutex
	loadedAt time.Time
	retryAt  time.Time // with no snapshot yet: when a failed load may be tried again
	loadErr  error     // why the last load failed, with no snapshot yet
	global   sessionRevocation
	users    map[int]sessionRevocation // nil until the first successful load
}

// installAccountHooks lets session revocation reject JWTs and react to password changes. Nothing is
// installed when commercial is disabled, so upstream auth behaves as before.
func installAccountHooks(cfg Config, svc *Service, auth *biz.AuthService) {
	if !cfg.Enabled {
		return
	}
	auth.SessionValidator = svc.ValidateSession
	auth.UserService.OnPasswordChanged = svc.HandlePasswordChanged
}

// ValidateSession is biz.AuthService.SessionValidator. Until the first snapshot loads it fails closed;
// after that a failed reload keeps the last snapshot for another period and raises an alert.
func (s *Service) ValidateSession(ctx context.Context, userID int, authTime time.Time) error {
	c := &s.acct.revocations
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); now.Sub(c.loadedAt) >= sessionRevocationTTL && !now.Before(c.retryAt) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionRevocationLoadTimeout)
		err := c.reload(loadCtx, s.store)
		cancel()
		switch {
		case err == nil:
		case c.users == nil:
			c.retryAt, c.loadErr = time.Now().Add(sessionRevocationRetry), err
		default:
			c.loadedAt = time.Now()
			log.Error(ctx, "using stale session revocations", log.Cause(err))
			s.Alerter().Notify(ctx, "session_revocations_stale", "reload", map[string]any{"error": err.Error()})
		}
	}
	if c.users == nil {
		return fmt.Errorf("load session revocations: %w", c.loadErr)
	}
	if c.global.revokes(authTime) || c.users[userID].revokes(authTime) {
		return ErrSessionRevoked
	}
	return nil
}

func (c *revocationCache) reload(ctx context.Context, store *Store) error {
	// Older revocations cannot match a live token: biz rejects sessions older than AdminSessionMaximum.
	rows, err := store.ListSessionRevocations(ctx, time.Now().Add(-biz.AdminSessionMaximum))
	if err != nil {
		return err
	}
	c.global, c.users = sessionRevocation{}, make(map[int]sessionRevocation, len(rows))
	for _, r := range rows {
		rev := sessionRevocation{before: r.RevokedBefore, kept: r.KeptAuthTime}
		if r.UserID == 0 {
			c.global = rev
		} else {
			c.users[r.UserID] = rev
		}
	}
	c.loadedAt = time.Now()
	return nil
}

// revokeSessions ends the sessions of userID (0: everyone) that signed in before the current second,
// except the one whose auth_time is keep (zero: none).
func (s *Service) revokeSessions(ctx context.Context, userID int, keep time.Time) error {
	var kept int64
	if !keep.IsZero() {
		kept = keep.Unix()
	}
	// auth_time has whole seconds, so the cut-off does too.
	if err := s.store.RevokeSessions(ctx, userID, time.Now().Truncate(time.Second), kept); err != nil {
		return err
	}
	c := &s.acct.revocations
	c.mu.Lock()
	c.loadedAt = time.Time{}
	c.mu.Unlock()
	return nil
}

// HandlePasswordChanged is biz.UserService.OnPasswordChanged: it ends the user's other sessions. A
// user who changed their own password stays signed in on the session that did it; a reset or an
// admin change ends every session.
func (s *Service) HandlePasswordChanged(ctx context.Context, userID int) {
	var keep time.Time
	if u, ok := contexts.GetUser(ctx); ok && u != nil && u.ID == userID {
		keep, _ = biz.SessionAuthTime(ctx)
	}
	if err := s.revokeSessions(ctx, userID, keep); err != nil {
		log.Error(ctx, "failed to revoke sessions after a password change", log.Int("user_id", userID), log.Cause(err))
		s.Alerter().Notify(ctx, "session_revoke_failed", "password_change", map[string]any{"user_id": userID, "error": err.Error()})
	}
}

// LogoutAllSessions signs userID out everywhere, the calling session included.
func (s *Service) LogoutAllSessions(ctx context.Context, userID int) error {
	if !s.cfg.Enabled {
		return ErrCommercialDisabled
	}
	return s.revokeSessions(ctx, userID, time.Time{})
}

// AdminRevokeUserSessions signs a user out everywhere.
func (s *Service) AdminRevokeUserSessions(ctx context.Context, userID int) error {
	if !s.cfg.Enabled {
		return ErrCommercialDisabled
	}
	exists, err := s.UserExists(ctx, userID)
	if err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if err := s.revokeSessions(ctx, userID, time.Time{}); err != nil {
		return err
	}
	s.Audit(ctx, "session.revoke_user", "user", strconv.Itoa(userID), nil)
	return nil
}

// AdminRevokeAllSessions signs every user out, the calling Owner included.
func (s *Service) AdminRevokeAllSessions(ctx context.Context) error {
	if !s.cfg.Enabled {
		return ErrCommercialDisabled
	}
	if err := s.revokeSessions(ctx, 0, time.Time{}); err != nil {
		return err
	}
	s.Audit(ctx, "session.revoke_all", "session", "all", nil)
	return nil
}
