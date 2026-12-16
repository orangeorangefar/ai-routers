// 职责: 配置 commercial.secret_key 后让渠道密钥（API Key、OAuth 令牌、服务账号 JSON、被禁用的 Key）落库加密：写入前加密、读出后解密，并在启动后把存量数据改成当前模式要求的形式。
// 关联文件:
//   internal/commercial/secretbox.go
//   internal/commercial/config.go
//   internal/server/server.go
//   internal/objects/channel.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   钩子和拦截器挂在 ent 客户端上，由 server.go 的 fx.Decorate 在任何服务构造之前注册；ChannelService 构造时就会读渠道。
//   只有返回 []*ent.Channel 的查询会被解密；Select(...).Scan 到自定义结构体读到的是库里的原值。
//   ChannelCredentials 新增密钥字段时要加进 channelSecrets，channel_credentials_test.go 会对未覆盖的字符串字段报错。
//   同步保留 updated_at：OAuth 刷新用它做乐观锁，改了会让并发刷新写不进去。只处理一分钟前更新的行，MySQL 的秒级时间戳才不会把同一秒的并发写当成未变。
//   encrypt_channel_credentials=false 或商业关闭（仍配置密钥）时按明文写入并把已加密的解回明文，用于回滚和多副本逐台升级。
//   启动后的同步失败时告警 channel_credentials/sync_failed，并按 1 分钟起、翻倍、最长 1 小时的间隔重跑，直到成功或停机。

package commercial

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/hook"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
)

const (
	channelSecretSyncBatch = 100
	// channelSecretSyncSettle is how long a row must sit unchanged before the sync rewrites it, and how
	// long after startup the sync starts, so it also covers rows written just before a restart.
	channelSecretSyncSettle = time.Minute
	// channelSecretSyncRetryMax caps the doubling wait before the startup sync runs again after failing.
	channelSecretSyncRetryMax = time.Hour
)

// rawChannelSecretsKey marks a context whose channel reads keep the stored values.
type rawChannelSecretsKey struct{}

func (c Config) encryptsChannelCredentials() bool { return c.Enabled && c.EncryptChannelCredentials }

// DecorateEntClient makes the gateway's channel reads and writes go through the credential codec when
// commercial.secret_key is set; without a key it leaves the client as is.
func DecorateEntClient(cfg Config, client *ent.Client) *ent.Client {
	box := NewSecretBox(cfg.SecretKey)
	if client == nil || !box.Enabled() {
		return client
	}
	client.Channel.Use(channelSecretsHook(box, cfg.encryptsChannelCredentials()))
	client.Channel.Intercept(channelSecretsInterceptor(box))
	return client
}

// channelSecrets copies credentials and disabled-key records with fn applied to every secret string.
// The inputs are left untouched, since callers keep using them.
func channelSecrets(c objects.ChannelCredentials, keys []objects.DisabledAPIKey, fn func(string) (string, error)) (objects.ChannelCredentials, []objects.DisabledAPIKey, error) {
	var firstErr error
	apply := func(s *string) {
		if *s == "" || firstErr != nil {
			return
		}
		v, err := fn(*s)
		if err != nil {
			firstErr = err
			return
		}
		*s = v
	}
	if c.OAuth != nil {
		oauth := *c.OAuth
		c.OAuth = &oauth
		apply(&oauth.AccessToken)
		apply(&oauth.RefreshToken)
		apply(&oauth.IDToken)
	}
	if c.GCP != nil {
		gcp := *c.GCP
		c.GCP = &gcp
		apply(&gcp.JSONData)
	}
	apply(&c.APIKey)
	apply(&c.ManagementAPIKey)
	c.APIKeys = slices.Clone(c.APIKeys)
	for i := range c.APIKeys {
		apply(&c.APIKeys[i])
	}
	c.VertexAPIKeys = slices.Clone(c.VertexAPIKeys)
	for i := range c.VertexAPIKeys {
		apply(&c.VertexAPIKeys[i].APIKey)
	}
	c.VertexServiceAccounts = slices.Clone(c.VertexServiceAccounts)
	for i := range c.VertexServiceAccounts {
		apply(&c.VertexServiceAccounts[i].JSONData)
	}
	keys = slices.Clone(keys)
	for i := range keys {
		apply(&keys[i].Key) // the full API key of a disabled key
	}
	return c, keys, firstErr
}

