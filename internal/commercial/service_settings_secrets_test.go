// 职责: 测试运行时设置的密钥落库加密：库里是密文、读回是明文，旧明文下次保存后变密文，密钥错误时报错并告警；
//   告警 Webhook 地址也按密钥处理（读取打码、回存 *** 保留原值、发告警用明文），密钥字段都是值字段。
// 关联文件:
//   internal/commercial/service_settings.go
//   internal/commercial/secretbox.go
//   internal/commercial/store_settings.go

package commercial

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var (
	testSecretKey      = hex.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	otherTestSecretKey = hex.EncodeToString([]byte("fedcba9876543210fedcba9876543210"))
)

func newKeyedService(store *Store, key string) *Service {
	cfg := DefaultConfig()
	cfg.SecretKey = key
	return NewService(cfg, store, nil, nil, nil, nil, nil, "")
}

func rawStoredSettings(t *testing.T, store *Store) string {
	t.Helper()
	var raw string
	require.NoError(t, store.db.QueryRow(store.rebind(`SELECT setting_value FROM commercial_settings WHERE setting_key = ?`), runtimeSettingsKey).Scan(&raw))
	return raw
}

func TestSettingsSecretsAreEncryptedAtRest(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := newKeyedService(store, testSecretKey)

	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.Payment.StripeSecretKey = "sk_live_plain_value"
	in.Payment.EasyPayKey = "easypay_plain_value"
	in.AlertWebhookSecret = "whsec_plain_value"
	masked, err := svc.UpdateSettings(ctx, in)
	require.NoError(t, err)
	require.Equal(t, secretMaskPlaceholder, masked.Payment.StripeSecretKey)

	raw := rawStoredSettings(t, store)
	require.NotContains(t, raw, "plain_value")
	var stored RuntimeSettings
	require.NoError(t, json.Unmarshal([]byte(raw), &stored))
	for _, f := range stored.secretFields() {
		if *f != "" {
			require.True(t, strings.HasPrefix(*f, secretBoxPrefix), "stored secret %q is not encrypted", *f)
		}
	}
	require.True(t, strings.HasPrefix(stored.Payment.StripeSecretKey, secretBoxPrefix))

	// A fresh replica with the same key reads the plaintext back.
	fresh := newKeyedService(store, testSecretKey)
	got, err := fresh.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, "sk_live_plain_value", got.Payment.StripeSecretKey)
	require.Equal(t, "easypay_plain_value", got.Payment.EasyPayKey)
	require.Equal(t, "whsec_plain_value", got.AlertWebhookSecret)

	// Saving the masked view back keeps the secrets and re-encrypts them.
	masked.BrandName = "Renamed"
	_, err = fresh.UpdateSettings(ctx, *masked)
	require.NoError(t, err)
	require.NotContains(t, rawStoredSettings(t, store), "plain_value")
	got, err = newKeyedService(store, testSecretKey).GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, "sk_live_plain_value", got.Payment.StripeSecretKey)
	require.Equal(t, "Renamed", got.BrandName)
}

func TestSettingsLegacyPlaintextSecretsEncryptOnNextSave(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	legacy := &RuntimeSettings{BrandName: "Legacy", Payment: PaymentProviderSettings{StripeSecretKey: "sk_legacy_value"}}
	require.NoError(t, store.SaveRuntimeSettings(ctx, legacy))

	svc := newKeyedService(store, testSecretKey)
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, "sk_legacy_value", rs.Payment.StripeSecretKey)
	require.Contains(t, rawStoredSettings(t, store), "sk_legacy_value", "reading does not rewrite the row")

	masked, err := svc.GetMaskedSettings(ctx)
	require.NoError(t, err)
	_, err = svc.UpdateSettings(ctx, *masked)
	require.NoError(t, err)
	require.NotContains(t, rawStoredSettings(t, store), "sk_legacy_value")

	rs, err = newKeyedService(store, testSecretKey).GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, "sk_legacy_value", rs.Payment.StripeSecretKey)
}

func TestSettingsWithoutSecretKeyStayPlaintext(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := newKeyedService(store, "")

	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.Payment.EasyPayKey = "easypay_plain_value"
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)
	require.Contains(t, rawStoredSettings(t, store), `"easypay_key":"easypay_plain_value"`)
}

