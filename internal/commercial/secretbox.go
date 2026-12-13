// 职责: 用 AES-256-GCM 加密落库的短密钥（支付私钥、SMTP 密码等），并兼容读取未加密的旧明文。
// 关联文件:
//   internal/commercial/config.go
//   internal/commercial/service.go
//   conf/conf.go
// 注意事项:
//   密文格式固定为 "enc:v1:" + base64(nonce||ciphertext)；没有该前缀的值视为旧明文原样返回。
//   未配置 commercial.secret_key 时 Encrypt 原样返回明文并只告警一次；配置后旧明文要重新保存才会被加密。
//   更换密钥后旧密文无法解密：轮换时先用旧密钥解密，再用新密钥重新保存。

package commercial

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"

	"github.com/looplj/axonhub/internal/log"
)

const secretBoxPrefix = "enc:v1:"

// SecretBox encrypts short secrets at rest. The zero key (empty commercial.secret_key) disables encryption.
type SecretBox struct {
	aead     cipher.AEAD
	warnOnce sync.Once
}

// NewSecretBox builds the AES-256 key from a 64-char hex string or standard base64 of 32 bytes;
// any other non-empty string is stretched with SHA-256.
func NewSecretBox(key string) *SecretBox {
	key = strings.TrimSpace(key)
	if key == "" {
		return &SecretBox{}
	}
	raw, err := hex.DecodeString(key)
	if err != nil || len(raw) != 32 {
		raw, err = base64.StdEncoding.DecodeString(key)
		if err != nil || len(raw) != 32 {
			sum := sha256.Sum256([]byte(key))
			raw = sum[:]
		}
	}
	block, _ := aes.NewCipher(raw) // a 32-byte key cannot fail
	aead, _ := cipher.NewGCM(block)
	return &SecretBox{aead: aead}
}

// Enabled reports whether a secret key is configured.
func (b *SecretBox) Enabled() bool { return b.aead != nil }

// Encrypt seals plaintext as "enc:v1:..." Empty and already-encrypted values pass through unchanged,
// as does everything when no key is configured.
func (b *SecretBox) Encrypt(plaintext string) (string, error) {
	if plaintext == "" || strings.HasPrefix(plaintext, secretBoxPrefix) {
		return plaintext, nil
	}
	if b.aead == nil {
		b.warnOnce.Do(func() {
			log.Warn(context.Background(), "commercial.secret_key is not configured; commercial secrets are stored in plaintext")
		})
		return plaintext, nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return secretBoxPrefix + base64.StdEncoding.EncodeToString(b.aead.Seal(nonce, nonce, []byte(plaintext), nil)), nil
}

// Decrypt opens a value produced by Encrypt. Values without the "enc:v1:" prefix are legacy plaintext.
func (b *SecretBox) Decrypt(value string) (string, error) {
	encoded, ok := strings.CutPrefix(value, secretBoxPrefix)
	if !ok {
		return value, nil
	}
	if b.aead == nil {
		return "", errors.New("decrypt secret: commercial.secret_key is not configured")
	}
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	n := b.aead.NonceSize()
	if err != nil || len(sealed) < n {
		return "", errors.New("decrypt secret: malformed ciphertext")
	}
	plain, err := b.aead.Open(nil, sealed[:n], sealed[n:], nil)
	if err != nil {
		return "", errors.New("decrypt secret: wrong commercial.secret_key or corrupted value")
	}
	return string(plain), nil
}
