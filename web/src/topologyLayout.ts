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

export function healthState(results: Array<{ state: string; checked_at: string }>, configured: boolean, now = Date.now()): string {
  if (!results.length) return configured ? 'unknown' : '';
  if (results.some((item) => now - Date.parse(item.checked_at) > 180_000)) return 'stale';
  const states = new Set(results.map((item) => item.state));
  if (states.size === 1) return states.values().next().value ?? 'unknown';
  return 'degraded';
}

export function nodeState(node: { connected: boolean; last_seen: string }, now = Date.now(), staleAfterMs = 90_000): 'online' | 'stale' | 'unknown' {
  if (node.connected) return 'online';
  const age = now - Date.parse(node.last_seen);
  return age > staleAfterMs ? 'stale' : 'unknown';
}

export function healthProbeNames(
  service: { host_id?: string; health_check?: { probe_host_id?: string; probe_host_ids?: string[] } },
  hosts: Array<{ id: string; name: string }>,
): string[] {
  const check = service.health_check;
  const ids = check?.probe_host_ids?.length ? check.probe_host_ids : check?.probe_host_id ? [check.probe_host_id] : service.host_id ? [service.host_id] : [];
  return ids.map((id) => hosts.find((host) => host.id === id)?.name ?? id);
}

export function connectionHealthProbeNames(
  connection: { source: string; health_check?: { probe_host_id?: string; probe_host_ids?: string[] } },
  hosts: Array<{ id: string; name: string }>,
  services: Array<{ id: string; host_id?: string; external?: boolean }>,
): string[] {
  const sourceHostID = hosts.some((host) => host.id === connection.source)
    ? connection.source
    : services.find((service) => service.id === connection.source && !service.external)?.host_id;
  return healthProbeNames({ host_id: sourceHostID, health_check: connection.health_check }, hosts);
}

export type ObservedSocket = { protocol: string; remote_address?: string; remote_port?: number; state: string; count: number };
export type ObservedSocketSnapshot = { host: string; collected_at: string; collector_status: string; connections?: ObservedSocket[] };
export type ObservedServiceLink = { sourceHostID: string; sourceName: string; serviceID: string; protocol: string; port: number; count: number; observedAt: string };

function normalizeIP(address: string): string {
  try {
    const hostname = new URL(`http://${address.includes(':') ? `[${address}]` : address}`).hostname.toLowerCase();
    return hostname.replace(/^\[|\]$/g, '');
  } catch {
    return address.toLowerCase();
  }
}

export function observedServiceLinks(
  hosts: Array<{ id: string; name: string; addresses?: string[] }>,
  services: Array<{ id: string; host_id?: string; external?: boolean; ports?: number[] }>,
  enrolled: Array<{ id: string; name: string }>,
  snapshots: ObservedSocketSnapshot[],
  now = Date.now(),
): ObservedServiceLink[] {
  const hostByName = new Map(hosts.map((host) => [host.name, host]));
  const clientByName = new Map(enrolled.map((client) => [client.name, client]));
  const servicesByEndpoint = new Map<string, Array<{ id: string; hostID: string }>>();
  for (const host of hosts) {
    const addresses = host.addresses ?? [];
    for (const service of services) {
      if (service.external || service.host_id !== host.id) continue;
      for (const port of service.ports ?? []) {
        for (const address of addresses) {
          const key = `${normalizeIP(address)}\x00${port}`;
          const matches = servicesByEndpoint.get(key) ?? [];
          if (!matches.some((match) => match.id === service.id)) servicesByEndpoint.set(key, [...matches, { id: service.id, hostID: host.id }]);
        }
      }
    }
  }

  const links = new Map<string, ObservedServiceLink>();
  for (const snapshot of snapshots) {
    const collected = Date.parse(snapshot.collected_at);
    if (snapshot.collector_status !== 'ok' || !Number.isFinite(collected) || now - collected > 180_000 || collected - now > 60_000) continue;
    const source = hostByName.get(snapshot.host) ?? clientByName.get(snapshot.host);
    if (!source) continue;
    for (const socket of snapshot.connections ?? []) {
      if (socket.protocol !== 'tcp' || socket.state !== 'established' || !socket.remote_address || !socket.remote_port) continue;
      const matches = servicesByEndpoint.get(`${normalizeIP(socket.remote_address)}\x00${socket.remote_port}`) ?? [];
      if (matches.length !== 1 || matches[0].hostID === source.id || socket.count < 1) continue;
      const key = `${source.id}\x00${matches[0].id}\x00${socket.remote_port}`;
      const existing = links.get(key);
      if (existing) existing.count = Math.min(4096, existing.count + socket.count);
      else if (links.size < 256) links.set(key, { sourceHostID: source.id, sourceName: snapshot.host, serviceID: matches[0].id, protocol: 'tcp', port: socket.remote_port, count: Math.min(4096, socket.count), observedAt: snapshot.collected_at });
    }
  }
  return [...links.values()].sort((a, b) => a.sourceName.localeCompare(b.sourceName) || a.serviceID.localeCompare(b.serviceID) || a.port - b.port);
}
