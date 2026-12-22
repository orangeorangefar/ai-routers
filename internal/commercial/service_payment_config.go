// 职责: 保存支付配置时校验各渠道的必填项与格式（RSA 密钥能解析、微信商户号/证书序列号/APIv3 密钥长度、Stripe 密钥前缀），并用已保存的配置查一个不存在的订单来测试渠道凭证。
// 关联文件:
//   internal/commercial/service_settings.go
//   internal/commercial/service_orders.go
//   internal/commercial/payment/provider.go
//   internal/commercial/handlers_settings.go
// 注意事项:
//   支付配置整体没变时不校验，旧版本存下的不合格值不会挡住保存其他设置；只要改了支付配置就整块校验。
//   「没变」指与库中值或 GET 显示值（套用服务器锁定后，如被锁关的 sandbox_enabled）之一完全相同。
//   渠道测试只证明查单用到的凭证可用（易支付 PID/密钥、支付宝 AppID/应用私钥、微信商户号/证书序列号/商户私钥、Stripe 密钥）；
//   回调验签用的支付宝公钥、微信 APIv3 密钥与平台公钥/微信支付公钥、Stripe whsec 查单用不到，只能靠保存时的格式校验。
//   微信平台公钥不再必填：平台证书按需自动下载，新商户用公钥模式（wechat_public_key_id 与 wechat_public_key 成对填写）。

package commercial

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/commercial/payment"
)

// settingError is a setting refused on save. Field is its JSON path, such as payment.wechat_mch_id.
type settingError struct {
	Field, Reason string
}

func (e *settingError) Error() string {
	return fmt.Sprintf("%s: invalid %s: %s", ErrInvalidInput, e.Field, e.Reason)
}

func (e *settingError) Unwrap() error { return ErrInvalidInput }

var (
	wechatMchIDPattern       = regexp.MustCompile(`^[0-9]{1,32}$`)
	wechatSerialNoPattern    = regexp.MustCompile(`^[0-9A-Fa-f]{8,40}$`)
	wechatPublicKeyIDPattern = regexp.MustCompile(`^PUB_KEY_ID_[0-9A-Za-z_]{1,64}$`)
)

