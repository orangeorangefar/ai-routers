// 职责: 验证商业化金额格式化的符号、位数与零值处理。
// 关联文件:
//   frontend/src/features/commercial/money.ts
import assert from 'node:assert/strict';
import test from 'node:test';
import { formatCNY, formatUSD, microToUSD } from './money.ts';

test('formatUSD puts the minus sign before the currency symbol', () => {
  assert.equal(formatUSD(-1200), '-$0.0012');
  assert.equal(formatUSD(1200), '$0.0012');
  assert.equal(formatUSD(-2_500_000), '-$2.50');
  assert.equal(formatUSD(12_345_678, 2), '$12.35');
  assert.equal(formatUSD(-12_345_678, 2), '-$12.35');
});

test('formatUSD never prints a negative zero', () => {
  assert.equal(formatUSD(-1), '$0.0000');
  assert.equal(formatUSD(-1, 2), '$0.00');
  assert.equal(formatUSD(null), '$0.0000');
});

test('formatUSD and formatCNY group thousands', () => {
  assert.equal(formatUSD(1_234_567_890_000, 2), '$1,234,567.89');
  assert.equal(formatUSD(-1_234_000_000), '-$1,234.00');
  assert.equal(formatCNY(123_456_78), '¥123,456.78');
});

test('formatCNY formats cents with the same sign rule', () => {
  assert.equal(formatCNY(-100), '-¥1.00');
  assert.equal(formatCNY(72_00), '¥72.00');
  assert.equal(formatCNY(undefined), '¥0.00');
  assert.equal(microToUSD(1_500_000), 1.5);
});
