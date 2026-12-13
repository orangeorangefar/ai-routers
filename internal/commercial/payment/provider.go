// 职责: 定义商业化支付网关统一接口、下单请求/响应结构及通用 PEM 密钥解析工具。
// 关联文件:
//   internal/commercial/payment/easypay.go
//   internal/commercial/payment/alipay.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/stripe.go
//   internal/commercial/service_orders.go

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
	"net/url"
	"regexp"
	"strings"
	"time"
)

// CheckoutRequest describes a unified checkout initiation request for any payment gateway.
type CheckoutRequest struct {
	OrderNo        string
	Subject        string
	PayChannel     string // "alipay" | "wxpay" | "card" | "sandbox"
	AmountCNYCents int64  // Used by CNY providers (EasyPay, Alipay, WeChat)
	AmountUSDCents int64  // Used by USD providers (Stripe)
	Currency       string // "CNY" | "USD"
	NotifyURL      string
	ReturnURL      string
	ClientIP       string
	ExpiresAt      time.Time // When the order expires; gateways that support it close the payment then
}

// chinaTZ is Beijing time (UTC+8, no daylight saving), which Alipay and WeChat Pay timestamps use.
var chinaTZ = time.FixedZone("CST", 8*3600)

// CheckoutResult holds checkout redirect URL or native QR code data returned to the frontend.
type CheckoutResult struct {
	PayURL          string
	QRCode          string
	ProviderTradeNo string
}

// NotifyResult holds verified payment callback details.
type NotifyResult struct {
	OrderNo         string
	ProviderTradeNo string
	Paid            bool
	PaidAmountCents int64  // Verified amount in minor currency units (CNY fen or USD cents)
	Currency        string // "CNY" | "USD"
	VerifyAmount    bool   // When true, callers MUST match PaidAmountCents & Currency against the stored order
	TradeStatus     string // The gateway's own status, e.g. TRADE_SUCCESS or NOTPAY, for the payment event log
	AckBody         string
	AckContentType  string
}

var claimedOrderNoPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ClaimedOrderNo returns the order number a callback names, read without verifying it, so a rejected
// callback can still be filed under its order. Never settle anything on it. WeChat encrypts the order
// number, so its callbacks yield "".
func ClaimedOrderNo(r *http.Request, body []byte) string {
	no := r.URL.Query().Get("out_trade_no") // EasyPay
	if no == "" {
		if form, err := url.ParseQuery(string(body)); err == nil {
			no = form.Get("out_trade_no") // Alipay, EasyPay POST
		}
	}
	if no == "" {
		var evt struct {
			Data struct {
				Object struct {
					ClientReferenceID string            `json:"client_reference_id"`
					Metadata          map[string]string `json:"metadata"`
				} `json:"object"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &evt) == nil { // Stripe
			no = evt.Data.Object.Metadata["order_no"]
			if no == "" {
				no = evt.Data.Object.ClientReferenceID
			}
		}
	}
	if no = strings.TrimSpace(no); !claimedOrderNoPattern.MatchString(no) {
		return ""
	}
	return no
}

// ParseDecimalToCents parses a positive decimal currency string (e.g. "72.00", "0.01", "100")
// into exact integer minor units (cents/fen) without floating-point rounding drift.
func ParseDecimalToCents(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("empty amount")
	}
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, fmt.Errorf("invalid signed amount: %q", raw)
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("malformed decimal amount: %q", raw)
	}
	intPart := parts[0]
	if intPart == "" {
		return 0, fmt.Errorf("missing integer part in amount: %q", raw)
	}
	var major int64
	for i := 0; i < len(intPart); i++ {
		c := intPart[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("non-digit in amount: %q", raw)
		}
		if major > (1<<62-1)/1000 {
			return 0, fmt.Errorf("amount overflow: %q", raw)
		}
		major = major*10 + int64(c-'0')
	}

	var minor int64
	if len(parts) == 2 {
		frac := parts[1]
		if len(frac) == 0 || len(frac) > 2 {
			return 0, fmt.Errorf("amount must have 1 or 2 decimal places: %q", raw)
		}
		for i := 0; i < len(frac); i++ {
			c := frac[i]
			if c < '0' || c > '9' {
				return 0, fmt.Errorf("non-digit in fractional amount: %q", raw)
			}
			minor = minor*10 + int64(c-'0')
		}
		if len(frac) == 1 {
			minor *= 10
		}
	}
	return major*100 + minor, nil
}

// Provider is implemented by each payment gateway adapter.
type Provider interface {
	Name() string
	CreateCheckout(ctx context.Context, req CheckoutRequest) (*CheckoutResult, error)
	VerifyNotify(r *http.Request, body []byte) (*NotifyResult, error)
}

// ParseRSAPrivateKey parses a PKCS1 or PKCS8 PEM private key (or raw base64 body without headers).
func ParseRSAPrivateKey(raw string) (*rsa.PrivateKey, error) {
	pemBytes := normalizePEM(raw, "PRIVATE KEY")
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("invalid RSA private key PEM")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("parsed PKCS8 key is not RSA")
		}
		return rsaKey, nil
	}
	rsaKey, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse RSA private key: %w", err)
	}
	return rsaKey, nil
}

// ParseRSAPublicKey parses a PKIX/X.509 certificate or RSA public key PEM (or raw base64 body).
func ParseRSAPublicKey(raw string) (*rsa.PublicKey, error) {
	trimmed := strings.TrimSpace(raw)
	var pemBytes []byte
	if strings.Contains(trimmed, "BEGIN CERTIFICATE") {
		pemBytes = []byte(trimmed)
	} else {
		pemBytes = normalizePEM(trimmed, "PUBLIC KEY")
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("invalid RSA public key PEM")
	}
	if block.Type == "CERTIFICATE" {
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse X509 certificate: %w", err)
		}
		rsaPub, ok := cert.PublicKey.(*rsa.PublicKey)
		if !ok {
			return nil, errors.New("certificate public key is not RSA")
		}
		return rsaPub, nil
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err == nil {
		rsaPub, ok := pub.(*rsa.PublicKey)
		if !ok {
			return nil, errors.New("parsed PKIX key is not RSA")
		}
		return rsaPub, nil
	}
	rsaPub, err := x509.ParsePKCS1PublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse RSA public key: %w", err)
	}
	return rsaPub, nil
}

func normalizePEM(raw, defaultType string) []byte {
	trimmed := strings.TrimSpace(raw)
	if strings.Contains(trimmed, "-----BEGIN ") {
		return []byte(trimmed)
	}
	// Wrap bare base64 string into standard 64-char PEM lines.
	clean := strings.ReplaceAll(strings.ReplaceAll(trimmed, "\r", ""), "\n", "")
	var b strings.Builder
	b.WriteString("-----BEGIN " + defaultType + "-----\n")
	for i := 0; i < len(clean); i += 64 {
		end := i + 64
		if end > len(clean) {
			end = len(clean)
		}
		b.WriteString(clean[i:end])
		b.WriteByte('\n')
	}
	b.WriteString("-----END " + defaultType + "-----\n")
	return []byte(b.String())
}
