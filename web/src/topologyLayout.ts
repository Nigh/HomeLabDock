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

  const cycleLayer = Math.max(0, ...layers.values());
  for (const id of ordered) if (incoming.get(id)! > 0) layers.set(id, cycleLayer);
  return layers;
}

export function nodeState(node: { connected: boolean; last_seen: string }, now = Date.now(), staleAfterMs = 90_000): 'online' | 'stale' | 'unknown' {
  if (node.connected) return 'online';
  const age = now - Date.parse(node.last_seen);
  return age > staleAfterMs ? 'stale' : 'unknown';
}
export function stateTone(value?: string): 'success' | 'warning' | 'error' | 'neutral' {
  const state = value?.trim().toLowerCase() ?? '';
  if (/\b(offline|unavailable|error|failed|unhealthy|exited|dead|disconnected|removed|not found|refused)\b/.test(state)) return 'error';
  if (/\b(stale|unknown|checking|starting|activating|restarting|created|paused|maintenance|partial|not observed|not running|not connected|inactive|stopped|degraded|pending|time wait|close wait|syn sent|fin wait)\b/.test(state)) return 'warning';
  if (/\b(online|connected|ok|healthy|running|active|listening|enabled|established|passed|fresh|added)\b/.test(state)) return 'success';
  return 'neutral';
}

type EndpointService = { id: string; host_id?: string; external?: boolean; endpoints?: string[]; depends_on?: string[] };
type EndpointHost = { id: string; name: string; hostname?: string; addresses?: string[] };
export type DomainEvidence = { id: string; hostname: string; serviceIDs: string[]; hostIDs: string[]; endpoints: string[] };
export type DeclaredRelationship = { id: string; source: string; target: string; type: string; evidenceIDs: string[] };

function canonicalAddress(value: string): string {
  const trimmed = value.trim();
  if (!trimmed) return '';
  const address = trimmed.includes(':') && !trimmed.startsWith('[') ? `[${trimmed}]` : trimmed;
  try {
    const url = new URL(`http://${address}`);
    if (url.username || url.password || url.port || url.pathname !== '/' || url.search || url.hash) return '';
    return url.hostname.toLowerCase().replace(/^\[|\]$/g, '').replace(/\.$/, '');
  } catch {
    return '';
  }
}

function isIPLiteral(value: string): boolean {
  if (value.includes(':')) return true;
  const octets = value.split('.');
  return octets.length === 4 && octets.every((octet) => /^\d+$/.test(octet) && Number(octet) <= 255);
}

function normalizeDomainName(value: string): string {
  const hostname = canonicalAddress(value);
  if (!hostname || isIPLiteral(hostname) || hostname.length > 253) return '';
  const labels = hostname.split('.');
  return labels.every((label) => label.length > 0 && label.length <= 63 && /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(label))
    ? hostname
    : '';
}

function endpointDomain(value: string): string {
  try {
    const url = new URL(value);
    return url.protocol === 'http:' || url.protocol === 'https:' ? normalizeDomainName(url.hostname) : '';
  } catch {
    return '';
  }
}

export function declaredEndpointDomains(hosts: EndpointHost[], services: EndpointService[]): DomainEvidence[] {
  const hostIDs = new Set(hosts.map((host) => host.id));
  const domains = new Map<string, { serviceIDs: Set<string>; hostIDs: Set<string>; endpoints: Set<string> }>();
  for (const service of services) {
    for (const endpoint of service.endpoints ?? []) {
      const hostname = endpointDomain(endpoint);
      if (!hostname) continue;
      const domain = domains.get(hostname) ?? { serviceIDs: new Set<string>(), hostIDs: new Set<string>(), endpoints: new Set<string>() };
      domain.serviceIDs.add(service.id);
      domain.endpoints.add(endpoint);
      if (!service.external && service.host_id && hostIDs.has(service.host_id)) domain.hostIDs.add(service.host_id);
      domains.set(hostname, domain);
    }
  }
  return [...domains].sort(([a], [b]) => a.localeCompare(b)).map(([hostname, evidence]) => ({
    id: `domain:${hostname}`,
    hostname,
    serviceIDs: [...evidence.serviceIDs].sort(),
    hostIDs: [...evidence.hostIDs].sort(),
    endpoints: [...evidence.endpoints].sort(),
  }));
}

