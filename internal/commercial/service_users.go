// 职责: 为商业层查询 AxonHub 用户：批量补充邮箱、校验用户存在，以及带缓存地解析 API Key 的计费用户及其账户状态。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/service_wallet.go
//   internal/commercial/service_orders.go
// 注意事项:
//   resolveKeyPayer 按 APIKey ID 缓存 60 秒，满 10000 条时整表清空；Key 创建者不存在时回落到项目 Owner。
//   缓存里带着付款人是否 activated：管理员停用账户后，它的 Key 最多再用 60 秒。
//   查询出错时返回错误、不回落也不缓存：回落到属于系统 Owner 的项目会让请求被豁免计费。

package commercial

import (
	"context"
	"fmt"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
)

type cachedOwner struct {
	keyPayer

	expiresAt time.Time
}

// keyPayer is who pays for the requests of an API key.
type keyPayer struct {
	userID  int
	isOwner bool
	active  bool // the account is activated; upstream API key auth does not check it
}

func (s *Service) lookupEmails(ctx context.Context, userIDs []int) map[int]string {
	out := make(map[int]string, len(userIDs))
	if s.entClient == nil || len(userIDs) == 0 {
		return out
	}
	unique := lo.Uniq(userIDs)
	users, err := authz.RunWithSystemBypass(ctx, "commercial-lookup-emails", func(bctx context.Context) ([]*ent.User, error) {
		return s.entClient.User.Query().Where(user.IDIn(unique...)).All(bctx)
	})
	if err != nil {
		return out
	}
	for _, u := range users {
		out[u.ID] = u.Email
	}
	return out
}

// accountActive reports whether userID's account is activated; a missing user row is not. Without an ent client
// (standalone unit tests) every account is.
func (s *Service) accountActive(ctx context.Context, userID int) (bool, error) {
	if s.entClient == nil {
		return true, nil
	}
	u, err := authz.RunWithSystemBypass(ctx, "commercial-account-status", func(bctx context.Context) (*ent.User, error) {
		return s.entClient.User.Query().Where(user.IDEQ(userID)).Only(bctx)
	})
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return u.Status == user.StatusActivated, nil
}

// UserExists reports whether targetUserID exists in the AxonHub users table.
// When entClient is nil (standalone unit tests), it returns true.
func (s *Service) UserExists(ctx context.Context, targetUserID int) (bool, error) {
	if s.entClient == nil {
		return true, nil
	}
	return authz.RunWithSystemBypass(ctx, "commercial-user-exists", func(bctx context.Context) (bool, error) {
		return s.entClient.User.Query().Where(user.IDEQ(targetUserID)).Exist(bctx)
	})
}

func (s *Service) EnrichRebates(ctx context.Context, records []RebateRecord) []RebateRecord {
	ids := make([]int, 0, len(records))
	for _, r := range records {
		ids = append(ids, r.InviteeUserID)
	}
	emails := s.lookupEmails(ctx, ids)
	for i := range records {
		records[i].InviteeEmail = emails[records[i].InviteeUserID]
	}
	return records
}

// ResolveAPIKeyOwner resolves the billing user ID and owner flag for an API key or project (see resolveKeyPayer).
func (s *Service) ResolveAPIKeyOwner(ctx context.Context, apiKey *ent.APIKey, projectID int) (userID int, isOwner bool, err error) {
	p, err := s.resolveKeyPayer(ctx, apiKey, projectID)
	return p.userID, p.isOwner, err
}

// resolveKeyPayer resolves who pays for an API key's requests, using a short-lived bounded in-memory cache keyed by
// APIKey ID to keep the gateway hot path fast. A key whose creator no longer exists bills the project owner; a
// failed lookup returns an error. Without an ent client (unit tests) the key's creator pays and is active.
// InvalidateOwnerCacheForUser drops cached API key owner entries belonging to userID.
func (s *Service) InvalidateOwnerCacheForUser(userID int) {
	s.ownerCacheMu.Lock()
	defer s.ownerCacheMu.Unlock()
	for k, v := range s.ownerCache {
		if v.userID == userID {
			delete(s.ownerCache, k)
		}
	}
}

func (s *Service) resolveKeyPayer(ctx context.Context, apiKey *ent.APIKey, projectID int) (keyPayer, error) {
	if s.entClient == nil {
		if apiKey != nil {
			return keyPayer{userID: apiKey.UserID, active: true}, nil
		}
		return keyPayer{}, nil
	}

	if apiKey != nil && apiKey.ID > 0 {
		s.ownerCacheMu.RLock()
		if entry, ok := s.ownerCache[apiKey.ID]; ok && time.Now().Before(entry.expiresAt) {
			s.ownerCacheMu.RUnlock()
			return entry.keyPayer, nil
		}
		s.ownerCacheMu.RUnlock()
	}

	cacheResult := func(p keyPayer) (keyPayer, error) {
		if apiKey != nil && apiKey.ID > 0 && p.userID > 0 {
			s.ownerCacheMu.Lock()
			if len(s.ownerCache) >= 10000 {
				s.ownerCache = make(map[int]cachedOwner)
			}
			s.ownerCache[apiKey.ID] = cachedOwner{keyPayer: p, expiresAt: time.Now().Add(60 * time.Second)}
			s.ownerCacheMu.Unlock()
		}
		return p, nil
	}

	if apiKey != nil && apiKey.UserID > 0 {
		u, err := authz.RunWithSystemBypass(ctx, "commercial-resolve-key-user", func(bctx context.Context) (*ent.User, error) {
			return s.entClient.User.Query().Where(user.IDEQ(apiKey.UserID)).Only(bctx)
		})
		if err == nil {
			return cacheResult(payerOf(u))
		}
		if !ent.IsNotFound(err) {
			return keyPayer{}, fmt.Errorf("resolve api key user %d: %w", apiKey.UserID, err)
		}
	}

	pid := projectID
	if pid == 0 && apiKey != nil {
		pid = apiKey.ProjectID
	}
	if pid <= 0 {
		return keyPayer{}, nil
	}

	up, err := authz.RunWithSystemBypass(ctx, "commercial-resolve-project-owner", func(bctx context.Context) (*ent.UserProject, error) {
		return s.entClient.UserProject.Query().
			Where(userproject.ProjectIDEQ(pid), userproject.IsOwnerEQ(true)).
			Order(ent.Asc(userproject.FieldID)).
			WithUser().
			First(bctx)
	})
	if ent.IsNotFound(err) {
		return keyPayer{}, nil
	}
	if err != nil {
		return keyPayer{}, fmt.Errorf("resolve project %d owner: %w", pid, err)
	}
	if up.Edges.User != nil {
		return cacheResult(payerOf(up.Edges.User))
	}
	return cacheResult(keyPayer{userID: up.UserID, active: true}) // the owner's row did not load: billed as before
}

func payerOf(u *ent.User) keyPayer {
	return keyPayer{userID: u.ID, isOwner: u.IsOwner, active: u.Status == user.StatusActivated}
}
