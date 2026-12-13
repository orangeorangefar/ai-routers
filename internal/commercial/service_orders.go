// 职责: 列出启用的支付渠道，创建充值或套餐订单并向渠道下单，校验支付回调后幂等核销，以及沙箱订单付款。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/store_orders.go
//   internal/commercial/service_settings.go
//   internal/commercial/handlers_orders.go
// 注意事项:
//   公开回调一律拒绝 sandbox，沙箱订单只能经登录后的 sandbox-pay 接口核销。
//   回调核销前校验订单渠道、币种与实付金额，CNY 订单比对下单时快照的 pay_amount_cny_cents。

package commercial

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/commercial/payment"
)

var (
	ErrProviderDisabled = errors.New("selected payment provider is not enabled")
)

func (s *Service) ListEnabledPaymentChannels(ctx context.Context) ([]PaymentChannelInfo, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	p := rs.Payment
	channels := make([]PaymentChannelInfo, 0, 5)

	if p.AlipayEnabled {
		channels = append(channels, PaymentChannelInfo{
			Provider: "alipay", PayChannel: "alipay",
			LabelZh: "支付宝官方", LabelEn: "Alipay Official", Currency: "CNY",
		})
	} else if p.EasyPayEnabled && p.EasyPayAlipay {
		channels = append(channels, PaymentChannelInfo{
			Provider: "easypay", PayChannel: "alipay",
			LabelZh: "支付宝（易支付）", LabelEn: "Alipay (EasyPay)", Currency: "CNY",
		})
	}

	if p.WechatEnabled {
		channels = append(channels, PaymentChannelInfo{
			Provider: "wechat", PayChannel: "wxpay",
			LabelZh: "微信支付官方", LabelEn: "WeChat Pay Official", Currency: "CNY",
		})
	} else if p.EasyPayEnabled && p.EasyPayWechat {
		channels = append(channels, PaymentChannelInfo{
			Provider: "easypay", PayChannel: "wxpay",
			LabelZh: "微信支付（易支付）", LabelEn: "WeChat Pay (EasyPay)", Currency: "CNY",
		})
	}

	if p.StripeEnabled {
		channels = append(channels, PaymentChannelInfo{
			Provider: "stripe", PayChannel: "card",
			LabelZh: "Stripe 国际信用卡", LabelEn: "Stripe Card / Global", Currency: "USD",
		})
	}

	if p.SandboxEnabled {
		channels = append(channels, PaymentChannelInfo{
			Provider: "sandbox", PayChannel: "sandbox",
			LabelZh: "沙箱测试支付（演示）", LabelEn: "Sandbox Test Pay", Currency: "CNY",
		})
	}
	return channels, nil
}

func (s *Service) resolvePaymentProvider(rs *RuntimeSettings, providerName string) (payment.Provider, error) {
	p := rs.Payment
	switch strings.ToLower(strings.TrimSpace(providerName)) {
	case "easypay":
		if !p.EasyPayEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.EasyPayProvider{BaseURL: p.EasyPayBaseURL, PID: p.EasyPayPID, Key: p.EasyPayKey}, nil
	case "alipay":
		if !p.AlipayEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.AlipayProvider{
			AppID: p.AlipayAppID, PrivateKey: p.AlipayPrivateKey,
			PublicKey: p.AlipayPublicKey, GatewayURL: p.AlipayGatewayURL,
		}, nil
	case "wechat":
		if !p.WechatEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.WechatPayProvider{
			AppID: p.WechatAppID, MchID: p.WechatMchID, SerialNo: p.WechatSerialNo,
			APIv3Key: p.WechatAPIv3Key, PrivateKey: p.WechatPrivateKey, PlatformPub: p.WechatPlatformPub,
		}, nil
	case "stripe":
		if !p.StripeEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.StripeProvider{SecretKey: p.StripeSecretKey, WebhookSecret: p.StripeWebhookSecret}, nil
	case "sandbox":
		if !p.SandboxEnabled {
			return nil, ErrProviderDisabled
		}
		return &payment.SandboxProvider{}, nil
	default:
		return nil, ErrProviderDisabled
	}
}