// validatePaymentSettings trims the payment settings and checks them, so that a mistyped key fails on save
// rather than on the first payment. An enabled channel needs every field its checkout and callbacks use;
// any field filled in must have the right format.
func validatePaymentSettings(p *PaymentProviderSettings) error {
	for _, f := range []*string{&p.EasyPayBaseURL, &p.EasyPayPID, &p.AlipayAppID, &p.AlipayGatewayURL, &p.WechatAppID, &p.WechatMchID, &p.WechatSerialNo, &p.WechatPublicKeyID, &p.NowPaymentsBaseURL} {
		*f = strings.TrimSpace(*f)
	}
	type field struct{ name, value string } // name is the JSON name under payment
	channels := []struct {
		enabled bool
		fields  []field
	}{
		{p.EasyPayEnabled, []field{{"easypay_base_url", p.EasyPayBaseURL}, {"easypay_pid", p.EasyPayPID}, {"easypay_key", p.EasyPayKey}}},
		{p.AlipayEnabled, []field{{"alipay_app_id", p.AlipayAppID}, {"alipay_private_key", p.AlipayPrivateKey}, {"alipay_public_key", p.AlipayPublicKey}}},
		{p.WechatEnabled, []field{
			{"wechat_app_id", p.WechatAppID},
			{"wechat_mch_id", p.WechatMchID},
			{"wechat_serial_no", p.WechatSerialNo},
			{"wechat_apiv3_key", p.WechatAPIv3Key},
			{"wechat_private_key", p.WechatPrivateKey},
		}},
		{p.StripeEnabled, []field{{"stripe_secret_key", p.StripeSecretKey}, {"stripe_webhook_secret", p.StripeWebhookSecret}}},
		{p.NowPaymentsEnabled, []field{{"nowpayments_api_key", p.NowPaymentsAPIKey}, {"nowpayments_ipn_secret", p.NowPaymentsIPNSecret}}},
	}
	for _, c := range channels {
		for _, f := range c.fields {
			if c.enabled && f.value == "" {
				return &settingError{"payment." + f.name, "required while the channel is enabled"}
			}
		}
	}

	for _, f := range []field{{"easypay_base_url", p.EasyPayBaseURL}, {"alipay_gateway_url", p.AlipayGatewayURL}, {"nowpayments_base_url", p.NowPaymentsBaseURL}} {
		if err := validateOptionalHTTPURL(f.value, false); err != nil {
			return &settingError{"payment." + f.name, err.Error()}
		}
	}
	for _, f := range []field{{"easypay_base_url", p.EasyPayBaseURL}, {"nowpayments_base_url", p.NowPaymentsBaseURL}} {
		if raw := strings.TrimSpace(f.value); raw != "" {
			if u, err := url.Parse(raw); err == nil && strings.EqualFold(u.Scheme, "http") && !isLoopbackHost(u.Hostname()) {
				return &settingError{"payment." + f.name, "must use https (http is only allowed for loopback addresses)"}
			}
		}
	}
	if err := checkKeyPair("alipay_private_key", p.AlipayPrivateKey, "alipay_public_key", p.AlipayPublicKey,
		"paste the Alipay public key from the open platform, not the app public key"); err != nil {
		return err
	}
	if p.WechatMchID != "" && !wechatMchIDPattern.MatchString(p.WechatMchID) {
		return &settingError{"payment.wechat_mch_id", "must be the digits of the WeChat Pay merchant ID"}
	}
	if p.WechatSerialNo != "" && !wechatSerialNoPattern.MatchString(p.WechatSerialNo) {
		return &settingError{"payment.wechat_serial_no", "must be the hex serial number of the merchant API certificate, without separators"}
	}
	if n := len(p.WechatAPIv3Key); n != 0 && n != 32 {
		return &settingError{"payment.wechat_apiv3_key", fmt.Sprintf("must be 32 characters long, not %d", n)}
	}
	if err := checkKeyPair("wechat_private_key", p.WechatPrivateKey, "wechat_platform_pub", p.WechatPlatformPub,
		"paste the WeChat Pay platform certificate or public key, not the merchant's own"); err != nil {
		return err
	}
	if p.WechatPublicKeyID != "" && !wechatPublicKeyIDPattern.MatchString(p.WechatPublicKeyID) {
		return &settingError{"payment.wechat_public_key_id", "must be the WeChat Pay public key ID, which starts with PUB_KEY_ID_"}
	}
	switch {
	case p.WechatPublicKeyID != "" && p.WechatPublicKey == "":
		return &settingError{"payment.wechat_public_key", "required with wechat_public_key_id"}
	case p.WechatPublicKeyID == "" && p.WechatPublicKey != "":
		return &settingError{"payment.wechat_public_key_id", "required with wechat_public_key"}
	}
	if err := checkKeyPair("wechat_private_key", p.WechatPrivateKey, "wechat_public_key", p.WechatPublicKey,
		"paste the WeChat Pay public key from the merchant platform, not the merchant's own"); err != nil {
		return err
	}
	secretKey := lo.ContainsBy([]string{"sk_live_", "sk_test_", "rk_live_", "rk_test_"}, func(prefix string) bool {
		return strings.HasPrefix(p.StripeSecretKey, prefix)
	})
	if p.StripeSecretKey != "" && !secretKey {
		return &settingError{"payment.stripe_secret_key", "must be a secret key (sk_live_…, sk_test_…) or a restricted key (rk_…), not a publishable key"}
	}
	if k := p.StripeWebhookSecret; k != "" && !strings.HasPrefix(k, "whsec_") {
		return &settingError{"payment.stripe_webhook_secret", "must be the webhook signing secret, which starts with whsec_"}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// checkKeyPair checks that a merchant private key and a gateway public key parse, and that the public key is
// not the merchant's own: pasting that one instead of the gateway's is the usual mix-up.
func checkKeyPair(privField, privPEM, pubField, pubPEM, hint string) error {
	var priv *rsa.PrivateKey
	if privPEM != "" {
		k, err := payment.ParseRSAPrivateKey(privPEM)
		if err != nil {
			return &settingError{"payment." + privField, err.Error()}
		}
		priv = k
	}
	if pubPEM == "" {
		return nil
	}
	pub, err := payment.ParseRSAPublicKey(pubPEM)
	if err != nil {
		return &settingError{"payment." + pubField, err.Error()}
	}
	if priv != nil && priv.PublicKey.Equal(pub) {
		return &settingError{"payment." + pubField, "this is the public half of " + privField + "; " + hint}
	}
	return nil
}

// TestPaymentChannel checks a channel's saved credentials by asking its gateway about an order that does not
// exist: a "no such order" answer means the gateway took the credentials. It returns the gateway's trade
// status; a gateway failure comes back wrapped in ErrGatewayQuery.
func (s *Service) TestPaymentChannel(ctx context.Context, providerName string) (string, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return "", err
	}
	provider, err := paymentProvider(rs, providerName)
	if err != nil {
		return "", err
	}
	if tester, ok := provider.(payment.CredentialTester); ok {
		status, err := tester.TestCredentials(ctx)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrGatewayQuery, err)
		}
		return status, nil
	}
	probe := fmt.Sprintf("TEST%s%s", time.Now().UTC().Format("20060102150405"), generateCode("", 4))
	res, err := provider.QueryOrder(ctx, probe, "cs_"+probe) // Stripe looks orders up by session id
	switch {
	case err == nil:
		return res.TradeStatus, nil
	case errors.Is(err, payment.ErrQueryNotSupported):
		return "", err
	}
	return "", fmt.Errorf("%w: %w", ErrGatewayQuery, err)
}
