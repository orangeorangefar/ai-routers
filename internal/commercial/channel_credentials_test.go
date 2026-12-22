// 职责: 测试渠道密钥落库加密：创建、更新、批量更新、追加禁用 Key、读取都只在库里留密文；存量同步加密、解回明文、跳过近期更新的行、报告无法解密的行、失败时告警并重试；每个密钥字段都被覆盖；fx 装饰器先于任何构造函数生效。
// 关联文件:
//   internal/commercial/channel_credentials.go
//   internal/commercial/secretbox.go

package commercial

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/objects"
)

var (
	channelTestKey      = strings.Repeat("ab", 32)
	channelTestSecrets  = []string{"sk-legacy-secret", "sk-key-one", "sk-key-two", "oauth-access-secret", "oauth-refresh-secret", "oauth-id-secret", "vertex-key-secret", "sa-secret", "mgmt-secret", "gcp-secret"}
	channelTestDisabled = []objects.DisabledAPIKey{{Key: "sk-key-two", DisabledAt: time.Unix(1_800_000_000, 0).UTC(), ErrorCode: 401}}
)

func fullChannelCredentials() objects.ChannelCredentials {
	return objects.ChannelCredentials{
		APIKey:  "sk-legacy-secret",
		APIKeys: []string{"sk-key-one", "sk-key-two"},
		OAuth: &objects.OAuthCredentials{
			ClientID: "client-id", AccessToken: "oauth-access-secret", RefreshToken: "oauth-refresh-secret",
			IDToken: "oauth-id-secret", TokenType: "Bearer", Scopes: []string{"scope"},
		},
		VertexAPIKeys:         []objects.VertexAPIKey{{ProjectID: "vertex-project", APIKey: "vertex-key-secret", Region: "us-central1"}},
		VertexServiceAccounts: []objects.GCPCredential{{Region: "us-east1", ProjectID: "sa-project", JSONData: `{"private_key":"sa-secret"}`}},
		ManagementAPIKey:      "mgmt-secret",
		Azure:                 &objects.AzureCredential{APIVersion: "2024-01-01"},
		GCP:                   &objects.GCPCredential{Region: "europe-west1", ProjectID: "gcp-project", JSONData: `{"private_key":"gcp-secret"}`},
	}
}

func sealedChannelConfig() Config {
	cfg := DefaultConfig()
	cfg.SecretKey = channelTestKey
	return cfg
}

