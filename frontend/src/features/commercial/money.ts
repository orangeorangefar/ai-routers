// 职责: 商业化金额换算与展示：micro-USD 转美元、美元与人民币分的带符号格式化。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/billing/index.tsx
// 注意事项:
//   不 import 任何模块，money.test.mjs 用 Node 直接加载。
//   负数写成 -$0.0012 / -¥1.00；四舍五入后为 0 的负数不带负号。
//   整数部分按 en-US 千分位分组（$1,234.56），与官网价格表 portal/prices.ts 一致。

export const MICRO_USD_PER_USD = 1_000_000;

export function microToUSD(micro: number | undefined | null): number {
  return (micro ?? 0) / MICRO_USD_PER_USD;
}

function signed(symbol: string, value: number, digits: number): string {
  const abs = Math.abs(value);
  const text = abs.toLocaleString('en-US', { minimumFractionDigits: digits, maximumFractionDigits: digits });
  return `${value < 0 && Number(abs.toFixed(digits)) !== 0 ? '-' : ''}${symbol}${text}`;
}

/** Amounts of a dollar or more keep at most two decimals; smaller ones show `digits`. */
export function formatUSD(micro: number | undefined | null, digits = 4): string {
  const v = microToUSD(micro);
  return signed('$', v, Math.abs(v) >= 1 ? Math.min(digits, 2) : digits);
}

export function formatCNY(cnyCents: number | undefined | null): string {
  return signed('¥', (cnyCents ?? 0) / 100, 2);
}
