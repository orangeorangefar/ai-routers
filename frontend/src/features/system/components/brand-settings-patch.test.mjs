import assert from 'node:assert/strict';
import test from 'node:test';
import { brandSettingsPatch } from './brand-settings-patch.ts';

const saved = { brandName: 'Acme', title: 'Acme Console', brandLogo: 'data:image/png;base64,AAA' };

test('clearing a field sends an empty string, which the backend stores', () => {
  assert.deepEqual(brandSettingsPatch(saved, { ...saved, title: '' }), { title: '' });
  assert.deepEqual(brandSettingsPatch(saved, { ...saved, brandName: '', brandLogo: '' }), { brandName: '', brandLogo: '' });
});

test('unchanged fields, the logo above all, are not sent again', () => {
  assert.deepEqual(brandSettingsPatch(saved, { ...saved }), {});
  assert.deepEqual(brandSettingsPatch(saved, { ...saved, title: '  New  ' }), { title: 'New' });
  assert.deepEqual(brandSettingsPatch(undefined, { brandName: 'X', title: '', brandLogo: '' }), { brandName: 'X' });
});