type CreateOrderInput struct {
	OrderType  string  `json:"order_type"` // "topup" | "plan"
	AmountUSD  float64 `json:"amount_usd"` // for topup
	PlanID     *int64  `json:"plan_id"`    // for plan
	Provider   string  `json:"provider" binding:"required"`
	PayChannel string  `json:"pay_channel"`
}

func (s *Service) CreateOrder(ctx context.Context, userID int, input CreateOrderInput, requestOrigin, clientIP string) (*Order, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.store.EnsureWallet(ctx, userID, 0, nil); err != nil {
		return nil, err
	}

	provider, err := s.resolvePaymentProvider(rs, input.Provider)
	if err != nil {
		return nil, err
	}

	orderType := input.OrderType
	if orderType == "" {
		orderType = OrderTypeTopup
	}

	var (
		amountMicro int64
		subject     string
		planID      *int64
	)

	if orderType == OrderTypePlan {
		if input.PlanID == nil || *input.PlanID <= 0 {
			return nil, ErrPlanUnavailable
		}
		plan, err := s.store.GetPlan(ctx, *input.PlanID)
		if err != nil || !plan.Enabled {
			return nil, ErrPlanUnavailable
		}
		if err := s.CheckPlanSwitch(ctx, userID, plan.ID); err != nil {
			return nil, err
		}
		amountMicro = plan.PriceMicro
		planID = &plan.ID
		subject = fmt.Sprintf("%s - %s", rs.BrandName, plan.NameEn)
	} else {
		orderType = OrderTypeTopup
		if math.IsNaN(input.AmountUSD) || math.IsInf(input.AmountUSD, 0) || input.AmountUSD < 0.5 || input.AmountUSD > 100000 {
			return nil, errors.New("top-up amount must be between $0.50 and $100,000")
		}
		amountMicro = USDToMicro(input.AmountUSD)
		subject = fmt.Sprintf("%s API Credits ($%.2f)", rs.BrandName, input.AmountUSD)
	}

	currency := "CNY"
	if provider.Name() == "stripe" {
		currency = "USD"
	}
	cnyCents := MicroUSDToCNYCents(amountMicro, rs.CNYPerUSD)
	usdCents := MicroUSDToUSDCents(amountMicro)

	payChannel := strings.TrimSpace(input.PayChannel)
	if payChannel == "" {
		switch provider.Name() {
		case "alipay":
			payChannel = "alipay"
		case "wechat":
			payChannel = "wxpay"
		case "stripe":
			payChannel = "card"
		case "sandbox":
			payChannel = "sandbox"
		default:
			payChannel = "alipay"
		}
	}

	orderNo := fmt.Sprintf("ORD%s%s", time.Now().UTC().Format("20060102150405"), generateCode("", 4))
	order, err := s.store.CreateOrder(ctx, Order{
		OrderNo:          orderNo,
		UserID:           userID,
		OrderType:        orderType,
		PlanID:           planID,
		Provider:         provider.Name(),
		PayChannel:       payChannel,
		AmountMicro:      amountMicro,
		PayAmountCNYCent: cnyCents,
		Currency:         currency,
		Status:           OrderStatusPending,
		ExpiresAt:        time.Now().UTC().Add(30 * time.Minute),
	})
	if err != nil {
		return nil, err
	}

	baseURL := strings.TrimRight(strings.TrimSpace(rs.PublicWebBaseURL), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(requestOrigin), "/")
	}
	notifyURL := baseURL + "/commercial/payments/webhook/" + provider.Name()
	returnURL := baseURL + "/billing?order=" + orderNo

	checkout, err := provider.CreateCheckout(ctx, payment.CheckoutRequest{
		OrderNo:        orderNo,
		Subject:        subject,
		PayChannel:     payChannel,
		AmountCNYCents: cnyCents,
		AmountUSDCents: usdCents,
		Currency:       currency,
		NotifyURL:      notifyURL,
		ReturnURL:      returnURL,
		ClientIP:       clientIP,
	})
	if err != nil {
		return nil, err
	}

	if err := s.store.UpdateOrderCheckout(ctx, orderNo, checkout.PayURL, checkout.QRCode, checkout.ProviderTradeNo); err != nil {
		return nil, err
	}
	order.PayURL = checkout.PayURL
	order.QRCode = checkout.QRCode
	order.ProviderTradeNo = checkout.ProviderTradeNo
	return order, nil
}

