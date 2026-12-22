// 职责: 封装商业化模块所有公开、用户计费、账户安全与管理员商业运营 REST API 客户端及类型定义。
// 关联文件:
//   frontend/src/lib/api-client.ts
//   frontend/src/config/brand.ts
//   frontend/src/features/commercial/money.ts
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/features/commercial/account/index.tsx
// 注意事项:
//   字段名照后端 JSON（internal/commercial/models.go 等）；注册接口是 camelCase，其余是 snake_case。
//   commercialAdminApi 与管理端类型由商业运营后台使用，改动前先确认 features/commercial/admin。

import { apiRequest } from '@/lib/api-client';
import { appPath } from '@/lib/app-path';
import { ensureFreshAccessToken } from '@/lib/auth-session';
import type { AuthUser } from '@/stores/authStore';

export { formatCNY, formatUSD, MICRO_USD_PER_USD, microToUSD } from './money';

export interface PublicBrandInfo {
  brand_name: string;
  brand_name_zh: string;
  brand_tagline: string;
  brand_tagline_zh: string;
  brand_description: string;
  brand_description_zh: string;
  brand_logo_url: string;
  support_email: string;
  /** The operator's documentation site; absent until one is set. */
  docs_url?: string;
  public_api_base_url: string;
  allow_self_registration: boolean;
  default_currency: string;
  cny_per_usd: number;
  welcome_credit_usd: number;
}

export interface PublicModelPricing {
  model_id: string;
  name: string;
  developer: string;
  type: string;
  group: string;
  input_per_1m_usd: number;
  output_per_1m_usd: number;
  cache_read_per_1m_usd: number;
  cache_write_per_1m_usd: number;
  context_window: number;
  max_output_tokens: number;
  reasoning: boolean;
  vision: boolean;
  tool_call: boolean;
  modalities_input: string[];
  modalities_output: string[];
  /** Price of one call, for models billed per request (images, video, audio). */
  per_request_usd: number;
  /** False when some route has no price or no channel serves the model: calls are refused. */
  priced: boolean;
  price_source: 'channel' | 'model_library' | '';
  /** Several channels serve the model and each price shown is the highest of them. */
  highest_of_channels: boolean;
}

/** Retail prices of the enabled models and the plans on sale. */
export interface PublicPricing {
  models: PublicModelPricing[];
  plans: CommercialPlan[];
  currency: string;
  /** Exchange rate the operator set, used for CNY payments and estimates. */
  cny_per_usd: number;
}

export interface CommercialPlan {
  id: number;
  slug: string;
  name_zh: string;
  name_en: string;
  desc_zh: string;
  desc_en: string;
  price_micro: number;
  duration_days: number;
  daily_quota_micro: number;
  monthly_quota_micro: number;
  allowed_models: string[];
  sort_order: number;
  enabled: boolean;
  /** Days one purchase lasts (duration_days restated); a plan is not a calendar month. */
  period_days: number;
  /** Quota for the whole period (monthly_quota_micro restated). */
  period_quota_micro: number;
}

/** A plan as the current user may buy it now. */
export interface PurchasablePlan extends CommercialPlan {
  /** The user holds this plan: buying extends it to renew_expires_at. */
  can_renew: boolean;
  renew_expires_at: string | null;
  /** Another plan is active until then; buying this one is refused with 409 plan_switch_blocked. */
  switch_blocked_until: string | null;
}

export interface CommercialWallet {
  user_id: number;
  user_email?: string;
  balance_micro: number;
  total_recharged_micro: number;
  total_consumed_micro: number;
  total_bonus_micro: number;
  inflight_micro: number;
  available_micro: number;
  invite_code: string;
  invited_by_user_id?: number;
  created_at: string;
  updated_at: string;
}

export interface UserSubscription {
  id: number;
  user_id: number;
  plan_id: number;
  plan_slug?: string;
  plan_name_zh?: string;
  plan_name_en?: string;
  daily_quota_micro?: number;
  monthly_quota_micro?: number;
  allowed_models?: string[];
  status: string;
  started_at: string;
  expires_at: string;
  daily_used_micro: number;
  daily_reset_at: string;
  period_used_micro: number;
  price_micro: number;
  paid_micro: number;
  period_days: number;
  period_quota_micro: number;
  /** Set on the purchase that renewed this subscription. */
  renewed?: boolean;
}

export interface WalletDashboard {
  wallet: CommercialWallet;
  subscription: UserSubscription | null;
  subscription_remaining_micro: number;
  currency: string;
  cny_per_usd: number;
  invite_rebate_percent: number;
}