// channelSecretsHook stores channel secrets sealed (encrypt) or in plaintext, and hands the caller
// the saved channel decrypted.
func channelSecretsHook(box *SecretBox, encrypt bool) ent.Hook {
	store := box.Decrypt
	if encrypt {
		store = box.Encrypt
	}
	return func(next ent.Mutator) ent.Mutator {
		return hook.ChannelFunc(func(ctx context.Context, m *ent.ChannelMutation) (ent.Value, error) {
			if creds, ok := m.Credentials(); ok {
				stored, _, err := channelSecrets(creds, nil, store)
				if err != nil {
					return nil, fmt.Errorf("store channel credentials: %w", err)
				}
				m.SetCredentials(stored)
			}
			keys, hasKeys := m.DisabledAPIKeys()
			appended, hasAppended := m.AppendedDisabledAPIKeys()
			if hasKeys || hasAppended {
				_, storedKeys, err := channelSecrets(objects.ChannelCredentials{}, keys, store)
				if err != nil {
					return nil, fmt.Errorf("store disabled channel keys: %w", err)
				}
				_, storedAppended, err := channelSecrets(objects.ChannelCredentials{}, appended, store)
				if err != nil {
					return nil, fmt.Errorf("store disabled channel keys: %w", err)
				}
				// SetDisabledAPIKeys drops a pending append and AppendDisabledAPIKeys only adds, so
				// rebuild the change in the order ent applies it.
				cleared := m.DisabledAPIKeysCleared()
				m.ResetDisabledAPIKeys()
				if cleared {
					m.ClearDisabledAPIKeys()
				}
				if hasKeys {
					m.SetDisabledAPIKeys(storedKeys)
				}
				if hasAppended {
					m.AppendDisabledAPIKeys(storedAppended)
				}
			}
			v, err := next.Mutate(ctx, m)
			if ch, ok := v.(*ent.Channel); ok && ch != nil {
				openChannel(ctx, box, ch)
			}
			return v, err
		})
	}
}

func channelSecretsInterceptor(box *SecretBox) ent.Interceptor {
	return ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			v, err := next.Query(ctx, q)
			if channels, ok := v.([]*ent.Channel); ok && err == nil && ctx.Value(rawChannelSecretsKey{}) == nil {
				for _, ch := range channels {
					openChannel(ctx, box, ch)
				}
			}
			return v, err
		})
	})
}

// openChannel decrypts ch in place. A value that does not decrypt stays sealed and is logged, so one
// bad row cannot fail every channel read.
func openChannel(ctx context.Context, box *SecretBox, ch *ent.Channel) {
	failed := false
	ch.Credentials, ch.DisabledAPIKeys, _ = channelSecrets(ch.Credentials, ch.DisabledAPIKeys, func(s string) (string, error) {
		plain, err := box.Decrypt(s)
		if err != nil {
			failed = true
			return s, nil //nolint:nilerr // keep unreadable ciphertext sealed so one bad row cannot fail all channel reads
		}
		return plain, nil
	})
	if failed {
		log.Error(ctx, "channel credentials do not decrypt with commercial.secret_key", log.Int("channel_id", ch.ID))
	}
}

// startChannelSecretSync converts the stored channel secrets to the current mode a while after startup, again
// while that fails.
func startChannelSecretSync(lc fx.Lifecycle, svc *Service) {
	if svc.entClient == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			go func() {
				defer func() {
					if r := recover(); r != nil {
						log.Error(ctx, "channel credential sync panicked", log.Any("panic", r))
					}
				}()
				svc.syncChannelSecretsUntilDone(ctx, channelSecretSyncSettle)
			}()
			return nil
		},
		OnStop: func(context.Context) error {
			cancel()
			return nil
		},
	})
}

// syncChannelSecretsUntilDone runs syncChannelSecrets after wait, and while it fails again after waits that double
// up to channelSecretSyncRetryMax, until it succeeds or ctx ends.
func (s *Service) syncChannelSecretsUntilDone(ctx context.Context, wait time.Duration) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if _, _, err := s.syncChannelSecrets(ctx, time.Now().Add(-channelSecretSyncSettle)); err == nil {
			return
		}
		wait = min(wait*2, channelSecretSyncRetryMax)
	}
}

