// 职责: 验证运营后台纯函数：设置表单往返、400 字段定位、退款单号复用规则、套餐请求体一致性与 CSV 按列过滤。
// 关联文件:
//   frontend/src/features/commercial/admin/utils.ts

import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  SETTING_FIELDS,
  errorInfo,
  filterCsvByColumn,
  formToSettings,
  parseCsv,
  reportExportIncomplete,
  fromLocalInput,
  isAdminTab,
  moderationStats,
  planPayload,
  redeemPayload,
  refundNoReusable,
  refundableMicro,
  settingsErrorField,
  settingsToForm,
  toLocalInput,
  usdToMicro,
} from './utils.ts';

// GET returns every number; start from zeros like a fresh install.
const numbers = Object.fromEntries(
  Object.entries(SETTING_FIELDS)
    .filter(([key, kind]) => ['int', 'float', 'usd'].includes(kind) && !key.includes('.'))
    .map(([key]) => [key, 0])
);

const settings = {
  ...numbers,
  brand_name: 'AI Routers',
  welcome_credit_micro_usd: 0,
  sell_price_multiplier: 1.2,
  default_max_output_tokens: 0,
  new_account_days: null,
  new_account_max_topup_micro: 200_000_000,
  rebate_first_order_only: null,
  smtp_password: '***',
  default_currency: 'CNY',
  locked_by_server: ['payment.sandbox_enabled'],
  payment: {
    easypay_key: '***',
    easypay_enabled: true,
    nowpayments_enabled: true,
    nowpayments_api_key: '***',
    nowpayments_ipn_secret: '***',
    nowpayments_base_url: 'https://api-sandbox.nowpayments.io',
    sandbox_enabled: false,
  },
};

test('settings round-trip keeps unknown fields, secrets and nulls', () => {
  const form = settingsToForm(settings);
  assert.equal(form.new_account_days, '');
  assert.equal(form.new_account_max_topup_micro, '200');
  assert.equal(form.rebate_first_order_only, true);
  assert.equal(form['payment.easypay_key'], '***');
  assert.equal(form['payment.nowpayments_api_key'], '***');
  assert.equal(form['payment.nowpayments_ipn_secret'], '***');
  assert.equal(form['payment.nowpayments_base_url'], 'https://api-sandbox.nowpayments.io');

  const out = formToSettings({ ...form, welcome_credit_micro_usd: '1.5' }, settings);
  assert.ok('payload' in out);
  const p = out.payload;
  assert.equal(p.default_currency, 'CNY', 'fields the page does not edit are sent back');
  assert.equal(p.locked_by_server, undefined);
  assert.equal(p.welcome_credit_micro_usd, 1_500_000);
  assert.equal(p.new_account_days, null, 'blank nullable means server default');
  assert.equal(p.new_account_max_topup_micro, 200_000_000);
  assert.equal(p.smtp_password, '***', 'masked secrets go back as *** so the server keeps them');
  assert.equal(p.payment.easypay_key, '***');
  assert.equal(p.payment.easypay_enabled, true);
  assert.equal(p.payment.nowpayments_enabled, true);
  assert.equal(p.payment.nowpayments_api_key, '***');
  assert.equal(p.payment.nowpayments_ipn_secret, '***');
  assert.equal(p.payment.nowpayments_base_url, 'https://api-sandbox.nowpayments.io');
  assert.equal(p.rebate_first_order_only, true);
  assert.equal(settings.welcome_credit_micro_usd, 0, 'the original is not mutated');
  assert.equal(Object.keys(SETTING_FIELDS).filter((k) => !(k in form)).length, 0);
});

test('formToSettings names the first malformed number', () => {
  const form = settingsToForm(settings);
  assert.deepEqual(formToSettings({ ...form, default_max_output_tokens: '1.5' }, settings), { invalid: 'default_max_output_tokens' });
  assert.deepEqual(formToSettings({ ...form, sell_price_multiplier: 'abc' }, settings), { invalid: 'sell_price_multiplier' });
  assert.deepEqual(formToSettings({ ...form, cny_per_usd: ' ' }, settings), { invalid: 'cny_per_usd' }, 'a cleared rate is not saved as 0');
});

