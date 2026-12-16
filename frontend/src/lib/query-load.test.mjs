import assert from 'node:assert/strict';
import test from 'node:test';
import { queryLoadFailed } from './query-load.ts';

test('the first load shows skeletons until an attempt fails', () => {
  assert.equal(queryLoadFailed({ data: undefined, failureCount: 0, errorUpdateCount: 0 }), false);
});

test('a failed attempt shows the failure while retries run, and after they give up', () => {
  assert.equal(queryLoadFailed({ data: undefined, failureCount: 1, errorUpdateCount: 0 }), true);
  assert.equal(queryLoadFailed({ data: undefined, failureCount: 3, errorUpdateCount: 1 }), true);
});

test('a retry after a failure keeps the failure on screen instead of flashing skeletons', () => {
  // A new fetch without data resets status to pending and failureCount to 0; errorUpdateCount survives.
  assert.equal(queryLoadFailed({ data: undefined, failureCount: 0, errorUpdateCount: 1 }), true);
});

test('a failed refresh keeps the rows already on screen', () => {
  assert.equal(queryLoadFailed({ data: { edges: [] }, failureCount: 1, errorUpdateCount: 2 }), false);
});
