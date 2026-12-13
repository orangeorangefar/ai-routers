// 职责: 测试保存支付配置时的必填与格式校验（400 带出错字段）、旧配置不挡保存其他设置，以及渠道凭证测试接口。
// 关联文件:
//   internal/commercial/service_payment_config.go
//   internal/commercial/handlers_settings.go
//   internal/commercial/handlers_orders.go

package commercial

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// putSettings sends the settings through the admin API and returns the status and decoded body.
func putSettings(t *testing.T, svc *Service, rs RuntimeSettings) (int, map[string]any) {
	t.Helper()
	body, err := json.Marshal(rs)
	require.NoError(t, err)
	return paymentsCall(t, ownerRouter(svc), http.MethodPut, "/admin/commercial/manage/settings", string(body))
}

func TestUpdateSettingsChecksPaymentFields(t *testing.T) {
	ctx := context.Background()
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	merchantPriv, merchantPub, _ := testRSAKeyPEM(t)
	_, gatewayPub, _ := testRSAKeyPEM(t)
	base, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	valid := *base
	valid.Payment = PaymentProviderSettings{
		EasyPayEnabled: true, EasyPayBaseURL: "https://pay.example.com", EasyPayPID: "10088", EasyPayKey: "ep_key",
		AlipayEnabled: true, AlipayAppID: " 2021000000000001 ", AlipayPrivateKey: merchantPriv, AlipayPublicKey: gatewayPub,
		WechatEnabled: true, WechatAppID: "wx1234567890abcdef", WechatMchID: "1600000001",
		WechatSerialNo: "5157F09EFDC096DE15EBE81A47057A7232F1B8E1", WechatAPIv3Key: strings.Repeat("k", 32),
		WechatPrivateKey: merchantPriv, WechatPlatformPub: gatewayPub,
		StripeEnabled: true, StripeSecretKey: "sk_test_123", StripeWebhookSecret: "whsec_123",
	}
	code, body := putSettings(t, svc, valid)
	require.Equal(t, http.StatusOK, code, body)
	saved, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, "2021000000000001", saved.Payment.AlipayAppID, "IDs are trimmed")

	for _, tc := range []struct {
		field string
		edit  func(p *PaymentProviderSettings)
	}{
		{"payment.easypay_key", func(p *PaymentProviderSettings) { p.EasyPayKey = "" }},
		{"payment.easypay_base_url", func(p *PaymentProviderSettings) { p.EasyPayBaseURL = "ftp://pay.example.com" }},
		{"payment.alipay_public_key", func(p *PaymentProviderSettings) { p.AlipayPublicKey = "" }},
		{"payment.alipay_private_key", func(p *PaymentProviderSettings) { p.AlipayPrivateKey = "not a key" }},
		{"payment.alipay_public_key", func(p *PaymentProviderSettings) { p.AlipayPublicKey = merchantPub }}, // the app public key
		{"payment.wechat_mch_id", func(p *PaymentProviderSettings) { p.WechatMchID = "MCH1600" }},
		{"payment.wechat_serial_no", func(p *PaymentProviderSettings) { p.WechatSerialNo = "51:57:F0:9E:FD:C0" }},
		{"payment.wechat_apiv3_key", func(p *PaymentProviderSettings) { p.WechatAPIv3Key = strings.Repeat("k", 31) }},
		{"payment.wechat_platform_pub", func(p *PaymentProviderSettings) { p.WechatPlatformPub = merchantPub }},
		{"payment.wechat_platform_pub", func(p *PaymentProviderSettings) {
			p.WechatPlatformPub = "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----"
		}},
		{"payment.stripe_secret_key", func(p *PaymentProviderSettings) { p.StripeSecretKey = "pk_live_123" }},
		{"payment.stripe_webhook_secret", func(p *PaymentProviderSettings) { p.StripeWebhookSecret = "" }},
		// A disabled channel's fields need not be there, but what is there must fit.
		{"payment.stripe_webhook_secret", func(p *PaymentProviderSettings) { p.StripeEnabled = false; p.StripeWebhookSecret = "sk_test_123" }},
	} {
		in := valid
		tc.edit(&in.Payment)
		code, body := putSettings(t, svc, in)
		require.Equal(t, http.StatusBadRequest, code, tc.field)
		require.Equal(t, tc.field, body["field"])
		require.Contains(t, body["error"], tc.field)
	}
	stored, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, saved.Payment, stored.Payment, "nothing refused was saved")

	off := valid
	off.Payment = PaymentProviderSettings{StripeSecretKey: "sk_test_123"} // a disabled channel may be half filled in
	code, body = putSettings(t, svc, off)
	require.Equal(t, http.StatusOK, code, body)

	// The masked form sends the secrets back as placeholders: the checks see the stored values.
	code, _ = putSettings(t, svc, valid)
	require.Equal(t, http.StatusOK, code)
	masked, err := svc.GetMaskedSettings(ctx)
	require.NoError(t, err)
	masked.Payment.WechatMchID = " 1600000002 "
	code, body = putSettings(t, svc, *masked)
	require.Equal(t, http.StatusOK, code, body)
	stored, err = svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, "1600000002", stored.Payment.WechatMchID)
	require.Equal(t, strings.TrimSpace(merchantPriv), stored.Payment.WechatPrivateKey, "secrets are saved trimmed")
}