test('settingsErrorField prefers field, then the first setting named in the message', () => {
  assert.equal(settingsErrorField({ error: 'invalid input: x', field: 'payment.wechat_mch_id' }), 'payment.wechat_mch_id');
  assert.equal(settingsErrorField({ error: 'invalid input: smtp_from is required when smtp_host is set' }), 'smtp_from');
  assert.equal(settingsErrorField({ error: 'invalid input: email_verification_required needs smtp_host and smtp_from' }), 'email_verification_required');
  assert.equal(settingsErrorField({ error: 'invalid input: moderation_keywords line 3: bad' }), 'moderation_keywords');
  assert.equal(settingsErrorField({ error: 'invalid input: invalid docs_url: parse error' }), 'docs_url');
  assert.equal(settingsErrorField({ error: 'invalid input: a secret setting must not start with "enc:v1:"' }), null);
  assert.equal(settingsErrorField(null), null);
});

test('errorInfo reads ApiError status, code and message', () => {
  const e = Object.assign(new Error('fallback'), { status: 409, response: { error: 'conflict', code: 'refund_no_conflict' } });
  assert.deepEqual(
    { ...errorInfo(e), body: undefined },
    { status: 409, code: 'refund_no_conflict', message: 'conflict', body: undefined }
  );
  assert.equal(errorInfo(new Error('offline')).status, 0);
  assert.equal(errorInfo(new Error('offline')).message, 'offline');
});

test('errorInfo reads the nested gateway error shape through the shared parser', () => {
  const e = Object.assign(new Error('slow down'), { status: 429, response: { error: { code: 'rate_limited', message: 'slow down' } } });
  assert.equal(errorInfo(e).code, 'rate_limited');
  assert.equal(errorInfo(e).message, 'slow down');
  assert.equal(errorInfo({ status: 500 }).code, undefined);
});

test('refund_no is reused only while the outcome is unknown or nothing was booked', () => {
  assert.equal(refundNoReusable({ status: 0, message: '' }), true);
  assert.equal(refundNoReusable({ status: 500, code: 'internal_error', message: '' }), true);
  assert.equal(refundNoReusable({ status: 409, code: 'insufficient_balance', message: '' }), true);
  assert.equal(refundNoReusable({ status: 502, code: 'refund_failed', message: '' }), false);
  assert.equal(refundNoReusable({ status: 502, code: 'refund_not_supported', message: '' }), false);
  assert.equal(refundNoReusable({ status: 409, code: 'refund_no_conflict', message: '' }), false);
});

test('refundableMicro', () => {
  assert.equal(refundableMicro({ amount_micro: 10_000_000, refunded_micro: 4_000_000, status: 'partially_refunded' }), 6_000_000);
  assert.equal(refundableMicro({ amount_micro: 10_000_000, status: 'paid' }), 10_000_000);
  assert.equal(refundableMicro({ amount_micro: 10_000_000, status: 'refunded' }), 0);
  assert.equal(refundableMicro({ amount_micro: 10_000_000, status: 'pending' }), 0);
});

const planForm = {
  slug: ' pro ',
  name_zh: '专业版',
  name_en: 'Pro',
  desc_zh: '',
  desc_en: '',
  price_usd: '19.9',
  period_days: '30',
  daily_quota_usd: '2',
  period_quota_usd: '35',
  allowed_models: 'gpt-4o, claude\n',
  sort_order: '',
  enabled: false,
};

test('planPayload states period fields equal to the legacy ones', () => {
  const out = planPayload(planForm);
  assert.ok('payload' in out);
  const p = out.payload;
  assert.equal(p.slug, 'pro');
  assert.equal(p.price_micro, 19_900_000);
  assert.equal(p.duration_days, 30);
  assert.equal(p.period_days, 30);
  assert.equal(p.monthly_quota_micro, 35_000_000);
  assert.equal(p.period_quota_micro, 35_000_000);
  assert.deepEqual(p.allowed_models, ['gpt-4o', 'claude']);
  assert.equal(p.sort_order, 0);
});

