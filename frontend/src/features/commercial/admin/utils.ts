// 职责: 运营后台的纯函数：标签页名、金额换算、设置表单与请求体互转、后端错误解析、退款单号、套餐请求体与 CSV 过滤。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/settings-tab.tsx
//   frontend/src/features/commercial/admin/utils.test.mjs
//   frontend/src/features/commercial/errors.ts
//   internal/commercial/models.go
// 注意事项:
//   node --test 直接导入本文件：不能用 @/ 别名、enum 等要编译的 TS 语法，也不能导入其他 .tsx；导入 .ts 要写扩展名。
//   SETTING_FIELDS 的键就是后端 JSON 名（支付字段带 payment. 前缀），400 返回的 field 和输入框 id 都按它对应。
import { apiErrorInfo } from '../errors.ts';

export const MICRO = 1_000_000;

export const ADMIN_TABS = [
  'overview',
  'orders',
  'wallets',
  'plans',
  'call-prices',
  'redeem',
  'announcements',
  'legal',
  'audit',
  'moderation',
  'settings',
] as const;
export type AdminTab = (typeof ADMIN_TABS)[number];

export function isAdminTab(value: unknown): value is AdminTab {
  return typeof value === 'string' && (ADMIN_TABS as readonly string[]).includes(value);
}

/** A finite number from user input, or null when blank or malformed. */
export function parseNumber(input: string): number | null {
  const s = input.trim();
  if (s === '') return null;
  const n = Number(s);
  return Number.isFinite(n) ? n : null;
}

/** USD typed by a person to micro-USD, or null when it is not a number. */
export function usdToMicro(input: string): number | null {
  const n = parseNumber(input);
  return n === null ? null : Math.round(n * MICRO);
}

export function microToUsdInput(micro: number | null | undefined): string {
  return micro == null ? '' : String(micro / MICRO);
}

// ---- settings form ----

export type SettingKind = 'text' | 'secret' | 'bool' | 'bool?' | 'int' | 'int?' | 'float' | 'usd' | 'usd?';

/** Every RuntimeSettings field the page edits. A trailing ? marks fields where null means "server default". */
export const SETTING_FIELDS: Record<string, SettingKind> = {
  brand_name: 'text',
  brand_name_zh: 'text',
  brand_tagline: 'text',
  brand_tagline_zh: 'text',
  brand_description: 'text',
  brand_description_zh: 'text',
  brand_logo_url: 'text',
  public_api_base_url: 'text',
  public_web_base_url: 'text',
  docs_url: 'text',
  support_email: 'text',
  support_url: 'text',
  icp_number: 'text',
  police_record_number: 'text',
  police_record_url: 'text',

  allow_self_registration: 'bool',
  registration_mode: 'text',
  email_verification_required: 'bool',
  welcome_credit_micro_usd: 'usd',
  new_account_days: 'int?',
  new_account_max_topup_micro: 'usd?',

  smtp_host: 'text',
  smtp_port: 'int',
  smtp_tls_mode: 'text',
  smtp_username: 'text',
  smtp_password: 'secret',
  smtp_from: 'text',
  turnstile_site_key: 'text',
  turnstile_secret_key: 'secret',

  enforce_billing: 'bool',
  enforce_for_owners: 'bool',
  allow_unpriced_models: 'bool',
  default_currency: 'text',
  sell_price_multiplier: 'float',
  cny_per_usd: 'float',
  fallback_per_1k_micro_usd: 'usd',
  min_reserve_micro_usd: 'usd',
  default_max_output_tokens: 'int',
  max_inflight_per_user: 'int',
  default_rpm_per_user: 'int',
  default_daily_spend_cap_micro: 'usd',
  max_charge_per_call_micro: 'usd?',
  quota_timezone: 'text',

  invite_rebate_enabled: 'bool',
  invite_rebate_mode: 'text',
  invite_rebate_percent: 'float',
  invite_rebate_fixed_micro_usd: 'usd',
  rebate_first_order_only: 'bool?',
  rebate_max_per_invitee_micro: 'usd',
  rebate_fixed_cap_micro: 'usd',

  alert_webhook_url: 'secret',
  alert_webhook_secret: 'secret',

  moderation_enabled: 'bool',
  moderation_action: 'text',
  moderation_keywords: 'text',
  moderation_hit_retention_days: 'int?',

  'payment.sandbox_enabled': 'bool',
  'payment.easypay_enabled': 'bool',
  'payment.easypay_base_url': 'text',
  'payment.easypay_pid': 'text',
  'payment.easypay_key': 'secret',
  'payment.easypay_alipay': 'bool',
  'payment.easypay_wechat': 'bool',
  'payment.alipay_enabled': 'bool',
  'payment.alipay_app_id': 'text',
  'payment.alipay_private_key': 'secret',
  'payment.alipay_public_key': 'secret',
  'payment.alipay_gateway_url': 'text',
  'payment.alipay_seller_id': 'text',
  'payment.alipay_wap_enabled': 'bool',
  'payment.wechat_enabled': 'bool',
  'payment.wechat_app_id': 'text',
  'payment.wechat_mch_id': 'text',
  'payment.wechat_serial_no': 'text',
  'payment.wechat_apiv3_key': 'secret',
  'payment.wechat_private_key': 'secret',
  'payment.wechat_platform_pub': 'secret',
  'payment.wechat_public_key_id': 'text',
  'payment.wechat_public_key': 'secret',
  'payment.wechat_h5_enabled': 'bool',
  'payment.stripe_enabled': 'bool',
  'payment.stripe_secret_key': 'secret',
  'payment.stripe_webhook_secret': 'secret',
  'payment.nowpayments_enabled': 'bool',
  'payment.nowpayments_api_key': 'secret',
  'payment.nowpayments_ipn_secret': 'secret',
  'payment.nowpayments_base_url': 'text',
};

