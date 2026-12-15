import assert from 'node:assert/strict';
import test from 'node:test';
import { estimateCost, formatAmount, formatContext, formatRate } from './prices.ts';

test('rates show 2 to 4 decimals and a dash when unset', () => {
  assert.equal(formatRate(3, 'USD', 7.2), '$3.00');
  assert.equal(formatRate(0.0375, 'USD', 7.2), '$0.0375');
  assert.equal(formatRate(1250.5, 'USD', 7.2), '$1,250.50');
  assert.equal(formatRate(0.5, 'CNY', 7.2), '¥3.60');
  assert.equal(formatRate(0, 'USD', 7.2), '—');
  assert.equal(formatAmount(0, 'USD', 7.2), '$0.00');
  assert.equal(formatAmount(0.012346, 'USD', 7.2, 5), '$0.01235');
});

test('context lengths are abbreviated', () => {
  assert.equal(formatContext(0), '—');
  assert.equal(formatContext(128_000), '128K');
  assert.equal(formatContext(1_000_000), '1M');
  assert.equal(formatContext(1_048_576), '1M');
  assert.equal(formatContext(2_500_000), '2.5M');
});

test('cached input is charged at the cache price only', () => {
  const rates = { input_per_1m_usd: 3, output_per_1m_usd: 15, cache_read_per_1m_usd: 0.3 };
  const w = { inputTokens: 1_000_000, outputTokens: 100_000, requestsPerDay: 10, cacheHitPct: 50 };
  const { perRequest, per30Days } = estimateCost(rates, w);
  // 0.5M fresh × $3 + 0.5M cached × $0.3 + 0.1M out × $15
  assert.ok(Math.abs(perRequest - (1.5 + 0.15 + 1.5)) < 1e-9);
  assert.ok(Math.abs(per30Days - perRequest * 300) < 1e-9);
  // No cache price: cached tokens cost nothing.
  const free = estimateCost({ ...rates, cache_read_per_1m_usd: 0 }, { ...w, outputTokens: 0, cacheHitPct: 100 });
  assert.equal(free.perRequest, 0);
});
