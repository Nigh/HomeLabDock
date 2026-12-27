import { healthState, linkRuntimeCandidates, type RuntimeServiceCandidate } from './topologyLayout.ts';

export type HostMetric = { collected_at: string; cpu_percent?: number; memory_total_bytes: number; memory_available_bytes: number; memory_used_percent: number; load_1: number; uptime_seconds: number; network_received_bytes: number; network_sent_bytes: number; disk_read_bytes?: number; disk_write_bytes?: number; disk_total_bytes?: number; disk_available_bytes?: number; disk_used_percent?: number };
export type DeclaredHost = { id: string; name: string; hostname?: string; location?: string; description?: string; os?: string; architecture?: string; tags?: string[]; ssh_user?: string; access_routes?: string[]; addresses?: string[]; notes?: string; maintenance?: boolean };
export type Host = { id: string; name: string; connected: boolean; last_seen: string; rotation_requested?: boolean; docker_control?: boolean; declared?: DeclaredHost; metrics?: HostMetric };
export type DeclaredService = { id: string; name: string; host_id?: string; external?: boolean; type: string; runtime?: string; runtime_id?: string; purpose?: string; config_files?: string[]; endpoints?: string[]; ports?: number[]; depends_on?: string[]; maintenance?: boolean; health_check?: { type: string; target: string; probe_host_id?: string; probe_host_ids?: string[]; timeout_seconds?: number } };
export type DeclaredConnection = { id: string; source: string; destination: string; type: string; destination_port?: number; description?: string };
export type ObservedService = RuntimeServiceCandidate & {
  description?: string; sub_state?: string; unit_file_state?: string; restart_count?: number; started_at?: string; exit_code?: number;
  ports?: number[]; published_ports?: number[]; proxy_domains?: { domain: string; source: 'caddy' | 'traefik' }[];
  frp?: { role: 'client' | 'server'; proxy_type?: string; server_address?: string; server_port?: number; local_address?: string; local_port?: number; remote_port?: number; bind_address?: string; domains?: string[] };
};
export type ServiceMetric = { service_id: string; collected_at: string; cpu_percent?: number; memory_used_bytes: number; memory_limit_bytes: number };
export type ObservedConnection = { id: string; protocol: 'tcp' | 'udp'; local_address: string; local_port: number; remote_address?: string; remote_port?: number; state: string; count: number; processes?: string[] };
export type HealthState = { host: string; service_id: string; probe_node: string; state: 'healthy' | 'down' | 'unknown'; checked_at: string; detail?: string };
export type Discovery = {
  host: string; collected_at: string; last_attempt_at?: string; collector_status: 'ok' | 'error' | 'disabled'; collector_error?: string;
  collectors?: Record<string, string>; services: ObservedService[]; proxy_routes?: { domain: string; upstream: string }[];
  service_metrics?: ServiceMetric[]; service_metrics_truncated?: boolean; service_details_truncated?: boolean;
  connections?: ObservedConnection[]; network_truncated?: boolean;
};
export type Status = { as_of: string; hosts: Host[]; declared_services: DeclaredService[]; declared_connections: DeclaredConnection[]; observed_services: Discovery[]; health_checks: HealthState[] };
export type ServiceRow = {
  key: string; host: Host; name: string; runtime: string; observed?: ObservedService; declared?: DeclaredService;
  metric?: ServiceMetric; domains: string[]; probe: string; state: string;
};
export type Route = { domain: string; source: string; host: Host; upstream: string; targets: ServiceRow[]; observedAt?: string };
export type Group = { host: Host; snapshot?: Discovery; rows: ServiceRow[]; routes: Route[] };

export function stale(at: string, now: number) {
  const age = now - Date.parse(at);
  return !Number.isFinite(age) || age > 180_000 || age < -60_000;
}

export function controlBlock(host: Host, snapshot: Discovery | undefined, now: number) {
  if (!host.connected) return 'Client disconnected';
  if (!host.docker_control) return 'Read only. Set HOMELABDOCK_DOCKER_CONTROL=true on this Client to enable controls.';
  if (!snapshot || stale(snapshot.collected_at, now) || snapshot.collector_status === 'disabled' ||
      snapshot.collector_status === 'error' && (snapshot.collectors?.docker !== 'ok' || snapshot.last_attempt_at !== snapshot.collected_at)) return 'Refresh Docker observations before controlling containers.';
  return '';
}

const normalize = (value: string) => value.toLowerCase().replace(/\.$/, '').replace(/^\[|\]$/g, '');
function endpointDomains(service?: DeclaredService) {
  const domains = new Set<string>();
  for (const endpoint of service?.endpoints ?? []) {
    try {
      const url = new URL(endpoint.includes('://') ? endpoint : `https://${endpoint}`);
      if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) continue;
      const domain = normalize(url.hostname);
      if (domain.includes('.') && !/^[\d.]+$/.test(domain)) domains.add(domain);
    } catch { /* Non-URL inventory endpoints do not identify a domain. */ }
  }
  return domains;
}

