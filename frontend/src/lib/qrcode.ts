// 职责: 最小 QR 码编码器：UTF-8 byte 模式、纠错等级 M、按内容长度自动选版本 (1–40)、8 种掩码按惩罚分择优。
// 关联文件:
//   frontend/src/features/commercial/qr-code.tsx
//   frontend/scripts/verify-qrcode/verify.mjs
// 注意事项:
//   只用可擦除的 TS 语法且不 import 其他模块：Node 单测和 scripts/verify-qrcode 直接加载本文件。
//   超过 40-M 的容量（2331 字节）会抛错，调用方要兜底显示原文。
//   改动编码逻辑后要跑 scripts/verify-qrcode 用真实解码器验证，单测只覆盖已知向量。

/** Error-correction codewords per block at level M, by version (index 0 unused). */
const EC_PER_BLOCK_M = [
  0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26, 26, 28, 28, 28, 28, 28, 28, 28, 28, 28,
  28, 28, 28, 28, 28, 28, 28, 28, 28, 28,
];
/** Number of error-correction blocks at level M, by version. */
const BLOCKS_M = [
  0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16, 17, 17, 18, 20, 21, 23, 25, 26, 28, 29, 31, 33, 35, 37,
  38, 40, 43, 45, 47, 49,
];
/** Level M in the format information (L=01, M=00, Q=11, H=10). */
const FORMAT_LEVEL_M = 0b00;

export const QR_MAX_BYTES = 2331;
/** Light border required around the symbol, in modules. */
export const QR_QUIET_ZONE = 4;

export interface QrCode {
  version: number;
  size: number;
  mask: number;
  /** Row-major, size × size; 1 is a dark module. */
  modules: Uint8Array;
}

// ---- GF(256) with the QR polynomial x^8 + x^4 + x^3 + x^2 + 1 ----

const GF_EXP = new Uint8Array(512);
const GF_LOG = new Uint8Array(256);
for (let i = 0, x = 1; i < 255; i++) {
  GF_EXP[i] = x;
  GF_LOG[x] = i;
  x <<= 1;
  if (x & 0x100) x ^= 0x11d;
}
for (let i = 255; i < 512; i++) GF_EXP[i] = GF_EXP[i - 255];

export function gfMul(a: number, b: number): number {
  return a === 0 || b === 0 ? 0 : GF_EXP[GF_LOG[a] + GF_LOG[b]];
}

/** Generator polynomial ∏(x − α^i), i < degree; coefficients high to low with the leading 1 dropped. */
function rsGenerator(degree: number): Uint8Array {
  const g = new Uint8Array(degree);
  g[degree - 1] = 1;
  for (let i = 0, root = 1; i < degree; i++, root = gfMul(root, 2)) {
    for (let j = 0; j < degree; j++) {
      g[j] = gfMul(g[j], root) ^ (j + 1 < degree ? g[j + 1] : 0);
    }
  }
  return g;
}

/** Reed–Solomon error-correction codewords for one block. */
export function rsRemainder(data: ArrayLike<number>, degree: number): Uint8Array {
  const gen = rsGenerator(degree);
  const rem = new Uint8Array(degree);
  for (let i = 0; i < data.length; i++) {
    const factor = data[i] ^ rem[0];
    rem.copyWithin(0, 1);
    rem[degree - 1] = 0;
    for (let j = 0; j < degree; j++) rem[j] ^= gfMul(gen[j], factor);
  }
  return rem;
}

// ---- BCH-protected format and version information ----

/** 15-bit format information for level M and the given mask, already XORed with 0x5412. */
export function formatBits(mask: number): number {
  const data = (FORMAT_LEVEL_M << 3) | mask;
  let rem = data;
  for (let i = 0; i < 10; i++) rem = (rem << 1) ^ ((rem >>> 9) * 0x537);
  return ((data << 10) | rem) ^ 0x5412;
}

/** 18-bit version information (versions 7 and up). */
export function versionBits(version: number): number {
  let rem = version;
  for (let i = 0; i < 12; i++) rem = (rem << 1) ^ ((rem >>> 11) * 0x1f25);
  return (version << 12) | rem;
}

// ---- capacity ----

function rawDataModules(version: number): number {
  let n = (16 * version + 128) * version + 64;
  if (version >= 2) {
    const align = Math.floor(version / 7) + 2;
    n -= (25 * align - 10) * align - 55;
    if (version >= 7) n -= 36;
  }
  return n;
}

function dataCodewords(version: number): number {
  return Math.floor(rawDataModules(version) / 8) - EC_PER_BLOCK_M[version] * BLOCKS_M[version];
}

/** Smallest version whose level-M byte-mode capacity holds `byteLength` bytes, or 0 when none does. */
export function pickVersion(byteLength: number): number {
  for (let version = 1; version <= 40; version++) {
    const countBits = version < 10 ? 8 : 16;
    if (4 + countBits + byteLength * 8 <= dataCodewords(version) * 8) return version;
  }
  return 0;
}

