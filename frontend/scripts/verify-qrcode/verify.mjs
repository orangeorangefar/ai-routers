// 职责: 端到端验证 src/lib/qrcode.ts：按 QR 组件同样的 SVG 用 Playwright 渲染成 PNG，再用 CoreImage 解码并逐字比对原文。
// 关联文件:
//   frontend/src/lib/qrcode.ts
//   frontend/src/features/commercial/qr-code.tsx
//   frontend/scripts/verify-qrcode/decode.swift
// 用法（macOS，在 frontend/ 下，Node ≥ 22.18 以直接加载 .ts）:
//   node scripts/verify-qrcode/verify.mjs [PNG 输出目录]
//   不给目录时写到系统临时目录下的新目录，用完自行删除。
//   Playwright 期望的 chromium 版本没装时，用 CHROMIUM_PATH 指向已装的 chromium / chrome-headless-shell。
// 注意事项:
//   任何一条未识别、识别出多条或与原文不一致都以非零退出；改动编码器后必须重跑。
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from '@playwright/test';
import { encodeQr, QR_QUIET_ZONE, qrPathData } from '../../src/lib/qrcode.ts';

const here = dirname(fileURLToPath(import.meta.url));
const outDir = process.argv[2] ?? mkdtempSync(join(tmpdir(), 'verify-qrcode-'));
mkdirSync(outDir, { recursive: true });

const otpauth =
  'otpauth://totp/AI%20Routers:' +
  encodeURIComponent('a.rather.long.mailbox.name.for.qr.verification@example.com') +
  `?secret=${'JBSWY3DPEHPK3PXP'.repeat(4)}&issuer=AI%20Routers&algorithm=SHA1&digits=6&period=30`;
const cases = [
  ['wechat', 'weixin://wxpay/bizpayurl?pr=AbCd123'],
  ['alipay', 'https://qr.alipay.com/bax01234abcd5678efgh9'],
  ['otpauth', otpauth],
  ['utf8-zh', '扫码支付：账户充值 ¥100.00，订单号 20261214000001。请在 30 分钟内完成付款，超时订单会自动关闭。'],
  ['ascii-500', Array.from({ length: 500 }, (_, i) => String.fromCharCode(33 + ((i * 7) % 94))).join('')],
  ['mixed-long', ('二维码 QR-码 ✓ 0123456789 abcdefghijklmnopqrstuvwxyz ').repeat(40).slice(0, 700)],
];
if (new TextEncoder().encode(otpauth).length <= 200) throw new Error('otpauth case must exceed 200 bytes');

const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH || undefined });
const page = await browser.newPage({ deviceScaleFactor: 1 });
const files = [];
try {
  for (const [name, text] of cases) {
    const qr = encodeQr(text);
    const dim = qr.size + QR_QUIET_ZONE * 2;
    const px = dim * 5;
    // Same markup as the QrCode component: white square, black path, crisp edges.
    await page.setContent(
      `<body style="margin:0;background:#fff"><svg xmlns="http://www.w3.org/2000/svg" width="${px}" height="${px}" viewBox="0 0 ${dim} ${dim}" shape-rendering="crispEdges"><rect width="${dim}" height="${dim}" fill="#fff"/><path d="${qrPathData(qr)}" fill="#000"/></svg></body>`
    );
    const file = join(outDir, `${name}.png`);
    await page.locator('svg').screenshot({ path: file });
    files.push({ name, text, file, version: qr.version, bytes: new TextEncoder().encode(text).length });
  }
} finally {
  await browser.close();
}

const decoded = JSON.parse(execFileSync('swift', [join(here, 'decode.swift'), ...files.map((f) => f.file)], { encoding: 'utf8' }));
let failed = 0;
for (const f of files) {
  const result = decoded.find((r) => r.file === f.file);
  const messages = result?.messages ?? [];
  const ok = messages.length === 1 && messages[0] === f.text;
  if (!ok) failed++;
  process.stdout.write(`${ok ? 'PASS' : 'FAIL'} ${f.name} (v${f.version}, ${f.bytes} bytes)${ok ? '' : ` -> ${JSON.stringify(result)}`}\n`);
}
process.stdout.write(`PNG files: ${outDir}\n`);
process.exit(failed ? 1 : 0);
