// 职责: 测试易支付 MD5、支付宝官方 RSA2、微信支付 APIv3 AEAD_AES_256_GCM、Stripe HMAC-SHA256 与沙箱支付的签名、下单、金额/商户号校验与防重放验签。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/payment/easypay.go
//   internal/commercial/payment/alipay.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/stripe.go
//   internal/commercial/payment/sandbox.go

package payment

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func generateTestRSAKeypair(t *testing.T) (privPEM, pubPEM string, priv *rsa.PrivateKey) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	privBytes, err := x509.MarshalPKCS8PrivateKey(priv)
	require.NoError(t, err)
	privPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privBytes}))

	pubBytes, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	require.NoError(t, err)
	pubPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubBytes}))
	return privPEM, pubPEM, priv
}

func TestParseDecimalToCents(t *testing.T) {
	c, err := ParseDecimalToCents("72.00")
	require.NoError(t, err)
	require.Equal(t, int64(7200), c)

	c, err = ParseDecimalToCents("0.01")
	require.NoError(t, err)
	require.Equal(t, int64(1), c)

	c, err = ParseDecimalToCents("100")
	require.NoError(t, err)
	require.Equal(t, int64(10000), c)

	c, err = ParseDecimalToCents("1.5")
	require.NoError(t, err)
	require.Equal(t, int64(150), c)

	for _, bad := range []string{"", "-1.00", "+1.00", "1.001", "1.", ".50", "abc", "1.2.3"} {
		_, err = ParseDecimalToCents(bad)
		require.Error(t, err, "input %q should fail", bad)
	}
}

func TestEasyPaySignAndVerify(t *testing.T) {
	p := &EasyPayProvider{
		BaseURL: "https://pay.example.com",
		PID:     "10001",
		Key:     "secret_key_xyz",
	}
	res, err := p.CreateCheckout(context.Background(), CheckoutRequest{
		OrderNo:        "ORD123",
		Subject:        "API Credits",
		PayChannel:     "alipay",
		AmountCNYCents: 7200,
		NotifyURL:      "https://api.example.com/commercial/payments/webhook/easypay",
		ReturnURL:      "https://api.example.com/billing",
	})
	require.NoError(t, err)
	require.Contains(t, res.PayURL, "https://pay.example.com/submit.php?")
	require.Contains(t, res.PayURL, "money=72.00")

	// Build valid async callback.
	params := map[string]string{
		"pid":          "10001",
		"trade_no":     "EP20261207001",
		"out_trade_no": "ORD123",
		"type":         "alipay",
		"name":         "API Credits",
		"money":        "72.00",
		"trade_status": "TRADE_SUCCESS",
	}
	sign := SignEasyPay(params, p.Key)
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	q.Set("sign", sign)
	q.Set("sign_type", "MD5")

	req := httptest.NewRequest(http.MethodGet, "/webhook?"+q.Encode(), nil)
	notify, err := p.VerifyNotify(req, nil)
	require.NoError(t, err)
	require.True(t, notify.Paid)
	require.Equal(t, "ORD123", notify.OrderNo)
	require.Equal(t, "EP20261207001", notify.ProviderTradeNo)
	require.Equal(t, int64(7200), notify.PaidAmountCents)
	require.Equal(t, "CNY", notify.Currency)
	require.True(t, notify.VerifyAmount)

	// Tampered amount must fail signature check.
	q.Set("money", "0.01")
	badReq := httptest.NewRequest(http.MethodGet, "/webhook?"+q.Encode(), nil)
	_, err = p.VerifyNotify(badReq, nil)
	require.Error(t, err)

	// Wrong merchant PID even with valid signature must fail.
	wrongPIDParams := map[string]string{
		"pid":          "99999",
		"trade_no":     "EP20261207002",
		"out_trade_no": "ORD123",
		"money":        "72.00",
		"trade_status": "TRADE_SUCCESS",
	}
	wq := url.Values{}
	for k, v := range wrongPIDParams {
		wq.Set(k, v)
	}
	wq.Set("sign", SignEasyPay(wrongPIDParams, p.Key))
	_, err = p.VerifyNotify(httptest.NewRequest(http.MethodGet, "/webhook?"+wq.Encode(), nil), nil)
	require.ErrorContains(t, err, "pid mismatch")
}

