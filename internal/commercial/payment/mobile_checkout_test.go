// 职责: 测试手机浏览器下单：支付宝 alipay.trade.wap.pay（QUICK_WAP_WAY、quit_url），微信 H5 下单带 scene_info 与付款人 IP、h5_url 后接 redirect_url，以及不走手机产品时仍是电脑网站支付与 Native 二维码。
// 关联文件:
//   internal/commercial/payment/alipay.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/provider.go

package payment

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAlipayMobileCheckout(t *testing.T) {
	privPEM, pubPEM, _ := generateTestRSAKeypair(t)
	p := &AlipayProvider{AppID: "2026", PrivateKey: privPEM, PublicKey: pubPEM}
	req := CheckoutRequest{OrderNo: "ORD-M-1", Subject: "Credits", AmountCNYCents: 7205, NotifyURL: "https://gw.example.com/n", ReturnURL: "https://gw.example.com/billing?order=ORD-M-1"}
	checkout := func(mobile bool) (url.Values, map[string]any) {
		t.Helper()
		req.Mobile = mobile
		res, err := p.CreateCheckout(context.Background(), req)
		require.NoError(t, err)
		u, err := url.Parse(res.PayURL)
		require.NoError(t, err)
		var biz map[string]any
		require.NoError(t, json.Unmarshal([]byte(u.Query().Get("biz_content")), &biz))
		return u.Query(), biz
	}

	q, biz := checkout(true)
	require.Equal(t, "alipay.trade.wap.pay", q.Get("method"))
	require.Equal(t, "QUICK_WAP_WAY", biz["product_code"])
	require.Equal(t, req.ReturnURL, biz["quit_url"], "where a payer who gives up goes back to")
	require.Equal(t, "72.05", biz["total_amount"])
	require.Equal(t, req.ReturnURL, q.Get("return_url"))

	q, biz = checkout(false)
	require.Equal(t, "alipay.trade.page.pay", q.Get("method"))
	require.Equal(t, "FAST_INSTANT_TRADE_PAY", biz["product_code"])
	require.NotContains(t, biz, "quit_url")
}

func TestWechatH5Checkout(t *testing.T) {
	privPEM, pubPEM, _ := generateTestRSAKeypair(t)
	pub, err := ParseRSAPublicKey(pubPEM)
	require.NoError(t, err)
	var path string
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		assertWechatSigned(t, pub, r, body)
		path, sent = r.URL.Path, nil
		assert.NoError(t, json.Unmarshal(body, &sent))
		if r.URL.Path == "/v3/pay/transactions/h5" {
			_, _ = w.Write([]byte(`{"h5_url":"https://wx.tenpay.com/cgi-bin/mmpayweb-bin/checkmweb?prepay_id=wx2016&package=1037687096"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code_url":"weixin://wxpay/bizpayurl?pr=abc"}`))
	}))
	t.Cleanup(srv.Close)
	p := &WechatPayProvider{AppID: "wx1", MchID: "1600", SerialNo: "S1", PrivateKey: privPEM, APIBaseURL: srv.URL}
	req := CheckoutRequest{OrderNo: "ORD-H5-1", Subject: "Credits", AmountCNYCents: 7200, ReturnURL: "https://gw.example.com/billing?order=ORD-H5-1", ClientIP: "203.0.113.7", Mobile: true}

	res, err := p.CreateCheckout(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "/v3/pay/transactions/h5", path)
	require.Equal(t, map[string]any{"payer_client_ip": "203.0.113.7", "h5_info": map[string]any{"type": "Wap"}}, sent["scene_info"])
	require.Equal(t, "https://wx.tenpay.com/cgi-bin/mmpayweb-bin/checkmweb?prepay_id=wx2016&package=1037687096&redirect_url="+url.QueryEscape(req.ReturnURL), res.PayURL)
	require.Empty(t, res.QRCode)

	noIP := req
	noIP.ClientIP = ""
	_, err = p.CreateCheckout(context.Background(), noIP)
	require.ErrorContains(t, err, "payer's IP")

	req.Mobile = false
	res, err = p.CreateCheckout(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "/v3/pay/transactions/native", path)
	require.NotContains(t, sent, "scene_info")
	require.Equal(t, "weixin://wxpay/bizpayurl?pr=abc", res.QRCode)
	require.Empty(t, res.PayURL)
}