function encodeSegment(bytes: Uint8Array, version: number): Uint8Array {
  const out = new Uint8Array(dataCodewords(version));
  const capacity = out.length * 8;
  let bitLen = 0;
  const push = (value: number, width: number) => {
    for (let i = width - 1; i >= 0; i--, bitLen++) {
      if ((value >>> i) & 1) out[bitLen >>> 3] |= 0x80 >>> (bitLen & 7);
    }
  };
  push(0b0100, 4); // byte mode
  push(bytes.length, version < 10 ? 8 : 16);
  for (const b of bytes) push(b, 8);
  push(0, Math.min(4, capacity - bitLen)); // terminator
  push(0, (8 - (bitLen % 8)) % 8);
  for (let i = bitLen / 8, pad = 0xec; i < out.length; i++, pad ^= 0xec ^ 0x11) out[i] = pad;
  return out;
}

/** Splits data into blocks, appends each block's EC codewords and interleaves them. */
function interleave(data: Uint8Array, version: number): Uint8Array {
  const numBlocks = BLOCKS_M[version];
  const ecLen = EC_PER_BLOCK_M[version];
  const raw = Math.floor(rawDataModules(version) / 8);
  const numShort = numBlocks - (raw % numBlocks);
  const shortData = Math.floor(raw / numBlocks) - ecLen;
  const blocks: { data: Uint8Array; ec: Uint8Array }[] = [];
  for (let b = 0, k = 0; b < numBlocks; b++) {
    const len = shortData + (b < numShort ? 0 : 1);
    const block = data.subarray(k, k + len);
    k += len;
    blocks.push({ data: block, ec: rsRemainder(block, ecLen) });
  }
  const out = new Uint8Array(raw);
  let o = 0;
  for (let i = 0; i <= shortData; i++) {
    for (const block of blocks) if (i < block.data.length) out[o++] = block.data[i];
  }
  for (let i = 0; i < ecLen; i++) {
    for (const block of blocks) out[o++] = block.ec[i];
  }
  return out;
}

// ---- module placement ----

interface Grid {
  size: number;
  dark: Uint8Array;
  fixed: Uint8Array;
}

function setFixed(g: Grid, x: number, y: number, dark: boolean) {
  g.dark[y * g.size + x] = dark ? 1 : 0;
  g.fixed[y * g.size + x] = 1;
}

function alignmentPositions(version: number, size: number): number[] {
  if (version === 1) return [];
  const count = Math.floor(version / 7) + 2;
  const step = Math.floor((version * 8 + count * 3 + 5) / (count * 4 - 4)) * 2;
  const out = [6];
  for (let pos = size - 7; out.length < count; pos -= step) out.splice(1, 0, pos);
  return out;
}

function drawFormat(g: Grid, mask: number) {
  const bits = formatBits(mask);
  const bit = (i: number) => ((bits >>> i) & 1) === 1;
  const n = g.size;
  // Around the top-left finder.
  for (let i = 0; i <= 5; i++) setFixed(g, 8, i, bit(i));
  setFixed(g, 8, 7, bit(6));
  setFixed(g, 8, 8, bit(7));
  setFixed(g, 7, 8, bit(8));
  for (let i = 9; i < 15; i++) setFixed(g, 14 - i, 8, bit(i));
  // Split between the top-right and bottom-left finders.
  for (let i = 0; i < 8; i++) setFixed(g, n - 1 - i, 8, bit(i));
  for (let i = 8; i < 15; i++) setFixed(g, 8, n - 15 + i, bit(i));
  setFixed(g, 8, n - 8, true); // the always-dark module
}

function drawFunctionPatterns(g: Grid, version: number) {
  const n = g.size;
  for (let i = 0; i < n; i++) {
    setFixed(g, 6, i, i % 2 === 0);
    setFixed(g, i, 6, i % 2 === 0);
  }
  // Finders with their separators; they overwrite the timing pattern ends.
  for (const [cx, cy] of [
    [3, 3],
    [n - 4, 3],
    [3, n - 4],
  ]) {
    for (let dy = -4; dy <= 4; dy++) {
      for (let dx = -4; dx <= 4; dx++) {
        const x = cx + dx;
        const y = cy + dy;
        if (x < 0 || y < 0 || x >= n || y >= n) continue;
        const ring = Math.max(Math.abs(dx), Math.abs(dy));
        setFixed(g, x, y, ring !== 2 && ring !== 4);
      }
    }
  }
  const align = alignmentPositions(version, n);
  const last = align.length - 1;
  align.forEach((cy, i) => {
    align.forEach((cx, j) => {
      if ((i === 0 && j === 0) || (i === 0 && j === last) || (i === last && j === 0)) return;
      for (let dy = -2; dy <= 2; dy++) {
        for (let dx = -2; dx <= 2; dx++) setFixed(g, cx + dx, cy + dy, Math.max(Math.abs(dx), Math.abs(dy)) !== 1);
      }
    });
  });
  drawFormat(g, 0); // reserves the area; redrawn once the mask is chosen
  if (version >= 7) {
    const bits = versionBits(version);
    for (let i = 0; i < 18; i++) {
      const dark = ((bits >>> i) & 1) === 1;
      const a = n - 11 + (i % 3);
      const b = Math.floor(i / 3);
      setFixed(g, a, b, dark);
      setFixed(g, b, a, dark);
    }
  }
}

