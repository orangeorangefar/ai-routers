import assert from 'node:assert/strict';
import test from 'node:test';
import { CHARGES_MAX_REQUEST_IDS, collectRetailCharges } from './retail-charges.ts';

test('charges are summed per request and zero request ids are skipped', async () => {
  const page = {
    items: [
      { request_id: 7, retail_charge_micro: 1200, estimated: false },
      { request_id: 7, retail_charge_micro: 300, estimated: true },
      { request_id: 0, retail_charge_micro: 999, estimated: false },
    ],
  };
  const charges = await collectRetailCharges(async () => page, [7]);
  assert.deepEqual(charges.get(7), { micro: 1500, estimated: true });
  assert.equal(charges.has(0), false);
});

test('every request id is asked for once, in batches the endpoint accepts', async () => {
  const ids = Array.from({ length: 2 * CHARGES_MAX_REQUEST_IDS + 1 }, (_, i) => i + 1);
  const batches = [];
  const charges = await collectRetailCharges(async (batch) => {
    batches.push(batch);
    return { items: batch.map((id) => ({ request_id: id, retail_charge_micro: id, estimated: false })) };
  }, ids);

  assert.deepEqual(
    batches.map((batch) => batch.length),
    [CHARGES_MAX_REQUEST_IDS, CHARGES_MAX_REQUEST_IDS, 1]
  );
  assert.deepEqual(batches.flat(), ids);
  assert.equal(charges.size, ids.length);
  assert.deepEqual(charges.get(ids.length), { micro: ids.length, estimated: false });
});

test('no request ids fetch nothing', async () => {
  let calls = 0;
  const charges = await collectRetailCharges(async () => {
    calls++;
    return { items: [] };
  }, []);
  assert.equal(calls, 0);
  assert.equal(charges.size, 0);
});
