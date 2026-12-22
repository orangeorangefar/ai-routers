// 职责: 测试微信退款通知经公开回调路由验签后更新退款：成功完成、重复通知幂等、已成功后又说关闭只告警、关闭的待定退款整笔撤销、本站没发起过的退款只确认并告警。
// 关联文件:
//   internal/commercial/service_refunds.go
//   internal/commercial/service_orders.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/handlers_orders.go

package commercial

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testWechatAPIv3Key = "0123456789abcdef0123456789abcdef"

// setGatewayAPIBase points a WeChat Pay or Stripe adapter at a test server for the rest of the test.
func setGatewayAPIBase(t *testing.T, provider, base string) {
	t.Helper()
	prev := gatewayAPIBases
	gatewayAPIBases = map[string]string{provider: base}
	for k, v := range prev {
		if k != provider {
			gatewayAPIBases[k] = v
		}
	}
	t.Cleanup(func() { gatewayAPIBases = prev })
}

// newWechatService returns a service with WeChat Pay enabled, and the platform key that signs its callbacks.
func newWechatService(t *testing.T, store *Store, alertURL string, edit func(p *PaymentProviderSettings)) (*Service, *rsa.PrivateKey) {
	t.Helper()
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")
	merchantPriv, _, _ := testRSAKeyPEM(t)
	_, platformPub, platform := testRSAKeyPEM(t)
	rs, err := svc.GetSettings(context.Background())
	require.NoError(t, err)
	in := *rs
	in.AlertWebhookURL = alertURL
	in.Payment.WechatEnabled = true
	in.Payment.WechatAppID = "wx1234567890abcdef"
	in.Payment.WechatMchID = "1600000001"
	in.Payment.WechatSerialNo = "5157F09EFDC096DE15EBE81A47057A7232F1B8E1"
	in.Payment.WechatAPIv3Key = testWechatAPIv3Key
	in.Payment.WechatPrivateKey = merchantPriv
	in.Payment.WechatPlatformPub = platformPub
	if edit != nil {
		edit(&in.Payment)
	}
	_, err = svc.UpdateSettings(context.Background(), in)
	require.NoError(t, err)
	return svc, platform
}

// wechatCallback builds a WeChat Pay callback of eventType carrying plain, signed by key and naming serial
// in Wechatpay-Serial when set.
func wechatCallback(t *testing.T, key *rsa.PrivateKey, serial, eventType string, plain []byte) *http.Request {
	t.Helper()
	block, err := aes.NewCipher([]byte(testWechatAPIv3Key))
	require.NoError(t, err)
	gcm, err := cipher.NewGCM(block)
	require.NoError(t, err)
	nonce := "abcdefghijkl"
	body, err := json.Marshal(map[string]any{
		"id": "EV-" + strconv.FormatInt(time.Now().UnixNano(), 36), "event_type": eventType,
		"resource": map[string]any{
			"algorithm": "AEAD_AES_256_GCM", "associated_data": "refund", "nonce": nonce,
			"ciphertext": base64.StdEncoding.EncodeToString(gcm.Seal(nil, []byte(nonce), plain, []byte("refund"))),
		},
	})
	require.NoError(t, err)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	h := sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%s\n", ts, "nonce-1", body))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/commercial/payments/webhook/wechat", bytes.NewReader(body))
	req.Header.Set("Wechatpay-Timestamp", ts)
	req.Header.Set("Wechatpay-Nonce", "nonce-1")
	req.Header.Set("Wechatpay-Signature", base64.StdEncoding.EncodeToString(sig))
	if serial != "" {
		req.Header.Set("Wechatpay-Serial", serial)
	}
	return req
}

func publicRouter(svc *Service) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewHandlers(svc).RegisterPublicRoutes(router.Group(""))
	return router
}