export interface LedgerEntry {
  id: number;
  user_id: number;
  entry_type: string;
  delta_micro: number;
  balance_after_micro: number;
  retail_charge_micro: number;
  currency: string;
  ref_id: string;
  model_id?: string;
  request_id?: number;
  usage_log_id?: number;
  note?: string;
  created_at: string;
}

export type OrderStatus = 'pending' | 'paid' | 'expired' | 'cancelled' | 'failed' | 'refunded' | 'partially_refunded';

/** How to take the payer to the gateway; only pending non-sandbox orders carry one. */
export type PaymentInstruction =
  | { type: 'redirect'; url: string }
  | { type: 'qrcode'; qr_code: string }
  | { type: 'form'; method: 'POST'; action: string; fields: Record<string, string> };

export interface CommercialOrder {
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
  status: OrderStatus;
  provider_trade_no?: string;
  pay_url?: string;
  qr_code?: string;
  paid_at?: string;
  expires_at: string;
  created_at: string;
  updated_at?: string;
  /** Credits refunded so far, pending refunds included. */
  refunded_micro: number;
  subscription_id?: number;
  payment: PaymentInstruction | null;
}

export interface UserCharge {
  /** usage: settled from reported usage; per_call: a fixed price per call; estimate: charged without usage. */
  type: 'usage' | 'per_call' | 'estimate';
  id: number;
  created_at: string;
  model: string;
  request_id: number;
  retail_charge_micro: number;
  plan_paid_micro: number;
  wallet_paid_micro: number;
  paid_from: 'plan' | 'wallet' | 'plan+wallet' | 'none';
  estimated: boolean;
}

export interface ChargePage {
  items: UserCharge[];
  total: number;
  from: string;
  to: string;
  quota_timezone: string;
}

export interface PaymentChannelInfo {
  provider: string;
  pay_channel: string;
  label_zh: string;
  label_en: string;
  currency: string;
}

export interface RedeemCode {
  id: number;
  code: string;
  value_micro: number;
  max_uses: number;
  used_count: number;
  expires_at?: string;
  enabled: boolean;
  batch_label?: string;
  created_by: number;
  created_at: string;
}

export interface RebateRecord {
  id: number;
  inviter_user_id: number;
  invitee_user_id: number;
  invitee_email?: string;
  order_id: number;
  order_amount_micro: number;
  rebate_amount_micro: number;
  /** Taken back by refunds of the order. */
  reversed_micro: number;
  rebate_mode: string;
  created_at: string;
}

export interface InviteOverview {
  invite_code: string;
  invited_count: number;
  /** Net of what refunds took back. */
  total_rebate_micro: number;
  rebate_enabled: boolean;
  rebate_mode: string;
  rebate_percent: number;
  rebate_fixed_micro: number;
  rebate_first_order_only: boolean;
  /** 0 means no cap. */
  rebate_max_per_invitee_micro: number;
  /** 0 means no cap. */
  rebate_fixed_cap_micro: number;
  records: RebateRecord[];
  records_total?: number;
}

export interface PaymentProviderSettings {
  easypay_enabled: boolean;
  easypay_base_url: string;
  easypay_pid: string;
  easypay_key?: string;
  easypay_alipay: boolean;
  easypay_wechat: boolean;
  alipay_enabled: boolean;
  alipay_app_id: string;
  alipay_private_key?: string;
  alipay_public_key?: string;
  alipay_gateway_url: string;
  wechat_enabled: boolean;
  wechat_app_id: string;
  wechat_mch_id: string;
  wechat_serial_no: string;
  wechat_apiv3_key?: string;
  wechat_private_key?: string;
  wechat_platform_pub?: string;
  stripe_enabled: boolean;
  stripe_secret_key?: string;
  stripe_webhook_secret?: string;
  nowpayments_enabled: boolean;
  nowpayments_api_key?: string;
  nowpayments_ipn_secret?: string;
  nowpayments_base_url: string;
  sandbox_enabled: boolean;
}

export interface RuntimeSettings {
  brand_name: string;
  brand_name_zh: string;
  brand_tagline: string;
  brand_tagline_zh: string;
  brand_description: string;
  brand_description_zh: string;
  brand_logo_url: string;
  support_email: string;
  docs_url: string;
  public_api_base_url: string;
  public_web_base_url: string;
  allow_self_registration: boolean;
  enforce_billing: boolean;
  enforce_for_owners: boolean;
  default_currency: string;
  cny_per_usd: number;
  sell_price_multiplier: number;
  fallback_per_1k_micro_usd: number;
  welcome_credit_micro_usd: number;
  min_reserve_micro_usd: number;
  invite_rebate_enabled: boolean;
  invite_rebate_mode: string;
  invite_rebate_percent: number;
  invite_rebate_fixed_micro_usd: number;
  payment: PaymentProviderSettings;
}