export function declaredRelationships(
  hosts: EndpointHost[],
  services: EndpointService[],
  connections: Array<{ id: string; source: string; destination: string; type: string }>,
  domains: DomainEvidence[],
): DeclaredRelationship[] {
  const hostIDs = new Set(hosts.map((host) => host.id));
  const serviceByID = new Map(services.map((service) => [service.id, service]));
  const domainsByService = new Map<string, string[]>();
  for (const domain of domains) {
    for (const serviceID of domain.serviceIDs) {
      domainsByService.set(serviceID, [...(domainsByService.get(serviceID) ?? []), domain.id]);
    }
  }
  const nodesFor = (id: string): string[] => {
    if (hostIDs.has(id)) return [`host:${id}`];
    const service = serviceByID.get(id);
    if (!service) return [];
    if (!service.external && service.host_id && hostIDs.has(service.host_id)) return [`host:${service.host_id}`];
    return service.external ? domainsByService.get(id) ?? [] : [];
  };
  const merged = new Map<string, { source: string; target: string; type: string; evidenceIDs: Set<string> }>();
  const add = (source: string, target: string, type: string, evidenceID: string) => {
    if (source === target) return;
    const key = `${source}\0${target}\0${type}`;
    const relationship = merged.get(key) ?? { source, target, type, evidenceIDs: new Set<string>() };
    relationship.evidenceIDs.add(evidenceID);
    merged.set(key, relationship);
  };

  for (const connection of connections) {
    for (const source of nodesFor(connection.source)) {
      for (const target of nodesFor(connection.destination)) add(source, target, connection.type, connection.id);
    }
  }
  for (const service of services) {
    for (const dependency of service.depends_on ?? []) {
      for (const source of nodesFor(dependency)) {
        for (const target of nodesFor(service.id)) add(source, target, 'service_dependency', service.id);
      }
    }
  }
  for (const domain of domains) {
    for (const hostID of domain.hostIDs) {
      for (const serviceID of domain.serviceIDs) add(`host:${hostID}`, domain.id, 'declared_endpoint', serviceID);
    }
  }
  return [...merged.values()]
    .map((relationship) => ({
      id: `declared:${relationship.source}:${relationship.target}:${relationship.type}`,
      source: relationship.source,
      target: relationship.target,
      type: relationship.type,
      evidenceIDs: [...relationship.evidenceIDs].sort(),
    }))
    .sort((a, b) => a.source.localeCompare(b.source) || a.target.localeCompare(b.target) || a.type.localeCompare(b.type));
}

export type RuntimeService = {
  id: string;
  name: string;
  runtime?: string;
  runtime_id?: string;
  state?: string;
  health?: string;
  description?: string;
  compose_project?: string;
  compose_service?: string;
  ports?: number[];
  observed_at?: string;
  frp?: {
    role: string;
    domains?: string[];
    server_address?: string;
    server_port?: number;
    remote_port?: number;
    local_address?: string;
    local_port?: number;
  };
};
export type RuntimeDiscovery = {
  host: string;
  collected_at: string;
  collector_status: string;
  collectors?: Record<string, string>;
  services: RuntimeService[];
};
export type FRPDomainEvidence = { id: string; hostname: string; sourceID: string; serviceID: string; collectedAt: string; stale: boolean };
export type FRPServerEvidence = {
  sourceID: string;
  targetID: string;
  targetAddress: string;
  serviceID: string;
  serverPort?: number;
  remotePort?: number;
  localAddress?: string;
  localPort?: number;
  collectedAt: string;
  stale: boolean;
  resolution: 'host' | 'external' | 'ambiguous';
};

