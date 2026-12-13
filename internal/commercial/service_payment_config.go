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
//   回调验签用的支付宝公钥、微信 APIv3 密钥与平台公钥、Stripe whsec 查单用不到，只能靠保存时的格式校验。

package commercial

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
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
	wechatMchIDPattern    = regexp.MustCompile(`^[0-9]{1,32}$`)
	wechatSerialNoPattern = regexp.MustCompile(`^[0-9A-Fa-f]{8,40}$`)
)

// validatePaymentSettings trims the payment settings and checks them, so that a mistyped key fails on save
// rather than on the first payment. An enabled channel needs every field its checkout and callbacks use;
// any field filled in must have the right format.
func validatePaymentSettings(p *PaymentProviderSettings) error {
	for _, f := range []*string{&p.EasyPayBaseURL, &p.EasyPayPID, &p.AlipayAppID, &p.AlipayGatewayURL, &p.WechatAppID, &p.WechatMchID, &p.WechatSerialNo} {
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
			{"wechat_app_id", p.WechatAppID}, {"wechat_mch_id", p.WechatMchID}, {"wechat_serial_no", p.WechatSerialNo},
			{"wechat_apiv3_key", p.WechatAPIv3Key}, {"wechat_private_key", p.WechatPrivateKey}, {"wechat_platform_pub", p.WechatPlatformPub},
		}},
		{p.StripeEnabled, []field{{"stripe_secret_key", p.StripeSecretKey}, {"stripe_webhook_secret", p.StripeWebhookSecret}}},
	}
	for _, c := range channels {
		for _, f := range c.fields {
			if c.enabled && f.value == "" {
				return &settingError{"payment." + f.name, "required while the channel is enabled"}
			}
		}
	}

	for _, f := range []field{{"easypay_base_url", p.EasyPayBaseURL}, {"alipay_gateway_url", p.AlipayGatewayURL}} {
		if err := validateOptionalHTTPURL(f.value, false); err != nil {
			return &settingError{"payment." + f.name, err.Error()}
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
