// 职责: 用 httptest 和自签证书测试微信支付回调验签选钥：平台证书下载解密、按序列号缓存、未知序列号刷新一次且每分钟最多一次、12 小时过期刷新、下载失败沿用缓存，以及公钥模式与两种模式并存。
// 关联文件:
//   internal/commercial/payment/wechat_certs.go
//   internal/commercial/payment/wechat.go

package payment

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	testAPIv3Key = "0123456789abcdef0123456789abcdef"
	certSerial1  = "5157F09EFDC096DE15EBE81A47057A7232F1B8E1"
	certSerial2  = "0A1B2C3D4E5F60718293A4B5C6D7E8F901234567"
)

// selfSignedCert makes a platform certificate with the serial, and returns it as PEM with its key.
func selfSignedCert(t *testing.T, serialHex string, notAfter time.Time) (string, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	serial, ok := new(big.Int).SetString(serialHex, 16)
	require.True(t, ok)
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "Tenpay.com Root CA"},
		NotBefore: notAfter.Add(-48 * time.Hour), NotAfter: notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), key
}

// fakeCertServer answers GET /v3/certificates with its certificates, encrypted with apiV3Key.
type fakeCertServer struct {
	mu       sync.Mutex
	certs    map[string]string // serial → PEM
	apiV3Key string
	fail     bool
	hits     int
}

