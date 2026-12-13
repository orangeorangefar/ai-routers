// 职责: 用 httptest 测试告警 Webhook：HMAC 签名与报文、(kind,key) 去重窗口、失败重试、读设置失败沿用旧配置，以及结算失败触发告警。
// 关联文件:
//   internal/commercial/alert.go
//   internal/commercial/billing.go

package commercial

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
)

type webhookHit struct {
	body      []byte
	signature string
}

type alertMessage struct {
	Kind    string         `json:"kind"`
	Key     string         `json:"key"`
	Payload map[string]any `json:"payload"`
	At      time.Time      `json:"at"`
}

// newWebhookServer answers the n-th call (1-based) with status(n) and reports every call on the channel.
func newWebhookServer(t *testing.T, status func(n int) int) (*httptest.Server, <-chan webhookHit) {
	t.Helper()
	hits := make(chan webhookHit, 16)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		hits <- webhookHit{body: body, signature: r.Header.Get(alertSignatureHeader)}
		w.WriteHeader(status(int(calls.Add(1))))
	}))
	t.Cleanup(srv.Close)
	return srv, hits
}

func waitHit(t *testing.T, hits <-chan webhookHit) webhookHit {
	t.Helper()
	select {
	case h := <-hits:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("alert webhook was not called")
		return webhookHit{}
	}
}

func requireNoHit(t *testing.T, hits <-chan webhookHit) {
	t.Helper()
	select {
	case h := <-hits:
		t.Fatalf("unexpected alert webhook call: %s", h.body)
	case <-time.After(200 * time.Millisecond):
	}
}

func hmacHex(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func staticAlertSettings(url, secret string) func(context.Context) (*RuntimeSettings, error) {
	return func(context.Context) (*RuntimeSettings, error) {
		return &RuntimeSettings{AlertWebhookURL: url, AlertWebhookSecret: secret}, nil
	}
}

func TestAlerter_SignsAndDedupsDeliveries(t *testing.T) {
	ctx := context.Background()
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	a := NewAlerter(staticAlertSettings(srv.URL, "s3cret"))

	a.Notify(ctx, "settlement_failed", "settle_usage", map[string]any{"usage_log_id": 7})
	h := waitHit(t, hits)
	require.Equal(t, hmacHex("s3cret", h.body), h.signature)
	var msg alertMessage
	require.NoError(t, json.Unmarshal(h.body, &msg))
	require.Equal(t, "settlement_failed", msg.Kind)
	require.Equal(t, "settle_usage", msg.Key)
	require.EqualValues(t, 7, msg.Payload["usage_log_id"])
	require.WithinDuration(t, time.Now(), msg.At, time.Minute)

	a.Notify(ctx, "settlement_failed", "settle_usage", nil)         // same (kind, key): suppressed
	a.Notify(ctx, "settlement_failed", "settings_unavailable", nil) // new key: delivered
	require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
	require.Equal(t, "settings_unavailable", msg.Key)
	requireNoHit(t, hits)
}

func TestAlerter_DedupWindowExpires(t *testing.T) {
	a := NewAlerter(staticAlertSettings("", ""))
	t0 := time.Now()
	require.True(t, a.claim("k", t0))
	require.False(t, a.claim("k", t0.Add(alertDedupWindow-time.Second)))
	require.True(t, a.claim("k", t0.Add(alertDedupWindow)))
}

func TestAlerter_RetriesAndKeepsLastWebhookWhenSettingsFail(t *testing.T) {
	ctx := context.Background()
	srv, hits := newWebhookServer(t, func(n int) int {
		if n <= 2 {
			return http.StatusInternalServerError
		}
		return http.StatusNoContent
	})
	var settingsDown atomic.Bool
	a := NewAlerter(func(context.Context) (*RuntimeSettings, error) {
		if settingsDown.Load() {
			return nil, errors.New("database unavailable")
		}
		return &RuntimeSettings{AlertWebhookURL: srv.URL}, nil
	})
	a.retryDelay = time.Millisecond

	a.Notify(ctx, "k1", "a", nil)
	for range 3 { // two 500s, then the delivery succeeds
		require.Empty(t, waitHit(t, hits).signature, "no secret configured, no signature header")
	}
	requireNoHit(t, hits)

	settingsDown.Store(true)
	a.Notify(ctx, "k2", "a", nil)
	waitHit(t, hits)
	requireNoHit(t, hits)
}

func TestAlerter_GivesUpAfterTwoRetries(t *testing.T) {
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusBadGateway })
	a := NewAlerter(staticAlertSettings(srv.URL, ""))
	a.retryDelay = time.Millisecond

	a.Notify(context.Background(), "k", "a", nil)
	for range 3 {
		waitHit(t, hits)
	}
	requireNoHit(t, hits)
}

func TestSettlementFailureRaisesAlert(t *testing.T) {
	srv, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	store := newTestStore(t)
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	ctx := contexts.WithUser(context.Background(), &ent.User{ID: 9})

	rs, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	in := *rs
	in.AlertWebhookURL = srv.URL
	in.AlertWebhookSecret = "whsec"
	masked, err := svc.UpdateSettings(ctx, in)
	require.NoError(t, err)
	require.Equal(t, secretMaskPlaceholder, masked.AlertWebhookSecret)

	_, err = store.db.Exec(`DROP TABLE commercial_usage_settlements`)
	require.NoError(t, err)
	svc.HandleUsageLogRecorded(ctx, &ent.UsageLog{ID: 77, TotalTokens: 1000})

	h := waitHit(t, hits)
	require.Equal(t, hmacHex("whsec", h.body), h.signature)
	var msg alertMessage
	require.NoError(t, json.Unmarshal(h.body, &msg))
	require.Equal(t, "settlement_failed", msg.Kind)
	require.Equal(t, "settle_usage", msg.Key)
	require.EqualValues(t, 77, msg.Payload["usage_log_id"])
	require.EqualValues(t, 9, msg.Payload["user_id"])
	require.EqualValues(t, 1000, msg.Payload["retail_charge_micro"])
}
