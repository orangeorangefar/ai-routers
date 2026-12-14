import assert from 'node:assert/strict';
import test from 'node:test';
import { CHARGES_MAX_PAGES, CHARGES_PAGE_SIZE, chargesWindow, collectRetailCharges } from './retail-charges.ts';

const DAY = 86_400_000;

test('window pads a day on each side and stays within 366 days', () => {
  const noon = new Date(2026, 11, 14, 12).getTime();
  assert.deepEqual(chargesWindow(noon, noon), { from: '2026-12-13', to: '2026-12-15' });
  const { from, to } = chargesWindow(noon - 800 * DAY, noon);
  const days = Math.round((Date.parse(to) - Date.parse(from)) / DAY) + 1;
  assert.equal(to, '2026-12-15');
  assert.equal(days, 366);
});

test('charges are summed per request and zero request ids are skipped', async () => {
  const page = {
    items: [
      { request_id: 7, created_at: '2026-12-14T10:00:00Z', retail_charge_micro: 1200, estimated: false },
      { request_id: 7, created_at: '2026-12-14T09:59:00Z', retail_charge_micro: 300, estimated: true },
      { request_id: 0, created_at: '2026-12-14T09:58:00Z', retail_charge_micro: 999, estimated: false },
    ],
  };
  const charges = await collectRetailCharges(async () => page, 0);
  assert.deepEqual(charges.get(7), { micro: 1500, estimated: true });
  assert.equal(charges.has(0), false);
});

test('paging stops once it passes the oldest request, and at the page cap', async () => {
  const fullPage = (createdAt) => ({
    items: Array.from({ length: CHARGES_PAGE_SIZE }, (_, i) => ({
      request_id: i + 1,
      created_at: createdAt,
      retail_charge_micro: 1,
      estimated: false,
    })),
  });
  const offsets = [];
  await collectRetailCharges(async (offset) => {
    offsets.push(offset);
    return fullPage(offset === 0 ? '2026-12-14T10:00:00Z' : '2026-12-13T10:00:00Z');
  }, Date.parse('2026-12-14T00:00:00Z'));
  assert.deepEqual(offsets, [0, CHARGES_PAGE_SIZE]);

  let calls = 0;
  await collectRetailCharges(async () => {
    calls++;
    return fullPage('2026-12-14T10:00:00Z');
  }, 0);
  assert.equal(calls, CHARGES_MAX_PAGES);
});