export interface DailyProfitPoint {
  date: string;
  requests: number;
  topup_micro: number;
  upstream_cost_micro: number;
  retail_charge_micro: number;
  profit_micro: number;
}

export interface ModelProfitSummary {
  model_id: string;
  requests: number;
  total_tokens: number;
  upstream_cost_micro: number;
  retail_charge_micro: number;
  profit_micro: number;
}

export interface ProfitOverview {
  total_users: number;
  active_subscriptions: number;
  paid_orders_count: number;
  total_topup_micro: number;
  total_wallet_balance_micro: number;
  total_upstream_cost_micro: number;
  total_retail_charge_micro: number;
  gross_profit_micro: number;
  gross_margin_percent: number;
  total_rebates_micro: number;
  daily_series: DailyProfitPoint[];
  top_models: ModelProfitSummary[];
}

export type RegistrationMode = 'open' | 'invite_only' | 'closed';

export interface AuthConfig {
  /** Sent with commercial mode off too (false); the only reliable mode flag. */
  commercial_enabled: boolean;
  registration_mode: RegistrationMode;
  email_verification_required: boolean;
  password_reset_enabled: boolean;
  turnstile_enabled: boolean;
  turnstile_site_key: string;
}

export interface Announcement {
  id: number;
  title_zh: string;
  title_en: string;
  /** Plain text or Markdown, never HTML. */
  body_zh: string;
  body_en: string;
  level: 'info' | 'warning' | 'critical';
  pinned?: boolean;
  starts_at: string | null;
  ends_at: string | null;
  created_at: string;
  updated_at: string;
}

/** Operator contact and filing details; each field is left out until the operator sets it. */
export interface PublicSiteInfo {
  support_url?: string;
  support_email?: string;
  icp_number?: string;
  police_record_number?: string;
  police_record_url?: string;
  announcements: Announcement[];
}

export const LEGAL_SLUGS = ['terms', 'privacy', 'refund', 'acceptable_use'] as const;
export type LegalSlug = (typeof LEGAL_SLUGS)[number];

export interface LegalDoc {
  slug: LegalSlug;
  locale: 'zh' | 'en';
  version: number;
  title: string;
  body_markdown: string;
  updated_at: string;
}

export interface RegisterPayload {
  email: string;
  password: string;
  firstName: string;
  lastName?: string;
  preferLanguage?: string;
  inviteCode?: string;
  emailCode?: string;
  turnstileToken?: string;
  /** Versions of the terms and privacy policy the form showed; older ones fail with 409 legal_outdated. */
  legalVersions?: Partial<Record<'terms' | 'privacy', number>>;
}

export const commercialPublicApi = {
  getBrand: () => apiRequest<PublicBrandInfo>('/commercial/public/brand'),
  getPricing: () => apiRequest<PublicPricing>('/commercial/public/pricing'),
  getAuthConfig: () => apiRequest<AuthConfig>('/commercial/public/auth-config'),
  getSite: () => apiRequest<PublicSiteInfo>('/commercial/public/site'),
  getLegalDoc: (slug: LegalSlug, locale: 'zh' | 'en') =>
    apiRequest<LegalDoc>(`/commercial/public/legal/${slug}?locale=${locale}`),
  requestEmailCode: (payload: { email: string; purpose: 'register' | 'reset_password'; language?: string; turnstile_token?: string }) =>
    apiRequest<{ ok: boolean; expires_in_seconds: number; resend_after_seconds: number }>('/commercial/public/email-code', {
      method: 'POST',
      body: payload,
    }),
  resetPassword: (payload: { email: string; code: string; new_password: string; turnstile_token?: string }) =>
    apiRequest<{ ok: boolean }>('/commercial/auth/reset-password', { method: 'POST', body: payload }),
  register: (payload: RegisterPayload) =>
    apiRequest<{ user: AuthUser; token: string; wallet: CommercialWallet }>('/commercial/auth/register', {
      method: 'POST',
      body: payload,
    }),
};