func newFakeCertServer(t *testing.T, merchantPub *rsa.PublicKey, certs map[string]string) (*fakeCertServer, *httptest.Server) {
	t.Helper()
	f := &fakeCertServer{certs: certs, apiV3Key: testAPIv3Key}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		assertWechatSigned(t, merchantPub, r, body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hits++
		if r.URL.Path != "/v3/certificates" || f.fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"SYSTEM_ERROR","message":"busy"}`))
			return
		}
		block, _ := aes.NewCipher([]byte(f.apiV3Key))
		gcm, _ := cipher.NewGCM(block)
		var data []map[string]any
		for serial, certPEM := range f.certs {
			nonce := "nonce1234567"
			data = append(data, map[string]any{
				"serial_no": serial, "effective_time": "2026-12-01T00:00:00+08:00", "expire_time": "2031-12-01T00:00:00+08:00",
				"encrypt_certificate": map[string]any{
					"algorithm": "AEAD_AES_256_GCM", "nonce": nonce, "associated_data": "certificate",
					"ciphertext": base64.StdEncoding.EncodeToString(gcm.Seal(nil, []byte(nonce), []byte(certPEM), []byte("certificate"))),
				},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeCertServer) set(fn func(f *fakeCertServer)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeCertServer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits
}

// backdateCerts moves the merchant's certificate cache back by d, as if fetched and tried that long ago.
func backdateCerts(t *testing.T, p *WechatPayProvider, d time.Duration) {
	t.Helper()
	v, ok := wechatCerts.Load(p.apiBase() + "|" + p.MchID)
	require.True(t, ok)
	set := v.(*wechatCertSet)
	set.mu.Lock()
	defer set.mu.Unlock()
	set.fetchedAt, set.triedAt = set.fetchedAt.Add(-d), set.triedAt.Add(-d)
}

// wechatNotifier signs the same paid callback with any key and serial and verifies it with p.
func wechatNotifier(t *testing.T, p *WechatPayProvider) func(signer *rsa.PrivateKey, serial string) error {
	envelope := sealWechatEnvelope(t, testAPIv3Key,
		[]byte(`{"appid":"wx123456","mchid":"1600000001","out_trade_no":"ORD-WX-01","transaction_id":"4200","trade_state":"SUCCESS","amount":{"total":7200,"currency":"CNY"}}`))
	return func(signer *rsa.PrivateKey, serial string) error {
		req := signWechatReq(t, signer, time.Now().Unix(), envelope)
		if serial != "" {
			req.Header.Set("Wechatpay-Serial", serial)
		}
		res, err := p.VerifyNotify(req, envelope)
		if err == nil {
			require.True(t, res.Paid)
		}
		return err
	}
}

func TestWechatPlatformCertificates(t *testing.T) {
	merchantPriv, merchantPubPEM, _ := generateTestRSAKeypair(t)
	merchantPub, err := ParseRSAPublicKey(merchantPubPEM)
	require.NoError(t, err)
	cert1, key1 := selfSignedCert(t, certSerial1, time.Now().Add(365*24*time.Hour))
	cert2, key2 := selfSignedCert(t, certSerial2, time.Now().Add(365*24*time.Hour))
	f, srv := newFakeCertServer(t, merchantPub, map[string]string{certSerial1: cert1})
	p := &WechatPayProvider{AppID: "wx123456", MchID: "1600000001", SerialNo: "S1", APIv3Key: testAPIv3Key, PrivateKey: merchantPriv, APIBaseURL: srv.URL}
	notify := wechatNotifier(t, p)

	require.NoError(t, notify(key1, certSerial1), "the first callback downloads the certificates")
	require.Equal(t, 1, f.count())
	require.NoError(t, notify(key1, strings.ToLower(certSerial1)))
	require.Equal(t, 1, f.count(), "then they are cached")
	require.ErrorContains(t, notify(key2, certSerial1), "invalid wechat platform signature", "the serial picks the key; a different signer fails")

	// WeChat Pay rotates in a new certificate: its first callback refreshes the cache once.
	f.set(func(f *fakeCertServer) { f.certs[certSerial2] = cert2 })
	backdateCerts(t, p, wechatCertRetryWait)
	require.NoError(t, notify(key2, certSerial2))
	require.Equal(t, 2, f.count())
	require.NoError(t, notify(key1, certSerial1), "the old certificate still verifies until it expires")

	// A serial nobody has: one refresh, then no more downloads within the minute.
	backdateCerts(t, p, wechatCertRetryWait)
	require.ErrorContains(t, notify(key1, "ABCDEF0123456789"), "no WeChat Pay key")
	require.ErrorContains(t, notify(key1, "ABCDEF0123456789"), "no WeChat Pay key")
	require.Equal(t, 3, f.count())

	// Every 12 hours the certificates are fetched again; a failed fetch keeps the cached ones.
	f.set(func(f *fakeCertServer) { f.fail = true })
	backdateCerts(t, p, wechatCertRefresh+time.Minute)
	require.NoError(t, notify(key1, certSerial1))
	require.Equal(t, 4, f.count())
	f.set(func(f *fakeCertServer) { f.fail = false })
	backdateCerts(t, p, wechatCertRefresh+time.Minute)
	require.NoError(t, notify(key2, certSerial2))
	require.Equal(t, 5, f.count())

	// Without a serial only the pasted platform key is tried.
	require.ErrorContains(t, notify(key1, ""), "platform public key is required")
	withPasted := *p
	withPasted.PlatformPub = cert1
	require.NoError(t, wechatNotifier(t, &withPasted)(key1, ""))
}

func TestWechatPlatformCertificateDownloadChecks(t *testing.T) {
	merchantPriv, merchantPubPEM, _ := generateTestRSAKeypair(t)
	merchantPub, err := ParseRSAPublicKey(merchantPubPEM)
	require.NoError(t, err)
	expired, oldKey := selfSignedCert(t, certSerial1, time.Now().Add(-time.Hour))
	valid, key2 := selfSignedCert(t, certSerial2, time.Now().Add(time.Hour))

	f, srv := newFakeCertServer(t, merchantPub, map[string]string{certSerial1: expired, certSerial2: valid})
	p := &WechatPayProvider{AppID: "wx123456", MchID: "1600000001", SerialNo: "S1", APIv3Key: testAPIv3Key, PrivateKey: merchantPriv, APIBaseURL: srv.URL}
	notify := wechatNotifier(t, p)
	require.NoError(t, notify(key2, certSerial2))
	require.ErrorContains(t, notify(oldKey, certSerial1), "no WeChat Pay key", "an expired certificate is dropped")

	// Certificates not sealed with this merchant's APIv3 key are refused.
	f2, srv2 := newFakeCertServer(t, merchantPub, map[string]string{certSerial2: valid})
	f2.set(func(f *fakeCertServer) { f.apiV3Key = "ffffffffffffffffffffffffffffffff" })
	p2 := *p
	p2.APIBaseURL = srv2.URL
	require.ErrorContains(t, wechatNotifier(t, &p2)(key2, certSerial2), "wechat platform certificate")

	// A certificate filed under another serial is refused too.
	_, srv3 := newFakeCertServer(t, merchantPub, map[string]string{certSerial1: valid})
	p3 := *p
	p3.APIBaseURL = srv3.URL
	require.ErrorContains(t, wechatNotifier(t, &p3)(key2, certSerial1), "does not hold the RSA key of that serial")
	require.Equal(t, 1, f.count())
}

func TestWechatPublicKeyMode(t *testing.T) {
	merchantPriv, merchantPubPEM, _ := generateTestRSAKeypair(t)
	merchantPub, err := ParseRSAPublicKey(merchantPubPEM)
	require.NoError(t, err)
	_, wechatPubPEM, wechatKey := generateTestRSAKeypair(t)
	cert1, key1 := selfSignedCert(t, certSerial1, time.Now().Add(time.Hour))
	f, srv := newFakeCertServer(t, merchantPub, map[string]string{certSerial1: cert1})
	const keyID = "PUB_KEY_ID_0114232134912410000000000000"
	p := &WechatPayProvider{
		AppID: "wx123456", MchID: "1600000001", SerialNo: "S1", APIv3Key: testAPIv3Key, PrivateKey: merchantPriv,
		PublicKeyID: keyID, PublicKey: wechatPubPEM, APIBaseURL: srv.URL,
	}
	notify := wechatNotifier(t, p)

	require.NoError(t, notify(wechatKey, keyID), "the public key ID in Wechatpay-Serial picks the WeChat Pay public key")
	require.Equal(t, 0, f.count(), "no certificates needed")
	require.ErrorContains(t, notify(wechatKey, "PUB_KEY_ID_0999"), "not the configured wechat_public_key_id")
	require.ErrorContains(t, notify(key1, keyID), "invalid wechat platform signature")
	require.Equal(t, 0, f.count(), "another public key ID never triggers a download")

	// Both modes at once, as while a merchant moves from certificates to the public key.
	require.NoError(t, notify(key1, certSerial1))
	require.Equal(t, 1, f.count())
	require.NoError(t, notify(wechatKey, keyID))
}