export function observationIsStale(value: string, now = Date.now()): boolean {
  const collected = Date.parse(value);
  return !Number.isFinite(collected) || now - collected > 180_000 || collected - now > 60_000;
}

export type CaddyRouteEvidence = {
  id: string;
  sourceID: string;
  serviceID: string;
  domain: string;
  port?: number;
  target: string;
  targetKind: 'docker' | 'upstream';
  targetID: string;
  targetService?: RuntimeService;
  collectedAt: string;
  stale: boolean;
};

function caddyRouteDomain(value: string): string {
  const trimmed = value.trim().toLowerCase();
  const wildcard = trimmed.startsWith('*.');
  const hostname = normalizeDomainName(wildcard ? trimmed.slice(2) : trimmed);
  return hostname ? `${wildcard ? '*.' : ''}${hostname}` : '';
}

export function caddyRouteEvidence(
  hosts: EndpointHost[],
  enrolled: Array<{ id: string; name: string }>,
  discoveries: RuntimeDiscovery[],
  now = Date.now(),
): CaddyRouteEvidence[] {
  const hostByName = new Map(hosts.map((host) => [host.name, host]));
  const clientByName = new Map(enrolled.map((client) => [client.name, client]));
  const routes: CaddyRouteEvidence[] = [];
  for (const discovery of discoveries) {
    const client = clientByName.get(discovery.host);
    const collected = Date.parse(discovery.collected_at);
    if (!client || discovery.collectors?.caddy !== 'ok' || !Number.isFinite(collected) || collected - now > 60_000) continue;
    const host = hostByName.get(client.name);
    const sourceID = host ? `host:${host.id}` : `node:${client.id}`;
    const stale = observationIsStale(discovery.collected_at, now);
    const dockerServices = discovery.services.filter((service) => service.runtime === 'docker');
    for (const service of discovery.services) {
      if (service.runtime !== 'caddy' || service.state !== 'configured') continue;
      const domain = caddyRouteDomain(service.name);
      if (!domain) continue;
      const composeProject = service.compose_project?.trim() ?? '';
      const composeService = service.compose_service?.trim() ?? '';
      const candidates = composeService
        ? dockerServices.filter((candidate) => candidate.compose_service === composeService && (!composeProject || candidate.compose_project === composeProject))
        : [];
      const targetService = candidates.length === 1 ? candidates[0] : undefined;
      const targetKind = composeService ? 'docker' : 'upstream';
      const target = targetService
        ? `${targetService.compose_project ? `${targetService.compose_project}/` : ''}${targetService.compose_service || targetService.name}`
        : composeService
          ? `${composeProject ? `${composeProject}/` : ''}${composeService}`
          : service.description?.trim() || 'not reported';
      const ports = [...new Set(service.ports ?? [])].filter((port) => Number.isInteger(port) && port > 0 && port <= 65535).sort((a, b) => a - b);
      for (const port of ports.length ? ports : [undefined]) {
        routes.push({
          id: `caddy:${client.id}:${service.id}:${port ?? 'unknown'}`,
          sourceID,
          serviceID: service.id,
          domain,
          port,
          target,
          targetKind,
          targetID: targetService ? `docker:${client.id}:${targetService.id}` : '',
          targetService,
          collectedAt: discovery.collected_at,
          stale,
        });
      }
    }
  }
  return routes;
}
export function groupCaddyRoutesByHost(routes: CaddyRouteEvidence[]): Array<{ sourceID: string; routes: CaddyRouteEvidence[] }> {
  const groups = new Map<string, CaddyRouteEvidence[]>();
  for (const route of routes) {
    const group = groups.get(route.sourceID) ?? [];
    group.push(route);
    groups.set(route.sourceID, group);
  }
  return [...groups].map(([sourceID, groupedRoutes]) => ({ sourceID, routes: groupedRoutes }));
}

