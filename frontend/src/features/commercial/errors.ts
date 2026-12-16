// 职责: 读出接口错误的状态码、错误码、Retry-After 与附带字段，并翻译成中英文用户文案。
// 关联文件:
//   frontend/src/lib/api-client.ts
//   frontend/src/features/commercial/api.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   后端 message 是英文且可能带内部细节：界面只显示按 code / 状态码映射的文案，从不直出 message。
//   商业化接口回 {"error","code"}，登录与网关回 {"error":{"code","message"}}，两种都要认。
//   只 import 类型：errors.test.mjs 用 Node 直接加载本文件。
import type { TFunction } from 'i18next';

/** Backend error codes with their own copy under commercial.apiErrors.codes. */
export const KNOWN_ERROR_CODES = [
  // accounts: sign-up, password reset, data export, deletion
  'invalid_input',
  'invalid_request',
  'commercial_disabled',
  'registration_closed',
  'invite_code_required',
  'invalid_invite_code',
  'email_verification_disabled',
  'invalid_email_code',
  'captcha_failed',
  'captcha_unavailable',
  'registration_failed',
  'not_found',
  'legal_outdated',
  'legal_doc_conflict',
  'email_not_configured',
  'email_send_failed',
  'invalid_password',
  'password_not_set',
  'owner_account',
  'rate_limited',
  'balance_remaining',
  'internal_error',
  'unauthorized',
  // two-factor authentication
  'mfa_unavailable',
  'mfa_required',
  'mfa_invalid',
  'sso_only',
  'mfa_already_enabled',
  'mfa_setup_required',
  'mfa_not_enabled',
  // plans and orders
  'plan_switch_blocked',
  'plan_expiry_too_late',
  'topup_limit_new_account',
  'gateway_checkout_failed',
  // API gateway billing
  'insufficient_balance',
  'wallet_in_debt',
  'too_many_inflight',
  'rate_limit_exceeded',
  'daily_spend_cap_exceeded',
  'max_charge_per_call_exceeded',
  'model_not_priced',
  'account_disabled',
  'content_blocked',
  'invalid_request_body',
  // 503 with type billing_unavailable: the code is what tells the two apart
  'service_unavailable',
  'rate_limiter_unavailable',
  'billing_currency_unsupported',
] as const;

export type KnownErrorCode = (typeof KNOWN_ERROR_CODES)[number];

export interface ApiErrorInfo {
  /** HTTP status; 0 when the request never got an answer. */
  status: number;
  /** Backend error code, '' when the body has none. */
  code: string;
  /** Seconds from the Retry-After header. */
  retryAfter?: number;
  /** Parsed error body, for fields such as balance_micro or current_plan. */
  body: Record<string, unknown>;
}

const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null;

export function apiErrorInfo(error: unknown): ApiErrorInfo {
  const e = isRecord(error) ? error : {};
  const body = isRecord(e.response) ? e.response : {};
  const nested = isRecord(body.error) ? body.error : {};
  const code = typeof body.code === 'string' ? body.code : typeof nested.code === 'string' ? nested.code : '';
  const retryAfter = typeof e.retryAfter === 'number' && e.retryAfter > 0 ? e.retryAfter : undefined;
  return { status: typeof e.status === 'number' ? e.status : 0, code, retryAfter, body };
}

export function isKnownErrorCode(code: string): code is KnownErrorCode {
  return (KNOWN_ERROR_CODES as readonly string[]).includes(code);
}

/** "45 秒" / "3 分钟" / "2 小时", rounded up. */
export function formatWait(t: TFunction, seconds: number): string {
  const s = Math.max(1, Math.ceil(seconds));
  if (s < 60) return t('commercial.apiErrors.waitSeconds', { n: s });
  if (s < 3600) return t('commercial.apiErrors.waitMinutes', { n: Math.ceil(s / 60) });
  return t('commercial.apiErrors.waitHours', { n: Math.ceil(s / 3600) });
}

function baseMessage(t: TFunction, status: number, code: string): string {
  if (isKnownErrorCode(code)) return t(`commercial.apiErrors.codes.${code}`);
  if (status === 429) return t('commercial.apiErrors.rateLimited');
  if (status === 0) return t('commercial.apiErrors.network');
  if (status >= 500) return t('commercial.apiErrors.server');
  if (status === 401) return t('commercial.apiErrors.unauthorized');
  if (status === 403) return t('commercial.apiErrors.forbidden');
  if (status === 404) return t('commercial.apiErrors.notFound');
  return t('commercial.apiErrors.generic');
}

/** User-facing copy for any error thrown by apiRequest; a 429 also says when to retry. */
export function errorMessage(t: TFunction, error: unknown): string {
  const { status, code, retryAfter } = apiErrorInfo(error);
  const message = baseMessage(t, status, code);
  if (status !== 429) return message;
  return message + (retryAfter ? t('commercial.apiErrors.retryIn', { wait: formatWait(t, retryAfter) }) : t('commercial.apiErrors.retryLater'));
}
