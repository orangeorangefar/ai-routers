// 职责: 验证 CSV 导出工具对公式注入 (CWE-1236) 载荷及特殊字符的防御正确性，以及负数金额保持为数字。
// 关联文件:
//   frontend/src/features/commercial/csv.ts
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { buildSafeCsv, sanitizeCsvCell } from './csv.ts';

test('neutralizes leading formula triggers (=, +, -, @, whitespace+trigger)', () => {
  assert.equal(sanitizeCsvCell('=HYPERLINK("https://evil.com","click")@a.com'), `"'=HYPERLINK(""https://evil.com"",""click"")@a.com"`);
  assert.equal(sanitizeCsvCell('+cmd|/C calc!A0@evil.com'), `'+cmd|/C calc!A0@evil.com`);
  assert.equal(sanitizeCsvCell('-2+3'), `'-2+3`);
  assert.equal(sanitizeCsvCell('@SUM(A1:A10)'), `'@SUM(A1:A10)`);
  assert.equal(sanitizeCsvCell('\t=1+1'), `'\t=1+1`);
  assert.equal(sanitizeCsvCell('  =1+1'), `'  =1+1`);
  assert.equal(sanitizeCsvCell('-1e3'), `'-1e3`, 'only plain decimals pass as numbers');
});

test('keeps negative amounts numeric so spreadsheets can sum them', () => {
  assert.equal(sanitizeCsvCell(-0.5), '-0.5');
  assert.equal(sanitizeCsvCell('-0.001234'), '-0.001234');
  assert.equal(sanitizeCsvCell('-12'), '-12');
  assert.equal(buildSafeCsv(['delta'], [['-0.001234'], [2.5]]), '﻿delta\n-0.001234\n2.5');
});

test('preserves normal emails, numbers, and quotes commas safely', () => {
  assert.equal(sanitizeCsvCell('alice@example.com'), 'alice@example.com');
  assert.equal(sanitizeCsvCell(42.5), '42.5');
  assert.equal(sanitizeCsvCell('Note, with "quotes"'), '"Note, with ""quotes"""');
  assert.equal(sanitizeCsvCell(null), '');
});