export function frpConfigurationEvidence(
  hosts: EndpointHost[],
  enrolled: Array<{ id: string; name: string }>,
  discoveries: RuntimeDiscovery[],
  now = Date.now(),
): { domains: FRPDomainEvidence[]; servers: FRPServerEvidence[] } {
  const hostByName = new Map(hosts.map((host) => [host.name, host]));
  const clientByName = new Map(enrolled.map((client) => [client.name, client]));
  const domains: FRPDomainEvidence[] = [];
  const servers: FRPServerEvidence[] = [];
  for (const discovery of discoveries) {
    const collected = Date.parse(discovery.collected_at);
    if (discovery.collectors?.frp !== 'ok' || !Number.isFinite(collected) || collected - now > 60_000) continue;
    const client = clientByName.get(discovery.host);
    if (!client) continue;
    const host = hostByName.get(client.name);
    const sourceID = host ? `host:${host.id}` : `node:${client.id}`;
    const stale = observationIsStale(discovery.collected_at, now);
    for (const service of discovery.services) {
      const frp = service.frp;
      if (frp?.role !== 'client') continue;
      for (const configuredDomain of frp.domains ?? []) {
        const hostname = normalizeDomainName(configuredDomain);
        if (hostname) domains.push({ id: `domain:${hostname}`, hostname, sourceID, serviceID: service.id, collectedAt: discovery.collected_at, stale });
      }
      const address = frp.server_address?.trim() ?? '';
      const normalizedAddress = canonicalAddress(address);
      if (!normalizedAddress) continue;
      const matchingClients = enrolled.filter((candidate) => {
        const declaredHost = hostByName.get(candidate.name);
        return [candidate.name, declaredHost?.hostname, ...(declaredHost?.addresses ?? [])]
          .some((alias) => alias && canonicalAddress(alias) === normalizedAddress);
      });
      const resolution = matchingClients.length === 1 ? 'host' : matchingClients.length > 1 ? 'ambiguous' : 'external';
      const matchingClient = resolution === 'host' ? matchingClients[0] : undefined;
      if (matchingClient?.id === client.id) continue;
      const targetHost = matchingClient ? hostByName.get(matchingClient.name) : undefined;
      servers.push({
        sourceID,
        targetID: matchingClient ? targetHost ? `host:${targetHost.id}` : `node:${matchingClient.id}` : `endpoint:frp:${normalizedAddress}`,
        targetAddress: address,
        serviceID: service.id,
        serverPort: frp.server_port,
        remotePort: frp.remote_port,
        localAddress: frp.local_address,
        localPort: frp.local_port,
        collectedAt: discovery.collected_at,
        stale,
        resolution,
      });
    }
  }
  return { domains, servers };
}

export type ObservedSocket = { protocol: string; remote_address?: string; remote_port?: number; state: string; count: number; processes?: string[] };
export type ObservedSocketSnapshot = { host: string; collected_at: string; collector_status: string; connections?: ObservedSocket[] };
export type ObservedHostLink = {
  sourceHostID: string;
  sourceName: string;
  targetHostID: string;
  targetServiceID: string;
  sourceServiceID?: string;
  processName?: string;
  protocol: string;
  port: number;
  count: number;
  observedAt: string;
};

function normalizeIP(address: string): string {
  return canonicalAddress(address) || address.trim().toLowerCase().replace(/\.$/, '');
}

