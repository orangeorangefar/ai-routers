// 职责: 定义商业化支付网关统一接口（下单、回调验签、查单、关单、退款与退款查询）、请求/响应结构，以及网关 API 调用与 PEM 密钥解析等通用工具。
// 关联文件:
//   internal/commercial/payment/easypay.go
//   internal/commercial/payment/alipay.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/stripe.go
//   internal/commercial/payment/nowpayments.go
//   internal/commercial/service_orders.go
// 注意事项:
//   查单、关单和退款的答复不验签、只信 TLS：doQuery 要求 https（测试用的回环地址除外）且不跟随重定向；
//   易支付把商户密钥放在查单 URL 里，doQuery 返回的错误不能带 URL。
//   CloseOrder 遇到渠道拒绝关单时要先查单分清「已付」和「早已关闭」：已付返回付款结果交给调用方核销，不能当成关单失败。

package payment

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/looplj/axonhub/llm/httpclient"
)

// CheckoutRequest describes a unified checkout initiation request for any payment gateway.
type CheckoutRequest struct {
	OrderNo        string
	Subject        string
	PayChannel     string // "alipay" | "wxpay" | "card" | "crypto" | "sandbox"
	AmountCNYCents int64  // Used by CNY providers (EasyPay, Alipay, WeChat)
	AmountUSDCents int64  // Used by USD providers (Stripe, NOWPayments)
	Currency       string // "CNY" | "USD"
	NotifyURL      string
	ReturnURL      string
	ClientIP       string
	ExpiresAt      time.Time // When the order expires; gateways that support it close the payment then
	// Mobile pays in a phone browser through the channel's mobile web product: Alipay wap.pay, WeChat Pay
	// H5. The other channels ignore it.
	Mobile bool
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

	// Kind says what a callback reports: "" is a payment answer as above, else one of the Notify* kinds.
	Kind          string
	EventID       string        // the gateway's id of the event, when it has one: each event is applied once
	EventType     string        // the gateway's name of the event, e.g. checkout.session.completed
	Refund        *RefundResult // NotifyRefund: the refund's new state
	RefundedCents int64         // NotifyChargeRefunded: all the gateway has refunded of the payment so far
	Dispute       *Dispute      // NotifyDispute
}

// Callback kinds besides a payment answer, see NotifyResult.Kind. OrderNo is "" when no order of this
// site made the payment.
const (
	NotifyRefund         = "refund"          // a refund of the order changed state
	NotifyPaymentFailed  = "payment_failed"  // the order's payment failed after checkout; it will not arrive
	NotifyChargeRefunded = "charge_refunded" // the gateway refunded some of the payment, maybe not through this site
	NotifyDispute        = "dispute"         // the payer disputed the payment with their bank
	NotifyIgnored        = "ignored"         // a verified event this site does not act on
)

// Dispute is a payer's chargeback of an order's payment.
type Dispute struct {
	ID          string
	ChargeID    string
	AmountCents int64
	Currency    string
	Reason      string // e.g. fraudulent
	Status      string // e.g. needs_response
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
			OrderID string `json:"order_id"`
			Data    struct {
				Object struct {
					ClientReferenceID string            `json:"client_reference_id"`
					Metadata          map[string]string `json:"metadata"`
				} `json:"object"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &evt) == nil { // Stripe, NOWPayments
			no = evt.Data.Object.Metadata["order_no"]
			if no == "" {
				no = evt.Data.Object.ClientReferenceID
			}
			if no == "" {
				no = evt.OrderID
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
	for i := range len(intPart) {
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
		for i := range len(frac) {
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
	// QueryOrder asks the gateway about orderNo; providerTradeNo is the gateway id saved at checkout
	// (Stripe's session id). A gateway that never saw the order answers unpaid. Ack fields are unset.
	QueryOrder(ctx context.Context, orderNo, providerTradeNo string) (*NotifyResult, error)
	// CloseOrder closes the order at the gateway so that it takes no payment from now on, and returns
	// nil, nil; an order the gateway never opened counts as closed. When the gateway has already taken
	// the payment it returns that paid answer instead, to be settled like a callback (Ack fields unset).
	CloseOrder(ctx context.Context, orderNo, providerTradeNo string) (*NotifyResult, error)
	// Refund asks the gateway to return req.AmountCents of a paid order. req.RefundNo makes it idempotent:
	// sending the same refund again gets the first one's outcome, never a second refund. An error means
	// the outcome is unknown and the refund may have been made, except ErrRefundNotSupported: it was not.
	Refund(ctx context.Context, req RefundRequest) (*RefundResult, error)
	// QueryRefund asks about a refund sent before; RefundNotFound means the gateway never got it.
	QueryRefund(ctx context.Context, req RefundRequest) (*RefundResult, error)
}

// CredentialTester is optionally implemented by gateways that validate credentials without QueryOrder
// (for example, invoice-based gateways where a payment ID is only created after the payer chooses a coin).
type CredentialTester interface {
	TestCredentials(ctx context.Context) (string, error)
}

var (
	// ErrQueryNotSupported is QueryOrder's answer for a channel without an order query.
	ErrQueryNotSupported = errors.New("this payment channel has no order query")
	// ErrCloseNotSupported is CloseOrder's answer for a channel that cannot close orders: its payment
	// page stays usable until the gateway's own timeout.
	ErrCloseNotSupported = errors.New("this payment channel cannot close orders")
)

// queryClient never follows redirects: query and close answers are trusted on TLS alone, so they must
// come from the configured host itself.
var queryClient = &http.Client{
	Timeout:       15 * time.Second,
	Transport:     httpclient.NewHttpClient(httpclient.WithOutboundGuard(true)).GetNativeClient().Transport,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// doQuery sends an order query, close or refund call and returns the HTTP status and up to 1 MiB of body.
// Answers are not signature-checked, so the URL must be https (loopback hosts aside, for tests). Errors
// leave the URL out: EasyPay puts the merchant key in it. Callers prefix errors with the call made.
func doQuery(req *http.Request) (int, []byte, error) {
	if host := req.URL.Hostname(); req.URL.Scheme != "https" && host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return 0, nil, fmt.Errorf("needs an https gateway URL, not %s://%s", req.URL.Scheme, host)
	}
	resp, err := queryClient.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, fmt.Errorf("read answer: %w", err)
	}
	return resp.StatusCode, body, nil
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
		end := min(i+64, len(clean))
		b.WriteString(clean[i:end])
		b.WriteByte('\n')
	}
	b.WriteString("-----END " + defaultType + "-----\n")
	return []byte(b.String())
}
