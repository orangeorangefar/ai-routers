// 职责: 测试 ClaimedOrderNo：从未验签的易支付、支付宝、Stripe 回调里取出自称的订单号，非法值一律返回空串。
// 关联文件:
//   internal/commercial/payment/provider.go

package payment

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaimedOrderNo(t *testing.T) {
	get := func(target string) *http.Request { return httptest.NewRequest(http.MethodGet, target, nil) }
	post := httptest.NewRequest(http.MethodPost, "/webhook", nil)

	require.Equal(t, "ORD1", ClaimedOrderNo(get("/webhook?out_trade_no=ORD1&sign=x"), nil))
	require.Equal(t, "ORD2", ClaimedOrderNo(post, []byte("app_id=1&out_trade_no=ORD2&sign=x")))
	require.Equal(t, "ORD3", ClaimedOrderNo(post, []byte(`{"data":{"object":{"metadata":{"order_no":"ORD3"},"client_reference_id":"X"}}}`)))
	require.Equal(t, "ORD4", ClaimedOrderNo(post, []byte(`{"data":{"object":{"client_reference_id":"ORD4"}}}`)))
	require.Equal(t, "ORD5", ClaimedOrderNo(post, []byte(`{"order_id":"ORD5","payment_status":"finished"}`)))

	// WeChat encrypts the order number; garbage, oversized or odd values are dropped.
	require.Empty(t, ClaimedOrderNo(post, []byte(`{"resource":{"ciphertext":"abc"}}`)))
	require.Empty(t, ClaimedOrderNo(get("/webhook?out_trade_no=%27%3B+DROP+TABLE"), nil))
	require.Empty(t, ClaimedOrderNo(get("/webhook?out_trade_no="+strings.Repeat("A", 65)), nil))
	require.Empty(t, ClaimedOrderNo(post, []byte("\xff\xfe")))
}
