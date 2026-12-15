// 职责: 官网价格表与费用估算的纯函数：单价格式化、上下文长度缩写、按缓存命中率估算单次与 30 天费用。
// 关联文件:
//   frontend/src/features/commercial/portal/pricing-section.tsx
//   frontend/src/features/commercial/api.ts
// 注意事项:
//   不 import 运行时模块，prices.test.mjs 用 Node 直接加载。
//   命中缓存的输入 Token 只按缓存读取价计费，不再按输入价计（internal/server/biz/cost_calc.go）；模型没有缓存价时这部分为 0。

export type DisplayCurrency = 'USD' | 'CNY';

export interface TokenRates {
  input_per_1m_usd: number;
  output_per_1m_usd: number;
  cache_read_per_1m_usd: number;
}

export interface Workload {
  inputTokens: number;
  outputTokens: number;
  requestsPerDay: number;
  cacheHitPct: number;
}

/** A USD amount in the display currency with 2 to maxDigits decimals. */
export function formatAmount(usd: number, currency: DisplayCurrency, cnyPerUsd: number, maxDigits = 2): string {
  const value = currency === 'CNY' ? usd * cnyPerUsd : usd;
  const text = value.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: Math.max(2, maxDigits) });
  return `${currency === 'CNY' ? '¥' : '$'}${text}`;
}

/** A listed price with 2 to 4 decimals; '—' when the price is not set. */
export function formatRate(usd: number, currency: DisplayCurrency, cnyPerUsd: number): string {
  return usd > 0 ? formatAmount(usd, currency, cnyPerUsd, 4) : '—';
}

export function formatContext(tokens: number): string {
  if (!(tokens > 0)) return '—';
  if (tokens >= 1_000_000) return `${Number((tokens / 1_000_000).toFixed(1))}M`;
  if (tokens >= 1_000) return `${Math.round(tokens / 1_000)}K`;
  return String(tokens);
}

/** Estimated USD cost of one request and of 30 days of requests at the listed token rates. */
export function estimateCost(rates: TokenRates, w: Workload): { perRequest: number; per30Days: number } {
  const cached = w.inputTokens * Math.min(1, Math.max(0, w.cacheHitPct / 100));
  const perRequest =
    ((w.inputTokens - cached) * rates.input_per_1m_usd + cached * rates.cache_read_per_1m_usd + w.outputTokens * rates.output_per_1m_usd) /
    1_000_000;
  return { perRequest, per30Days: perRequest * w.requestsPerDay * 30 };
}