export type SettingsForm = Record<string, string | boolean>;

function readPath(obj: Record<string, unknown>, key: string): unknown {
  let cur: unknown = obj;
  for (const part of key.split('.')) {
    cur = cur && typeof cur === 'object' ? (cur as Record<string, unknown>)[part] : undefined;
  }
  return cur;
}

function writePath(obj: Record<string, unknown>, key: string, value: unknown): void {
  const parts = key.split('.');
  let cur = obj;
  for (const part of parts.slice(0, -1)) {
    if (!cur[part] || typeof cur[part] !== 'object') cur[part] = {};
    cur = cur[part] as Record<string, unknown>;
  }
  cur[parts[parts.length - 1]] = value;
}

/** Settings as GET returns them, as strings and booleans for inputs; money shows in USD. */
export function settingsToForm(settings: Record<string, unknown>): SettingsForm {
  const form: SettingsForm = {};
  for (const [key, kind] of Object.entries(SETTING_FIELDS)) {
    const v = readPath(settings, key);
    if (kind === 'bool') form[key] = v === true;
    else if (kind === 'bool?') form[key] = v !== false; // null: the server default, true
    else if (kind === 'usd' || kind === 'usd?') form[key] = typeof v === 'number' ? microToUsdInput(v) : '';
    else if (kind === 'int' || kind === 'int?' || kind === 'float') form[key] = typeof v === 'number' ? String(v) : '';
    else form[key] = typeof v === 'string' ? v : '';
  }
  return form;
}

/**
 * The PUT body: the settings GET returned with the form's fields written over them, so fields this page does not
 * know keep their values. Returns the key of the first number that does not parse instead.
 */
export function formToSettings<T extends Record<string, unknown>>(form: SettingsForm, original: T): { payload: T } | { invalid: string } {
  const payload: Record<string, unknown> = structuredClone(original);
  delete payload.locked_by_server;
  for (const [key, kind] of Object.entries(SETTING_FIELDS)) {
    const raw = form[key];
    if (kind === 'bool' || kind === 'bool?') {
      writePath(payload, key, raw === true);
      continue;
    }
    const s = typeof raw === 'string' ? raw : '';
    if (kind === 'text' || kind === 'secret') {
      writePath(payload, key, s);
      continue;
    }
    if (kind.endsWith('?') && s.trim() === '') {
      writePath(payload, key, null);
      continue;
    }
    const n = parseNumber(s);
    if (n === null) return { invalid: key };
    if (kind === 'usd' || kind === 'usd?') writePath(payload, key, Math.round(n * MICRO));
    else if (kind === 'float') writePath(payload, key, n);
    else if (Number.isInteger(n)) writePath(payload, key, n);
    else return { invalid: key };
  }
  return { payload: payload as T };
}

/** The setting a 400 from PUT /settings is about: its field, else the first setting named in its message. */
export function settingsErrorField(body: unknown): string | null {
  if (!body || typeof body !== 'object') return null;
  const { field, error } = body as { field?: unknown; error?: unknown };
  if (typeof field === 'string' && field in SETTING_FIELDS) return field;
  if (typeof error !== 'string') return null;
  for (const token of error.match(/[a-z0-9_.]+/g) ?? []) {
    const key = token.replace(/\.+$/, '');
    if (key in SETTING_FIELDS) return key;
  }
  return null;
}

