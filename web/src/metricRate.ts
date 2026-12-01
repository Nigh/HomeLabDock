export function counterRate(previous: number | undefined, current: number | undefined, previousAt: string, currentAt: string): number | null {
  const seconds = (Date.parse(currentAt) - Date.parse(previousAt)) / 1000;
  const delta = (current ?? 0) - (previous ?? 0);
  return previous != null && current != null && seconds > 0 && delta >= 0 ? delta / seconds : null;
}
