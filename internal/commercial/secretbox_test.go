// 职责: 测试 SecretBox：加解密往返、三种密钥格式、旧明文兼容，以及错误密钥、篡改和未配置密钥时的报错。
// 关联文件:
//   internal/commercial/secretbox.go

package commercial

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSecretBox_RoundTripAndLegacyPlaintext(t *testing.T) {
	const secret = "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----"
	raw := bytes.Repeat([]byte{0x5a}, 32)

	for _, key := range []string{hex.EncodeToString(raw), base64.StdEncoding.EncodeToString(raw), "  any passphrase longer than 32 chars is sha256-hashed\n"} {
		box := NewSecretBox(key)
		require.True(t, box.Enabled())

		enc, err := box.Encrypt(secret)
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(enc, "enc:v1:"))
		require.NotContains(t, enc, "PRIVATE KEY")

		other, err := box.Encrypt(secret)
		require.NoError(t, err)
		require.NotEqual(t, enc, other, "each encryption uses a fresh nonce")

		again, err := box.Encrypt(enc)
		require.NoError(t, err)
		require.Equal(t, enc, again, "already-encrypted values are not wrapped twice")

		dec, err := box.Decrypt(enc)
		require.NoError(t, err)
		require.Equal(t, secret, dec)

		legacy, err := box.Decrypt("legacy-plaintext-secret")
		require.NoError(t, err)
		require.Equal(t, "legacy-plaintext-secret", legacy)

		empty, err := box.Encrypt("")
		require.NoError(t, err)
		require.Empty(t, empty)
	}

	// Hex and base64 of the same 32 bytes must be the same key, not two SHA-256 derivations.
	enc, err := NewSecretBox(hex.EncodeToString(raw)).Encrypt("shared")
	require.NoError(t, err)
	dec, err := NewSecretBox(base64.StdEncoding.EncodeToString(raw)).Decrypt(enc)
	require.NoError(t, err)
	require.Equal(t, "shared", dec)
}

func TestSecretBox_Errors(t *testing.T) {
	enc, err := NewSecretBox("key-one").Encrypt("secret")
	require.NoError(t, err)

	_, err = NewSecretBox("key-two").Decrypt(enc)
	require.ErrorContains(t, err, "wrong commercial.secret_key")

	_, err = NewSecretBox("").Decrypt(enc)
	require.ErrorContains(t, err, "not configured")

	sealed, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, "enc:v1:"))
	require.NoError(t, err)
	sealed[len(sealed)-1] ^= 0x01
	_, err = NewSecretBox("key-one").Decrypt("enc:v1:" + base64.StdEncoding.EncodeToString(sealed))
	require.Error(t, err, "tampered ciphertext must not decrypt")

	for _, bad := range []string{"enc:v1:%%%", "enc:v1:" + base64.StdEncoding.EncodeToString([]byte("short"))} {
		_, err = NewSecretBox("key-one").Decrypt(bad)
		require.ErrorContains(t, err, "malformed", bad)
	}
}

func TestSecretBox_NoKeyKeepsPlaintext(t *testing.T) {
	box := NewSecretBox(" ")
	require.False(t, box.Enabled())

	for range 2 { // the plaintext warning is logged once; both calls still succeed
		out, err := box.Encrypt("plain-secret")
		require.NoError(t, err)
		require.Equal(t, "plain-secret", out)
	}
	out, err := box.Decrypt("plain-secret")
	require.NoError(t, err)
	require.Equal(t, "plain-secret", out)
}
