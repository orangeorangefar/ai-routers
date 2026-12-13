// 职责: 实现微信支付官方 APIv3 Native 扫码下单、SHA256-RSA 签名、AEAD_AES_256_GCM 回调解密验签，以及按商户订单号查单与关单。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/service_orders.go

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
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const defaultWechatAPIBase = "https://api.mch.weixin.qq.com"

type WechatPayProvider struct {
	AppID       string
	MchID       string
	SerialNo    string
	APIv3Key    string
	PrivateKey  string
	PlatformPub string
	APIBaseURL  string
	HTTPClient  *http.Client
}

func (p *WechatPayProvider) Name() string { return "wechat" }

func (p *WechatPayProvider) apiBase() string {
	if base := strings.TrimRight(strings.TrimSpace(p.APIBaseURL), "/"); base != "" {
		return base
	}
	return defaultWechatAPIBase
}

func (p *WechatPayProvider) CreateCheckout(ctx context.Context, req CheckoutRequest) (*CheckoutResult, error) {
	if strings.TrimSpace(p.AppID) == "" || strings.TrimSpace(p.MchID) == "" || strings.TrimSpace(p.SerialNo) == "" || strings.TrimSpace(p.PrivateKey) == "" {
		return nil, errors.New("wechat pay APIv3 is not configured")
	}
	priv, err := ParseRSAPrivateKey(p.PrivateKey)
	if err != nil {
		return nil, err
	}

	payload := map[string]any{
		"appid":        p.AppID,
		"mchid":        p.MchID,
		"description":  req.Subject,
		"out_trade_no": req.OrderNo,
		"notify_url":   req.NotifyURL,
		"amount": map[string]any{
			"total":    req.AmountCNYCents,
			"currency": "CNY",
		},
	}
	if !req.ExpiresAt.IsZero() {
		payload["time_expire"] = req.ExpiresAt.In(chinaTZ).Format(time.RFC3339)
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	apiPath := "/v3/pay/transactions/native"
	authHeader, err := BuildWechatAuthHeader("POST", apiPath, string(bodyBytes), p.MchID, p.SerialNo, priv)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiBase()+apiPath, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Authorization", authHeader)

	client := p.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("wechat native create request: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("wechat native api status %d: %s", resp.StatusCode, string(respBody))
	}

	var parsed struct {
		CodeURL string `json:"code_url"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("decode wechat native response: %w", err)
	}
	if parsed.CodeURL == "" {
		return nil, errors.New("wechat response missing code_url")
	}
	return &CheckoutResult{
		QRCode: parsed.CodeURL,
	}, nil
}

// BuildWechatAuthHeader constructs the WECHATPAY2-SHA256-RSA2048 Authorization header.
func BuildWechatAuthHeader(method, canonicalURL, body, mchID, serialNo string, priv *rsa.PrivateKey) (string, error) {
	nonceBytes := make([]byte, 16)
	_, _ = rand.Read(nonceBytes)
	nonce := hex.EncodeToString(nonceBytes)
	ts := strconv.FormatInt(time.Now().Unix(), 10)

	msg := fmt.Sprintf("%s\n%s\n%s\n%s\n%s\n", method, canonicalURL, ts, nonce, body)
	hash := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, hash[:])
	if err != nil {
		return "", err
	}

	return fmt.Sprintf(
		`WECHATPAY2-SHA256-RSA2048 mchid="%s",nonce_str="%s",signature="%s",timestamp="%s",serial_no="%s"`,
		mchID, nonce, base64.StdEncoding.EncodeToString(sig), ts, serialNo,
	), nil
}

// DecryptWechatResource decrypts a WeChat APIv3 AEAD_AES_256_GCM callback resource payload.
func DecryptWechatResource(apiV3Key, associatedData, nonce, ciphertextB64 string) ([]byte, error) {
	if len(apiV3Key) != 32 {
		return nil, errors.New("wechat APIv3 key must be 32 bytes")
	}
	ct, err := base64.StdEncoding.DecodeString(ciphertextB64)
	if err != nil {
		return nil, fmt.Errorf("decode ciphertext: %w", err)
	}
	block, err := aes.NewCipher([]byte(apiV3Key))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, []byte(nonce), ct, []byte(associatedData))
	if err != nil {
		return nil, fmt.Errorf("decrypt wechat AEAD_AES_256_GCM: %w", err)
	}
	return plain, nil
}

func (p *WechatPayProvider) VerifyNotify(r *http.Request, body []byte) (*NotifyResult, error) {
	if strings.TrimSpace(p.APIv3Key) == "" {
		return nil, errors.New("wechat APIv3 key not configured")
	}
	if strings.TrimSpace(p.PlatformPub) == "" {
		return nil, errors.New("wechat platform public key is required for webhook signature verification")
	}

	// Strictly verify WeChat Pay platform RSA signature and anti-replay timestamp window (±5 minutes).
	ts := strings.TrimSpace(r.Header.Get("Wechatpay-Timestamp"))
	nonce := r.Header.Get("Wechatpay-Nonce")
	sigB64 := r.Header.Get("Wechatpay-Signature")
	if ts == "" || nonce == "" || sigB64 == "" {
		return nil, errors.New("missing WeChat Pay signature headers")
	}
	tsInt, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return nil, errors.New("invalid WeChat Pay timestamp header")
	}
	if math.Abs(float64(time.Now().Unix()-tsInt)) > 300 {
		return nil, errors.New("WeChat Pay webhook timestamp outside 5-minute tolerance window")
	}

	pub, err := ParseRSAPublicKey(p.PlatformPub)
	if err != nil {
		return nil, err
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		return nil, fmt.Errorf("decode wechat signature: %w", err)
	}
	msg := fmt.Sprintf("%s\n%s\n%s\n", ts, nonce, string(body))
	hash := sha256.Sum256([]byte(msg))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, hash[:], sig); err != nil {
		return nil, fmt.Errorf("invalid wechat platform signature: %w", err)
	}

	var envelope struct {
		EventType string `json:"event_type"`
		Resource  struct {
			Algorithm      string `json:"algorithm"`
			Ciphertext     string `json:"ciphertext"`
			AssociatedData string `json:"associated_data"`
			Nonce          string `json:"nonce"`
		} `json:"resource"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("parse wechat notify envelope: %w", err)
	}
	if envelope.Resource.Ciphertext == "" {
		return nil, errors.New("missing encrypted resource in wechat notify")
	}

	plain, err := DecryptWechatResource(p.APIv3Key, envelope.Resource.AssociatedData, envelope.Resource.Nonce, envelope.Resource.Ciphertext)
	if err != nil {
		return nil, err
	}
	return p.transactionResult(plain)
}

// api sends a merchant-signed APIv3 call (body nil for GET) and returns the HTTP status and body. Answers
// are trusted on TLS; their platform signature is not checked.
func (p *WechatPayProvider) api(ctx context.Context, method, apiPath string, body []byte) (int, []byte, error) {
	if strings.TrimSpace(p.MchID) == "" || strings.TrimSpace(p.SerialNo) == "" || strings.TrimSpace(p.PrivateKey) == "" {
		return 0, nil, errors.New("wechat pay APIv3 is not configured")
	}
	priv, err := ParseRSAPrivateKey(p.PrivateKey)
	if err != nil {
		return 0, nil, err
	}
	authHeader, err := BuildWechatAuthHeader(method, apiPath, string(body), p.MchID, p.SerialNo, priv)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, p.apiBase()+apiPath, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", authHeader)
	return doQuery(req)
}

// QueryOrder fetches the transaction by out_trade_no.
func (p *WechatPayProvider) QueryOrder(ctx context.Context, orderNo, _ string) (*NotifyResult, error) {
	apiPath := "/v3/pay/transactions/out-trade-no/" + url.PathEscape(orderNo) + "?mchid=" + url.QueryEscape(p.MchID)
	status, body, err := p.api(ctx, http.MethodGet, apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("wechat order query: %w", err)
	}
	if status != http.StatusOK {
		var e struct{ Code, Message string }
		_ = json.Unmarshal(body, &e)
		if status == http.StatusNotFound && e.Code == "ORDER_NOT_EXIST" {
			return &NotifyResult{OrderNo: orderNo, Currency: "CNY", TradeStatus: e.Code}, nil
		}
		return nil, fmt.Errorf("wechat order query failed: HTTP %d %s %s", status, e.Code, e.Message)
	}
	res, err := p.transactionResult(body)
	if err != nil {
		return nil, err
	}
	if res.OrderNo != orderNo {
		return nil, fmt.Errorf("wechat order query answered for order %q", res.OrderNo)
	}
	return res, nil
}

// CloseOrder closes the transaction: POST …/out-trade-no/{out_trade_no}/close. When WeChat Pay refuses,
// the order is queried to tell a paid one from one closed already.
func (p *WechatPayProvider) CloseOrder(ctx context.Context, orderNo, _ string) (*NotifyResult, error) {
	body, err := json.Marshal(map[string]string{"mchid": p.MchID})
	if err != nil {
		return nil, err
	}
	status, ans, err := p.api(ctx, http.MethodPost, "/v3/pay/transactions/out-trade-no/"+url.PathEscape(orderNo)+"/close", body)
	if err != nil {
		return nil, fmt.Errorf("wechat order close: %w", err)
	}
	if status == http.StatusNoContent || status == http.StatusOK {
		return nil, nil
	}
	var e struct{ Code, Message string }
	_ = json.Unmarshal(ans, &e)
	res, err := p.QueryOrder(ctx, orderNo, "")
	switch {
	case err != nil:
		return nil, fmt.Errorf("wechat order close failed: HTTP %d %s %s, then %w", status, e.Code, e.Message, err)
	case res.Paid:
		return res, nil
	case res.TradeStatus == "CLOSED", res.TradeStatus == "ORDER_NOT_EXIST":
		return nil, nil
	}
	return nil, fmt.Errorf("wechat order close failed: HTTP %d %s %s with trade state %s", status, e.Code, e.Message, res.TradeStatus)
}

// transactionResult checks a WeChat Pay transaction, from a decrypted callback or a query answer, against
// this merchant and turns it into a NotifyResult.
func (p *WechatPayProvider) transactionResult(raw []byte) (*NotifyResult, error) {
	var txData struct {
		AppID         string `json:"appid"`
		MchID         string `json:"mchid"`
		OutTradeNo    string `json:"out_trade_no"`
		TransactionID string `json:"transaction_id"`
		TradeState    string `json:"trade_state"`
		Amount        struct {
			Total    int64  `json:"total"`
			Currency string `json:"currency"`
		} `json:"amount"`
	}
	if err := json.Unmarshal(raw, &txData); err != nil {
		return nil, fmt.Errorf("parse wechat transaction: %w", err)
	}
	if txData.OutTradeNo == "" {
		return nil, errors.New("missing out_trade_no in wechat transaction")
	}
	if expectedAppID := strings.TrimSpace(p.AppID); expectedAppID != "" && txData.AppID != expectedAppID {
		return nil, fmt.Errorf("wechat appid mismatch: expected %s, got %s", expectedAppID, txData.AppID)
	}
	if expectedMchID := strings.TrimSpace(p.MchID); expectedMchID != "" && txData.MchID != expectedMchID {
		return nil, fmt.Errorf("wechat mchid mismatch: expected %s, got %s", expectedMchID, txData.MchID)
	}

	paid := txData.TradeState == "SUCCESS"
	currency := strings.ToUpper(strings.TrimSpace(txData.Amount.Currency))
	if currency == "" {
		currency = "CNY"
	}
	var paidCents int64
	if paid {
		if txData.Amount.Total <= 0 {
			return nil, errors.New("missing or non-positive amount.total in wechat transaction")
		}
		paidCents = txData.Amount.Total
	}

	return &NotifyResult{
		OrderNo:         txData.OutTradeNo,
		ProviderTradeNo: txData.TransactionID,
		Paid:            paid,
		PaidAmountCents: paidCents,
		Currency:        currency,
		VerifyAmount:    paid,
		TradeStatus:     txData.TradeState,
		AckBody:         `{"code":"SUCCESS","message":"OK"}`,
		AckContentType:  "application/json",
	}, nil
}