func newChannelTestClient(t *testing.T) (*ent.Client, context.Context) {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	client := enttest.NewEntClient(t, "sqlite3", "file:channel-secrets-"+name+"?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	return client, authz.WithTestBypass(ent.NewContext(context.Background(), client))
}

func createTestChannel(t *testing.T, ctx context.Context, client *ent.Client, name string, creds objects.ChannelCredentials, disabled []objects.DisabledAPIKey) *ent.Channel {
	t.Helper()
	create := client.Channel.Create().SetType(channel.TypeOpenai).SetName(name).SetBaseURL("https://example.invalid/v1").
		SetCredentials(creds).SetSupportedModels([]string{"gpt-test"}).SetDefaultTestModel("gpt-test")
	if disabled != nil {
		create.SetDisabledAPIKeys(disabled)
	}
	ch, err := create.Save(ctx)
	require.NoError(t, err)
	return ch
}

// storedChannel reads a channel as stored, without decrypting it.
func storedChannel(t *testing.T, ctx context.Context, client *ent.Client, id int) *ent.Channel {
	t.Helper()
	ch, err := client.Channel.Query().Where(channel.ID(id)).Only(schematype.SkipSoftDelete(context.WithValue(ctx, rawChannelSecretsKey{}, true)))
	require.NoError(t, err)
	return ch
}

func storedSecretsJSON(t *testing.T, ch *ent.Channel) string {
	t.Helper()
	raw, err := json.Marshal([]any{ch.Credentials, ch.DisabledAPIKeys})
	require.NoError(t, err)
	return string(raw)
}

func TestChannelCredentialsAreSealedAtRest(t *testing.T) {
	client, ctx := newChannelTestClient(t)
	DecorateEntClient(sealedChannelConfig(), client)
	input := fullChannelCredentials()

	created := createTestChannel(t, ctx, client, "sealed", input, channelTestDisabled)
	require.Equal(t, fullChannelCredentials(), input, "the caller's value is left as it was")
	require.Equal(t, input, created.Credentials, "Save hands back plaintext")
	require.Equal(t, channelTestDisabled, created.DisabledAPIKeys)

	stored := storedChannel(t, ctx, client, created.ID)
	raw := storedSecretsJSON(t, stored)
	for _, secret := range channelTestSecrets {
		require.NotContains(t, raw, secret)
	}
	for _, public := range []string{"client-id", "Bearer", "vertex-project", "us-central1", "2024-01-01", "gcp-project"} {
		require.Contains(t, raw, public, "non-secret fields stay readable")
	}
	require.True(t, strings.HasPrefix(stored.Credentials.APIKey, secretBoxPrefix), stored.Credentials.APIKey)
	require.True(t, strings.HasPrefix(stored.DisabledAPIKeys[0].Key, secretBoxPrefix))

	got, err := client.Channel.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, input, got.Credentials)
	require.Equal(t, channelTestDisabled, got.DisabledAPIKeys)
	all, err := client.Channel.Query().Select(channel.FieldName, channel.FieldCredentials).All(ctx)
	require.NoError(t, err)
	require.Equal(t, input, all[0].Credentials, "partial selects are decrypted too")

	t.Run("update one", func(t *testing.T) {
		rotated := fullChannelCredentials()
		rotated.APIKeys = []string{"sk-key-three"}
		updated, err := client.Channel.UpdateOneID(created.ID).SetCredentials(rotated).Save(ctx)
		require.NoError(t, err)
		require.Equal(t, rotated, updated.Credentials)
		require.Equal(t, channelTestDisabled, updated.DisabledAPIKeys, "the reloaded row is decrypted")
		require.NotContains(t, storedSecretsJSON(t, storedChannel(t, ctx, client, created.ID)), "sk-key-three")
	})

	t.Run("bulk update", func(t *testing.T) {
		n, err := client.Channel.Update().Where(channel.ID(created.ID)).SetCredentials(objects.ChannelCredentials{APIKey: "sk-bulk-secret"}).Save(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, n)
		require.NotContains(t, storedSecretsJSON(t, storedChannel(t, ctx, client, created.ID)), "sk-bulk-secret")
		require.Equal(t, "sk-bulk-secret", client.Channel.GetX(ctx, created.ID).Credentials.APIKey)
	})

	t.Run("appended disabled keys", func(t *testing.T) {
		require.NoError(t, client.Channel.UpdateOneID(created.ID).AppendDisabledAPIKeys([]objects.DisabledAPIKey{{Key: "sk-appended-secret"}}).Exec(ctx))
		got := client.Channel.GetX(ctx, created.ID)
		require.Len(t, got.DisabledAPIKeys, 2)
		require.Equal(t, "sk-appended-secret", got.DisabledAPIKeys[1].Key)
		require.NotContains(t, storedSecretsJSON(t, storedChannel(t, ctx, client, created.ID)), "sk-appended-secret")
	})
}