export function observedHostLinks(
  hosts: Array<{ id: string; name: string; addresses?: string[] }>,
  services: Array<{ id: string; host_id?: string; external?: boolean; ports?: number[]; runtime?: string; runtime_id?: string }>,
  enrolled: Array<{ id: string; name: string }>,
  snapshots: ObservedSocketSnapshot[],
  now = Date.now(),
): ObservedHostLink[] {
  const hostByName = new Map(hosts.map((host) => [host.name, host]));
  const clientByName = new Map(enrolled.map((client) => [client.name, client]));
  const servicesByEndpoint = new Map<string, Array<{ id: string; hostID: string }>>();
  for (const host of hosts) {
    for (const address of host.addresses ?? []) {
      const normalizedAddress = normalizeIP(address);
      if (!isIPLiteral(normalizedAddress)) continue;
      for (const service of services) {
        if (service.external || service.host_id !== host.id) continue;
        for (const port of service.ports ?? []) {
          if (port < 1 || port > 65535) continue;
          const key = `${normalizedAddress}\0${port}`;
          const matches = servicesByEndpoint.get(key) ?? [];
          if (!matches.some((match) => match.id === service.id)) servicesByEndpoint.set(key, [...matches, { id: service.id, hostID: host.id }]);
        }
      }
    }
  }

  const links = new Map<string, ObservedHostLink>();
  for (const snapshot of snapshots) {
    const collected = Date.parse(snapshot.collected_at);
    if (snapshot.collector_status !== 'ok' || !Number.isFinite(collected) || now - collected > 180_000 || collected - now > 60_000) continue;
    const sourceHost = hostByName.get(snapshot.host);
    const sourceClient = clientByName.get(snapshot.host);
    const sourceID = sourceHost?.id ?? sourceClient?.id;
    if (!sourceID) continue;
    for (const socket of snapshot.connections ?? []) {
      if (socket.protocol !== 'tcp' || socket.state !== 'established' || !socket.remote_address || !socket.remote_port) continue;
      const matches = servicesByEndpoint.get(`${normalizeIP(socket.remote_address)}\0${socket.remote_port}`) ?? [];
      if (matches.length !== 1 || matches[0].hostID === sourceID || socket.count < 1) continue;
      const owners = services.filter((service) => service.host_id === sourceID && service.runtime === 'process' && service.runtime_id && socket.processes?.includes(service.runtime_id));
      const owner = owners.length === 1 ? owners[0] : undefined;
      const key = `${owner?.id ?? sourceID}\0${matches[0].id}\0${socket.remote_port}`;
      const existing = links.get(key);
      if (existing) existing.count = Math.min(4096, existing.count + socket.count);
      else if (links.size < 256) {
        links.set(key, {
          sourceHostID: sourceID,
          sourceName: snapshot.host,
          targetHostID: matches[0].hostID,
          targetServiceID: matches[0].id,
          ...(owner ? { sourceServiceID: owner.id, processName: owner.runtime_id } : {}),
          protocol: 'tcp',
          port: socket.remote_port,
          count: Math.min(4096, socket.count),
          observedAt: snapshot.collected_at,
        });
      }
    }
  }
  return [...links.values()].sort((a, b) => a.sourceName.localeCompare(b.sourceName) || a.targetServiceID.localeCompare(b.targetServiceID) || a.port - b.port);
}

export type LayoutNode = { id: string; position: { x: number; y: number } };
export function restoreLayoutPositions<T extends LayoutNode>(nodes: T[], saved: Record<string, { x: number; y: number }>): T[] {
  return nodes.map((node) => {
    const position = saved[node.id];
    return position && Number.isFinite(position.x) && Number.isFinite(position.y) ? { ...node, position } : node;
  });
}

export function topologyLayoutPositions(nodes: LayoutNode[]): Record<string, { x: number; y: number }> {
  return Object.fromEntries(nodes.map(({ id, position }) => [id, position]));
}
export function topologyNodesChanged(current: string[], next: string[]): boolean {
  if (current.length !== next.length) return true;
  const currentIDs = new Set(current);
  return next.some((id) => !currentIDs.has(id));
}
export type ForceLayoutNode = {
  id: string;
  position: { x: number; y: number };
  width?: number;
  height?: number;
  fixed?: boolean;
};

export type ForceLayoutVector = { x: number; y: number };