func TestAlipayRSA2CheckoutAndNotify(t *testing.T) {
	privPEM, pubPEM, priv := generateTestRSAKeypair(t)
	p := &AlipayProvider{
		AppID:      "20260001",
		PrivateKey: privPEM,
		PublicKey:  pubPEM,
	}

	res, err := p.CreateCheckout(context.Background(), CheckoutRequest{
		OrderNo:        "ORD-ALI-01",
		Subject:        "AI Routers Credits",
		AmountCNYCents: 9900,
		NotifyURL:      "https://api.example.com/commercial/payments/webhook/alipay",
		ReturnURL:      "https://api.example.com/billing",
	})
	require.NoError(t, err)
	require.Contains(t, res.PayURL, "alipay.trade.page.pay")
	require.Contains(t, res.PayURL, "sign_type=RSA2")

	// Simulate valid RSA2 async notification signed with Alipay key.
	params := map[string]string{
		"app_id":       "20260001",
		"out_trade_no": "ORD-ALI-01",
		"trade_no":     "202612072200149999",
		"trade_status": "TRADE_SUCCESS",
		"total_amount": "99.00",
		"sign_type":    "RSA2",
	}
	sig, err := SignAlipayRSA2(BuildAlipaySignContent(params, true), priv)
	require.NoError(t, err)

	form := url.Values{}
	for k, v := range params {
		form.Set(k, v)
	}
	form.Set("sign", sig)

	body := []byte(form.Encode())
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	notify, err := p.VerifyNotify(req, body)
	require.NoError(t, err)
	require.True(t, notify.Paid)
	require.Equal(t, "ORD-ALI-01", notify.OrderNo)
	require.Equal(t, int64(9900), notify.PaidAmountCents)
	require.Equal(t, "CNY", notify.Currency)
	require.True(t, notify.VerifyAmount)
	require.Equal(t, "success", notify.AckBody)

	// Tampered form fails RSA2 verification.
	form.Set("total_amount", "0.01")
	badBody := []byte(form.Encode())
	badReq := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(badBody))
	_, err = p.VerifyNotify(badReq, badBody)
	require.Error(t, err)

	// Wrong app_id even with valid signature must fail.
	wrongApp := map[string]string{
		"app_id":       "99999999",
		"out_trade_no": "ORD-ALI-01",
		"trade_no":     "202612072200149999",
		"trade_status": "TRADE_SUCCESS",
		"total_amount": "99.00",
		"sign_type":    "RSA2",
	}
	wsig, err := SignAlipayRSA2(BuildAlipaySignContent(wrongApp, true), priv)
	require.NoError(t, err)
	wform := url.Values{}
	for k, v := range wrongApp {
		wform.Set(k, v)
	}
	wform.Set("sign", wsig)
	wbody := []byte(wform.Encode())
	_, err = p.VerifyNotify(httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(wbody)), wbody)
	require.ErrorContains(t, err, "app_id mismatch")
}

func sealWechatEnvelope(t *testing.T, apiV3Key string, plain []byte) []byte {
	t.Helper()
	nonce := "123456789012"
	aad := "transaction"
	block, err := aes.NewCipher([]byte(apiV3Key))
	require.NoError(t, err)
	gcm, err := cipher.NewGCM(block)
	require.NoError(t, err)
	ct := gcm.Seal(nil, []byte(nonce), plain, []byte(aad))

	envelope, err := json.Marshal(map[string]any{
		"event_type": "TRANSACTION.SUCCESS",
		"resource": map[string]any{
			"algorithm":       "AEAD_AES_256_GCM",
			"ciphertext":      base64.StdEncoding.EncodeToString(ct),
			"associated_data": aad,
			"nonce":           nonce,
		},
	})
	require.NoError(t, err)
	return envelope
}

func signWechatReq(t *testing.T, priv *rsa.PrivateKey, ts int64, envelope []byte) *http.Request {
	t.Helper()
	tsStr := strconv.FormatInt(ts, 10)
	hdrNonce := "nonce-abc"
	signMsg := fmt.Sprintf("%s\n%s\n%s\n", tsStr, hdrNonce, string(envelope))
	h := sha256.Sum256([]byte(signMsg))
	sigBytes, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, h[:])
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(envelope))
	req.Header.Set("Wechatpay-Timestamp", tsStr)
	req.Header.Set("Wechatpay-Nonce", hdrNonce)
	req.Header.Set("Wechatpay-Signature", base64.StdEncoding.EncodeToString(sigBytes))
	return req
}

