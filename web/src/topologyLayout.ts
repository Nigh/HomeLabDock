export function dependencyLayers(nodes: string[], links: Array<[string, string]>): Map<string, number> {
  const ordered = [...new Set(nodes)];
  const present = new Set(ordered);
  const outgoing = new Map(ordered.map((id) => [id, new Set<string>()]));
  const incoming = new Map(ordered.map((id) => [id, 0]));
  for (const [from, to] of links) {
    if (!present.has(from) || !present.has(to) || from === to || outgoing.get(from)!.has(to)) continue;
    outgoing.get(from)!.add(to);
    incoming.set(to, incoming.get(to)! + 1);
  }

  const ready = ordered.filter((id) => incoming.get(id) === 0);
  const layers = new Map(ordered.map((id) => [id, 0]));
  for (let cursor = 0; cursor < ready.length; cursor++) {
    const id = ready[cursor];
    for (const next of outgoing.get(id)!) {
      layers.set(next, Math.max(layers.get(next)!, layers.get(id)! + 1));
      incoming.set(next, incoming.get(next)! - 1);
      if (incoming.get(next) === 0) ready.push(next);
    }
  }

  const cycleLayer = Math.max(...layers.values()) + 1;
  for (const id of ordered) if (incoming.get(id)! > 0) layers.set(id, cycleLayer);
  return layers;
}