test('planPayload rejects what the server would', () => {
  assert.deepEqual(planPayload({ ...planForm, price_usd: '0' }), { invalid: 'price_usd' });
  assert.deepEqual(planPayload({ ...planForm, period_days: '3651' }), { invalid: 'period_days' });
  assert.deepEqual(planPayload({ ...planForm, daily_quota_usd: '0', period_quota_usd: '' }), { invalid: 'period_quota_usd' });
  assert.deepEqual(planPayload({ ...planForm, slug: '' }), { invalid: 'slug' });
  assert.deepEqual(planPayload({ ...planForm, name_zh: '名'.repeat(43) }), { invalid: 'name_zh' }, '129 bytes');
});

test('filterCsvByColumn keeps quoted line breaks and the BOM', () => {
  const csv = '﻿time,user_id,model,ref\n' + 't1,7,"gpt, 4",a\n' + 't2,8,m,"x\ny"\n' + 't3,7,m,"say ""hi"""\n';
  const out = filterCsvByColumn(csv, 'user_id', '7');
  assert.ok(out);
  assert.equal(out.rows, 2);
  assert.equal(out.text, '﻿time,user_id,model,ref\nt1,7,"gpt, 4",a\nt3,7,m,"say ""hi"""\n');
  assert.equal(filterCsvByColumn(csv, 'nope', '7'), null);
});

test('reportExportIncomplete spots the marker row only at the end', () => {
  assert.equal(reportExportIncomplete('time,user_id\nt1,7\nerror,export incomplete\n'), true);
  assert.equal(reportExportIncomplete('error,export incomplete'), true);
  assert.equal(reportExportIncomplete('time,user_id\nt1,7\n'), false);
  assert.equal(reportExportIncomplete('time,note\nt1,"x\nerror,export incomplete"\nt2,y\n'), false);
});

test('parseCsv unquotes fields and drops the BOM', () => {
  const rows = parseCsv('﻿time,model,ref\nt1,"gpt, 4","x\ny"\nt2,m,"say ""hi"""\n');
  assert.deepEqual(rows, [
    ['time', 'model', 'ref'],
    ['t1', 'gpt, 4', 'x\ny'],
    ['t2', 'm', 'say "hi"'],
  ]);
});

test('redeemPayload keeps to the batch endpoint bounds', () => {
  const form = { count: '10', prefix: ' ', value_usd: '5', max_uses: '1', expires_in_days: '', batch_label: ' promo ' };
  assert.deepEqual(redeemPayload(form), {
    payload: { count: 10, prefix: 'RDM-', value_usd: 5, max_uses: 1, expires_in_days: 0, batch_label: 'promo' },
  });
  assert.deepEqual(redeemPayload({ ...form, count: '501' }), { invalid: 'count' });
  assert.deepEqual(redeemPayload({ ...form, value_usd: 'abc' }), { invalid: 'value_usd' });
  assert.deepEqual(redeemPayload({ ...form, value_usd: '0.001' }), { invalid: 'value_usd' });
  assert.deepEqual(redeemPayload({ ...form, max_uses: '1.5' }), { invalid: 'max_uses' });
  assert.deepEqual(redeemPayload({ ...form, expires_in_days: '3651' }), { invalid: 'expires_in_days' });
  assert.equal(redeemPayload({ ...form, expires_in_days: '3650' }).payload.expires_in_days, 3650);
});

test('datetime-local conversion round-trips', () => {
  const iso = fromLocalInput('2026-03-01T08:30');
  assert.ok(iso);
  assert.equal(toLocalInput(iso), '2026-03-01T08:30');
  assert.equal(fromLocalInput(''), null);
  assert.equal(toLocalInput(null), '');
});

test('small helpers', () => {
  assert.equal(usdToMicro('0.1'), 100_000);
  assert.equal(usdToMicro('x'), null);
  assert.deepEqual(moderationStats(' a \n\n re:b+ \n'), { rules: 2, bytes: 7 });
  assert.equal(isAdminTab('call-prices'), true);
  assert.equal(isAdminTab('nope'), false);
});