// HandlePaymentWebhook verifies an incoming gateway notification, validates order provider/currency/amount,
// and fulfills the order idempotently.
func (s *Service) HandlePaymentWebhook(ctx context.Context, providerName string, r *http.Request, body []byte) (*payment.NotifyResult, error) {
	normalized := strings.ToLower(strings.TrimSpace(providerName))
	// Sandbox orders must ONLY be settled via the authenticated /admin/commercial/orders/:orderNo/sandbox-pay endpoint.
	if normalized == "sandbox" {
		return nil, ErrForbidden
	}

	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	provider, err := s.resolvePaymentProvider(rs, normalized)
	if err != nil {
		return nil, err
	}
	res, err := provider.VerifyNotify(r, body)
	if err != nil {
		return nil, err
	}
	if res.Paid {
		ord, err := s.store.GetOrderByNo(ctx, res.OrderNo)
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(ord.Provider, normalized) {
			return nil, fmt.Errorf("payment provider mismatch for order %s: expected %s, got %s", ord.OrderNo, ord.Provider, normalized)
		}
		if res.VerifyAmount {
			if !strings.EqualFold(ord.Currency, res.Currency) {
				return nil, fmt.Errorf("payment currency mismatch for order %s: expected %s, got %s", ord.OrderNo, ord.Currency, res.Currency)
			}
			var expectedCents int64
			if strings.EqualFold(ord.Currency, "USD") {
				expectedCents = MicroUSDToUSDCents(ord.AmountMicro)
			} else {
				expectedCents = ord.PayAmountCNYCent
			}
			if res.PaidAmountCents != expectedCents {
				return nil, fmt.Errorf("payment amount mismatch for order %s: expected %d %s cents, got %d %s cents",
					ord.OrderNo, expectedCents, ord.Currency, res.PaidAmountCents, res.Currency)
			}
		}
		if _, _, err := s.store.CompleteOrderPaid(ctx, res.OrderNo, res.ProviderTradeNo, rs); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// CompleteSandboxOrder marks a sandbox order paid when sandbox gateway is enabled.
func (s *Service) CompleteSandboxOrder(ctx context.Context, userID int, isOwner bool, orderNo string) (*Order, bool, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, false, err
	}
	if !rs.Payment.SandboxEnabled {
		return nil, false, ErrProviderDisabled
	}
	ord, err := s.store.GetOrderByNo(ctx, orderNo)
	if err != nil {
		return nil, false, err
	}
	if ord.Provider != "sandbox" {
		return nil, false, errors.New("only sandbox orders can be settled via sandbox-pay")
	}
	if !isOwner && ord.UserID != userID {
		return nil, false, ErrForbidden
	}
	if ord.Status == OrderStatusPending && !ord.ExpiresAt.IsZero() && time.Now().UTC().After(ord.ExpiresAt) {
		return nil, false, ErrOrderExpired
	}
	return s.store.CompleteOrderPaid(ctx, orderNo, "SBX-PAID-"+orderNo, rs)
}

func (s *Service) EnrichOrders(ctx context.Context, orders []Order) []Order {
	ids := make([]int, 0, len(orders))
	for _, o := range orders {
		ids = append(ids, o.UserID)
	}
	emails := s.lookupEmails(ctx, ids)
	for i := range orders {
		orders[i].UserEmail = emails[orders[i].UserID]
	}
	return orders
}