func TestWechatAPIv3DecryptAndVerify(t *testing.T) {
	privPEM, pubPEM, priv := generateTestRSAKeypair(t)
	apiV3Key := "0123456789abcdef0123456789abcdef" // 32 bytes

	p := &WechatPayProvider{
		AppID:       "wx123456",
		MchID:       "1600000001",
		SerialNo:    "SERIAL1234",
		APIv3Key:    apiV3Key,
		PrivateKey:  privPEM,
		PlatformPub: pubPEM,
	}

	// Verify request Authorization header generation.
	authHeader, err := BuildWechatAuthHeader("POST", "/v3/pay/transactions/native", `{"test":1}`, p.MchID, p.SerialNo, priv)
	require.NoError(t, err)
	require.Contains(t, authHeader, "WECHATPAY2-SHA256-RSA2048")

	// Valid encrypted transaction payload with appid, mchid, amount.
	plain := []byte(`{"appid":"wx123456","mchid":"1600000001","out_trade_no":"ORD-WX-01","transaction_id":"42000020261207","trade_state":"SUCCESS","amount":{"total":7200,"currency":"CNY"}}`)
	envelope := sealWechatEnvelope(t, apiV3Key, plain)
	req := signWechatReq(t, priv, time.Now().Unix(), envelope)

	notify, err := p.VerifyNotify(req, envelope)
	require.NoError(t, err)
	require.True(t, notify.Paid)
	require.Equal(t, "ORD-WX-01", notify.OrderNo)
	require.Equal(t, "42000020261207", notify.ProviderTradeNo)
	require.Equal(t, int64(7200), notify.PaidAmountCents)
	require.Equal(t, "CNY", notify.Currency)
	require.True(t, notify.VerifyAmount)

	// Missing PlatformPub MUST be rejected (never allow unsigned callbacks).
	noPubProvider := *p
	noPubProvider.PlatformPub = ""
	_, err = noPubProvider.VerifyNotify(req, envelope)
	require.ErrorContains(t, err, "platform public key is required")

	// Expired timestamp (> 5 min) MUST be rejected against replay attacks.
	oldReq := signWechatReq(t, priv, time.Now().Add(-10*time.Minute).Unix(), envelope)
	_, err = p.VerifyNotify(oldReq, envelope)
	require.ErrorContains(t, err, "tolerance window")

	// Mismatched MchID inside decrypted payload MUST be rejected.
	wrongMchPlain := []byte(`{"appid":"wx123456","mchid":"9999999999","out_trade_no":"ORD-WX-01","transaction_id":"42000020261207","trade_state":"SUCCESS","amount":{"total":7200,"currency":"CNY"}}`)
	wrongMchEnv := sealWechatEnvelope(t, apiV3Key, wrongMchPlain)
	_, err = p.VerifyNotify(signWechatReq(t, priv, time.Now().Unix(), wrongMchEnv), wrongMchEnv)
	require.ErrorContains(t, err, "mchid mismatch")
}

func TestStripeWebhookSignatureAndReplay(t *testing.T) {
	secret := "whsec_test_secret_12345"
	p := &StripeProvider{WebhookSecret: secret}

	payload := []byte(`{"type":"checkout.session.completed","data":{"object":{"id":"cs_test_1","client_reference_id":"ORD-STR-01","payment_status":"paid","amount_total":2000,"currency":"usd","metadata":{"order_no":"ORD-STR-01"}}}}`)
	ts := time.Now().Unix()
	sig := ComputeStripeSignature(ts, payload, secret)

	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(payload))
	req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", ts, sig))

	notify, err := p.VerifyNotify(req, payload)
	require.NoError(t, err)
	require.True(t, notify.Paid)
	require.Equal(t, "ORD-STR-01", notify.OrderNo)
	require.Equal(t, "cs_test_1", notify.ProviderTradeNo)
	require.Equal(t, int64(2000), notify.PaidAmountCents)
	require.Equal(t, "USD", notify.Currency)
	require.True(t, notify.VerifyAmount)

	// Missing amount_total must fail.
	zeroPayload := []byte(`{"type":"checkout.session.completed","data":{"object":{"id":"cs_test_2","payment_status":"paid","amount_total":0,"currency":"usd","metadata":{"order_no":"ORD-STR-02"}}}}`)
	zsig := ComputeStripeSignature(ts, zeroPayload, secret)
	zreq := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(zeroPayload))
	zreq.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", ts, zsig))
	_, err = p.VerifyNotify(zreq, zeroPayload)
	require.ErrorContains(t, err, "amount_total")

	// Old timestamp (>5 min) must be rejected against replay attacks.
	oldTS := time.Now().Add(-10 * time.Minute).Unix()
	oldSig := ComputeStripeSignature(oldTS, payload, secret)
	oldReq := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(payload))
	oldReq.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", oldTS, oldSig))
	_, err = p.VerifyNotify(oldReq, payload)
	require.Error(t, err)
}

func TestSandboxProvider(t *testing.T) {
	p := &SandboxProvider{}
	res, err := p.CreateCheckout(context.Background(), CheckoutRequest{
		OrderNo:   "ORD-SBX-1",
		ReturnURL: "http://localhost:8090/billing",
	})
	require.NoError(t, err)
	require.Contains(t, res.PayURL, "ORD-SBX-1")

	body := []byte(`{"order_no":"ORD-SBX-1","paid":true}`)
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	notify, err := p.VerifyNotify(req, body)
	require.NoError(t, err)
	require.True(t, notify.Paid)
	require.Equal(t, "ORD-SBX-1", notify.OrderNo)
}
