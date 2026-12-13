// 职责: 提供用于本地开发与 CI 自动化联调的确定性沙箱支付通道，默认关闭仅在显式开启时可用。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/service_orders.go
//   internal/commercial/handlers_orders.go

package payment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

type SandboxProvider struct{}

func (p *SandboxProvider) Name() string { return "sandbox" }

func (p *SandboxProvider) CreateCheckout(_ context.Context, req CheckoutRequest) (*CheckoutResult, error) {
	return &CheckoutResult{
		PayURL:          fmt.Sprintf("%s?sandbox_order=%s", req.ReturnURL, req.OrderNo),
		QRCode:          fmt.Sprintf("sandbox://pay/%s", req.OrderNo),
		ProviderTradeNo: "SBX-" + req.OrderNo,
	}, nil
}

func (p *SandboxProvider) QueryOrder(context.Context, string, string) (*NotifyResult, error) {
	return nil, ErrQueryNotSupported
}

// CloseOrder has nothing to close: sandbox orders never reach a gateway.
func (p *SandboxProvider) CloseOrder(context.Context, string, string) (*NotifyResult, error) {
	return nil, nil
}

func (p *SandboxProvider) VerifyNotify(_ *http.Request, body []byte) (*NotifyResult, error) {
	var payload struct {
		OrderNo string `json:"order_no"`
		TradeNo string `json:"trade_no"`
		Paid    bool   `json:"paid"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("parse sandbox notify: %w", err)
	}
	if payload.OrderNo == "" {
		return nil, errors.New("missing order_no")
	}
	tradeNo := payload.TradeNo
	if tradeNo == "" {
		tradeNo = "SBX-" + payload.OrderNo
	}
	return &NotifyResult{
		OrderNo:         payload.OrderNo,
		ProviderTradeNo: tradeNo,
		Paid:            payload.Paid,
		AckBody:         `{"status":"ok"}`,
		AckContentType:  "application/json",
	}, nil
}
