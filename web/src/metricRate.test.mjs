import assert from 'node:assert/strict';
import test from 'node:test';
import { counterRate } from './metricRate.ts';

test('counter rate needs two increasing samples and rejects resets', () => {
  const at = '2026-12-01T00:00:00Z';
  const next = '2026-12-01T00:00:10Z';
  assert.equal(counterRate(undefined, 100, at, next), null);
  assert.equal(counterRate(100, 0, at, next), null);
  assert.equal(counterRate(0, 100, next, at), null);
  assert.equal(counterRate(1024, 3072, at, next), 204.8);
});
