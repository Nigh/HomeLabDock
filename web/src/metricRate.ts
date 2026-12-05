export function counterRate(previous: number | undefined, current: number | undefined, previousAt: string, currentAt: string): number | null {
  const seconds = (Date.parse(currentAt) - Date.parse(previousAt)) / 1000;
  const delta = (current ?? 0) - (previous ?? 0);
  return previous != null && current != null && seconds > 0 && delta >= 0 ? delta / seconds : null;
}

export function counterRatePath(samples: Array<{ collected_at: string; value?: number }>, start: number, rangeMs: number): string {
  const rates = samples.slice(1).map((sample, index) => ({
    at: Date.parse(sample.collected_at),
    rate: counterRate(samples[index].value, sample.value, samples[index].collected_at, sample.collected_at),
  }));
  const visible = rates.filter(({ at }) => at >= start && at <= start + rangeMs);
  const max = Math.max(1, ...visible.map(({ rate }) => rate ?? 0));
  let connected = false;
  return visible.map(({ at, rate }) => {
    if (rate == null) { connected = false; return ''; }
    const x = Math.max(0, Math.min(100, (at - start) * 100 / rangeMs));
    const y = 30 - rate * 26 / max;
    const point = `${connected ? 'L' : 'M'} ${x.toFixed(1)} ${y.toFixed(1)}`;
    connected = true;
    return point;
  }).filter(Boolean).join(' ');
}

export function hostMetricFreshness(connected: boolean, collectedAt?: string | null, now = Date.now()): 'unknown' | 'stale' | 'current' {
  if (!collectedAt) return 'unknown';
  const age = now - Date.parse(collectedAt);
  return !connected || !Number.isFinite(age) || age > 180_000 ? 'stale' : 'current';
}

