// 职责: 实现 RFC 6238 TOTP（HMAC-SHA1、6 位、30 秒步长、前后各容差 1 步）与 otpauth URI，以及一次性恢复码的生成、比对和哈希。
// 关联文件:
//   internal/commercial/service_mfa.go
//   internal/commercial/store_mfa.go
// 注意事项:
//   matchTOTP 只接受步长大于 lastStep 的验证码，调用方必须用条件更新把命中的步长落库，否则同一验证码可在 90 秒内重放。
//   恢复码有 80 位随机熵，所以只存不加盐的 SHA-256；比对用常量时间。

package commercial

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP is HMAC-SHA1, the algorithm authenticator apps implement.
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	totpDigits        = 6
	totpPeriod        = 30 // seconds per step
	totpSkew          = 1  // steps accepted before and after the current one
	totpSecretBytes   = 20 // 160 bits, as RFC 4226 recommends
	recoveryCodeCount = 10
	recoveryCodeBytes = 10 // 80 bits: 16 base32 characters
)

var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// recoveryCode is one stored recovery code: the SHA-256 of its normalized form and whether it was used.
type recoveryCode struct {
	Hash string `json:"hash"`
	Used bool   `json:"used"`
}

func newTOTPSecret() (string, error) {
	raw := make([]byte, totpSecretBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return totpEncoding.EncodeToString(raw), nil
}

// hotp is RFC 4226 HOTP: HMAC-SHA1 of the big-endian counter, dynamically truncated to digits.
func hotp(key []byte, counter uint64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	code := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, code%mod)
}

// matchTOTP returns the step within totpSkew of now, and after lastStep, whose code equals code.
func matchTOTP(secret, code string, now time.Time, lastStep int64) (int64, bool) {
	key, err := totpEncoding.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if err != nil || len(key) == 0 || len(code) != totpDigits {
		return 0, false
	}
	current := now.Unix() / totpPeriod
	for step := current - totpSkew; step <= current+totpSkew; step++ {
		if step <= lastStep || step < 0 {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hotp(key, uint64(step), totpDigits)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// totpURI is the Key URI Format that authenticator apps scan: otpauth://totp/Issuer:account?secret=...
func totpURI(issuer, account, secret string) string {
	issuer = strings.ReplaceAll(issuer, ":", "")
	query := url.Values{
		"secret":    {secret},
		"issuer":    {issuer},
		"algorithm": {"SHA1"},
		"digits":    {fmt.Sprint(totpDigits)},
		"period":    {fmt.Sprint(totpPeriod)},
	}
	// Apps decode '+' literally, so spaces must travel as %20 and a '+' in an email as %2B.
	label := strings.ReplaceAll(url.PathEscape(issuer+":"+account), "+", "%2B")
	return "otpauth://totp/" + label + "?" + strings.ReplaceAll(query.Encode(), "+", "%20")
}

// newRecoveryCodes returns codes formatted xxxx-xxxx-xxxx-xxxx and the records to store for them.
func newRecoveryCodes() ([]string, []recoveryCode, error) {
	codes := make([]string, recoveryCodeCount)
	stored := make([]recoveryCode, recoveryCodeCount)
	for i := range codes {
		raw := make([]byte, recoveryCodeBytes)
		if _, err := rand.Read(raw); err != nil {
			return nil, nil, err
		}
		s := strings.ToLower(totpEncoding.EncodeToString(raw))
		codes[i] = s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
		stored[i] = recoveryCode{Hash: hashRecoveryCode(s)}
	}
	return codes, stored, nil
}

// hashRecoveryCode ignores case, spaces and dashes, so codes can be typed back loosely.
func hashRecoveryCode(code string) string {
	normalized := strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(code))
	if normalized == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// useRecoveryCode marks the unused code matching code as used and reports whether there was one.
func useRecoveryCode(codes []recoveryCode, code string) bool {
	want := hashRecoveryCode(code)
	if want == "" {
		return false
	}
	match := -1
	for i, c := range codes {
		if !c.Used && subtle.ConstantTimeCompare([]byte(c.Hash), []byte(want)) == 1 {
			match = i
		}
	}
	if match < 0 {
		return false
	}
	codes[match].Used = true
	return true
}
