// 职责: 商业运营后台 (/admin/commercial/manage/*) 的 REST 客户端与类型，字段名照后端 JSON。
// 关联文件:
//   internal/commercial/handlers.go
//   internal/commercial/models.go
//   frontend/src/lib/api-client.ts
//   frontend/src/features/commercial/api.ts
// 注意事项:
//   PUT /manage/settings 整体替换：要带回 GET 的全部字段（含 *** 密钥），未改动的保持原值。
//   报表导出返回 CSV 而非 JSON，apiRequest 会把它当成 {}，所以单独用 fetch 取 Blob。
import { apiRequest } from '@/lib/api-client';
import { appPath } from '@/lib/app-path';
import { ensureFreshAccessToken } from '@/lib/auth-session';
import type { CommercialPlan, CommercialWallet, RedeemCode, UserSubscription } from '../api';

const MANAGE = '/admin/commercial/manage';

type Method = 'GET' | 'POST' | 'PUT' | 'DELETE';

function manage<T>(path: string, method: Method = 'GET', body?: unknown): Promise<T> {
  return apiRequest<T>(`${MANAGE}${path}`, { method, body, requireAuth: true });
}

function query(params: Record<string, string | number | undefined>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== '') q.set(k, String(v));
  }
  const s = q.toString();
  return s ? `?${s}` : '';
}

const seg = encodeURIComponent;

export interface Page<T> {
  items: T[];
  total: number;
}

// ---- overview & reports ----

export type ReportRange = { days: number } | { from: string; to: string };

export interface ReportFigures {
  requests: number;
  wallet_revenue_micro: number;
  plan_sales_micro: number;
  revenue_micro: number;
  upstream_cost_micro: number;
  profit_micro: number;
  usage_retail_micro: number;
  plan_quota_used_micro: number;
  unknown_cost_requests: number;
  unknown_cost_retail_micro: number;
  estimated_charges: number;
  estimated_retail_micro: number;
  paid_orders: number;
  topup_micro: number;
  topup_refunds_micro: number;
  forfeited_micro: number;
  rebates_micro: number;
  bonus_micro: number;
}

export interface DailyPoint extends ReportFigures {
  date: string;
}

export interface ModelSummary {
  model_id: string;
  requests: number;
  total_tokens: number;
  upstream_cost_micro: number;
  wallet_revenue_micro: number;
  profit_micro: number;
  usage_retail_micro: number;
  plan_quota_used_micro: number;
  unknown_cost_requests: number;
}

export interface Overview {
  from: string;
  to: string;
  quota_timezone: string;
  total_users: number;
  active_subscriptions: number;
  total_wallet_balance_micro: number;
  totals: ReportFigures;
  gross_margin_percent: number;
  daily_series: DailyPoint[];
  top_models: ModelSummary[];
}

function rangeQuery(range: ReportRange): string {
  return 'days' in range ? query({ days: range.days }) : query({ from: range.from, to: range.to });
}

// ---- settings ----

export interface PaymentSettings {
  easypay_enabled: boolean;
  easypay_base_url: string;
  easypay_pid: string;
  easypay_key: string;
  easypay_alipay: boolean;
  easypay_wechat: boolean;
  alipay_enabled: boolean;
  alipay_app_id: string;
  alipay_private_key: string;
  alipay_public_key: string;
  alipay_gateway_url: string;
  alipay_seller_id?: string;
  alipay_wap_enabled: boolean;
  wechat_enabled: boolean;
  wechat_app_id: string;
  wechat_mch_id: string;
  wechat_serial_no: string;
  wechat_apiv3_key: string;
  wechat_private_key: string;
  wechat_platform_pub: string;
  wechat_public_key_id: string;
  wechat_public_key: string;
  wechat_h5_enabled: boolean;
  stripe_enabled: boolean;
  stripe_secret_key: string;
  stripe_webhook_secret: string;
  nowpayments_enabled: boolean;
  nowpayments_api_key: string;
  nowpayments_ipn_secret: string;
  nowpayments_base_url: string;
  sandbox_enabled: boolean;
}

