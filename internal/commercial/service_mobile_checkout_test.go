// 职责: 经下单接口测试手机支付：不带 client 时按 User-Agent 猜设备（微信内置浏览器按 pc），微信 H5 与支付宝手机网站支付各有开关，以及订单 JSON 里的统一支付指令（跳转、二维码、表单，非待付或沙箱订单为 null）。
// 关联文件:
//   internal/commercial/payment_instruction.go
//   internal/commercial/service_orders.go
//   internal/commercial/handlers_orders.go
//   internal/commercial/payment/wechat.go
//   internal/commercial/payment/alipay.go

package commercial

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
)

const (
	iPhoneSafari = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"
	iPhoneWechat = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 MicroMessenger/8.0.50(0x1800323c) NetType/WIFI Language/zh_CN"
	macChrome    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// placeOrder creates an order through the buyer's order endpoint from a browser with userAgent.
func placeOrder(t *testing.T, buyer *gin.Engine, userAgent, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/commercial/orders", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	buyer.ServeHTTP(w, req)
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	return w.Code, out
}

// instruction returns the order's payment instruction, which is always there, null or not.
func instruction(t *testing.T, ord map[string]any) map[string]any {
	t.Helper()
	p, ok := ord["payment"]
	require.True(t, ok, "no payment in %v", ord)
	if p == nil {
		return nil
	}
	return p.(map[string]any)
}

func setPaymentSwitch(t *testing.T, svc *Service, edit func(p *PaymentProviderSettings)) {
	t.Helper()
	rs, err := svc.GetSettings(context.Background())
	require.NoError(t, err)
	in := *rs
	edit(&in.Payment)
	_, err = svc.UpdateSettings(context.Background(), in)
	require.NoError(t, err)
}

func TestWechatH5ForPhones(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var sceneInfo any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent map[string]any
		assert.NoError(t, json.Unmarshal(body, &sent))
		mu.Lock()
		paths, sceneInfo = append(paths, r.URL.Path), sent["scene_info"]
		mu.Unlock()
		if r.URL.Path == "/v3/pay/transactions/h5" {
			_, _ = w.Write([]byte(`{"h5_url":"https://wx.tenpay.com/cgi-bin/mmpayweb-bin/checkmweb?prepay_id=wx1&package=1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code_url":"weixin://wxpay/bizpayurl?pr=abc"}`))
	}))
	t.Cleanup(api.Close)
	setGatewayAPIBase(t, "wechat", api.URL)
	store := newTestStore(t)
	svc, _ := newWechatService(t, store, "", func(p *PaymentProviderSettings) { p.WechatH5Enabled = true })
	_, err := store.EnsureWallet(context.Background(), 81, 0, nil)
	require.NoError(t, err)
	buyer := paymentsRouterAs(svc, &ent.User{ID: 81})
	lastPath := func() string {
		mu.Lock()
		defer mu.Unlock()
		return paths[len(paths)-1]
	}
	const order = `{"amount_usd":10,"provider":"wechat"%s}`

	code, ord := placeOrder(t, buyer, iPhoneSafari, fmt.Sprintf(order, ""))
	require.Equal(t, http.StatusCreated, code, ord)
	require.Equal(t, "/v3/pay/transactions/h5", lastPath(), "a phone browser is guessed from the User-Agent")
	require.Equal(t, map[string]any{"payer_client_ip": "192.0.2.1", "h5_info": map[string]any{"type": "Wap"}}, sceneInfo)
	pay := instruction(t, ord)
	require.Equal(t, "redirect", pay["type"])
	require.Equal(t, ord["pay_url"], pay["url"])
	require.True(t, strings.HasPrefix(pay["url"].(string), "https://wx.tenpay.com/cgi-bin/mmpayweb-bin/checkmweb?prepay_id=wx1&package=1&redirect_url="+
		url.QueryEscape("http://example.com/billing?order=")), pay["url"])

	for _, tc := range []struct{ name, userAgent, client string }{
		{"the client says so", iPhoneSafari, `,"client":"pc"`},
		{"a desktop browser", macChrome, ""},
		{"WeChat's own browser, where H5 payment does not run", iPhoneWechat, ""},
	} {
		code, ord = placeOrder(t, buyer, tc.userAgent, fmt.Sprintf(order, tc.client))
		require.Equal(t, http.StatusCreated, code, ord)
		require.Equal(t, "/v3/pay/transactions/native", lastPath(), tc.name)
		require.Equal(t, map[string]any{"type": "qrcode", "qr_code": "weixin://wxpay/bizpayurl?pr=abc"}, instruction(t, ord), tc.name)
	}

	setPaymentSwitch(t, svc, func(p *PaymentProviderSettings) { p.WechatH5Enabled = false })
	code, ord = placeOrder(t, buyer, iPhoneSafari, fmt.Sprintf(order, `,"client":"mobile"`))
	require.Equal(t, http.StatusCreated, code, ord)
	require.Equal(t, "/v3/pay/transactions/native", lastPath(), "H5 payment is off until the merchant has it")

	calls := len(paths)
	code, ord = placeOrder(t, buyer, iPhoneSafari, fmt.Sprintf(order, `,"client":"tablet"`))
	require.Equal(t, http.StatusBadRequest, code, ord)
	require.Contains(t, ord["error"], "client must be pc or mobile")
	require.Len(t, paths, calls)
	_, total, err := store.ListOrders(context.Background(), nil, "", 50, 0)
	require.NoError(t, err)
	require.EqualValues(t, 5, total, "no order for a refused request")
}