func TestSettingsUndecryptableSecretFailsAndAlerts(t *testing.T) {
	ctx := context.Background()
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc := newKeyedService(store, testSecretKey)

	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.AlertWebhookURL = srv.URL
	in.Payment.StripeSecretKey = "sk_live_plain_value"
	_, err = svc.UpdateSettings(ctx, in)
	require.NoError(t, err)

	// A replica started with another key, or without any key, refuses the settings instead of
	// running with empty secrets.
	_, err = newKeyedService(store, otherTestSecretKey).GetSettings(ctx)
	require.ErrorContains(t, err, "decrypt secret")
	_, err = newKeyedService(store, "").GetSettings(ctx)
	require.ErrorContains(t, err, "decrypt secret")

	// A secret sealed with another key appears in the row while svc is running: once its cache
	// expires, svc fails too and the alert still reaches the webhook from the last good settings.
	stored, err := store.LoadRuntimeSettings(ctx)
	require.NoError(t, err)
	stored.Payment.StripeSecretKey, err = NewSecretBox(otherTestSecretKey).Encrypt("sk_from_other_key")
	require.NoError(t, err)
	require.NoError(t, store.SaveRuntimeSettings(ctx, stored))
	svc.settingsMu.Lock()
	svc.settingsLoaded = time.Time{}
	svc.settingsMu.Unlock()

	_, err = svc.GetSettings(ctx)
	require.ErrorContains(t, err, "decrypt secret")
	var msg alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
	require.Equal(t, "settings_decrypt_failed", msg.Kind)
	require.Equal(t, "runtime_settings", msg.Key)
	require.NotContains(t, msg.Payload["error"], "sk_")
}

// Chat webhooks carry their token in the URL: the console sees it masked, and saving the mask back keeps it.
func TestAlertWebhookURLIsASecret(t *testing.T) {
	ctx := context.Background()
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc := newKeyedService(store, testSecretKey)
	updateSettings(t, svc, func(rs *RuntimeSettings) { rs.AlertWebhookURL = srv.URL + "/hook?token=plain_value" })
	require.NotContains(t, rawStoredSettings(t, store), "plain_value", "encrypted at rest")

	router := ownerRouter(svc)
	w := serveJSON(router, http.MethodGet, "/admin/commercial/manage/settings", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "plain_value")
	var view map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
	require.Equal(t, secretMaskPlaceholder, view["alert_webhook_url"])

	view["brand_name"] = "Renamed"
	body, err := json.Marshal(view)
	require.NoError(t, err)
	w = serveJSON(router, http.MethodPut, "/admin/commercial/manage/settings", string(body))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got, err := newKeyedService(store, testSecretKey).GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, srv.URL+"/hook?token=plain_value", got.AlertWebhookURL, "saving the mask back keeps the URL")
	require.Equal(t, "Renamed", got.BrandName)

	svc.Alerter().Notify(ctx, "settlement_failed", "settle_usage", map[string]any{"usage_log_id": 1})
	var msg alertMessage
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg), "alerts go to the decrypted URL")
	require.Equal(t, "settlement_failed", msg.Kind)

	view["alert_webhook_url"] = ""
	body, err = json.Marshal(view)
	require.NoError(t, err)
	w = serveJSON(router, http.MethodPut, "/admin/commercial/manage/settings", string(body))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got, err = svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Empty(t, got.AlertWebhookURL, "an empty URL still switches alerts off")
}

// saveSettings encrypts a shallow copy: a secret held behind a pointer would come back encrypted to the caller,
// whose settings the cache then serves.
func TestSecretFieldsAreValueFields(t *testing.T) {
	svc := newKeyedService(newTestStore(t), testSecretKey)
	var rs RuntimeSettings
	for i, f := range rs.secretFields() {
		*f = fmt.Sprintf("secret-%d", i)
	}
	require.NoError(t, svc.saveSettings(context.Background(), &rs))
	for i, f := range rs.secretFields() {
		require.Equal(t, fmt.Sprintf("secret-%d", i), *f)
	}
}

func TestUpdateSettingsRejectsCiphertextShapedSecret(t *testing.T) {
	ctx := context.Background()
	svc := newKeyedService(newTestStore(t), testSecretKey)
	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.Payment.StripeSecretKey = secretBoxPrefix + "pasted-from-the-database"
	_, err = svc.UpdateSettings(ctx, in)
	require.ErrorIs(t, err, ErrInvalidInput)
}
