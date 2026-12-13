// 职责: 记录管理员写操作的审计日志（操作者与客户端 IP 取自 ctx），并按 JSON 路径比对出变更的键名。
// 关联文件:
//   internal/commercial/store_audit.go
//   internal/commercial/handlers_audit.go
//   internal/commercial/service_settings.go
// 注意事项:
//   审计在业务写入提交后尽力写入，失败只记 ERROR 日志，不回滚业务也不影响接口返回。
//   detail 原样落库并返回给管理端：不能放密钥、兑换码等敏感值，设置变更只记录键名。
//   不要在 Store 事务内调用 Audit：它走 s.db，SQLite 单连接池下会死锁。

package commercial

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
)

type clientIPKey struct{}

func withClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPKey{}, ip)
}

func clientIPFromContext(ctx context.Context) string {
	ip, _ := ctx.Value(clientIPKey{}).(string)
	return ip
}

// Audit records an admin write. actor_user_id is 0 when ctx carries no user (system actions).
func (s *Service) Audit(ctx context.Context, action, targetType, targetID string, detail any) {
	entry := AuditLog{
		Action:     action,
		TargetType: targetType,
		TargetID:   targetID,
		Detail:     json.RawMessage("{}"),
		IP:         clientIPFromContext(ctx),
		CreatedAt:  time.Now().UTC(),
	}
	if u, ok := contexts.GetUser(ctx); ok && u != nil {
		entry.ActorUserID = u.ID
	}
	if detail != nil {
		raw, err := json.Marshal(detail)
		switch {
		case err != nil:
			log.Error(ctx, "commercial audit detail is not JSON serializable", log.String("action", action), log.Cause(err))
		case string(raw) != "null": // a typed nil map or pointer keeps the "{}" default
			entry.Detail = raw
		}
	}

	// The audited change is already committed; keep the record even if the client went away.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.InsertAuditLog(wctx, &entry); err != nil {
		log.Error(ctx, "commercial audit log write failed",
			log.String("action", action), log.String("target_type", targetType), log.String("target_id", targetID), log.Cause(err))
	}
}

// changedKeys returns the sorted JSON paths whose values differ between before and after;
// nested objects are joined with ".", e.g. "payment.stripe_secret_key". Values are never returned.
func changedKeys(before, after any) []string {
	a, b := flattenJSON(before), flattenJSON(after)
	keys := []string{}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			keys = append(keys, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

func flattenJSON(v any) map[string]string {
	out := map[string]string{}
	raw, err := json.Marshal(v)
	if err != nil {
		return out
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil || tree == nil {
		return out
	}
	var walk func(prefix string, node any)
	walk = func(prefix string, node any) {
		if m, ok := node.(map[string]any); ok {
			for k, child := range m {
				walk(strings.TrimPrefix(prefix+"."+k, "."), child)
			}
			return
		}
		leaf, _ := json.Marshal(node)
		out[prefix] = string(leaf)
	}
	walk("", tree)
	return out
}
