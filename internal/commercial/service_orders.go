// 职责: 列出启用的支付渠道，创建充值或套餐订单并向渠道下单，校验支付回调后幂等核销并记录支付事件（其他回调按类型分发、按事件 ID 去重），以及沙箱订单付款。
// 关联文件:
//   internal/commercial/payment/provider.go
//   internal/commercial/store_orders.go
//   internal/commercial/store_payment_events.go
//   internal/commercial/service_settings.go
//   internal/commercial/handlers_orders.go
// 注意事项:
//   公开回调一律拒绝 sandbox，沙箱订单只能经登录后的 sandbox-pay 接口核销。
//   回调核销前校验订单渠道、币种与实付金额，CNY 订单比对下单时快照的 pay_amount_cny_cents。
//   每次回调都写一条支付事件（不处理的事件类型和同一事件 ID 的重发除外），验签失败的每渠道每分钟最多 60 条；事件和告警在业务提交之后写，不能放进 Store 事务（SQLite 单连接会死锁）。
//   回调只依赖已保存的验签密钥、不看渠道开关（paymentProvider），渠道关闭前发出的订单仍能入账；只有新下单要求开关打开（checkoutProvider）。
//   gatewayAPIBases 只给测试把微信支付和 Stripe 指到本地服务器，生产环境为 nil。
//   支付宝手机网站支付和微信 H5 要商户另外开通，各有开关、默认关闭；关闭时手机浏览器照旧走电脑网站支付或 Native 二维码。
//   核销统一走 completeOrderPaid：注销账号的订单照常入账（钱已到账）并发 payment_for_closed_account 告警，由 Owner 退款；
//   邀请人注销或停用时不返佣，原因写日志；查邀请人状态出错时整笔核销报错，由渠道重试，不能当成可以返佣。

package commercial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/commercial/payment"
	"github.com/looplj/axonhub/internal/log"
)

var (
	ErrProviderDisabled = errors.New("selected payment provider is not enabled")
	ErrGatewayCheckout  = errors.New("payment gateway failed to create checkout")
)