/** Places codewords in the two-column zigzag, skipping function modules. */
function placeCodewords(g: Grid, codewords: Uint8Array) {
  const n = g.size;
  const total = codewords.length * 8;
  let i = 0;
  for (let right = n - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5; // skip the vertical timing column
    const upward = ((right + 1) & 2) === 0;
    for (let step = 0; step < n; step++) {
      const y = upward ? n - 1 - step : step;
      for (let j = 0; j < 2; j++) {
        const idx = y * n + right - j;
        if (g.fixed[idx] || i >= total) continue;
        g.dark[idx] = (codewords[i >>> 3] >>> (7 - (i & 7))) & 1;
        i++;
      }
    }
  }
}

const MASKS: ((x: number, y: number) => boolean)[] = [
  (x, y) => (x + y) % 2 === 0,
  (_x, y) => y % 2 === 0,
  (x) => x % 3 === 0,
  (x, y) => (x + y) % 3 === 0,
  (x, y) => (Math.floor(x / 3) + Math.floor(y / 2)) % 2 === 0,
  (x, y) => ((x * y) % 2) + ((x * y) % 3) === 0,
  (x, y) => (((x * y) % 2) + ((x * y) % 3)) % 2 === 0,
  (x, y) => (((x + y) % 2) + ((x * y) % 3)) % 2 === 0,
];

/** XORs the mask onto data modules; applying it twice restores the grid. */
function applyMask(g: Grid, mask: number) {
  const fn = MASKS[mask];
  for (let y = 0; y < g.size; y++) {
    for (let x = 0; x < g.size; x++) {
      const idx = y * g.size + x;
      if (!g.fixed[idx] && fn(x, y)) g.dark[idx] ^= 1;
    }
  }
}

const FINDER_LIKE = [
  [1, 0, 1, 1, 1, 0, 1, 0, 0, 0, 0],
  [0, 0, 0, 0, 1, 0, 1, 1, 1, 0, 1],
];

/** Penalty score of ISO/IEC 18004 §7.8.3; lower reads better. */
export function penalty(dark: Uint8Array, size: number): number {
  let score = 0;
  for (let pass = 0; pass < 2; pass++) {
    for (let a = 0; a < size; a++) {
      const at = (b: number) => (pass === 0 ? dark[a * size + b] : dark[b * size + a]);
      let run = 1;
      for (let b = 1; b <= size; b++) {
        if (b < size && at(b) === at(b - 1)) {
          run++;
          continue;
        }
        if (run >= 5) score += 3 + run - 5;
        run = 1;
      }
      for (let b = 0; b + 11 <= size; b++) {
        for (const pattern of FINDER_LIKE) {
          if (pattern.every((v, k) => at(b + k) === v)) score += 40;
        }
      }
    }
  }
  for (let y = 0; y + 1 < size; y++) {
    for (let x = 0; x + 1 < size; x++) {
      const c = dark[y * size + x];
      if (c === dark[y * size + x + 1] && c === dark[(y + 1) * size + x] && c === dark[(y + 1) * size + x + 1]) score += 3;
    }
  }
  let darkCount = 0;
  for (const v of dark) darkCount += v;
  const total = size * size;
  score += Math.max(0, Math.ceil(Math.abs(darkCount * 20 - total * 10) / total) - 1) * 10;
  return score;
}

/** Encodes text as UTF-8 bytes; throws when it exceeds QR_MAX_BYTES. */
export function encodeQr(text: string): QrCode {
  const bytes = new TextEncoder().encode(text);
  const version = pickVersion(bytes.length);
  if (version === 0) throw new RangeError(`QR payload too long: ${bytes.length} bytes`);
  const size = version * 4 + 17;
  const g: Grid = { size, dark: new Uint8Array(size * size), fixed: new Uint8Array(size * size) };
  drawFunctionPatterns(g, version);
  placeCodewords(g, interleave(encodeSegment(bytes, version), version));
  let best = 0;
  let bestScore = Infinity;
  for (let mask = 0; mask < 8; mask++) {
    applyMask(g, mask);
    drawFormat(g, mask);
    const score = penalty(g.dark, size);
    if (score < bestScore) {
      best = mask;
      bestScore = score;
    }
    applyMask(g, mask);
  }
  applyMask(g, best);
  drawFormat(g, best);
  return { version, size, mask: best, modules: g.dark };
}

/** SVG path data drawing each horizontal run of dark modules, offset by `margin` modules. */
export function qrPathData(qr: QrCode, margin = QR_QUIET_ZONE): string {
  let d = '';
  for (let y = 0; y < qr.size; y++) {
    for (let x = 0; x < qr.size; x++) {
      if (!qr.modules[y * qr.size + x]) continue;
      let run = 1;
      while (x + run < qr.size && qr.modules[y * qr.size + x + run]) run++;
      d += `M${x + margin} ${y + margin}h${run}v1h-${run}z`;
      x += run - 1;
    }
  }
  return d;
}