// syncChannelSecrets rewrites channels last updated before cutoff whose secrets are not in the
// current mode's form, soft-deleted ones included, and reports rows it cannot decrypt. Without a key
// it only reports sealed rows.
func (s *Service) syncChannelSecrets(ctx context.Context, cutoff time.Time) (rewritten, unreadable int, err error) {
	encrypt := s.secrets.Enabled() && s.cfg.encryptsChannelCredentials()
	cutoff = cutoff.UTC() // SQLite compares timestamps as text, and updated_at is stored in UTC
	ctx = context.WithValue(ctx, rawChannelSecretsKey{}, true)
	ctx = schematype.SkipSoftDelete(authz.WithSystemBypass(ctx, "commercial-channel-credential-sync"))
	for afterID := 0; ; {
		var seen, n, bad int
		afterID, seen, n, bad, err = s.syncChannelSecretBatch(ctx, afterID, cutoff, encrypt)
		rewritten, unreadable = rewritten+n, unreadable+bad
		if err != nil {
			log.Error(ctx, "channel credential sync failed", log.Int("rewritten", rewritten), log.Cause(err))
			if ctx.Err() == nil {
				s.alerter.Notify(ctx, "channel_credentials", "sync_failed", map[string]any{"rewritten": rewritten, "error": err.Error()})
			}
			return rewritten, unreadable, err
		}
		if seen < channelSecretSyncBatch {
			break
		}
	}
	if rewritten > 0 {
		log.Info(ctx, "channel credentials converted", log.Bool("encrypted", encrypt), log.Int("channels", rewritten))
	}
	if unreadable > 0 {
		log.Error(ctx, "channel credentials do not decrypt; restore the commercial.secret_key that sealed them", log.Int("channels", unreadable))
		s.alerter.Notify(ctx, "channel_credentials", "undecryptable", map[string]any{"channels": unreadable})
	}
	return rewritten, unreadable, nil
}

// syncChannelSecretBatch handles the channels after afterID in one transaction, so it reads the
// primary database rather than a read replica.
func (s *Service) syncChannelSecretBatch(ctx context.Context, afterID int, cutoff time.Time, encrypt bool) (lastID, seen, rewritten, unreadable int, err error) {
	lastID = afterID
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return lastID, 0, 0, 0, fmt.Errorf("begin channel credential sync: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	rows, err := tx.Channel.Query().
		Where(channel.IDGT(afterID), channel.UpdatedAtLT(cutoff)).
		Order(channel.ByID()).
		Limit(channelSecretSyncBatch).
		Select(channel.FieldCredentials, channel.FieldDisabledAPIKeys, channel.FieldUpdatedAt).
		All(ctx)
	if err != nil {
		return lastID, 0, 0, 0, fmt.Errorf("load channels after id %d: %w", afterID, err)
	}
	for _, ch := range rows {
		lastID = ch.ID
		stale := false
		creds, keys, openErr := channelSecrets(ch.Credentials, ch.DisabledAPIKeys, func(v string) (string, error) {
			stale = stale || strings.HasPrefix(v, secretBoxPrefix) != encrypt
			return s.secrets.Decrypt(v)
		})
		if openErr != nil {
			unreadable++
			continue
		}
		if !stale {
			continue
		}
		update := tx.Channel.Update().
			Where(channel.ID(ch.ID), channel.UpdatedAt(ch.UpdatedAt)).
			SetCredentials(creds).
			SetUpdatedAt(ch.UpdatedAt)
		if ch.DisabledAPIKeys != nil {
			update.SetDisabledAPIKeys(keys)
		}
		n, err := update.Save(ctx) // the hook stores creds in the current mode's form
		if err != nil {
			return lastID, len(rows), rewritten, unreadable, fmt.Errorf("rewrite channel %d credentials: %w", ch.ID, err)
		}
		rewritten += n
	}
	if err = tx.Commit(); err != nil {
		return lastID, len(rows), 0, unreadable, fmt.Errorf("commit channel credential sync: %w", err)
	}
	return lastID, len(rows), rewritten, unreadable, nil
}
