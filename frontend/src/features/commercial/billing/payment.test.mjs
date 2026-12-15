// 职责: 验证订单轮询退避、支付链接协议校验，以及支付表单按原样提交且不经过 innerHTML。
// 关联文件:
//   frontend/src/features/commercial/billing/payment.ts
import assert from 'node:assert/strict';
import test from 'node:test';
import { channelLabel, orderPollDelay, payableText, safeHttpUrl, submitPaymentForm } from './payment.ts';

test('order polling backs off from 2 s to at most 15 s', () => {
  assert.deepEqual([1, 2, 3, 4, 5, 6, 7, 50].map(orderPollDelay), [2000, 3000, 4500, 6750, 10125, 15000, 15000, 15000]);
  assert.equal(orderPollDelay(0), 2000);
});

test('only http(s) payment URLs are accepted, unchanged', () => {
  const alipay = 'https://openapi.alipay.com/gateway.do?charset=utf-8&method=alipay.trade.page.pay&sign=a%2Bb%3D';
  assert.equal(safeHttpUrl(alipay), alipay);
  assert.equal(safeHttpUrl('javascript:alert(1)'), null);
  assert.equal(safeHttpUrl('data:text/html,hi'), null);
  assert.equal(safeHttpUrl('/relative'), null);
  assert.equal(safeHttpUrl(''), null);
  assert.equal(safeHttpUrl(undefined), null);
});

function fakeDocument() {
  const appended = [];
  const make = (tag) => {
    const el = {
      tag,
      attrs: {},
      children: [],
      setAttribute(k, v) {
        this.attrs[k] = v;
      },
      appendChild(child) {
        this.children.push(child);
      },
      submit() {
        this.submitted = true;
      },
      remove() {
        this.removed = true;
      },
    };
    Object.defineProperty(el, 'innerHTML', {
      set() {
        throw new Error('innerHTML must not be used');
      },
    });
    return el;
  };
  return { appended, createElement: make, body: { appendChild: (el) => appended.push(el) } };
}

test('the payment form posts the action as-is with hidden fields, in a new tab', () => {
  const doc = fakeDocument();
  const action = 'https://openapi.alipay.com/gateway.do?charset=utf-8&sign=x%2By';
  const ok = submitPaymentForm({ type: 'form', method: 'POST', action, fields: { biz_content: '{"a":"<b>"}' } }, doc);
  assert.equal(ok, true);
  const [form] = doc.appended;
  assert.equal(form.tag, 'form');
  assert.equal(form.method, 'POST');
  assert.equal(form.action, action);
  assert.equal(form.target, '_blank');
  assert.equal(form.submitted, true);
  assert.equal(form.removed, true);
  assert.deepEqual(
    form.children.map((i) => [i.tag, i.type, i.name, i.value]),
    [['input', 'hidden', 'biz_content', '{"a":"<b>"}']]
  );
});

test('a form with a non-http action is never submitted', () => {
  const doc = fakeDocument();
  assert.equal(submitPaymentForm({ type: 'form', method: 'POST', action: 'javascript:alert(1)', fields: {} }, doc), false);
  assert.equal(doc.appended.length, 0);
});

test('payable amount follows the order currency and channel names fall back to codes', () => {
  assert.equal(payableText({ currency: 'CNY', amount_micro: 10_000_000, pay_amount_cny_cents: 7200 }), '¥72.00');
  assert.equal(payableText({ currency: 'USD', amount_micro: 10_000_000, pay_amount_cny_cents: 0 }), '$10.00');
  const channels = [{ provider: 'easypay', pay_channel: 'wxpay', label_zh: '微信支付（易支付）', label_en: 'WeChat Pay (EasyPay)', currency: 'CNY' }];
  assert.equal(channelLabel({ provider: 'easypay', pay_channel: 'wxpay' }, channels, true), '微信支付（易支付）');
  assert.equal(channelLabel({ provider: 'easypay', pay_channel: 'alipay' }, channels, false), 'easypay / alipay');
  assert.equal(channelLabel({ provider: 'stripe', pay_channel: 'stripe' }, undefined, false), 'stripe');
});
