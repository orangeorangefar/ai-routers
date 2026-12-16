// 职责: 实现 JWT 会话吊销：记录吊销点，带 30 秒进程内缓存校验会话，并在改密、找回密码、退出所有设备和 Owner 强制下线时触发。
// 关联文件:
//   internal/server/biz/auth.go
//   internal/server/biz/user.go
//   internal/commercial/store_accounts.go
//   internal/commercial/handlers_accounts.go
//   internal/commercial/fx_module.go
// 注意事项:
//   按秒判定：auth_time 早于 revoked_before（向下取整到秒）的会话失效；与吊销同一秒内签发的会话保留，以免改密/重置后同一秒内重新登录立即被拒。
//   本进程吊销立即生效，其他副本最多晚一个缓存周期（30 秒）。
//   只在 commercial.enabled 时安装钩子；关闭时 JWT 校验和改密流程与上游完全一致。
//   快照用 RWMutex 读、锁外 singleflight 合并重载，避免并发 JWT 校验相互阻塞；用单调代次（gen）防止旧重载覆盖刚写入的吊销。

package commercial

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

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
	mu       sync.RWMutex
	sf       singleflight.Group
	gen      uint64
	loadedAt time.Time
	retryAt  time.Time // with no snapshot yet: when a failed load may be tried again
	loadErr  error     // why the last load failed, with no snapshot yet
	global   sessionRevocation
	users    map[int]sessionRevocation // nil until the first successful load
}

type revocationSnapshot struct {
	gen    uint64
	global sessionRevocation
	users  map[int]sessionRevocation
}

// installAccountHooks lets session revocation reject JWTs and react to password changes and deactivation.
// Nothing is installed when commercial is disabled, so upstream auth behaves as before.
func installAccountHooks(cfg Config, svc *Service, auth *biz.AuthService) {
	if !cfg.Enabled {
		return
	}
	auth.SessionValidator = svc.ValidateSession
	auth.UserService.OnPasswordChanged = svc.HandlePasswordChanged
	auth.UserService.OnUserDeactivated = svc.HandleUserDeactivated
}

// ValidateSession is biz.AuthService.SessionValidator. Until the first snapshot loads it fails closed;
// after that a failed reload keeps the last snapshot for another period and raises an alert.
func (s *Service) ValidateSession(ctx context.Context, userID int, authTime time.Time) error {
	c := &s.acct.revocations
	now := time.Now()
	c.mu.RLock()
	needReload := now.Sub(c.loadedAt) >= sessionRevocationTTL && !now.Before(c.retryAt)
	users, global, loadErr := c.users, c.global, c.loadErr
	c.mu.RUnlock()

	const maxReloadAttempts = 3
	for attempt := range maxReloadAttempts {
		if !needReload {
			break
		}
		v, err, shared := c.sf.Do("reload", func() (any, error) {
			c.mu.RLock()
			loadGen := c.gen
			c.mu.RUnlock()
			loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionRevocationLoadTimeout)
			defer cancel()
			snap, loadErr := loadRevocationSnapshot(loadCtx, s.store)
			snap.gen = loadGen
			return snap, loadErr
		})
		retryStaleGen := false
		c.mu.Lock()
		switch {
		case err == nil:
			snap, ok := v.(revocationSnapshot)
			if ok && c.gen == snap.gen {
				c.global, c.users = snap.global, snap.users
				c.loadedAt = time.Now()
				c.loadErr = nil
			} else if attempt+1 < maxReloadAttempts {
				retryStaleGen = true
			} else {
				c.mu.Unlock()
				return fmt.Errorf("load session revocations: concurrent invalidation")
			}
		case c.users == nil:
			c.retryAt, c.loadErr = time.Now().Add(sessionRevocationRetry), err
		default:
			if snap, ok := v.(revocationSnapshot); !ok || c.gen == snap.gen {
				c.loadedAt = time.Now()
			}
			if !shared {
				log.Error(ctx, "using stale session revocations", log.Cause(err))
				s.Alerter().Notify(ctx, "session_revocations_stale", "reload", map[string]any{"error": err.Error()})
			}
		}
		users, global, loadErr = c.users, c.global, c.loadErr
		c.mu.Unlock()
		if !retryStaleGen {
			break
		}
	}
	if users == nil {
		if loadErr == nil {
			loadErr = fmt.Errorf("snapshot unavailable")
		}
		return fmt.Errorf("load session revocations: %w", loadErr)
	}
	if global.revokes(authTime) || users[userID].revokes(authTime) {
		return ErrSessionRevoked
	}
	return nil
}

func loadRevocationSnapshot(ctx context.Context, store *Store) (revocationSnapshot, error) {
	// Older revocations cannot match a live token: biz rejects sessions older than AdminSessionMaximum.
	rows, err := store.ListSessionRevocations(ctx, time.Now().Add(-biz.AdminSessionMaximum))
	if err != nil {
		return revocationSnapshot{}, err
	}
	snap := revocationSnapshot{users: make(map[int]sessionRevocation, len(rows))}
	for _, r := range rows {
		rev := sessionRevocation{before: r.RevokedBefore, kept: r.KeptAuthTime}
		if r.UserID == 0 {
			snap.global = rev
		} else {
			snap.users[r.UserID] = rev
		}
	}
	return snap, nil
}

// revokeSessions ends the sessions of userID (0: everyone) that signed in before the cut-off,
// except the one whose auth_time is keep (zero: none, including sessions created in the current second).
func (s *Service) revokeSessions(ctx context.Context, userID int, keep time.Time) error {
	var kept int64
	// auth_time has whole seconds, so the cut-off truncates to the current second so a fresh sign-in
	// immediately after a password reset (within the same second) is not rejected.
	cutoff := time.Now().Truncate(time.Second)
	if !keep.IsZero() {
		kept = keep.Unix()
	}
	if err := s.store.RevokeSessions(ctx, userID, cutoff, kept); err != nil {
		return err
	}
	c := &s.acct.revocations
	c.mu.Lock()
	c.gen++
	c.loadedAt = time.Time{}
	c.sf.Forget("reload")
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
	s.CancelUserStreams(userID)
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
	s.CancelAllStreams()
	s.Audit(ctx, "session.revoke_all", "session", "all", nil)
	return nil
}