export const commercialUserApi = {
  getWallet: () => apiRequest<WalletDashboard>('/admin/commercial/wallet', { requireAuth: true }),
  listLedger: (entryType = '', limit = 30, offset = 0) =>
    apiRequest<{ items: LedgerEntry[]; total: number }>(
      `/admin/commercial/ledger?limit=${limit}&offset=${offset}${entryType ? `&entry_type=${encodeURIComponent(entryType)}` : ''}`,
      { requireAuth: true }
    ),
  listPlans: () => apiRequest<{ items: PurchasablePlan[] }>('/admin/commercial/plans', { requireAuth: true }),
  subscribePlan: (planId: number) =>
    apiRequest<{ subscription: UserSubscription; wallet: CommercialWallet }>(`/admin/commercial/plans/${planId}/subscribe`, {
      method: 'POST',
      requireAuth: true,
    }),
  listPaymentChannels: () =>
    apiRequest<{ items: PaymentChannelInfo[] }>('/admin/commercial/payment-channels', { requireAuth: true }),
  createOrder: (payload: {
    order_type?: 'topup' | 'plan';
    amount_usd?: number;
    plan_id?: number;
    provider: string;
    pay_channel?: string;
    client?: 'pc' | 'mobile';
  }) =>
    apiRequest<CommercialOrder>('/admin/commercial/orders', {
      method: 'POST',
      body: payload,
      requireAuth: true,
    }),
  listOrders: (limit = 30, offset = 0) =>
    apiRequest<{ items: CommercialOrder[]; total: number }>(`/admin/commercial/orders?limit=${limit}&offset=${offset}`, {
      requireAuth: true,
    }),
  getOrder: (orderNo: string) =>
    apiRequest<CommercialOrder>(`/admin/commercial/orders/${encodeURIComponent(orderNo)}`, { requireAuth: true }),
  /** result: cancelled, or credited / already_paid when the gateway had the payment after all. */
  cancelOrder: (orderNo: string) =>
    apiRequest<{ order: CommercialOrder; result: 'cancelled' | 'credited' | 'already_paid' }>(
      `/admin/commercial/orders/${encodeURIComponent(orderNo)}/cancel`,
      { method: 'POST', requireAuth: true }
    ),
  listCharges: (days: number, limit: number, offset: number) =>
    apiRequest<ChargePage>(`/admin/commercial/charges?days=${days}&limit=${limit}&offset=${offset}`, { requireAuth: true }),
  sandboxPayOrder: (orderNo: string) =>
    apiRequest<{ order: CommercialOrder; already_paid: boolean }>(`/admin/commercial/orders/${encodeURIComponent(orderNo)}/sandbox-pay`, {
      method: 'POST',
      requireAuth: true,
    }),
  claimRedeemCode: (code: string) =>
    apiRequest<{ credited_micro: number; wallet: CommercialWallet }>('/admin/commercial/redeem', {
      method: 'POST',
      body: { code },
      requireAuth: true,
    }),
  downloadLedger: async (entryType = ''): Promise<{ blob: Blob; filename: string }> => {
    const token = await ensureFreshAccessToken();
    const qs = entryType ? `?entry_type=${encodeURIComponent(entryType)}` : '';
    const resp = await fetch(appPath(`/admin/commercial/ledger/export${qs}`), {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!resp.ok) {
      const body: unknown = await resp.json().catch(() => null);
      const message = body && typeof body === 'object' && 'error' in body && typeof body.error === 'string' ? body.error : `HTTP ${resp.status}`;
      throw Object.assign(new Error(message), { status: resp.status, response: body });
    }
    const match = /filename="?([^";]+)"?/i.exec(resp.headers.get('Content-Disposition') ?? '');
    return { blob: await resp.blob(), filename: match?.[1] ?? 'ai-routers-ledger.csv' };
  },
  getInvites: (limit?: number, offset?: number) => {
    const q = new URLSearchParams();
    if (limit !== undefined) q.set('limit', String(limit));
    if (offset !== undefined) q.set('offset', String(offset));
    const qs = q.toString();
    return apiRequest<InviteOverview>(`/admin/commercial/invites${qs ? `?${qs}` : ''}`, { requireAuth: true });
  },
};

export interface MfaStatus {
  enabled: boolean;
  /** A setup was started and awaits its first code. */
  pending: boolean;
  enabled_at?: string | null;
  recovery_codes_remaining: number;
}