/** Rules as the server counts them: one per non-blank line. */
export function moderationStats(keywords: string): { rules: number; bytes: number } {
  const lines = keywords
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean);
  return { rules: lines.length, bytes: new TextEncoder().encode(lines.join('\n')).length };
}

export const MODERATION_MAX_RULES = 1000;
export const MODERATION_MAX_BYTES = 16 * 1024;

// ---- errors ----

export interface ErrorInfo {
  /** HTTP status; 0 when the request never got an answer. */
  status: number;
  code?: string;
  message: string;
  body?: Record<string, unknown>;
}

/** The shared apiErrorInfo plus the server's own words, which the console shows to the owner. */
export function errorInfo(e: unknown): ErrorInfo {
  const { status, code, body } = apiErrorInfo(e);
  const message = (e as { message?: unknown } | null | undefined)?.message;
  return {
    status,
    code: code || undefined,
    message: typeof body.error === 'string' ? body.error : typeof message === 'string' ? message : String(e),
    body,
  };
}

// ---- refunds ----

export const REFUND_NO_PATTERN = /^[A-Za-z0-9_-]{6,64}$/;

/**
 * Whether a refund that failed this way may be sent again under the same refund_no. The server books a refund
 * under its refund_no, so a retry after an unknown outcome must reuse it; a failed or refused one needs a new one.
 */
export function refundNoReusable(info: ErrorInfo): boolean {
  return !['refund_failed', 'refund_not_supported', 'refund_no_conflict', 'order_not_refundable'].includes(info.code ?? '');
}

/** What is left to refund on an order, in micro-USD. */
export function refundableMicro(order: { amount_micro: number; refunded_micro?: number; status: string }): number {
  if (order.status !== 'paid' && order.status !== 'partially_refunded') return 0;
  return Math.max(0, order.amount_micro - (order.refunded_micro ?? 0));
}

// ---- plans ----

export interface PlanForm {
  slug: string;
  name_zh: string;
  name_en: string;
  desc_zh: string;
  desc_en: string;
  price_usd: string;
  period_days: string;
  daily_quota_usd: string;
  period_quota_usd: string;
  allowed_models: string;
  sort_order: string;
  enabled: boolean;
}

export interface PlanPayload {
  slug: string;
  name_zh: string;
  name_en: string;
  desc_zh: string;
  desc_en: string;
  price_micro: number;
  duration_days: number;
  period_days: number;
  daily_quota_micro: number;
  monthly_quota_micro: number;
  period_quota_micro: number;
  allowed_models: string[];
  sort_order: number;
  enabled: boolean;
}

export const SEED_PLAN_SLUGS = ['starter-30d', 'pro-coding-30d', 'team-scale-30d'];

const MAX_PLAN_MICRO = 1_000_000_000_000;

/**
 * The body for POST/PUT /plans, or the first field that is wrong. The period fields restate duration_days and
 * monthly_quota_micro; the server refuses a body where both names are set and differ, so both carry one value.
 */
export function planPayload(form: PlanForm): { payload: PlanPayload } | { invalid: keyof PlanForm } {
  const bytes = (s: string) => new TextEncoder().encode(s.trim()).length; // the server counts bytes
  const slug = form.slug.trim();
  if (!slug || bytes(slug) > 64) return { invalid: 'slug' };
  if (bytes(form.name_zh) > 128) return { invalid: 'name_zh' };
  if (bytes(form.name_en) > 128) return { invalid: 'name_en' };
  const price = usdToMicro(form.price_usd);
  if (price === null || price < 1 || price > MAX_PLAN_MICRO) return { invalid: 'price_usd' };
  const days = parseNumber(form.period_days);
  if (days === null || !Number.isInteger(days) || days < 1 || days > 3650) return { invalid: 'period_days' };
  const daily = form.daily_quota_usd.trim() === '' ? 0 : usdToMicro(form.daily_quota_usd);
  if (daily === null || daily < 0 || daily > MAX_PLAN_MICRO) return { invalid: 'daily_quota_usd' };
  const period = form.period_quota_usd.trim() === '' ? 0 : usdToMicro(form.period_quota_usd);
  if (period === null || period < 0 || period > MAX_PLAN_MICRO || (period === 0 && daily === 0)) return { invalid: 'period_quota_usd' };
  const sort = form.sort_order.trim() === '' ? 0 : parseNumber(form.sort_order);
  if (sort === null || !Number.isInteger(sort)) return { invalid: 'sort_order' };
  return {
    payload: {
      slug,
      name_zh: form.name_zh.trim(),
      name_en: form.name_en.trim(),
      desc_zh: form.desc_zh.trim(),
      desc_en: form.desc_en.trim(),
      price_micro: price,
      duration_days: days,
      period_days: days,
      daily_quota_micro: daily,
      monthly_quota_micro: period,
      period_quota_micro: period,
      allowed_models: form.allowed_models
        .split(/[,\n]/)
        .map((s) => s.trim())
        .filter(Boolean),
      sort_order: sort,
      enabled: form.enabled,
    },
  };
}