export function buildFleet(hosts: Host[], services: DeclaredService[], connections: DeclaredConnection[], snapshots: Discovery[], health: HealthState[], now: number): Group[] {
  const declaredHosts = hosts.flatMap(host => host.declared ?? []);
  const links = linkRuntimeCandidates(declaredHosts, services, snapshots);
  const declarations = new Map(services.map(service => [service.id, service]));
  const byService = new Map<string, ServiceRow[]>();
  const groups: Group[] = hosts.map(host => {
    const snapshot = snapshots.find(item => item.host === host.name);
    const metrics = new Map(snapshot?.service_metrics?.map(sample => [sample.service_id, sample]));
    const rows: ServiceRow[] = [];
    function add(name: string, runtime: string, declared?: DeclaredService, observed?: ObservedService) {
      const probe = declared?.health_check ? healthState(health.filter(item => item.service_id === declared.id), true, now) : '';
      const row: ServiceRow = { key: observed ? `runtime:${observed.id}` : `declared:${declared!.id}`, name, host, runtime, observed, declared,
        state: observed?.state ?? 'unobserved', probe, domains: [], metric: observed && metrics.get(observed.id) };
      rows.push(row);
      if (declared) {
        const matches = byService.get(declared.id) ?? [];
        matches.push(row);
        byService.set(declared.id, matches);
      }
    }
    for (const item of snapshot?.services ?? []) {
      const declared = declarations.get(links.byCandidate.get(`${host.name}\0${item.id}`) ?? '');
      add(item.name, item.runtime, declared, item);
    }
    for (const service of services) {
      if (!host.declared || service.host_id !== host.declared.id || links.byService.has(service.id)) continue;
      add(service.name, service.runtime === 'docker-compose' ? 'docker' : service.runtime || service.type, service);
    }
    rows.sort((a, b) => a.runtime.localeCompare(b.runtime) || a.name.localeCompare(b.name));
    return { host, rows, snapshot, routes: [] };
  });

  function route(group: Group, domain: string, source: string, upstream: string, targets: ServiceRow[], observedAt?: string) {
    const item = { domain: normalize(domain), source, host: group.host, upstream, targets, observedAt };
    group.routes.push(item);
    for (const row of targets) {
      if (!row.domains.includes(item.domain)) row.domains.push(item.domain);
      if (row.host !== group.host) {
        const backend = groups.find(other => other.host === row.host)!;
        if (!backend.routes.includes(item)) backend.routes.push(item);
      }
    }
  }

  function portTarget(group: Group, port: number) {
    const matches = group.rows.filter(row => row.observed?.published_ports?.includes(port) || row.declared?.ports?.includes(port));
    return matches.length === 1 ? matches : [];
  }

  // Container DNS names are local hints. A host address requires a published or declared host port, never just EXPOSE.
  function upstreamTarget(origin: Group, address: string, port: number) {
    const name = normalize(address);
    if (['localhost', '127.0.0.1', '::1'].includes(name)) return portTarget(origin, port);
    const servers = groups.filter(({ host }) => [host.name, host.declared?.hostname, ...host.declared?.addresses ?? []].some(alias => alias && normalize(alias) === name));
    const local = origin.rows.filter(({ observed }) => observed?.runtime === 'docker' && [observed.name, observed.compose_service].some(alias => alias && normalize(alias) === name));
    if (servers.length) return servers.length === 1 && !local.length ? portTarget(servers[0], port) : [];
    return local.length === 1 ? local : [];
  }

  for (const group of groups) {
    for (const row of group.rows) {
      const runtime = row.observed;
      for (const label of runtime?.proxy_domains ?? []) route(group, label.domain, label.source === 'traefik' ? 'Traefik label' : 'Caddy label', row.name, [row], runtime?.observed_at);
      const proxy = runtime?.frp;
      if (proxy?.role !== 'client') continue;
      const address = proxy.local_address || '127.0.0.1';
      const targets = proxy.local_port ? upstreamTarget(group, address, proxy.local_port) : [];
      for (const domain of proxy.domains ?? []) route(group, domain, 'FRP', proxy.local_port ? `${address}:${proxy.local_port}` : row.name, targets, runtime?.observed_at);
    }
    for (const { domain, upstream } of group.snapshot?.proxy_routes ?? []) {
      const split = upstream.lastIndexOf(':');
      route(group, domain, 'Caddyfile', upstream, upstreamTarget(group, upstream.slice(0, split), Number(upstream.slice(split + 1))), group.snapshot?.collected_at);
    }
  }
  const proxies = connections.filter(item => item.type === 'reverse_proxy');
  const hostGroup = (id: string) => groups.find(group => group.host.declared?.id === id);
  for (const connection of proxies) {
    const source = declarations.get(connection.source);
    const destination = declarations.get(connection.destination);
    const backend = hostGroup(destination?.host_id ?? connection.destination);
    const origin = hostGroup(source?.host_id ?? connection.source) ?? backend;
    if (!origin) continue;
    const targets = byService.get(connection.destination) ?? (backend && connection.destination_port ? portTarget(backend, connection.destination_port) : []);
    const domains = endpointDomains(source);
    const unique = proxies.filter(item => item.source === connection.source).length === 1;
    if (!domains.size) for (const domain of endpointDomains(destination)) domains.add(domain);
    for (const domain of domains) {
      if (!unique && !endpointDomains(destination).has(domain)) continue;
      route(origin, domain, 'Declared proxy', destination?.name || connection.destination, targets);
    }
  }
  for (const service of services) {
    const group = hostGroup(service.host_id ?? '');
    if (!group) continue;
    for (const domain of endpointDomains(service)) route(group, domain, 'Inventory', service.name, byService.get(service.id) ?? []);
  }
  for (const group of groups) group.routes.sort((a, b) => a.domain.localeCompare(b.domain));
  return groups;
}
