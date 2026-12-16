// 职责: 测试微信支付公钥模式的设置（公钥 ID 格式、与公钥成对、不能填商户自己的公钥、公钥按密钥脱敏）和只配公钥时回调经公开路由验签入账。
// 关联文件:
//   internal/commercial/service_payment_config.go
//   internal/commercial/service_settings.go
//   internal/commercial/payment/wechat_certs.go
//   internal/commercial/models.go

package commercial

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const testWechatPublicKeyID = "PUB_KEY_ID_0114232134912410000000000000"

func TestWechatPublicKeySettings(t *testing.T) {
	ctx := context.Background()
	svc := NewService(DefaultConfig(), newTestStore(t), nil, nil, nil, nil, nil, "")
	merchantPriv, merchantPub, _ := testRSAKeyPEM(t)
	_, wechatPub, _ := testRSAKeyPEM(t)
	base, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	valid := *base
	valid.Payment = PaymentProviderSettings{
		WechatEnabled: true, WechatAppID: "wx1234567890abcdef", WechatMchID: "1600000001",
		WechatSerialNo: "5157F09EFDC096DE15EBE81A47057A7232F1B8E1", WechatAPIv3Key: strings.Repeat("k", 32), WechatPrivateKey: merchantPriv,
		WechatPublicKeyID: " " + testWechatPublicKeyID + " ", WechatPublicKey: wechatPub,
	}
	code, body := putSettings(t, svc, valid)
	require.Equal(t, http.StatusOK, code, "no platform key needed: certificates download by themselves %v", body)
	saved, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, testWechatPublicKeyID, saved.Payment.WechatPublicKeyID, "trimmed")

	for _, tc := range []struct {
		field string
		edit  func(p *PaymentProviderSettings)
	}{
		{"payment.wechat_public_key_id", func(p *PaymentProviderSettings) { p.WechatPublicKeyID = "0114232134912410000000000000" }},
		{"payment.wechat_public_key", func(p *PaymentProviderSettings) { p.WechatPublicKey = "" }},
		{"payment.wechat_public_key_id", func(p *PaymentProviderSettings) { p.WechatPublicKeyID = "" }},
		{"payment.wechat_public_key", func(p *PaymentProviderSettings) { p.WechatPublicKey = merchantPub }},
		{"payment.wechat_public_key", func(p *PaymentProviderSettings) { p.WechatPublicKey = "not a key" }},
	} {
		in := valid
		tc.edit(&in.Payment)
		code, body := putSettings(t, svc, in)
		require.Equal(t, http.StatusBadRequest, code, tc.field)
		require.Equal(t, tc.field, body["field"])
	}

	certsOnly := valid
	certsOnly.Payment.WechatPublicKeyID, certsOnly.Payment.WechatPublicKey = "", ""
	code, body = putSettings(t, svc, certsOnly)
	require.Equal(t, http.StatusOK, code, "platform certificates alone are enough %v", body)
	code, body = putSettings(t, svc, valid)
	require.Equal(t, http.StatusOK, code, body)

	masked, err := svc.GetMaskedSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, secretMaskPlaceholder, masked.Payment.WechatPublicKey)
	require.Equal(t, testWechatPublicKeyID, masked.Payment.WechatPublicKeyID, "the key ID is no secret")
	masked.Payment.WechatMchID = "1600000002"
	code, body = putSettings(t, svc, *masked)
	require.Equal(t, http.StatusOK, code, body)
	stored, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, strings.TrimSpace(wechatPub), stored.Payment.WechatPublicKey, "kept when saved back masked")
}

func TestWechatCallbackInPublicKeyMode(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	_, wechatPub, wechatKey := testRSAKeyPEM(t)
	svc, platform := newWechatService(t, store, "", func(p *PaymentProviderSettings) {
		p.WechatPlatformPub, p.WechatPublicKeyID, p.WechatPublicKey = "", testWechatPublicKeyID, wechatPub
	})
	public := publicRouter(svc)
	ord := createTestOrder(t, store, Order{OrderNo: "ORD-WXPK-1", UserID: 21, Provider: "wechat", AmountMicro: 10_000_000, PayAmountCNYCent: 7200, Currency: "CNY"})
	paid := fmt.Appendf(nil, `{"appid":"wx1234567890abcdef","mchid":"1600000001","out_trade_no":%q,"transaction_id":"4200009","trade_state":"SUCCESS","amount":{"total":7200,"currency":"CNY"}}`, ord.OrderNo)

	w := serve(public, wechatCallback(t, platform, testWechatPublicKeyID, "TRANSACTION.SUCCESS", paid))
	require.Equal(t, http.StatusBadRequest, w.Code, "signed by another key than the public key the serial names")
	w = serve(public, wechatCallback(t, wechatKey, testWechatPublicKeyID, "TRANSACTION.SUCCESS", paid))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.EqualValues(t, 10_000_000, walletBalance(t, store, 21))
	got, err := store.GetOrderByNo(ctx, ord.OrderNo)
	require.NoError(t, err)
	require.Equal(t, OrderStatusPaid, got.Status)
}
