// 职责: 用已知向量验证 QR 编码器的 Reed–Solomon、格式/版本 BCH、版本选择与功能图形。
// 关联文件:
//   frontend/src/lib/qrcode.ts
//   frontend/scripts/verify-qrcode/verify.mjs
import assert from 'node:assert/strict';
import test from 'node:test';
import { encodeQr, formatBits, gfMul, pickVersion, QR_MAX_BYTES, qrPathData, rsRemainder, versionBits } from './qrcode.ts';

test('GF(256) multiplication follows the 0x11d field', () => {
  assert.equal(gfMul(0, 7), 0);
  assert.equal(gfMul(1, 0x53), 0x53);
  assert.equal(gfMul(2, 0x80), 0x1d);
  assert.equal(gfMul(0x53, 0xca), gfMul(0xca, 0x53));
});

test('Reed–Solomon matches the ISO/IEC 18004 Annex I example (01234567, 1-M)', () => {
  const data = [16, 32, 12, 86, 97, 128, 236, 17, 236, 17, 236, 17, 236, 17, 236, 17];
  assert.deepEqual([...rsRemainder(data, 10)], [165, 36, 212, 193, 237, 54, 199, 135, 44, 85]);
});

test('Reed–Solomon matches the HELLO WORLD 1-M example', () => {
  const data = [32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17];
  assert.deepEqual([...rsRemainder(data, 10)], [196, 35, 39, 119, 235, 215, 231, 226, 93, 23]);
});

test('format information for level M matches the standard table', () => {
  const expected = [
    '101010000010010',
    '101000100100101',
    '101111001111100',
    '101101101001011',
    '100010111111001',
    '100000011001110',
    '100111110010111',
    '100101010100000',
  ];
  expected.forEach((bits, mask) => assert.equal(formatBits(mask).toString(2).padStart(15, '0'), bits, `mask ${mask}`));
});

test('version information matches the standard table', () => {
  assert.equal(versionBits(7), 0x07c94);
  assert.equal(versionBits(8), 0x085bc);
  assert.equal(versionBits(21), 0x15683);
  assert.equal(versionBits(40), 0x28c69);
});

test('version selection follows the level-M byte capacity', () => {
  assert.equal(pickVersion(14), 1);
  assert.equal(pickVersion(15), 2);
  assert.equal(pickVersion(500), 17);
  assert.equal(pickVersion(504), 17);
  assert.equal(pickVersion(505), 18);
  assert.equal(pickVersion(QR_MAX_BYTES), 40);
  assert.equal(pickVersion(QR_MAX_BYTES + 1), 0);
  assert.throws(() => encodeQr('x'.repeat(QR_MAX_BYTES + 1)), RangeError);
});

test('symbols carry finders, the dark module and two matching format copies', () => {
  for (const text of ['hello', 'x'.repeat(500), '扫码支付'.repeat(40)]) {
    const qr = encodeQr(text);
    const n = qr.size;
    const at = (x, y) => qr.modules[y * n + x];
    assert.equal(n, qr.version * 4 + 17);
    for (const [cx, cy] of [
      [3, 3],
      [n - 4, 3],
      [3, n - 4],
    ]) {
      assert.equal(at(cx, cy), 1);
      assert.equal(at(cx - 2, cy), 0);
      assert.equal(at(cx - 3, cy), 1);
    }
    assert.equal(at(8, n - 8), 1);
    const first = [];
    const second = [];
    for (let i = 0; i <= 5; i++) first.push(at(8, i));
    first.push(at(8, 7), at(8, 8), at(7, 8));
    for (let i = 9; i < 15; i++) first.push(at(14 - i, 8));
    for (let i = 0; i < 8; i++) second.push(at(n - 1 - i, 8));
    for (let i = 8; i < 15; i++) second.push(at(8, n - 15 + i));
    const value = first.reduce((acc, bit, i) => acc | (bit << i), 0);
    assert.deepEqual(first, second);
    assert.equal(value, formatBits(qr.mask));
  }
});

test('path data merges horizontal runs and offsets by the quiet zone', () => {
  const qr = encodeQr('hello');
  const d = qrPathData(qr);
  assert.ok(d.startsWith('M4 4h7v1h-7z'), d.slice(0, 40));
  let dark = 0;
  for (const m of d.matchAll(/h(\d+)v1/g)) dark += Number(m[1]);
  assert.equal(
    dark,
    qr.modules.reduce((a, b) => a + b, 0)
  );
});