export const commercialAccountApi = {
  getMfaStatus: () => apiRequest<MfaStatus>('/admin/commercial/mfa', { requireAuth: true }),
  setupMfa: (password: string) =>
    apiRequest<{ secret: string; otpauth_uri: string }>('/admin/commercial/mfa/setup', {
      method: 'POST',
      body: { password },
      requireAuth: true,
    }),
  enableMfa: (totpCode: string) =>
    apiRequest<{ enabled: boolean; recovery_codes: string[] }>('/admin/commercial/mfa/enable', {
      method: 'POST',
      body: { totp_code: totpCode },
      requireAuth: true,
    }),
  disableMfa: (payload: { password: string; totp_code?: string; recovery_code?: string }) =>
    apiRequest<{ enabled: boolean }>('/admin/commercial/mfa/disable', { method: 'POST', body: payload, requireAuth: true }),
  regenerateRecoveryCodes: (totpCode: string) =>
    apiRequest<{ recovery_codes: string[] }>('/admin/commercial/mfa/regenerate-recovery-codes', {
      method: 'POST',
      body: { totp_code: totpCode },
      requireAuth: true,
    }),
  logoutAllSessions: () => apiRequest<{ ok: boolean }>('/admin/commercial/sessions/logout-all', { method: 'POST', requireAuth: true }),
  exportData: () => apiRequest<Record<string, unknown>>('/admin/commercial/account/export', { requireAuth: true }),
  deleteAccount: (payload: { password: string; confirm_forfeit: boolean }) =>
    apiRequest<{ ok: boolean; forfeited_micro: number }>('/admin/commercial/account/delete', {
      method: 'POST',
      body: payload,
      requireAuth: true,
    }),
};

export const commercialAdminApi = {
  getOverview: (days = 14) => apiRequest<ProfitOverview>(`/admin/commercial/manage/overview?days=${days}`, { requireAuth: true }),
  getSettings: () => apiRequest<RuntimeSettings>('/admin/commercial/manage/settings', { requireAuth: true }),
  updateSettings: (settings: RuntimeSettings) =>
    apiRequest<RuntimeSettings>('/admin/commercial/manage/settings', {
      method: 'PUT',
      body: settings,
      requireAuth: true,
    }),
  listOrders: (status = '', limit = 50, offset = 0) =>
    apiRequest<{ items: CommercialOrder[]; total: number }>(
      `/admin/commercial/manage/orders?limit=${limit}&offset=${offset}${status ? `&status=${encodeURIComponent(status)}` : ''}`,
      { requireAuth: true }
    ),
  listWallets: (limit = 50, offset = 0, q = '') =>
    apiRequest<{ items: CommercialWallet[]; total: number }>(
      `/admin/commercial/manage/wallets?limit=${limit}&offset=${offset}${q.trim() ? `&q=${encodeURIComponent(q.trim())}` : ''}`,
      {
        requireAuth: true,
      }
    ),
  adjustWallet: (userId: number, deltaUsd: number, note: string) =>
    apiRequest<CommercialWallet>(`/admin/commercial/manage/wallets/${userId}/adjust`, {
      method: 'POST',
      body: { delta_usd: deltaUsd, note },
      requireAuth: true,
    }),
  listPlans: () => apiRequest<{ items: CommercialPlan[] }>('/admin/commercial/manage/plans', { requireAuth: true }),
  createPlan: (plan: Partial<CommercialPlan>) =>
    apiRequest<CommercialPlan>('/admin/commercial/manage/plans', {
      method: 'POST',
      body: plan,
      requireAuth: true,
    }),
  updatePlan: (id: number, plan: Partial<CommercialPlan>) =>
    apiRequest<CommercialPlan>(`/admin/commercial/manage/plans/${id}`, {
      method: 'PUT',
      body: plan,
      requireAuth: true,
    }),
  deletePlan: (id: number) =>
    apiRequest<{ deleted: boolean }>(`/admin/commercial/manage/plans/${id}`, {
      method: 'DELETE',
      requireAuth: true,
    }),
  listRedeemCodes: (limit = 50, offset = 0) =>
    apiRequest<{ items: RedeemCode[]; total: number }>(`/admin/commercial/manage/redeem-codes?limit=${limit}&offset=${offset}`, {
      requireAuth: true,
    }),
  batchCreateRedeemCodes: (payload: {
    count: number;
    prefix: string;
    value_usd: number;
    max_uses: number;
    expires_in_days: number;
    batch_label: string;
  }) =>
    apiRequest<{ items: RedeemCode[] }>('/admin/commercial/manage/redeem-codes/batch', {
      method: 'POST',
      body: payload,
      requireAuth: true,
    }),
  deleteRedeemCode: (id: number) =>
    apiRequest<{ deleted: boolean }>(`/admin/commercial/manage/redeem-codes/${id}`, {
      method: 'DELETE',
      requireAuth: true,
    }),
};
