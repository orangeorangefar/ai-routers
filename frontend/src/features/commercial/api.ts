// 职责: 封装商业化模块所有公开、用户计费与管理员商业运营 REST API 客户端及类型定义。
// 关联文件:
//   frontend/src/lib/api-client.ts
//   frontend/src/config/brand.ts
//   frontend/src/features/commercial/portal/index.tsx
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/features/commercial/admin/index.tsx

import { apiRequest } from '@/lib/api-client';
import type { AuthUser } from '@/stores/authStore';

export const MICRO_USD_PER_USD = 1_000_000;

export function microToUSD(micro: number | undefined | null): number {
  return (micro ?? 0) / MICRO_USD_PER_USD;
}

export function formatUSD(micro: number | undefined | null, digits = 4): string {
  const v = microToUSD(micro);
  if (Math.abs(v) >= 1) {
    return `$${v.toFixed(Math.min(digits, 2))}`;
  }
  return `$${v.toFixed(digits)}`;
}

export function formatCNY(cnyCents: number | undefined | null): string {
  return `¥${((cnyCents ?? 0) / 100).toFixed(2)}`;
}

export interface PublicBrandInfo {
  brand_name: string;
  brand_name_zh: string;
  brand_tagline: string;
  brand_tagline_zh: string;
  brand_description: string;
  brand_description_zh: string;
  brand_logo_url: string;
  support_email: string;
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
  status: string;
  started_at: string;
  expires_at: string;
  daily_used_micro: number;
  daily_reset_at: string;
  period_used_micro: number;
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
  upstream_cost_micro: number;
  retail_charge_micro: number;
  currency: string;
  ref_id: string;
  model_id?: string;
  request_id?: number;
  usage_log_id?: number;
  note?: string;
  created_at: string;
}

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
  status: string;
  provider_trade_no?: string;
  pay_url?: string;
  qr_code?: string;
  paid_at?: string;
  expires_at: string;
  created_at: string;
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
  rebate_mode: string;
  created_at: string;
}

export interface InviteOverview {
  invite_code: string;
  invited_count: number;
  total_rebate_micro: number;
  rebate_enabled: boolean;
  rebate_mode: string;
  rebate_percent: number;
  rebate_fixed_micro: number;
  records: RebateRecord[];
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

export const commercialPublicApi = {
  getBrand: () => apiRequest<PublicBrandInfo>('/commercial/public/brand'),
  getPricing: () =>
    apiRequest<{
      models: PublicModelPricing[];
      plans: CommercialPlan[];
      currency: string;
      cny_per_usd: number;
      sell_price_multiplier: number;
    }>('/commercial/public/pricing'),
  register: (payload: {
    email: string;
    password: string;
    firstName: string;
    lastName?: string;
    preferLanguage?: string;
    inviteCode?: string;
  }) =>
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
  listPlans: () => apiRequest<{ items: CommercialPlan[] }>('/admin/commercial/plans', { requireAuth: true }),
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
  getInvites: () => apiRequest<InviteOverview>('/admin/commercial/invites', { requireAuth: true }),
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