func TestChannelCredentialSyncSealsExistingRows(t *testing.T) {
	client, ctx := newChannelTestClient(t)
	plain := createTestChannel(t, ctx, client, "plain", fullChannelCredentials(), channelTestDisabled)
	gone := createTestChannel(t, ctx, client, "gone", objects.ChannelCredentials{APIKey: "sk-deleted-secret"}, nil)
	require.NoError(t, client.Channel.DeleteOneID(gone.ID).Exec(ctx))
	plainUpdatedAt := storedChannel(t, ctx, client, plain.ID).UpdatedAt

	cfg := sealedChannelConfig()
	DecorateEntClient(cfg, client)
	svc := NewService(cfg, newTestStore(t), NewMemoryReservationStore(), client, nil, nil, nil, "")

	rewritten, unreadable, err := svc.syncChannelSecrets(context.Background(), plainUpdatedAt)
	require.NoError(t, err)
	require.Zero(t, rewritten+unreadable, "rows updated at or after the cutoff wait for a later pass")
	require.Contains(t, storedSecretsJSON(t, storedChannel(t, ctx, client, plain.ID)), "sk-legacy-secret")

	rewritten, unreadable, err = svc.syncChannelSecrets(context.Background(), time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, 2, rewritten, "soft-deleted channels are sealed too")
	require.Zero(t, unreadable)
	stored := storedChannel(t, ctx, client, plain.ID)
	raw := storedSecretsJSON(t, stored)
	for _, secret := range channelTestSecrets {
		require.NotContains(t, raw, secret)
	}
	require.Equal(t, plainUpdatedAt, stored.UpdatedAt, "updated_at is kept for the OAuth refresh's optimistic lock")
	require.NotContains(t, storedSecretsJSON(t, storedChannel(t, ctx, client, gone.ID)), "sk-deleted-secret")

	got := client.Channel.GetX(ctx, plain.ID)
	require.Equal(t, fullChannelCredentials(), got.Credentials)
	require.Equal(t, channelTestDisabled, got.DisabledAPIKeys)

	rewritten, unreadable, err = svc.syncChannelSecrets(context.Background(), time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.Zero(t, rewritten+unreadable, "a second pass finds nothing to do")
}

func TestChannelCredentialSyncDecryptsWhenEncryptionIsOff(t *testing.T) {
	for name, cfg := range map[string]Config{
		"encrypt_channel_credentials off": func() Config { c := sealedChannelConfig(); c.EncryptChannelCredentials = false; return c }(),
		"commercial module off":           func() Config { c := sealedChannelConfig(); c.Enabled = false; return c }(),
	} {
		t.Run(name, func(t *testing.T) {
			client, ctx := newChannelTestClient(t)
			box := NewSecretBox(channelTestKey)
			sealed, _, err := channelSecrets(fullChannelCredentials(), nil, box.Encrypt)
			require.NoError(t, err)
			_, sealedKeys, err := channelSecrets(objects.ChannelCredentials{}, channelTestDisabled, box.Encrypt)
			require.NoError(t, err)
			ch := createTestChannel(t, ctx, client, "sealed", sealed, sealedKeys)

			DecorateEntClient(cfg, client)
			require.Equal(t, fullChannelCredentials(), client.Channel.GetX(ctx, ch.ID).Credentials, "sealed rows read back while they wait for the sync")

			svc := NewService(cfg, newTestStore(t), NewMemoryReservationStore(), client, nil, nil, nil, "")
			rewritten, unreadable, err := svc.syncChannelSecrets(context.Background(), time.Now().Add(time.Hour))
			require.NoError(t, err)
			require.Equal(t, 1, rewritten)
			require.Zero(t, unreadable)
			stored := storedChannel(t, ctx, client, ch.ID)
			require.Equal(t, fullChannelCredentials(), stored.Credentials, "stored as plaintext again")
			require.Equal(t, channelTestDisabled, stored.DisabledAPIKeys)

			require.NoError(t, client.Channel.UpdateOneID(ch.ID).SetCredentials(objects.ChannelCredentials{APIKey: "sk-new"}).Exec(ctx))
			require.Equal(t, "sk-new", storedChannel(t, ctx, client, ch.ID).Credentials.APIKey, "new writes are plaintext")
		})
	}
}

func TestChannelCredentialSyncReportsUndecryptableRows(t *testing.T) {
	for name, key := range map[string]string{"no key": "", "another key": strings.Repeat("cd", 32)} {
		t.Run(name, func(t *testing.T) {
			client, ctx := newChannelTestClient(t)
			sealed, err := NewSecretBox(channelTestKey).Encrypt("sk-sealed-secret")
			require.NoError(t, err)
			ch := createTestChannel(t, ctx, client, "sealed", objects.ChannelCredentials{APIKey: sealed}, nil)
			createTestChannel(t, ctx, client, "plain", objects.ChannelCredentials{APIKey: "sk-plain"}, nil)

			cfg := DefaultConfig()
			cfg.SecretKey = key
			DecorateEntClient(cfg, client)
			require.Equal(t, sealed, client.Channel.GetX(ctx, ch.ID).Credentials.APIKey, "a value that does not decrypt is left as stored")

			svc := NewService(cfg, newTestStore(t), NewMemoryReservationStore(), client, nil, nil, nil, "")
			rewritten, unreadable, err := svc.syncChannelSecrets(context.Background(), time.Now().Add(time.Hour))
			require.NoError(t, err)
			require.Equal(t, 1, unreadable)
			require.Equal(t, map[string]int{"no key": 0, "another key": 1}[name], rewritten, "only a configured key seals the plaintext row")
			require.Equal(t, sealed, storedChannel(t, ctx, client, ch.ID).Credentials.APIKey, "the unreadable row is not touched")
		})
	}
}

func TestChannelCredentialSyncRetriesAndAlertsUntilItSucceeds(t *testing.T) {
	client, ctx := newChannelTestClient(t)
	createTestChannel(t, ctx, client, "plain", objects.ChannelCredentials{APIKey: "sk-plain"}, nil)
	cfg := DefaultConfig()
	cfg.SecretKey = channelTestKey
	DecorateEntClient(cfg, client)
	var attempts atomic.Int32
	client.Channel.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			if ctx.Value(rawChannelSecretsKey{}) != nil && attempts.Add(1) <= 2 {
				return nil, errors.New("injected: database unavailable")
			}
			return next.Query(ctx, q)
		})
	}))
	svc := NewService(cfg, newTestStore(t), NewMemoryReservationStore(), client, nil, nil, nil, "")
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.AlertWebhookURL = srv.URL })

	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.syncChannelSecretsUntilDone(context.Background(), time.Millisecond)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the sync did not finish after the database recovered")
	}
	require.EqualValues(t, 3, attempts.Load(), "two failed rounds, then one that succeeds")
	select {
	case h := <-hits:
		var msg alertMessage
		require.NoError(t, json.Unmarshal(h.body, &msg))
		require.Equal(t, "channel_credentials", msg.Kind)
		require.Equal(t, "sync_failed", msg.Key)
	case <-time.After(5 * time.Second):
		t.Fatal("no channel_credentials/sync_failed alert")
	}
}