// ---- dates ----

/** RFC 3339 to the value of an <input type="datetime-local"> in the browser's time zone. */
export function toLocalInput(iso: string | null | undefined): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** An <input type="datetime-local"> value to RFC 3339, or null when blank or invalid. */
export function fromLocalInput(value: string): string | null {
  if (!value) return null;
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? null : d.toISOString();
}

// ---- redeem codes ----

export type RedeemForm = Record<'count' | 'prefix' | 'value_usd' | 'max_uses' | 'expires_in_days' | 'batch_label', string>;

/** The body for POST /redeem-codes/batch within the server's bounds, or the first field that is wrong. */
export function redeemPayload(form: RedeemForm):
  | { payload: { count: number; prefix: string; value_usd: number; max_uses: number; expires_in_days: number; batch_label: string } }
  | { invalid: keyof RedeemForm } {
  const whole = (s: string, min: number, max: number) => {
    const n = parseNumber(s);
    return n !== null && Number.isInteger(n) && n >= min && n <= max ? n : null;
  };
  const count = whole(form.count, 1, 500);
  if (count === null) return { invalid: 'count' };
  const value = parseNumber(form.value_usd);
  if (value === null || value < 0.01 || value > 100_000) return { invalid: 'value_usd' };
  const maxUses = whole(form.max_uses, 1, 1_000_000);
  if (maxUses === null) return { invalid: 'max_uses' };
  // 0 never expires; the server caps the rest at 3650 days because MySQL TIMESTAMP ends in 2038.
  const days = form.expires_in_days.trim() === '' ? 0 : whole(form.expires_in_days, 0, 3650);
  if (days === null) return { invalid: 'expires_in_days' };
  return {
    payload: {
      count,
      prefix: form.prefix.trim() || 'RDM-',
      value_usd: value,
      max_uses: maxUses,
      expires_in_days: days,
      batch_label: form.batch_label.trim(),
    },
  };
}

// ---- CSV ----

/** Splits CSV text into records, keeping quoted line breaks inside their record. */
function csvRecords(text: string): string[] {
  const records: string[] = [];
  let start = 0;
  let quoted = false;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (c === '"') quoted = !quoted;
    else if (c === '\n' && !quoted) {
      records.push(text.slice(start, i).replace(/\r$/, ''));
      start = i + 1;
    }
  }
  if (start < text.length) records.push(text.slice(start).replace(/\r$/, ''));
  return records;
}

function csvFields(record: string): string[] {
  const fields: string[] = [];
  let cur = '';
  let quoted = false;
  for (let i = 0; i < record.length; i++) {
    const c = record[i];
    if (quoted) {
      if (c === '"' && record[i + 1] === '"') {
        cur += '"';
        i++;
      } else if (c === '"') quoted = false;
      else cur += c;
    } else if (c === '"') quoted = true;
    else if (c === ',') {
      fields.push(cur);
      cur = '';
    } else cur += c;
  }
  fields.push(cur);
  return fields;
}

/** CSV text to records of fields, header first, without the BOM. */
export function parseCsv(text: string): string[][] {
  return csvRecords(text.startsWith('\uFEFF') ? text.slice(1) : text).map(csvFields);
}

/**
 * Whether a report export ends in the `error,export incomplete` row the backend appends when the export fails
 * midway: the response is already 200 by then, so the marker row is the only sign that records are missing.
 */
export function reportExportIncomplete(csvTail: string): boolean {
  return /(^|\n)error,export incomplete\r?\n?$/.test(csvTail);
}

/** Keeps the header and the records whose column equals value, as they were written; null if there is no such column. */
export function filterCsvByColumn(text: string, column: string, value: string): { text: string; rows: number } | null {
  const bom = text.startsWith('﻿') ? '﻿' : '';
  const records = csvRecords(bom ? text.slice(1) : text);
  const header = records[0] ?? '';
  const index = csvFields(header).indexOf(column);
  if (index < 0) return null;
  const kept = records.slice(1).filter((r) => csvFields(r)[index] === value);
  return { text: `${bom}${[header, ...kept].join('\n')}\n`, rows: kept.length };
}