func serve(router http.Handler, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func refundNotice(refundNo, status string) []byte {
	return fmt.Appendf(nil, `{"mchid":"1600000001","out_trade_no":"ORD-WXRF-1","out_refund_no":%q,"refund_id":"503-%s","refund_status":%q,"amount":{"total":7200,"refund":7200}}`,
		refundNo, refundNo, status)
}

func TestWechatRefundCallbacks(t *testing.T) {
	ctx := context.Background()
	alerts, hits := newWebhookServer(t, func(int) int { return http.StatusOK })
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			OutRefundNo string `json:"out_refund_no"`
		}
		_ = json.Unmarshal(body, &req)
		assert.Equal(t, "/v3/refund/domestic/refunds", r.URL.Path)
		_, _ = fmt.Fprintf(w, `{"refund_id":"503-%s","out_refund_no":%q,"out_trade_no":"ORD-WXRF-1","status":"PROCESSING"}`, req.OutRefundNo, req.OutRefundNo)
	}))
	t.Cleanup(api.Close)
	setGatewayAPIBase(t, "wechat", api.URL)
	store := newTestStore(t)
	svc, platform := newWechatService(t, store, alerts.URL, nil)
	admin, public := ownerRouter(svc), publicRouter(svc)
	ord := paidTestOrder(t, store, nil, Order{OrderNo: "ORD-WXRF-1", UserID: 9, Provider: "wechat", AmountMicro: 10_000_000, PayAmountCNYCent: 7200, Currency: "CNY"})
	alertKind := func() string {
		var msg alertMessage
		require.NoError(t, json.Unmarshal(waitHit(t, hits).body, &msg))
		return msg.Kind
	}

	code, body := refundCall(t, admin, ord.OrderNo, `{"refund_no":"RF-WX-1","amount_micro":5000000,"reason":"r"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, RefundStatusPending, refundOf(t, body)["status"], "to a bank card: the callback tells")
	require.Equal(t, "503-RF-WX-1", refundOf(t, body)["provider_refund_id"])

	for range 2 { // WeChat Pay repeats a callback until acknowledged
		w := serve(public, wechatCallback(t, platform, "", "REFUND.SUCCESS", refundNotice("RF-WX-1", "SUCCESS")))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.JSONEq(t, `{"code":"SUCCESS","message":"OK"}`, w.Body.String())
	}
	r, err := store.GetRefund(ctx, "RF-WX-1")
	require.NoError(t, err)
	require.Equal(t, RefundStatusSucceeded, r.Status)
	require.EqualValues(t, 5_000_000, walletBalance(t, store, 9), "deducted once")

	w := serve(public, wechatCallback(t, platform, "", "REFUND.CLOSED", refundNotice("RF-WX-1", "CLOSED")))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	r, err = store.GetRefund(ctx, "RF-WX-1")
	require.NoError(t, err)
	require.Equal(t, RefundStatusSucceeded, r.Status, "a settled refund does not change")
	require.Equal(t, "payment_refund_conflict", alertKind())

	w = serve(public, wechatCallback(t, platform, "", "REFUND.SUCCESS", refundNotice("RF-MADE-IN-PORTAL", "SUCCESS")))
	require.Equal(t, http.StatusOK, w.Code, "acknowledged: retrying would not make it known")
	require.Equal(t, "payment_refund_unmatched", alertKind())

	code, body = refundCall(t, admin, ord.OrderNo, `{"refund_no":"RF-WX-2","reason":"the rest"}`)
	require.Equal(t, http.StatusOK, code, body)
	require.EqualValues(t, 0, walletBalance(t, store, 9))
	w = serve(public, wechatCallback(t, platform, "", "REFUND.CLOSED", refundNotice("RF-WX-2", "CLOSED")))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	r, err = store.GetRefund(ctx, "RF-WX-2")
	require.NoError(t, err)
	require.Equal(t, RefundStatusFailed, r.Status)
	require.EqualValues(t, 5_000_000, walletBalance(t, store, 9), "a closed refund is undone")
	require.Equal(t, "payment_refund_failed", alertKind())

	// A forged callback is turned away before it touches a refund.
	forger, _ := rsa.GenerateKey(rand.Reader, 2048)
	w = serve(public, wechatCallback(t, forger, "", "REFUND.SUCCESS", refundNotice("RF-WX-2", "SUCCESS")))
	require.Equal(t, http.StatusBadRequest, w.Code)
	var events []string
	for _, e := range listPaymentEvents(t, admin, ord.OrderNo) {
		events = append(events, e.EventType+":"+e.Result)
	}
	require.Equal(t, strings.Join([]string{
		"callback:refund_failed", "refund:refund_pending", "callback:rejected", "callback:refund_failed",
		"callback:refunded", "callback:refunded", "refund:refund_pending",
	}, ","), strings.Join(events, ","), "newest first")
}
