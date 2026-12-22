// 职责: 计费页的纯逻辑：订单轮询间隔、应付金额与渠道名、支付链接校验、按网关表单指令提交支付表单，以及支付后要刷新的查询。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/billing/order-panel.tsx
//   frontend/src/components/layout/app-header.tsx
// 注意事项:
//   支付表单只用 createElement 拼，不写 innerHTML；action 原样提交，支付宝的公共参数（含 charset）在它的查询串里。
//   ['commercial','wallet'] 也是页头余额的查询键，钱包有变动就要失效它。
//   除 money.ts 外只 import 类型：payment.test.mjs 用 Node 直接加载本文件。
import type { QueryClient } from '@tanstack/react-query';
import type { CommercialOrder, PaymentChannelInfo, PaymentInstruction } from '../api';
import { formatCNY, formatUSD } from '../money.ts';

/** Queries whose data changes when money moves: payment, plan purchase, redeem, cancellation. */
export const BILLING_QUERY_KEYS = [
  ['commercial', 'wallet'],
  ['commercial', 'ledger'],
  ['commercial', 'my-orders'],
  ['commercial', 'plans'],
  ['commercial', 'charges'],
  ['commercial', 'invites'],
] as const;

export const orderQueryKey = (orderNo: string) => ['commercial', 'order', orderNo] as const;

export function invalidateBilling(queryClient: QueryClient): void {
  for (const queryKey of BILLING_QUERY_KEYS) void queryClient.invalidateQueries({ queryKey });
}

/** Wait before the next status check of a pending order: 2 s, growing by half each time, at most 15 s. */
export function orderPollDelay(checks: number): number {
  return Math.min(15_000, Math.round(2_000 * 1.5 ** Math.max(0, checks - 1)));
}

/** The URL if it is http(s), else null: a gateway URL must never run script. */
export function safeHttpUrl(raw: string | undefined | null): string | null {
  if (!raw) return null;
  try {
    const { protocol } = new URL(raw);
    return protocol === 'https:' || protocol === 'http:' ? raw : null;
  } catch {
    return null;
  }
}

type FormPayment = Extract<PaymentInstruction, { type: 'form' }>;

/** Posts the gateway form in a new tab; false when its action is not an http(s) URL. */
export function submitPaymentForm(payment: FormPayment, doc: Document = document): boolean {
  const action = safeHttpUrl(payment.action);
  if (!action) return false;
  const form = doc.createElement('form');
  form.method = 'POST';
  form.action = action;
  form.target = '_blank';
  form.acceptCharset = 'utf-8';
  form.setAttribute('rel', 'noopener');
  for (const [name, value] of Object.entries(payment.fields ?? {})) {
    const input = doc.createElement('input');
    input.type = 'hidden';
    input.name = name;
    input.value = value;
    form.appendChild(input);
  }
  doc.body.appendChild(form);
  form.submit();
  form.remove();
  return true;
}

export const channelKey = (c: Pick<PaymentChannelInfo, 'provider' | 'pay_channel'>) => `${c.provider}:${c.pay_channel}`;

/** The channel's display name when it is still offered, else its provider / channel codes. */
export function channelLabel(
  order: Pick<CommercialOrder, 'provider' | 'pay_channel'>,
  channels: PaymentChannelInfo[] | undefined,
  isZh: boolean
): string {
  const match = channels?.find((c) => c.provider === order.provider && c.pay_channel === order.pay_channel);
  if (match) return isZh ? match.label_zh : match.label_en;
  return order.pay_channel && order.pay_channel !== order.provider ? `${order.provider} / ${order.pay_channel}` : order.provider;
}

/** What the payer is charged: CNY for domestic channels, USD for card payments. */
export function payableText(order: Pick<CommercialOrder, 'currency' | 'amount_micro' | 'pay_amount_cny_cents'>): string {
  return order.currency === 'USD' ? formatUSD(order.amount_micro, 2) : formatCNY(order.pay_amount_cny_cents);
}