// TestChannelSecretsCoversEveryCredentialString fails when a string field is added to the channel
// credentials without deciding whether it is a secret.
func TestChannelSecretsCoversEveryCredentialString(t *testing.T) {
	public := map[string]bool{
		"OAuth.ClientID": true, "OAuth.TokenType": true, "OAuth.Scopes[]": true,
		"VertexAPIKeys[].ProjectID": true, "VertexAPIKeys[].Region": true,
		"VertexServiceAccounts[].Region": true, "VertexServiceAccounts[].ProjectID": true,
		"Azure.APIVersion": true, "GCP.Region": true, "GCP.ProjectID": true,
		"Keys[].Reason": true,
	}
	var input struct {
		Creds objects.ChannelCredentials
		Keys  []objects.DisabledAPIKey
	}
	visitStrings(reflect.ValueOf(&input).Elem(), "", func(path string, s reflect.Value) { s.SetString(path) }, true)

	creds, keys, err := channelSecrets(input.Creds, input.Keys, func(s string) (string, error) { return "sealed:" + s, nil })
	require.NoError(t, err)
	output := input
	output.Creds, output.Keys = creds, keys
	visitStrings(reflect.ValueOf(&output).Elem(), "", func(path string, s reflect.Value) {
		want := "sealed:" + path
		if public[strings.TrimPrefix(path, "Creds.")] {
			want = path
		}
		require.Equal(t, want, s.String(), "%s: seal it in channelSecrets or list it as public here", path)
	}, false)
	visitStrings(reflect.ValueOf(&input).Elem(), "", func(path string, s reflect.Value) {
		require.Equal(t, path, s.String(), "%s: channelSecrets must not write through to its input", path)
	}, false)
}

// visitStrings calls fn for every exported string reachable from v; fill allocates nil pointers and
// gives nil slices one element first.
func visitStrings(v reflect.Value, path string, fn func(string, reflect.Value), fill bool) {
	switch v.Kind() {
	case reflect.String:
		fn(path, v)
	case reflect.Pointer:
		if v.IsNil() && fill {
			v.Set(reflect.New(v.Type().Elem()))
		}
		if !v.IsNil() {
			visitStrings(v.Elem(), path, fn, fill)
		}
	case reflect.Slice:
		if v.Len() == 0 && fill {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		}
		for i := range v.Len() {
			visitStrings(v.Index(i), path+"[]", fn, fill)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				visitStrings(v.Field(i), strings.TrimPrefix(path+"."+f.Name, "."), fn, fill)
			}
		}
	}
}

func TestDecorateEntClientAppliesBeforeAnyConstructor(t *testing.T) {
	client, ctx := newChannelTestClient(t)
	sealed, err := NewSecretBox(channelTestKey).Encrypt("sk-at-startup")
	require.NoError(t, err)
	createTestChannel(t, ctx, client, "sealed", objects.ChannelCredentials{APIKey: sealed}, nil)

	var seen string
	app := fx.New(fx.NopLogger,
		fx.Supply(sealedChannelConfig()),
		fx.Module("dependencies", fx.Provide(func() *ent.Client { return client })),
		fx.Module("biz", fx.Invoke(func(c *ent.Client) { seen = c.Channel.Query().OnlyX(ctx).Credentials.APIKey })),
		fx.Decorate(DecorateEntClient),
	)
	require.NoError(t, app.Err())
	require.Equal(t, "sk-at-startup", seen, "a constructor in another module reads plaintext during startup")
}