/** RuntimeSettings as GET returns it; secrets read "***" when set. */
export interface AdminSettings extends Record<string, unknown> {
  payment: PaymentSettings;
  locked_by_server?: string[];
}

export type PaymentProvider = 'easypay' | 'alipay' | 'wechat' | 'stripe' | 'nowpayments';

export interface ChannelTestResult {
  ok: boolean;
  provider: string;
  trade_status?: string;
  error?: string;
}

// ---- orders, payment events & refunds ----

export interface AdminOrder {
  id: number;
  order_no: string;
  user_id: number;
  user_email?: string;
  order_type: 'topup' | 'plan';
  plan_id?: number;
  provider: string;
  pay_channel: string;
  amount_micro: number;
  pay_amount_cny_cents: number;
  currency: string;
  status: string;
  provider_trade_no?: string;
  paid_at?: string;
  expires_at?: string;
  created_at: string;
  updated_at?: string;
  refunded_micro?: number;
  subscription_id?: number;
}

export interface PaymentEvent {
  id: number;
  order_no: string;
  provider: string;
  event_type: string;
  verified: boolean;
  result: string;
  detail: unknown;
  created_at: string;
}

export interface Refund {
  id: number;
  order_no: string;
  refund_no: string;
  provider: string;
  amount_micro: number;
  amount_cny_cents: number;
  amount_usd_cents: number;
  status: 'pending' | 'succeeded' | 'failed';
  provider_refund_id: string;
  reason: string;
  failure_reason: string;
  offline: boolean;
  wallet_deducted_micro: number;
  rebate_reversed_micro: number;
  rebate_shortfall_micro: number;
  cancel_subscription_id?: number;
  created_by: number;
  created_at: string;
  updated_at: string;
}

export interface RefundInput {
  refund_no: string;
  amount_micro: number;
  reason: string;
  force: boolean;
  offline: boolean;
  provider_refund_id?: string;
}

/** 200 body, and the 202 refund_unknown body that apiRequest also resolves with. */
export interface RefundOutcome {
  refund?: Refund;
  order?: AdminOrder;
  replayed?: boolean;
  result?: string;
  code?: string;
  error?: string;
}

export interface OrderActionResult {
  order: AdminOrder;
  result: string;
  trade_status?: string;
}

// ---- users ----

export interface DailySpendCap {
  user_id: number;
  daily_spend_cap_micro: number | null;
  default_daily_spend_cap_micro: number;
  effective_daily_spend_cap_micro: number;
  day: string;
  quota_timezone: string;
  spent_micro: number;
  pending_estimate_micro: number;
}

export interface AdminSubscription {
  subscription: (UserSubscription & { period_days?: number; period_quota_micro?: number; paid_micro?: number }) | null;
  prorated_refund_micro: number;
}

// ---- catalog & content ----

export interface AdminPlan extends CommercialPlan {
  period_days: number;
  period_quota_micro: number;
}

export type PlanInput = Omit<AdminPlan, 'id'>;

export interface CallPrice {
  id: number;
  model: string;
  price_micro: number;
  description?: string;
  enabled: boolean;
  updated_at: string;
}

export interface Announcement {
  id: number;
  title_zh: string;
  title_en: string;
  body_zh: string;
  body_en: string;
  level: 'info' | 'warning' | 'critical';
  pinned?: boolean;
  starts_at: string | null;
  ends_at: string | null;
  enabled: boolean;
  created_at: string;
  updated_at: string;
}

export type AnnouncementInput = Omit<Announcement, 'id' | 'created_at' | 'updated_at'>;

export const LEGAL_SLUGS = ['terms', 'privacy', 'refund', 'acceptable_use'] as const;
export const LEGAL_LOCALES = ['zh', 'en'] as const;

export interface LegalDoc {
  slug: string;
  locale: string;
  version: number;
  title: string;
  body_markdown: string;
  updated_at: string;
  updated_by?: number;
}

export interface AuditLog {
  id: number;
  actor_user_id: number;
  action: string;
  target_type: string;
  target_id: string;
  detail: unknown;
  ip: string;
  created_at: string;
}

