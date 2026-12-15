import assert from 'node:assert/strict';
import test from 'node:test';
import { commercialEnabledFrom, hidesUpstreamCost, homePathFor, isTenantUser, landingPathFor } from './tenant.ts';

const tenant = { isOwner: false, scopes: [] };
const owner = { isOwner: true, scopes: [] };
const channelAdmin = { isOwner: false, scopes: ['read_channels'] };
const dashboardViewer = { isOwner: false, scopes: ['read_dashboard'] };
const wildcard = { isOwner: false, scopes: ['*'] };

test('cost masking mirrors backend HideUpstreamCost', () => {
  assert.equal(hidesUpstreamCost(tenant), true);
  assert.equal(hidesUpstreamCost({ isOwner: false, scopes: null }), true);
  assert.equal(hidesUpstreamCost(owner), false);
  assert.equal(hidesUpstreamCost(channelAdmin), false);
  assert.equal(hidesUpstreamCost(dashboardViewer), false);
  assert.equal(hidesUpstreamCost(wildcard), false);
  assert.equal(hidesUpstreamCost(null), false);
});

test('tenant only when commercial mode is known to be on', () => {
  assert.equal(isTenantUser(tenant, true), true);
  assert.equal(isTenantUser(tenant, false), false);
  assert.equal(isTenantUser(tenant, undefined), false);
  assert.equal(isTenantUser(channelAdmin, true), false);
});

test('landing keeps upstream paths and sends tenants to billing', () => {
  assert.equal(landingPathFor(owner, true), '/');
  assert.equal(landingPathFor(tenant, true), '/billing');
  assert.equal(landingPathFor(tenant, false), '/project/playground');
  assert.equal(landingPathFor(channelAdmin, true), '/project/playground');
  assert.equal(landingPathFor(dashboardViewer, true), '/project/playground');
});

test('home is the dashboard only for users who can open it', () => {
  assert.equal(homePathFor(owner, true), '/');
  assert.equal(homePathFor(dashboardViewer, true), '/');
  assert.equal(homePathFor(wildcard, false), '/');
  assert.equal(homePathFor(tenant, true), '/billing');
  assert.equal(homePathFor(tenant, false), '/project/playground');
  assert.equal(homePathFor(channelAdmin, true), '/project/playground');
});

test('commercial mode is the auth config flag, whatever the registration mode', () => {
  // A commercial site with sign-up closed still sends visitors to the storefront.
  assert.equal(commercialEnabledFrom({ commercial_enabled: true, registration_mode: 'closed' }), true);
  assert.equal(commercialEnabledFrom({ commercial_enabled: true, registration_mode: 'invite_only' }), true);
  assert.equal(commercialEnabledFrom({ commercial_enabled: false, registration_mode: 'closed' }), false);
  // Without the flag the mode reads as off: an open registration mode alone is no longer the signal.
  assert.equal(commercialEnabledFrom({ registration_mode: 'open' }), false);
  assert.equal(commercialEnabledFrom({ commercial_enabled: 'true' }), false);
  assert.equal(commercialEnabledFrom(null), false);
  assert.equal(commercialEnabledFrom(undefined), false);
});
