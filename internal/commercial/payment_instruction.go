// 职责: 由待付订单保存的支付链接或二维码推出给前端的统一支付指令（跳转、二维码或自动提交的表单），随订单 JSON 一起返回。
// 关联文件:
//   internal/commercial/models.go
//   internal/commercial/service_orders.go
//   internal/commercial/payment/alipay.go
// 注意事项:
//   指令不落库，每次序列化订单时从 pay_url / qr_code 推出；只有 pending 的非沙箱订单才有，其余为 null。
//   支付宝链接按官方 SDK 的表单做法拆开：biz_content 作表单字段，其余公共参数留在 action 的查询串里（charset 必须在 URL 上）。

package commercial

import (
	"encoding/json"
	"net/url"
)

// PaymentInstruction tells the frontend how to take the payer to the gateway.
type PaymentInstruction struct {
	Type   string            `json:"type"`              // redirect | qrcode | form
	URL    string            `json:"url,omitempty"`     // redirect: open this URL
	QRCode string            `json:"qr_code,omitempty"` // qrcode: show this text as a QR code
	Method string            `json:"method,omitempty"`  // form: always POST
	Action string            `json:"action,omitempty"`  // form: where the form is submitted
	Fields map[string]string `json:"fields,omitempty"`  // form: its hidden fields
}

func (o *Order) paymentInstruction() *PaymentInstruction {
	if o.Status != OrderStatusPending || o.Provider == "sandbox" {
		return nil
	}
	switch {
	case o.QRCode != "":
		return &PaymentInstruction{Type: "qrcode", QRCode: o.QRCode}
	case o.PayURL == "":
		return nil
	case o.Provider == "alipay":
		if u, err := url.Parse(o.PayURL); err == nil && u.Query().Has("biz_content") {
			q := u.Query()
			fields := map[string]string{"biz_content": q.Get("biz_content")}
			q.Del("biz_content")
			u.RawQuery = q.Encode()
			return &PaymentInstruction{Type: "form", Method: "POST", Action: u.String(), Fields: fields}
		}
	}
	return &PaymentInstruction{Type: "redirect", URL: o.PayURL}
}

// MarshalJSON adds the payment instruction to the order.
func (o Order) MarshalJSON() ([]byte, error) {
	type order Order // without this method
	return json.Marshal(struct {
		order

		Payment *PaymentInstruction `json:"payment"`
	}{order(o), o.paymentInstruction()})
}
