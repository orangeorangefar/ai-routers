import assert from 'node:assert/strict';
import test from 'node:test';
import { passwordRetryMinutes } from './password-attempts.ts';

test('reads the Go duration at the end of the lockout message', () => {
  const prefix = 'too many password attempts, please try again later: retry in ';
  assert.equal(passwordRetryMinutes(prefix + '14m59s'), 15);
  assert.equal(passwordRetryMinutes(prefix + '15m0s'), 15);
  assert.equal(passwordRetryMinutes(prefix + '42s'), 1);
  assert.equal(passwordRetryMinutes(prefix + '1h0m0s'), 60);
  assert.equal(passwordRetryMinutes(prefix + '0s'), null);
  assert.equal(passwordRetryMinutes('too many password attempts, please try again later'), null);
  assert.equal(passwordRetryMinutes(undefined), null);
});