func TestAlipayWapForPhones(t *testing.T) {
	_, srv := newFakeAlipay(t)
	store := newTestStore(t)
	svc := newAlipayService(t, store, srv.URL, "")
	setPaymentSwitch(t, svc, func(p *PaymentProviderSettings) { p.AlipayWapEnabled = true })
	_, err := store.EnsureWallet(context.Background(), 82, 0, nil)
	require.NoError(t, err)
	buyer := paymentsRouterAs(svc, &ent.User{ID: 82})

	for _, tc := range []struct{ userAgent, method, product string }{
		{iPhoneSafari, "alipay.trade.wap.pay", "QUICK_WAP_WAY"},
		{macChrome, "alipay.trade.page.pay", "FAST_INSTANT_TRADE_PAY"},
	} {
		code, ord := placeOrder(t, buyer, tc.userAgent, `{"amount_usd":10,"provider":"alipay"}`)
		require.Equal(t, http.StatusCreated, code, ord)
		payURL, err := url.Parse(ord["pay_url"].(string))
		require.NoError(t, err)
		require.Equal(t, tc.method, payURL.Query().Get("method"))

		// The form posts the same signed parameters: biz_content in the body, the rest on the action URL.
		pay := instruction(t, ord)
		require.Equal(t, "form", pay["type"])
		require.Equal(t, "POST", pay["method"])
		action, err := url.Parse(pay["action"].(string))
		require.NoError(t, err)
		require.Equal(t, srv.URL, action.Scheme+"://"+action.Host+action.Path)
		fields := pay["fields"].(map[string]any)
		require.Len(t, fields, 1)
		posted := action.Query()
		require.False(t, posted.Has("biz_content"))
		posted.Set("biz_content", fields["biz_content"].(string))
		require.Equal(t, payURL.Query(), posted)
		var biz map[string]any
		require.NoError(t, json.Unmarshal([]byte(fields["biz_content"].(string)), &biz))
		require.Equal(t, tc.product, biz["product_code"])
	}
}

func TestPaymentInstructionOnlyForPendingOrders(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	svc := newEasyPayService(t, store, "")
	_, err := store.EnsureWallet(ctx, 83, 0, nil)
	require.NoError(t, err)
	buyer := paymentsRouterAs(svc, &ent.User{ID: 83})

	code, ord := placeOrder(t, buyer, iPhoneSafari, `{"amount_usd":10,"provider":"easypay","pay_channel":"wxpay"}`)
	require.Equal(t, http.StatusCreated, code, ord)
	require.Equal(t, map[string]any{"type": "redirect", "url": ord["pay_url"]}, instruction(t, ord), "EasyPay picks the device itself")

	orderNo := ord["order_no"].(string)
	_, _, err = store.CompleteOrderPaid(ctx, orderNo, "T-1", &RuntimeSettings{})
	require.NoError(t, err)
	code, ord = paymentsCall(t, buyer, http.MethodGet, "/admin/commercial/orders/"+orderNo, "")
	require.Equal(t, http.StatusOK, code, ord)
	require.Nil(t, instruction(t, ord), "nothing left to pay")

	sandbox := createTestOrder(t, store, Order{OrderNo: "ORD-SBX-PI", UserID: 83, Provider: "sandbox", PayURL: "http://example.com/billing?sandbox_order=ORD-SBX-PI", AmountMicro: 1_000_000, Currency: "CNY"})
	code, ord = paymentsCall(t, buyer, http.MethodGet, "/admin/commercial/orders/"+sandbox.OrderNo, "")
	require.Equal(t, http.StatusOK, code, ord)
	require.Nil(t, instruction(t, ord), "sandbox orders are paid on this site")
}
