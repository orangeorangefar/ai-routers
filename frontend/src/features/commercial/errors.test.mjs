// 职责: 验证错误码解析（两种响应体）、Retry-After 文案、每个已知错误码都有中英文文案，以及扣费页的网关错误码表与后端一致。
// 关联文件:
//   frontend/src/features/commercial/errors.ts
//   frontend/src/features/commercial/billing/charges-tab.tsx
//   internal/commercial/billing.go
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { apiErrorInfo, errorMessage, formatWait, KNOWN_ERROR_CODES } from './errors.ts';

const locale = (lang) => JSON.parse(readFileSync(new URL(`../../locales/${lang}/commercial.json`, import.meta.url), 'utf8'));
const lookup = (dict, key) => key.split('.').reduce((node, part) => node?.[part], dict);
const translator = (lang) => {
  const dict = locale(lang);
  return (key, opts = {}) => {
    const text = lookup(dict, key);
    assert.equal(typeof text, 'string', `missing ${lang} copy for ${key}`);
    return text.replace(/\{\{(\w+)\}\}/g, (_, name) => String(opts[name]));
  };
};
const apiError = (status, response, retryAfter) => Object.assign(new Error('raw backend text'), { status, response, retryAfter });

test('reads the code from both error body shapes', () => {
  assert.equal(apiErrorInfo(apiError(400, { error: 'x', code: 'invalid_email_code' })).code, 'invalid_email_code');
  assert.equal(apiErrorInfo(apiError(401, { error: { type: 'Unauthorized', code: 'mfa_required', message: 'x' } })).code, 'mfa_required');
  assert.deepEqual(apiErrorInfo(new TypeError('boom')), { status: 0, code: '', retryAfter: undefined, body: {} });
  assert.equal(apiErrorInfo(apiError(429, {}, 42)).retryAfter, 42);
});

test('every known code has Chinese and English copy', () => {
  for (const lang of ['zh-CN', 'en']) {
    const codes = locale(lang).commercial.apiErrors.codes;
    for (const code of KNOWN_ERROR_CODES) assert.equal(typeof codes[code], 'string', `${lang} ${code}`);
  }
});

test('messages never echo the backend text', () => {
  const t = translator('en');
  assert.equal(errorMessage(t, apiError(400, { error: 'x', code: 'invalid_email_code' })), 'The code is wrong or has expired. Request a new one.');
  assert.equal(errorMessage(t, apiError(400, { error: 'pq: duplicate key' })), 'Something went wrong. Try again later.');
  assert.equal(errorMessage(t, apiError(502, null)), 'The service is temporarily unavailable. Try again later.');
  assert.equal(errorMessage(t, new TypeError('Failed to fetch')), 'Network error. Check your connection and try again.');
});

test('a 429 says how long to wait', () => {
  const zh = translator('zh-CN');
  assert.equal(errorMessage(zh, apiError(429, { code: 'rate_limited' }, 45)), '操作过于频繁。请 45 秒后再试。');
  assert.equal(errorMessage(zh, apiError(429, { error: { message: 'x' } })), '操作过于频繁。请稍后再试。');
  const en = translator('en');
  assert.equal(errorMessage(en, apiError(429, { code: 'rate_limited' }, 125)), 'Too many attempts. Try again in 3 min.');
  assert.equal(formatWait(en, 3601), '2 h');
  assert.equal(formatWait(en, 0.2), '1s');
});

test('the gateway error table on the charges tab lists the codes the billing middleware sends', () => {
  const backend = ['billing.go', 'moderation.go']
    .map((f) => readFileSync(new URL(`../../../../internal/commercial/${f}`, import.meta.url), 'utf8'))
    .join('\n');
  const sent = new Set([...backend.matchAll(/abortBilling\(c, http\.Status\w+, "\w+", "(\w+)"/g)].map((m) => m[1]));
  for (const m of backend.matchAll(/"code":\s+"(\w+)"/g)) sent.add(m[1]);
  const table = readFileSync(new URL('./billing/charges-tab.tsx', import.meta.url), 'utf8');
  const listed = [...table.matchAll(/\[\d{3}, '(\w+)'\]/g)].map((m) => m[1]);
  assert.deepEqual([...listed].sort(), [...sent].sort());
  for (const code of listed) assert.ok(KNOWN_ERROR_CODES.includes(code), `${code} has no copy`);
});