func TestUpdateSettingsKeepsOlderPaymentSettings(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	// Saved before the checks existed: Stripe on without its webhook secret, a public key that is no key.
	// Sandbox was switched on too, which this server's config locks off.
	legacy := &RuntimeSettings{BrandName: "Legacy", Payment: PaymentProviderSettings{
		StripeEnabled: true, StripeSecretKey: "sk_live_old", AlipayPublicKey: "garbage", SandboxEnabled: true,
	}}
	require.NoError(t, store.SaveRuntimeSettings(ctx, legacy))
	svc := NewService(DefaultConfig(), store, nil, nil, nil, nil, nil, "")

	masked, err := svc.GetMaskedSettings(ctx)
	require.NoError(t, err)
	require.False(t, masked.Payment.SandboxEnabled, "shown as the server lock has it")
	masked.BrandName = "Renamed"
	_, err = svc.UpdateSettings(ctx, *masked)
	require.NoError(t, err, "settings other than payment still save, the locked value sent back included")

	masked.Payment.StripeSecretKey = "sk_live_new"
	_, err = svc.UpdateSettings(ctx, *masked)
	var se *settingError
	require.ErrorAs(t, err, &se, "touching payment checks all of it")
	require.Equal(t, "payment.stripe_webhook_secret", se.Field)
	require.ErrorIs(t, err, ErrInvalidInput)
}

func TestAdminTestPaymentChannel(t *testing.T) {
	gw, srv := newFakeAlipay(t)
	svc := newAlipayService(t, newTestStore(t), srv.URL, "")
	router := ownerRouter(svc)
	path := func(provider string) string { return "/admin/commercial/manage/payment-channels/" + provider + "/test" }

	code, body := paymentsCall(t, router, http.MethodPost, path("alipay"), "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, true, body["ok"], body)
	require.Equal(t, "alipay", body["provider"])
	require.Equal(t, "WAIT_BUYER_PAY", body["trade_status"])

	gw.set(func(f *fakeAlipay) { f.fail = true })
	code, body = paymentsCall(t, router, http.MethodPost, path("alipay"), "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, false, body["ok"])
	require.Contains(t, body["error"], "isv.invalid-signature")

	// A channel never filled in fails the test with the reason; no gateway is called.
	code, body = paymentsCall(t, router, http.MethodPost, path("stripe"), "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, false, body["ok"])
	require.Contains(t, body["error"], "stripe secret key is not configured")

	for _, provider := range []string{"sandbox", "paypal"} {
		code, _ = paymentsCall(t, router, http.MethodPost, path(provider), "")
		require.Equal(t, http.StatusBadRequest, code, provider)
	}
}