export interface ModerationHit {
  id: number;
  created_at: string;
  user_id: number;
  user_email?: string;
  /** The AH-Request-Id response header of the blocked or logged request. */
  request_id: string;
  rule: string;
  action: string;
}

export const adminApi = {
  getOverview: (range: ReportRange) => manage<Overview>(`/overview${rangeQuery(range)}`),

  /** Downloads the report CSV for the range (optionally scoped to one user); resolves with the file name the server chose. */
  downloadReport: async (range: ReportRange, userId?: number): Promise<{ blob: Blob; filename: string }> => {
    const token = await ensureFreshAccessToken();
    const qs = 'days' in range ? query({ days: range.days, user_id: userId }) : query({ from: range.from, to: range.to, user_id: userId });
    const resp = await fetch(appPath(`${MANAGE}/reports/export${qs}`), {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!resp.ok) {
      const body: unknown = await resp.json().catch(() => null);
      const message = body && typeof body === 'object' && 'error' in body && typeof body.error === 'string' ? body.error : `HTTP ${resp.status}`;
      throw Object.assign(new Error(message), { status: resp.status, response: body });
    }
    const match = /filename="?([^";]+)"?/i.exec(resp.headers.get('Content-Disposition') ?? '');
    return { blob: await resp.blob(), filename: match?.[1] ?? 'report.csv' };
  },

  getSettings: () => manage<AdminSettings>('/settings'),
  updateSettings: (settings: AdminSettings) => manage<AdminSettings>('/settings', 'PUT', settings),
  testSmtp: (to: string) => manage<{ ok: boolean; to: string }>('/smtp/test', 'POST', to ? { to } : {}),
  testPaymentChannel: (provider: PaymentProvider) => manage<ChannelTestResult>(`/payment-channels/${provider}/test`, 'POST'),

  listOrders: (status: string, limit: number, offset: number) =>
    manage<Page<AdminOrder>>(`/orders${query({ status, limit, offset })}`),
  listPaymentEvents: (orderNo: string, limit: number, offset: number) =>
    manage<Page<PaymentEvent>>(`/payment-events${query({ order_no: orderNo, limit, offset })}`),
  syncOrder: (orderNo: string) => manage<OrderActionResult>(`/orders/${seg(orderNo)}/sync`, 'POST'),
  // Cancelling lives in the user group: Owners cancel anyone's order there.
  cancelOrder: (orderNo: string) =>
    apiRequest<OrderActionResult>(`/admin/commercial/orders/${seg(orderNo)}/cancel`, { method: 'POST', requireAuth: true }),
  markOrderPaid: (orderNo: string, providerTradeNo: string, note: string) =>
    manage<OrderActionResult>(`/orders/${seg(orderNo)}/mark-paid`, 'POST', { provider_trade_no: providerTradeNo, note }),

  createRefund: (orderNo: string, input: RefundInput) => manage<RefundOutcome>(`/orders/${seg(orderNo)}/refunds`, 'POST', input),
  listRefunds: (orderNo: string) => manage<{ items: Refund[]; order: AdminOrder }>(`/orders/${seg(orderNo)}/refunds`),
  syncRefund: (refundNo: string) => manage<RefundOutcome>(`/refunds/${seg(refundNo)}/sync`, 'POST'),
  resolveRefund: (refundNo: string, status: 'succeeded' | 'failed', note: string) =>
    manage<RefundOutcome>(`/refunds/${seg(refundNo)}/resolve`, 'POST', { status, note }),

  listWallets: (q: string, limit: number, offset: number) => manage<Page<CommercialWallet>>(`/wallets${query({ q: q.trim(), limit, offset })}`),
  /** The same adjustNo is applied once, so a retry after a timeout cannot adjust twice. */
  adjustWallet: (userId: number, deltaUsd: number, note: string, adjustNo: string) =>
    manage<CommercialWallet>(`/wallets/${userId}/adjust`, 'POST', { delta_usd: deltaUsd, note, adjust_no: adjustNo }),
  getSubscription: (userId: number) => manage<AdminSubscription>(`/wallets/${userId}/subscription`),
  cancelSubscription: (userId: number, proratedRefund: boolean) =>
    manage<{ refund_micro: number }>(`/wallets/${userId}/subscription/cancel`, 'POST', { prorated_refund: proratedRefund }),
  getDailySpendCap: (userId: number) => manage<DailySpendCap>(`/wallets/${userId}/daily-spend-cap`),
  setDailySpendCap: (userId: number, micro: number) =>
    manage<DailySpendCap>(`/wallets/${userId}/daily-spend-cap`, 'PUT', { daily_spend_cap_micro: micro }),
  clearDailySpendCap: (userId: number) => manage<DailySpendCap>(`/wallets/${userId}/daily-spend-cap`, 'DELETE'),
  resetMfa: (userId: number) => manage<{ user_id: number; reset: boolean }>(`/mfa/${userId}`, 'DELETE'),
  revokeSessions: (userId: number) => manage<{ ok: boolean }>(`/users/${userId}/sessions/revoke`, 'POST'),
  /** Signs every user out, the calling Owner included. */
  revokeAllSessions: () => manage<{ ok: boolean }>('/sessions/revoke-all', 'POST'),

  listPlans: () => manage<{ items: AdminPlan[] }>('/plans'),
  createPlan: (plan: PlanInput) => manage<AdminPlan>('/plans', 'POST', plan),
  updatePlan: (id: number, plan: PlanInput) => manage<AdminPlan>(`/plans/${id}`, 'PUT', plan),
  deletePlan: (id: number) => manage<{ deleted: boolean }>(`/plans/${id}`, 'DELETE'),

  listCallPrices: () => manage<{ items: CallPrice[] }>('/call-prices'),
  createCallPrice: (input: Pick<CallPrice, 'model' | 'price_micro' | 'enabled' | 'description'>) => manage<CallPrice>('/call-prices', 'POST', input),
  updateCallPrice: (id: number, input: Pick<CallPrice, 'model' | 'price_micro' | 'enabled' | 'description'>) =>
    manage<CallPrice>(`/call-prices/${id}`, 'PUT', input),
  deleteCallPrice: (id: number) => manage<{ deleted: boolean }>(`/call-prices/${id}`, 'DELETE'),

  listRedeemCodes: (limit: number, offset: number) => manage<Page<RedeemCode>>(`/redeem-codes${query({ limit, offset })}`),
  batchCreateRedeemCodes: (payload: {
    count: number;
    prefix: string;
    value_usd: number;
    max_uses: number;
    expires_in_days: number;
    batch_label: string;
  }) => manage<{ items: RedeemCode[] }>('/redeem-codes/batch', 'POST', payload),
  deleteRedeemCode: (id: number) => manage<{ deleted: boolean }>(`/redeem-codes/${id}`, 'DELETE'),

  listAnnouncements: (limit: number, offset: number) => manage<Page<Announcement>>(`/announcements${query({ limit, offset })}`),
  createAnnouncement: (input: AnnouncementInput) => manage<Announcement>('/announcements', 'POST', input),
  updateAnnouncement: (id: number, input: AnnouncementInput) => manage<Announcement>(`/announcements/${id}`, 'PUT', input),
  deleteAnnouncement: (id: number) => manage<{ ok: boolean }>(`/announcements/${id}`, 'DELETE'),

  listLegalDocs: () => manage<{ items: LegalDoc[] }>('/legal-docs'),
  saveLegalDoc: (slug: string, locale: string, title: string, bodyMarkdown: string) =>
    manage<LegalDoc>(`/legal-docs/${seg(slug)}/${seg(locale)}`, 'PUT', { title, body_markdown: bodyMarkdown }),

  listAuditLogs: (action: string, limit: number, offset: number, from?: string, to?: string) =>
    manage<Page<AuditLog>>(`/audit-logs${query({ action, limit, offset, from, to })}`),
  listModerationHits: (limit: number, offset: number) => manage<Page<ModerationHit>>(`/moderation/hits${query({ limit, offset })}`),
};
