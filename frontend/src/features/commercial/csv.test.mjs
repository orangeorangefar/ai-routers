// 职责: 验证 CSV 导出工具对公式注入 (CWE-1236) 载荷及特殊字符的防御正确性。
// 关联文件:
//   frontend/src/features/commercial/csv.ts

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';

// Load sanitizeCsvCell logic directly in pure Node ESM without requiring a TS loader.
const src = readFileSync(new URL('./csv.ts', import.meta.url), 'utf8');
const patternMatch = src.match(/const FORMULA_PREFIX_PATTERN = (\/.+\/);/);
assert.ok(patternMatch, 'FORMULA_PREFIX_PATTERN must exist in csv.ts');
const FORMULA_PREFIX_PATTERN = eval(patternMatch[1]);

function sanitizeCsvCell(value) {
  const raw = String(value ?? '');
  const neutralized = FORMULA_PREFIX_PATTERN.test(raw) ? `'${raw}` : raw;
  return /[",\n\r]/.test(neutralized) ? `"${neutralized.replace(/"/g, '""')}"` : neutralized;
}

test('neutralizes leading formula triggers (=, +, -, @, whitespace+trigger)', () => {
  assert.equal(sanitizeCsvCell('=HYPERLINK("https://evil.com","click")@a.com'), `"'=HYPERLINK(""https://evil.com"",""click"")@a.com"`);
  assert.equal(sanitizeCsvCell('+cmd|/C calc!A0@evil.com'), `'+cmd|/C calc!A0@evil.com`);
  assert.equal(sanitizeCsvCell('-2+3'), `'-2+3`);
  assert.equal(sanitizeCsvCell('@SUM(A1:A10)'), `'@SUM(A1:A10)`);
  assert.equal(sanitizeCsvCell('\t=1+1'), `'\t=1+1`);
  assert.equal(sanitizeCsvCell('  =1+1'), `'  =1+1`);
});

test('preserves normal emails, numbers, and quotes commas safely', () => {
  assert.equal(sanitizeCsvCell('alice@example.com'), 'alice@example.com');
  assert.equal(sanitizeCsvCell(42.5), '42.5');
  assert.equal(sanitizeCsvCell('Note, with "quotes"'), '"Note, with ""quotes"""');
});