func (s *Service) ListEnabledPaymentChannels(ctx context.Context) ([]PaymentChannelInfo, error) {
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	p := rs.Payment
	channels := make([]PaymentChannelInfo, 0, 6)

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

	if p.NowPaymentsEnabled {
		channels = append(channels, PaymentChannelInfo{
			Provider: "nowpayments", PayChannel: "crypto",
			LabelZh: "加密货币（NOWPayments）", LabelEn: "Crypto (NOWPayments)", Currency: "USD",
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

// checkoutProvider returns the gateway for a new order, which requires the channel to be switched on.
func checkoutProvider(rs *RuntimeSettings, providerName string) (payment.Provider, error) {
	p := rs.Payment
	name := strings.ToLower(strings.TrimSpace(providerName))
	enabled := map[string]bool{
		"easypay": p.EasyPayEnabled, "alipay": p.AlipayEnabled, "wechat": p.WechatEnabled,
		"stripe": p.StripeEnabled, "nowpayments": p.NowPaymentsEnabled, "sandbox": p.SandboxEnabled,
	}[name]
	if !enabled {
		return nil, ErrProviderDisabled
	}
	return paymentProvider(rs, name)
}

// gatewayAPIBases points the WeChat Pay and Stripe adapters at another API host, by provider name. Only
// tests set it; the other gateways take their host from the settings.
var gatewayAPIBases map[string]string

// paymentProvider builds a gateway from its stored credentials whether or not the channel is enabled:
// callbacks, status queries and refunds need only the keys, so orders placed before a channel was switched
// off still settle and refund. New orders go through checkoutProvider.
func paymentProvider(rs *RuntimeSettings, providerName string) (payment.Provider, error) {
	p := rs.Payment
	switch strings.ToLower(strings.TrimSpace(providerName)) {
	case "easypay":
		return &payment.EasyPayProvider{BaseURL: p.EasyPayBaseURL, PID: p.EasyPayPID, Key: p.EasyPayKey}, nil
	case "alipay":
		return &payment.AlipayProvider{
			AppID: p.AlipayAppID, SellerID: p.AlipaySellerID, PrivateKey: p.AlipayPrivateKey,
			PublicKey: p.AlipayPublicKey, GatewayURL: p.AlipayGatewayURL,
		}, nil
	case "wechat":
		return &payment.WechatPayProvider{
			AppID: p.WechatAppID, MchID: p.WechatMchID, SerialNo: p.WechatSerialNo,
			APIv3Key: p.WechatAPIv3Key, PrivateKey: p.WechatPrivateKey, PlatformPub: p.WechatPlatformPub,
			PublicKeyID: p.WechatPublicKeyID, PublicKey: p.WechatPublicKey, APIBaseURL: gatewayAPIBases["wechat"],
		}, nil
	case "stripe":
		return &payment.StripeProvider{
			SecretKey: p.StripeSecretKey, WebhookSecret: p.StripeWebhookSecret, APIBaseURL: gatewayAPIBases["stripe"],
		}, nil
	case "nowpayments":
		baseURL := p.NowPaymentsBaseURL
		if override := gatewayAPIBases["nowpayments"]; override != "" {
			baseURL = override
		}
		return &payment.NowPaymentsProvider{
			APIKey: p.NowPaymentsAPIKey, IPNSecret: p.NowPaymentsIPNSecret, APIBaseURL: baseURL,
		}, nil
	case "sandbox":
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
	Client     string  `json:"client"` // ClientPC | ClientMobile: where the payer pays; the handler guesses it when left out
}

// Payer devices, see CreateOrderInput.Client.
const (
	ClientPC     = "pc"
	ClientMobile = "mobile"
)

// mobileCheckout reports whether the channel pays phone browsers in its mobile web product, which
// merchants apply for separately, so each has a switch.
func mobileCheckout(rs *RuntimeSettings, provider string) bool {
	switch provider {
	case "alipay":
		return rs.Payment.AlipayWapEnabled
	case "wechat":
		return rs.Payment.WechatH5Enabled
	}
	return false
}

func (s *Service) CreateOrder(ctx context.Context, userID int, input CreateOrderInput, requestOrigin, clientIP string) (*Order, error) {
	if input.Client != "" && input.Client != ClientPC && input.Client != ClientMobile {
		return nil, fmt.Errorf("%w: client must be %s or %s", ErrInvalidInput, ClientPC, ClientMobile)
	}
	rs, err := s.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	wallet, err := s.store.EnsureWallet(ctx, userID, 0, nil)
	if err != nil {
		return nil, err
	}

	provider, err := checkoutProvider(rs, input.Provider)
	if err != nil {
		return nil, err
	}

	orderType, amountMicro, subject, planID, err := s.resolveOrderTarget(ctx, rs, userID, input)
	if err != nil {
		return nil, err
	}
	if err := s.checkNewAccountTopup(ctx, rs, wallet, amountMicro); err != nil {
		return nil, err
	}

	currency := "CNY"
	if provider.Name() == "stripe" || provider.Name() == "nowpayments" {
		currency = "USD"
	}
	cnyCents := MicroUSDToCNYCents(amountMicro, rs.CNYPerUSD)
	usdCents := MicroUSDToUSDCents(amountMicro)

	payChannel, err := resolveOrderPayChannel(rs, provider.Name(), input.PayChannel)
	if err != nil {
		return nil, err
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

	baseURL := publicBaseURL(rs, s.publicURL, requestOrigin)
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
		ExpiresAt:      order.ExpiresAt,
		Mobile:         input.Client == ClientMobile && mobileCheckout(rs, provider.Name()),
	})
	if err != nil {
		log.Error(ctx, "commercial payment checkout failed", log.String("order_no", orderNo), log.String("provider", provider.Name()), log.Cause(err))
		if failErr := s.store.FailOrder(ctx, orderNo, time.Now().UTC()); failErr != nil {
			log.Warn(ctx, "mark failed checkout order failed", log.String("order_no", orderNo), log.Cause(failErr))
		}
		s.recordPaymentEvent(ctx, PaymentEvent{
			OrderNo: orderNo, Provider: provider.Name(), EventType: "checkout", Result: paymentResultError,
		}, map[string]any{"error": errText(err)})
		return nil, fmt.Errorf("%w: %w", ErrGatewayCheckout, err)
	}

	if err := s.store.UpdateOrderCheckout(ctx, orderNo, checkout.PayURL, checkout.QRCode, checkout.ProviderTradeNo); err != nil {
		return nil, err
	}
	order.PayURL = checkout.PayURL
	order.QRCode = checkout.QRCode
	order.ProviderTradeNo = checkout.ProviderTradeNo
	return order, nil
}

func (s *Service) resolveOrderTarget(ctx context.Context, rs *RuntimeSettings, userID int, input CreateOrderInput) (orderType string, amountMicro int64, subject string, planID *int64, err error) {
	if input.OrderType == OrderTypePlan {
		if input.PlanID == nil || *input.PlanID <= 0 {
			return "", 0, "", nil, ErrPlanUnavailable
		}
		plan, err := s.store.GetPlan(ctx, *input.PlanID)
		if err != nil || !plan.Enabled {
			return "", 0, "", nil, ErrPlanUnavailable
		}
		if err := s.CheckPlanSwitch(ctx, userID, plan); err != nil {
			return "", 0, "", nil, err
		}
		return OrderTypePlan, plan.PriceMicro, fmt.Sprintf("%s - %s", rs.BrandName, plan.NameEn), &plan.ID, nil
	}
	if math.IsNaN(input.AmountUSD) || math.IsInf(input.AmountUSD, 0) || input.AmountUSD < 0.5 || input.AmountUSD > 100000 {
		return "", 0, "", nil, errors.New("top-up amount must be between $0.50 and $100,000")
	}
	// Whole cents, as the gateway charges a USD order. A CNY order still converts at the rate, off by under a fen.
	amountMicro = MicroUSDToUSDCents(USDToMicro(input.AmountUSD)) * 10_000
	return OrderTypeTopup, amountMicro, fmt.Sprintf("%s API Credits ($%.2f)", rs.BrandName, input.AmountUSD), nil, nil
}

func resolveOrderPayChannel(rs *RuntimeSettings, providerName, rawChannel string) (string, error) {
	payChannel := strings.ToLower(strings.TrimSpace(rawChannel))
	if payChannel == "" {
		switch providerName {
		case "alipay":
			payChannel = "alipay"
		case "wechat":
			payChannel = "wxpay"
		case "stripe":
			payChannel = "card"
		case "nowpayments":
			payChannel = "crypto"
		case "sandbox":
			payChannel = "sandbox"
		case "easypay":
			if rs.Payment.EasyPayAlipay {
				payChannel = "alipay"
			} else if rs.Payment.EasyPayWechat {
				payChannel = "wxpay"
			}
		default:
			payChannel = "alipay"
		}
	}
	if providerName == "easypay" {
		switch payChannel {
		case "alipay":
			if !rs.Payment.EasyPayAlipay {
				return "", ErrProviderDisabled
			}
		case "wxpay":
			if !rs.Payment.EasyPayWechat {
				return "", ErrProviderDisabled
			}
		default:
			return "", ErrProviderDisabled
		}
	}
	return payChannel, nil
}

// publicBaseURL is where gateways reach this site: public_web_base_url, else server.public_url, else the request origin.
func publicBaseURL(rs *RuntimeSettings, configuredPublicURL, requestOrigin string) string {
	for _, candidate := range []string{rs.PublicWebBaseURL, configuredPublicURL, requestOrigin} {
		if base := strings.TrimRight(strings.TrimSpace(candidate), "/"); base != "" {
			return base
		}
	}
	return ""
}

// HandlePaymentWebhook verifies an incoming gateway notification, validates order provider/currency/amount,
// and fulfills the order idempotently; a refund notification updates its refund. Every callback is filed
// as a payment event.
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
	// Only the stored verification keys matter here, not the enabled switch: see paymentProvider.
	provider, err := paymentProvider(rs, normalized)
	if err != nil {
		return nil, err
	}
	res, err := provider.VerifyNotify(r, body)
	if err != nil {
		// Anyone can post here, so unverified callbacks get a capped share of the event log and alert log.
		if ok, _, limitErr := s.rateLimiter.Allow(ctx, "payment_callback_rejected:"+normalized, 60, time.Minute); ok || limitErr != nil {
			claimed := payment.ClaimedOrderNo(r, body)
			s.recordPaymentEvent(ctx, PaymentEvent{OrderNo: claimed, Provider: normalized, EventType: paymentEventCallback, Result: paymentResultRejected},
				map[string]any{"error": errText(err)})
			s.alerter.Notify(ctx, "payment_callback_rejected", normalized, map[string]any{"order_no": claimed, "error": errText(err)})
		}
		return nil, err
	}
	once := res.EventID != "" && res.Kind != payment.NotifyIgnored
	if once {
		seen, err := s.store.WebhookEventSeen(ctx, normalized, res.EventID)
		if err != nil {
			return nil, err
		}
		if seen {
			return res, nil // applied before: the gateway sends an event again until it gets a 2xx
		}
	}
	if err := s.applyNotify(ctx, rs, normalized, res); err != nil {
		return nil, err
	}
	if once {
		if err := s.store.MarkWebhookEvent(ctx, normalized, res.EventID, res.EventType); err != nil {
			log.Warn(ctx, "commercial webhook event not recorded; a repeat is applied again",
				log.String("provider", normalized), log.String("event_id", res.EventID), log.Cause(err))
		}
	}
	return res, nil
}

// applyNotify applies a verified callback by what it reports.
func (s *Service) applyNotify(ctx context.Context, rs *RuntimeSettings, providerName string, res *payment.NotifyResult) error {
	switch res.Kind {
	case payment.NotifyIgnored:
		return nil
	case payment.NotifyRefund:
		return s.applyRefundNotify(ctx, providerName, res)
	case payment.NotifyPaymentFailed:
		return s.applyPaymentFailed(ctx, providerName, res)
	case payment.NotifyChargeRefunded:
		return s.applyChargeRefunded(ctx, rs, providerName, res)
	case payment.NotifyDispute:
		s.applyDispute(ctx, providerName, res)
		return nil
	}
	_, err := s.applyPaymentResult(ctx, rs, providerName, paymentEventCallback, res, nil)
	return err
}

// Payment event types and results, see PaymentEvent.
const (
	paymentEventCallback   = "callback"
	paymentEventQuery      = "query"
	paymentEventSandboxPay = "sandbox_pay"
	paymentEventClose      = "close"  // an order cancelled, closed at the gateway first
	paymentEventManual     = "manual" // an Owner marked the order paid by hand

	paymentResultCredited    = "credited"
	paymentResultAlreadyPaid = "already_paid"
	paymentResultUnpaid      = "unpaid"
	paymentResultRejected    = "rejected"
	paymentResultError       = "error"
	paymentResultCancelled   = "cancelled"
)

// ErrPaymentMismatch marks a verified paid answer that does not fit its order: provider, currency or amount.
var ErrPaymentMismatch = errors.New("payment does not match the order")

// applyPaymentResult settles a verified gateway answer that reports the order paid, files the answer as a
// payment event and alerts when a paid answer cannot be settled. It returns the event result. A manual
// answer comes from an Owner, not the gateway, and is filed unverified.
func (s *Service) applyPaymentResult(ctx context.Context, rs *RuntimeSettings, providerName, eventType string, res *payment.NotifyResult, detail map[string]any) (string, error) {
	if detail == nil {
		detail = map[string]any{}
	}
	for k, v := range map[string]any{"trade_no": res.ProviderTradeNo, "trade_status": res.TradeStatus, "currency": res.Currency, "gateway_event": res.EventType} {
		if v != "" {
			detail[k] = v
		}
	}
	if res.PaidAmountCents != 0 {
		detail["paid_cents"] = res.PaidAmountCents
	}

	result := paymentResultUnpaid
	var err error
	if res.Paid {
		var alreadyPaid bool
		_, alreadyPaid, err = s.settlePaid(ctx, rs, providerName, res)
		switch {
		case err == nil && alreadyPaid:
			result = paymentResultAlreadyPaid
		case err == nil:
			result = paymentResultCredited
		case errors.Is(err, ErrPaymentMismatch), errors.Is(err, ErrNotFound), errors.Is(err, ErrAlreadyPaid):
			result = paymentResultRejected
		default:
			result = paymentResultError
		}
	}
	if err != nil {
		detail["error"] = errText(err)
		s.alerter.Notify(ctx, "payment_settle_failed", providerName,
			map[string]any{"order_no": res.OrderNo, "event_type": eventType, "result": result, "error": errText(err)})
	}
	s.recordPaymentEvent(ctx, PaymentEvent{OrderNo: res.OrderNo, Provider: providerName, EventType: eventType, Verified: eventType != paymentEventManual, Result: result}, detail)
	return result, err
}

// settlePaid fulfils a verified paid answer once: the order must belong to providerName and, when the
// gateway reports an amount, the paid currency and amount must match the order.
func (s *Service) settlePaid(ctx context.Context, rs *RuntimeSettings, providerName string, res *payment.NotifyResult) (*Order, bool, error) {
	ord, err := s.store.GetOrderByNo(ctx, res.OrderNo)
	if err != nil {
		return nil, false, err
	}
	if !strings.EqualFold(ord.Provider, providerName) {
		return nil, false, fmt.Errorf("%w: payment provider mismatch for order %s: expected %s, got %s", ErrPaymentMismatch, ord.OrderNo, ord.Provider, providerName)
	}
	if res.VerifyAmount {
		if !strings.EqualFold(ord.Currency, res.Currency) {
			return nil, false, fmt.Errorf("%w: payment currency mismatch for order %s: expected %s, got %s", ErrPaymentMismatch, ord.OrderNo, ord.Currency, res.Currency)
		}
		var expectedCents int64
		if strings.EqualFold(ord.Currency, "USD") {
			expectedCents = MicroUSDToUSDCents(ord.AmountMicro)
		} else {
			expectedCents = ord.PayAmountCNYCent
		}
		if res.PaidAmountCents != expectedCents {
			return nil, false, fmt.Errorf("%w: payment amount mismatch for order %s: expected %d %s cents, got %d %s cents",
				ErrPaymentMismatch, ord.OrderNo, expectedCents, ord.Currency, res.PaidAmountCents, res.Currency)
		}
	}
	return s.completeOrderPaid(ctx, ord, res.ProviderTradeNo, rs)
}

// completeOrderPaid settles a paid order. The money has arrived, so the order of a deleted account is credited as
// usual and the Owner alerted to refund it. An inviter whose account is deleted or deactivated earns no rebate.
func (s *Service) completeOrderPaid(ctx context.Context, ord *Order, tradeNo string, rs *RuntimeSettings) (*Order, bool, error) {
	payer, err := s.store.GetWallet(ctx, ord.UserID)
	if errors.Is(err, ErrNotFound) {
		payer, err = &Wallet{}, nil // CompleteOrderPaid creates it
	}
	if err != nil {
		return nil, false, err
	}
	// A repeated callback settles nothing: no need to look the inviter up.
	if rs != nil && rs.InviteRebateEnabled && payer.InvitedByUserID != nil && !ord.settled() {
		reason, err := s.rebateWithheld(ctx, *payer.InvitedByUserID)
		if err != nil {
			return nil, false, err
		}
		if reason != "" {
			log.Info(ctx, "commercial invite rebate withheld", log.String("order_no", ord.OrderNo),
				log.Int("inviter_user_id", *payer.InvitedByUserID), log.String("reason", reason))
			withheld := *rs
			withheld.InviteRebateEnabled = false
			rs = &withheld
		}
	}
	paid, alreadyPaid, err := s.store.CompleteOrderPaid(ctx, ord.OrderNo, tradeNo, rs)
	if err == nil && !alreadyPaid && payer.closed() {
		log.Warn(ctx, "commercial payment credited to a deleted account", log.String("order_no", ord.OrderNo), log.Int("user_id", ord.UserID))
		s.alerter.Notify(ctx, "payment_for_closed_account", ord.OrderNo, map[string]any{
			"order_no": ord.OrderNo, "user_id": ord.UserID, "order_type": ord.OrderType, "provider": ord.Provider, "amount_micro": ord.AmountMicro,
		})
	}
	return paid, alreadyPaid, err
}

// rebateWithheld says why inviterID earns no rebate: "inviter_account_closed" or "inviter_account_deactivated"
// (deactivated, or the user row is gone). Empty means it earns one.
func (s *Service) rebateWithheld(ctx context.Context, inviterID int) (string, error) {
	w, err := s.store.GetWallet(ctx, inviterID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return "", err
	}
	if err == nil && w.closed() {
		return "inviter_account_closed", nil
	}
	active, err := s.accountActive(ctx, inviterID)
	if err != nil || active {
		return "", err
	}
	return "inviter_account_deactivated", nil
}

// recordPaymentEvent files e once the change it describes has committed; a failed write is only logged.
// detail must hold no secrets: trade numbers, amounts, statuses and error summaries only.
func (s *Service) recordPaymentEvent(ctx context.Context, e PaymentEvent, detail map[string]any) {
	e.Detail = json.RawMessage("{}")
	if len(detail) > 0 {
		if raw, err := json.Marshal(detail); err == nil {
			e.Detail = raw
		}
	}
	e.CreatedAt = time.Now().UTC()
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.InsertPaymentEvent(wctx, &e); err != nil {
		log.Error(ctx, "commercial payment event write failed",
			log.String("order_no", e.OrderNo), log.String("event_type", e.EventType), log.String("result", e.Result), log.Cause(err))
	}
}

// errText shortens an error for event details and alerts; gateway errors can quote long response bodies.
func errText(err error) string {
	const maxRunes = 500
	msg := []rune(err.Error())
	if len(msg) > maxRunes {
		return string(msg[:maxRunes]) + "…"
	}
	return string(msg)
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
	// Unlike a gateway confirming money that already moved, sandbox-pay starts a payment: refuse expired
	// and cancelled orders.
	if ord.Status == OrderStatusCancelled {
		return nil, false, ErrOrderCancelled
	}
	if ord.Status == OrderStatusExpired || (ord.Status == OrderStatusPending && !ord.ExpiresAt.IsZero() && time.Now().UTC().After(ord.ExpiresAt)) {
		return nil, false, ErrOrderExpired
	}
	paid, alreadyPaid, err := s.completeOrderPaid(ctx, ord, "SBX-PAID-"+orderNo, rs)
	result, detail := paymentResultCredited, map[string]any{"actor_user_id": userID}
	switch {
	case err != nil:
		result, detail["error"] = paymentResultError, errText(err)
	case alreadyPaid:
		result = paymentResultAlreadyPaid
	}
	s.recordPaymentEvent(ctx, PaymentEvent{OrderNo: orderNo, Provider: "sandbox", EventType: paymentEventSandboxPay, Verified: true, Result: result}, detail)
	return paid, alreadyPaid, err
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