export function stepForceLayout(
  nodes: ForceLayoutNode[],
  links: ReadonlyArray<readonly [string, string]>,
  velocities: Map<string, ForceLayoutVector>,
  center: ForceLayoutVector,
  alpha: number,
): number {
  const forces = nodes.map(() => ({ x: 0, y: 0 }));
  const collisions = nodes.map(() => ({ x: 0, y: 0 }));
  const indexes = new Map<string, number>();
  nodes.forEach((node, index) => indexes.set(node.id, index));

  // ponytail: Pairwise repulsion is simple and fast for the collector-capped lab graph; use a spatial grid if node counts grow substantially.
  for (let left = 0; left < nodes.length; left++) {
    const a = nodes[left];
    for (let right = left + 1; right < nodes.length; right++) {
      const b = nodes[right];
      let dx = b.position.x - a.position.x;
      let dy = b.position.y - a.position.y;
      let distanceSquared = dx * dx + dy * dy;
      if (distanceSquared < 0.0001) {
        dx = (left + right) % 2 ? 0.01 : -0.01;
        dy = (left + right) % 2 ? -0.01 : 0.01;
        distanceSquared = dx * dx + dy * dy;
      }
      const distance = Math.sqrt(distanceSquared);
      const repulsion = 6000 / (distanceSquared + 100);
      let forceX = dx / distance * repulsion;
      let forceY = dy / distance * repulsion;

      const overlapX = ((a.width ?? 196) + (b.width ?? 196)) / 2 + 32 - Math.abs(dx);
      const overlapY = ((a.height ?? 116) + (b.height ?? 116)) / 2 + 32 - Math.abs(dy);
      if (overlapX > 0 && overlapY > 0) {
        if (overlapX < overlapY) {
          const push = (dx < 0 ? -1 : 1) * overlapX * 0.16;
          collisions[left].x -= push;
          collisions[right].x += push;
        } else {
          const push = (dy < 0 ? -1 : 1) * overlapY * 0.16;
          collisions[left].y -= push;
          collisions[right].y += push;
        }
      }
      forces[left].x -= forceX;
      forces[left].y -= forceY;
      forces[right].x += forceX;
      forces[right].y += forceY;
    }
  }

  for (const [source, target] of links) {
    const sourceIndex = indexes.get(source);
    const targetIndex = indexes.get(target);
    if (sourceIndex === undefined || targetIndex === undefined || sourceIndex === targetIndex) continue;
    const a = nodes[sourceIndex];
    const b = nodes[targetIndex];
    const dx = b.position.x - a.position.x;
    const dy = b.position.y - a.position.y;
    const distance = Math.hypot(dx, dy);
    if (distance < 0.01) continue;
    const spring = (distance - 260) * 0.018;
    const forceX = dx / distance * spring;
    const forceY = dy / distance * spring;
    forces[sourceIndex].x += forceX;
    forces[sourceIndex].y += forceY;
    forces[targetIndex].x -= forceX;
    forces[targetIndex].y -= forceY;
  }

  let maxSpeed = 0;
  for (let index = 0; index < nodes.length; index++) {
    const node = nodes[index];
    const previous = velocities.get(node.id);
    if (node.fixed) {
      if (previous?.x || previous?.y) velocities.set(node.id, { x: 0, y: 0 });
      continue;
    }
    let vx = ((previous?.x ?? 0) + forces[index].x * alpha + collisions[index].x + (center.x - node.position.x) * 0.00025 * alpha) * 0.82;
    let vy = ((previous?.y ?? 0) + forces[index].y * alpha + collisions[index].y + (center.y - node.position.y) * 0.00025 * alpha) * 0.82;
    const speed = Math.hypot(vx, vy);
    if (speed > 18) {
      vx *= 18 / speed;
      vy *= 18 / speed;
    }
    velocities.set(node.id, { x: vx, y: vy });
    node.position.x += vx;
    node.position.y += vy;
    maxSpeed = Math.max(maxSpeed, Math.hypot(vx, vy));
  }
  return maxSpeed;
}
