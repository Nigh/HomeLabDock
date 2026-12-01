import assert from 'node:assert/strict';
import test from 'node:test';
import { counterRate, counterRatePath } from './metricRate.ts';

test('counter rate needs two increasing samples and rejects resets', () => {
  const at = '2026-12-01T00:00:00Z';
  const next = '2026-12-01T00:00:10Z';
  assert.equal(counterRate(undefined, 100, at, next), null);
  assert.equal(counterRate(100, 0, at, next), null);
  assert.equal(counterRate(0, 100, next, at), null);
  assert.equal(counterRate(1024, 3072, at, next), 204.8);
});

test('counter rate history leaves a gap after resets and excludes samples outside the range', () => {
  const samples = [
    { collected_at: '2026-12-01T00:00:00Z', value: 0 },
    { collected_at: '2026-12-01T00:00:10Z', value: 100 },
    { collected_at: '2026-12-01T00:00:20Z', value: 50 },
    { collected_at: '2026-12-01T00:00:30Z', value: 150 },
  ];
  assert.equal(counterRatePath(samples, Date.parse(samples[0].collected_at), 30_000), 'M 33.3 4.0 M 100.0 4.0');
  assert.equal(counterRatePath(samples, Date.parse(samples[1].collected_at), 20_000), 'M 0.0 4.0 M 100.0 4.0');
});
