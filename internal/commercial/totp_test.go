// 职责: 用 RFC 6238 附录 B 的 SHA1 测试向量验证 TOTP 算法，并覆盖时间容差、重放拒绝、otpauth URI 和恢复码的一次性使用。
// 关联文件:
//   internal/commercial/totp.go

package commercial

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// rfc6238Seed is the SHA1 seed of RFC 6238 Appendix B.
const rfc6238Seed = "12345678901234567890"

func TestHOTPMatchesRFC6238AppendixB(t *testing.T) {
	for _, tc := range []struct {
		unix int64
		code string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	} {
		require.Equal(t, tc.code, hotp([]byte(rfc6238Seed), uint64(tc.unix/totpPeriod), 8), "T=%d", tc.unix)
		// Six digits are the low six of the same truncated value.
		require.Equal(t, tc.code[2:], hotp([]byte(rfc6238Seed), uint64(tc.unix/totpPeriod), totpDigits), "T=%d", tc.unix)
	}
}

func TestMatchTOTPAcceptsOneStepOfSkewAndRejectsReplay(t *testing.T) {
	secret := totpEncoding.EncodeToString([]byte(rfc6238Seed))
	at := time.Unix(59, 0) // step 1, code 287082

	step, ok := matchTOTP(secret, "287082", at, 0)
	require.True(t, ok)
	require.EqualValues(t, 1, step)

	_, ok = matchTOTP(strings.ToLower(secret), " 287 082 ", at, 0)
	require.True(t, ok, "lowercase secrets and spaced codes still match")

	_, ok = matchTOTP(secret, "287082", at.Add(totpPeriod*time.Second), 0)
	require.True(t, ok, "one step late is accepted")
	_, ok = matchTOTP(secret, "287082", at.Add(-totpPeriod*time.Second), 0)
	require.True(t, ok, "one step early is accepted")
	_, ok = matchTOTP(secret, "287082", at.Add(2*totpPeriod*time.Second), 0)
	require.False(t, ok, "two steps late is rejected")

	_, ok = matchTOTP(secret, "287082", at, 1)
	require.False(t, ok, "a step at or before the last used one is a replay")

	for _, bad := range []string{"", "28708", "2870822", "abcdef", "287083"} {
		_, ok = matchTOTP(secret, bad, at, 0)
		require.False(t, ok, "%q must not match", bad)
	}
	_, ok = matchTOTP("not base32!", "287082", at, 0)
	require.False(t, ok)
}

func TestNewTOTPSecretRoundTrips(t *testing.T) {
	secret, err := newTOTPSecret()
	require.NoError(t, err)
	require.Len(t, secret, 32, "20 bytes encode to 32 unpadded base32 characters")
	key, err := totpEncoding.DecodeString(secret)
	require.NoError(t, err)

	now := time.Now()
	code := hotp(key, uint64(now.Unix()/totpPeriod), totpDigits)
	_, ok := matchTOTP(secret, code, now, 0)
	require.True(t, ok)
}

func TestTOTPURI(t *testing.T) {
	uri := totpURI("AI Routers", "a+b@example.com", "JBSWY3DPEHPK3PXP")
	require.True(t, strings.HasPrefix(uri, "otpauth://totp/AI%20Routers:a%2Bb@example.com?"), uri)
	require.NotContains(t, uri, "+")

	parsed, err := url.Parse(uri)
	require.NoError(t, err)
	q := parsed.Query()
	require.Equal(t, "JBSWY3DPEHPK3PXP", q.Get("secret"))
	require.Equal(t, "AI Routers", q.Get("issuer"))
	require.Equal(t, "SHA1", q.Get("algorithm"))
	require.Equal(t, "6", q.Get("digits"))
	require.Equal(t, "30", q.Get("period"))

	require.Contains(t, totpURI("Evil:Brand", "u@example.com", "S"), "/EvilBrand:u@example.com?", "a colon in the issuer would split the label")
}

func TestRecoveryCodesWorkOnce(t *testing.T) {
	codes, stored, err := newRecoveryCodes()
	require.NoError(t, err)
	require.Len(t, codes, recoveryCodeCount)
	require.Len(t, stored, recoveryCodeCount)
	seen := map[string]bool{}
	for i, code := range codes {
		require.Regexp(t, `^[a-z2-7]{4}-[a-z2-7]{4}-[a-z2-7]{4}-[a-z2-7]{4}$`, code)
		require.Equal(t, hashRecoveryCode(code), stored[i].Hash, "only the hash is stored")
		require.False(t, seen[code])
		seen[code] = true
	}

	typed := strings.ToUpper(strings.ReplaceAll(codes[3], "-", " "))
	require.True(t, useRecoveryCode(stored, typed), "case, spaces and dashes are ignored")
	require.True(t, stored[3].Used)
	require.False(t, useRecoveryCode(stored, codes[3]), "a used code does not work again")
	require.False(t, useRecoveryCode(stored, ""))
	require.False(t, useRecoveryCode(stored, "aaaa-bbbb-cccc-dddd"))
	require.True(t, useRecoveryCode(stored, codes[4]))
}
