// 职责: 测试下单时把订单过期时间传给渠道：支付宝 time_expire、微信 time_expire（北京时间），Stripe expires_at 夹在 30 分钟到 24 小时之间。
// 关联文件:
//   internal/commercial/payment/alipay.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/stripe.go
//   internal/commercial/payment/provider.go

package payment

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCheckoutSendsOrderExpiry(t *testing.T) {
	ctx := context.Background()
	expires := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	req := CheckoutRequest{OrderNo: "ORD-EXP-1", Subject: "Credits", AmountCNYCents: 7200, AmountUSDCents: 1000, ExpiresAt: expires}

	privPEM, pubPEM, _ := generateTestRSAKeypair(t)
	ali, err := (&AlipayProvider{AppID: "2026", PrivateKey: privPEM, PublicKey: pubPEM}).CreateCheckout(ctx, req)
	require.NoError(t, err)
	u, err := url.Parse(ali.PayURL)
	require.NoError(t, err)
	var biz map[string]any
	require.NoError(t, json.Unmarshal([]byte(u.Query().Get("biz_content")), &biz))
	require.Equal(t, "2026-12-13 18:00:00", biz["time_expire"])

	var wxBody map[string]any
	wx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &wxBody)
		_, _ = w.Write([]byte(`{"code_url":"weixin://wxpay/bizpayurl?pr=x"}`))
	}))
	t.Cleanup(wx.Close)
	_, err = (&WechatPayProvider{AppID: "wx1", MchID: "1600", SerialNo: "S1", PrivateKey: privPEM, APIBaseURL: wx.URL}).CreateCheckout(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "2026-12-13T18:00:00+08:00", wxBody["time_expire"])

	var stripeForm url.Values
	st := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		stripeForm = r.PostForm
		_, _ = w.Write([]byte(`{"id":"cs_test_1","url":"https://checkout.stripe.com/c/pay/cs_test_1"}`))
	}))
	t.Cleanup(st.Close)
	stripe := &StripeProvider{SecretKey: "sk_test_1", APIBaseURL: st.URL}
	for _, tc := range []struct {
		name     string
		expires  time.Time
		min, max time.Duration
	}{
		{"a 30-minute order is raised to Stripe's minimum", time.Now().Add(30 * time.Minute), 31*time.Minute - 2*time.Second, 31 * time.Minute},
		{"a two-day expiry is capped below 24 hours", time.Now().Add(48 * time.Hour), 23*time.Hour + 58*time.Minute, 24 * time.Hour},
		{"an in-range expiry passes through", time.Now().Add(2 * time.Hour), 2*time.Hour - 2*time.Second, 2 * time.Hour},
	} {
		req.ExpiresAt = tc.expires
		_, err = stripe.CreateCheckout(ctx, req)
		require.NoError(t, err, tc.name)
		at, err := strconv.ParseInt(stripeForm.Get("expires_at"), 10, 64)
		require.NoError(t, err, tc.name)
		left := time.Until(time.Unix(at, 0))
		require.True(t, left >= tc.min && left <= tc.max, "%s: expires_at is %s away", tc.name, left)
	}

	req.ExpiresAt = time.Time{}
	_, err = stripe.CreateCheckout(ctx, req)
	require.NoError(t, err)
	require.False(t, stripeForm.Has("expires_at"), "no expiry, no expires_at")
}
