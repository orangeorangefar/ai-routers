// 职责: 为微信支付回调选验签公钥：按 Wechatpay-Serial 选用微信支付公钥（公钥模式）或平台证书（自动下载、按序列号缓存、12 小时刷新），都没有时用手工粘贴的平台公钥。
// 关联文件:
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/provider.go
//   internal/commercial/service_orders.go
// 注意事项:
//   /v3/certificates 的答复不验签：证书用 APIv3 密钥做 AEAD 加密，能解开就是微信支付发的（只有微信支付和商户有这个密钥），连接只走 TLS。
//   缓存按 API 地址 + 商户号分开、进程内共享；没见过的序列号触发的下载每分钟最多一次，伪造的序列号刷不爆下载接口。
//   序列号以 PUB_KEY_ID_ 开头却不是本商户配置的公钥 ID 时直接拒绝，不去下载证书。回调不带序列号时只用手工平台公钥。

package payment

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	wechatCertRefresh     = 12 * time.Hour
	wechatCertRetryWait   = time.Minute
	wechatPublicKeyPrefix = "PUB_KEY_ID_"
)

// wechatCertSet is the platform certificates of one merchant, by upper-case serial number.
type wechatCertSet struct {
	mu        sync.Mutex
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time
	triedAt   time.Time
}

var wechatCerts sync.Map // apiBase + "|" + mchID → *wechatCertSet

// notifyKey returns the key a callback naming serial in Wechatpay-Serial must be signed with.
func (p *WechatPayProvider) notifyKey(ctx context.Context, serial string) (*rsa.PublicKey, error) {
	serial = strings.TrimSpace(serial)
	if id := strings.TrimSpace(p.PublicKeyID); id != "" && strings.EqualFold(serial, id) {
		return ParseRSAPublicKey(p.PublicKey)
	}
	if strings.HasPrefix(strings.ToUpper(serial), wechatPublicKeyPrefix) {
		return nil, fmt.Errorf("wechat callback is signed with public key %s, not the configured wechat_public_key_id", serial)
	}
	var certErr error
	if serial != "" && p.canDownloadCerts() {
		var key *rsa.PublicKey
		if key, certErr = p.platformCert(ctx, serial); key != nil {
			return key, nil
		}
	}
	if strings.TrimSpace(p.PlatformPub) != "" {
		return ParseRSAPublicKey(p.PlatformPub)
	}
	return nil, errors.Join(fmt.Errorf("no WeChat Pay key for Wechatpay-Serial %q: wechat platform public key is required for webhook signature verification, "+
		"or the WeChat Pay public key or platform certificate with that serial", serial), certErr)
}

// canDownloadCerts reports whether the merchant credentials for calling /v3/certificates are there.
func (p *WechatPayProvider) canDownloadCerts() bool {
	for _, v := range []string{p.MchID, p.SerialNo, p.PrivateKey, p.APIv3Key} {
		if strings.TrimSpace(v) == "" {
			return false
		}
	}
	return true
}

// platformCert returns the platform certificate key with serial, downloading the certificates when the
// cache is over 12 hours old or does not have that serial, at most once a minute. A download that fails
// leaves the cached keys in use. It returns nil, nil for a serial the certificates do not have.
// ponytail: one lock per merchant held over the download, so callbacks wait for a refresh; fine at callback rates.
func (p *WechatPayProvider) platformCert(ctx context.Context, serial string) (*rsa.PublicKey, error) {
	v, _ := wechatCerts.LoadOrStore(p.apiBase()+"|"+strings.TrimSpace(p.MchID), &wechatCertSet{})
	set, ok := v.(*wechatCertSet)
	if !ok {
		set = &wechatCertSet{}
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	serial = strings.ToUpper(serial)
	now := time.Now()
	key := set.keys[serial]
	if (key == nil || now.Sub(set.fetchedAt) > wechatCertRefresh) && now.Sub(set.triedAt) >= wechatCertRetryWait {
		set.triedAt = now
		keys, err := p.downloadCerts(ctx)
		if err != nil {
			return key, err
		}
		set.keys, set.fetchedAt = keys, now
		key = keys[serial]
	}
	return key, nil
}

// downloadCerts fetches and decrypts the merchant's platform certificates, skipping expired ones.
func (p *WechatPayProvider) downloadCerts(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	status, body, err := p.api(ctx, http.MethodGet, "/v3/certificates", nil)
	if err != nil {
		return nil, fmt.Errorf("wechat platform certificates: %w", err)
	}
	if status != http.StatusOK {
		var e wechatAPIError
		_ = json.Unmarshal(body, &e)
		return nil, fmt.Errorf("wechat platform certificates: HTTP %d %s %s", status, e.Code, e.Message)
	}
	var ans struct {
		Data []struct {
			SerialNo           string `json:"serial_no"`
			EncryptCertificate struct {
				AssociatedData string `json:"associated_data"`
				Nonce          string `json:"nonce"`
				Ciphertext     string `json:"ciphertext"`
			} `json:"encrypt_certificate"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &ans); err != nil {
		return nil, fmt.Errorf("decode wechat platform certificates: %w", err)
	}
	keys := map[string]*rsa.PublicKey{}
	for _, c := range ans.Data {
		e := c.EncryptCertificate
		plain, err := DecryptWechatResource(p.APIv3Key, e.AssociatedData, e.Nonce, e.Ciphertext)
		if err != nil {
			return nil, fmt.Errorf("wechat platform certificate %s: %w", c.SerialNo, err)
		}
		block, _ := pem.Decode(plain)
		if block == nil {
			return nil, fmt.Errorf("wechat platform certificate %s is not PEM", c.SerialNo)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("wechat platform certificate %s: %w", c.SerialNo, err)
		}
		pub, ok := cert.PublicKey.(*rsa.PublicKey)
		if !ok || !strings.EqualFold(strings.TrimLeft(c.SerialNo, "0"), strings.TrimLeft(cert.SerialNumber.Text(16), "0")) {
			return nil, fmt.Errorf("wechat platform certificate %s does not hold the RSA key of that serial", c.SerialNo)
		}
		if time.Now().After(cert.NotAfter) {
			continue
		}
		keys[strings.ToUpper(c.SerialNo)] = pub
	}
	if len(keys) == 0 {
		return nil, errors.New("wechat platform certificates: none is valid")
	}
	return keys, nil
}
