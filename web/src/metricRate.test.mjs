import assert from 'node:assert/strict';
import test from 'node:test';
import { counterRate, counterRatePath, hostMetricFreshness } from './metricRate.ts';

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

test('host metric freshness distinguishes missing, disconnected, and older-than-three-minute samples', () => {
  const now = Date.parse('2026-12-01T00:03:00Z');
  assert.equal(hostMetricFreshness(true, null, now), 'unknown');
  assert.equal(hostMetricFreshness(true, '2026-12-01T00:00:00Z', now), 'current');
  assert.equal(hostMetricFreshness(true, '2026-11-30T23:59:59.999Z', now), 'stale');
  assert.equal(hostMetricFreshness(false, '2026-12-01T00:02:59Z', now), 'stale');
  assert.equal(hostMetricFreshness(true, 'not-a-timestamp', now), 'stale');
});

