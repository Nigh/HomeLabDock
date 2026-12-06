import assert from 'node:assert/strict';
import test from 'node:test';
import {
  caddyRouteEvidence,
  groupCaddyRoutesByHost,
  declaredEndpointDomains,
  declaredRelationships,
  dependencyLayers,
  frpConfigurationEvidence,
  nodeState,
  observationIsStale,
  observedHostLinks,
  restoreLayoutPositions,
  stateTone,
  topologyLayoutPositions,
  stepForceLayout,
  topologyNodesChanged,
} from './topologyLayout.ts';

test('node connectivity separates online, stale, and unknown observations', () => {
  const now = Date.parse('2026-12-01T00:00:00Z');
  assert.equal(nodeState({ connected: true, last_seen: '2026-11-30T00:00:00Z' }, now), 'online');
  assert.equal(nodeState({ connected: false, last_seen: '2026-11-30T23:57:59Z' }, now), 'stale');
  assert.equal(nodeState({ connected: false, last_seen: '2026-11-30T23:58:30Z' }, now), 'unknown');
  assert.equal(nodeState({ connected: false, last_seen: 'invalid' }, now), 'unknown');
});
test('status tones classify healthy, degraded, failed, and configuration states', () => {
  assert.equal(stateTone('online'), 'success');
  assert.equal(stateTone('running'), 'success');
  assert.equal(stateTone('stale'), 'warning');
  assert.equal(stateTone('unknown'), 'warning');
  assert.equal(stateTone('unhealthy'), 'error');
  assert.equal(stateTone('Update failed · last good'), 'error');
  assert.equal(stateTone('configured'), 'neutral');
  assert.equal(stateTone('active'), 'success');
  assert.equal(stateTone('inactive'), 'warning');
  assert.equal(stateTone('not running'), 'warning');
  assert.equal(stateTone('not connected'), 'warning');
});

test('dependency layers order upstream nodes before dependants and keep cycles stable', () => {
  const layers = dependencyLayers(['app', 'database', 'proxy', 'loop-a', 'loop-b', 'blocked'], [
    ['database', 'app'], ['app', 'proxy'], ['loop-a', 'loop-b'], ['loop-b', 'loop-a'], ['loop-b', 'blocked'],
  ]);
  assert.equal(layers.get('database'), 0);
  assert.equal(layers.get('app'), 1);
  assert.equal(layers.get('proxy'), 2);
  assert.deepEqual([layers.get('loop-a'), layers.get('loop-b'), layers.get('blocked')], [2, 2, 2]);
});

test('HTTP endpoint domains normalize, merge shared names, and exclude invalid or IP endpoints', () => {
  const hosts = [{ id: 'web', name: 'web' }, { id: 'api', name: 'api' }];
  const services = [
    { id: 'frontend', host_id: 'web', endpoints: ['HTTPS://Docs.Example.COM./health', 'http://shared.example:8080/path'] },
    { id: 'backend', host_id: 'api', endpoints: ['https://SHARED.example./v1'] },
    { id: 'external', external: true, endpoints: ['https://192.0.2.9/status'] },
    { id: 'invalid', host_id: 'web', endpoints: ['/relative', 'ftp://files.example', 'not a URL', 'http://[2001:db8::9]/'] },
  ];
  const domains = declaredEndpointDomains(hosts, services);
  assert.deepEqual(domains, [
    { id: 'domain:docs.example.com', hostname: 'docs.example.com', serviceIDs: ['frontend'], hostIDs: ['web'], endpoints: ['HTTPS://Docs.Example.COM./health'] },
    { id: 'domain:shared.example', hostname: 'shared.example', serviceIDs: ['backend', 'frontend'], hostIDs: ['api', 'web'], endpoints: ['http://shared.example:8080/path', 'https://SHARED.example./v1'] },
  ]);
  assert.equal(declaredEndpointDomains(hosts, services)[1].id, domains[1].id);
});

test('declared connections and service dependencies project to host or domain nodes', () => {
  const hosts = [{ id: 'front', name: 'front' }, { id: 'db', name: 'db' }];
  const services = [
    { id: 'web', host_id: 'front', endpoints: ['https://web.example.org/health'], depends_on: ['database'] },
    { id: 'database', host_id: 'db' },
    { id: 'outside', external: true, endpoints: ['https://api.example.net/v2'] },
  ];
  const domains = declaredEndpointDomains(hosts, services);
  const relationships = declaredRelationships(hosts, services, [
    { id: 'link-a', source: 'web', destination: 'database', type: 'ssh' },
    { id: 'link-b', source: 'front', destination: 'db', type: 'ssh' },
    { id: 'self', source: 'web', destination: 'web', type: 'ssh' },
    { id: 'external-link', source: 'db', destination: 'outside', type: 'https' },
  ], domains);
  assert.deepEqual(relationships, [
    { id: 'declared:host:db:domain:api.example.net:https', source: 'host:db', target: 'domain:api.example.net', type: 'https', evidenceIDs: ['external-link'] },
    { id: 'declared:host:db:host:front:service_dependency', source: 'host:db', target: 'host:front', type: 'service_dependency', evidenceIDs: ['web'] },
    { id: 'declared:host:front:domain:web.example.org:declared_endpoint', source: 'host:front', target: 'domain:web.example.org', type: 'declared_endpoint', evidenceIDs: ['web'] },
    { id: 'declared:host:front:host:db:ssh', source: 'host:front', target: 'host:db', type: 'ssh', evidenceIDs: ['link-a', 'link-b'] },
  ]);
});

test('FRP configuration uses successful snapshots, stable domains, unique aliases, and external fallback', () => {
  const now = Date.parse('2026-12-01T00:00:00Z');
  const hosts = [
    { id: 'client', name: 'client' },
    { id: 'frps', name: 'frps', hostname: 'FRPS.EXAMPLE.NET.', addresses: ['192.0.2.20'] },
    { id: 'alias', name: 'backup', addresses: ['192.0.2.20'] },
  ];
  const enrolled = [{ id: 'client-node', name: 'client' }, { id: 'frps-node', name: 'frps' }, { id: 'backup-node', name: 'backup' }];
  const proxy = (id, server_address, domains = [], extra = {}) => ({
    id,
    frp: { role: 'client', server_address, server_port: 7000, remote_port: 443, local_address: '127.0.0.1', local_port: 8443, domains, ...extra },
  });
  const evidence = frpConfigurationEvidence(hosts, enrolled, [
    {
      host: 'client', collected_at: '2026-12-01T00:00:00Z', collector_status: 'ok', collectors: { frp: 'ok' },
      services: [
        proxy('unique', 'frps.example.net', ['WWW.Example.NET.']),
        proxy('ambiguous', '192.0.2.20'),
        proxy('unmatched', 'remote.example.net'),
      ],
    },
    {
      host: 'client', collected_at: '2026-11-30T23:57:00Z', collector_status: 'ok', collectors: { frp: 'ok' },
      services: [proxy('boundary', 'boundary.example.net', ['boundary.example.net'])],
    },
    {
      host: 'client', collected_at: '2026-11-30T23:56:59Z', collector_status: 'ok', collectors: { frp: 'ok' },
      services: [proxy('stale', 'old.example.net', ['old.example.net'])],
    },
    {
      host: 'client', collected_at: '2026-12-01T00:00:00Z', collector_status: 'ok', collectors: { frp: 'error' },
      services: [proxy('failed', 'bad.example.net', ['bad.example.net'])],
    },
  ], now);

  assert.deepEqual(evidence.domains.map(({ id, stale }) => [id, stale]), [
    ['domain:www.example.net', false],
    ['domain:boundary.example.net', false],
    ['domain:old.example.net', true],
  ]);
  assert.deepEqual(evidence.servers.map(({ targetID, resolution, serviceID }) => [targetID, resolution, serviceID]), [
    ['host:frps', 'host', 'unique'],
    ['endpoint:frp:192.0.2.20', 'ambiguous', 'ambiguous'],
    ['endpoint:frp:remote.example.net', 'external', 'unmatched'],
    ['endpoint:frp:boundary.example.net', 'external', 'boundary'],
    ['endpoint:frp:old.example.net', 'external', 'stale'],
  ]);
  assert.equal(evidence.servers[0].serverPort, 7000);
  assert.equal(evidence.servers[0].remotePort, 443);
  assert.equal(evidence.servers[3].stale, false);
  assert.equal(evidence.servers[4].stale, true);
  assert.equal(observationIsStale('2026-11-30T23:57:00Z', now), false);
  assert.equal(observationIsStale('2026-11-30T23:56:59Z', now), true);
});
test('Caddy plugin routes expose domains and ports and link only to unique Docker Compose targets', () => {
  const now = Date.parse('2026-12-01T00:00:00Z');
  const hosts = [{ id: 'edge', name: 'edge' }];
  const enrolled = [{ id: 'edge-client', name: 'edge' }];
  const route = (id, name, compose_service, ports, description = '') => ({
    id, name, runtime: 'caddy', runtime_id: id, state: 'configured',
    compose_project: compose_service === 'frontend' ? 'apps' : '',
    compose_service, ports, description,
  });
  const docker = (id, name, compose_project, compose_service) => ({
    id, name, runtime: 'docker', runtime_id: id, state: 'running', compose_project, compose_service,
  });
  const discovery = {
    host: 'edge',
    collected_at: '2026-12-01T00:00:00Z',
    collector_status: 'error',
    collectors: { caddy: 'ok' },
    services: [
      route('web-route', 'App.Example.NET.', 'frontend', [443, 80]),
      docker('frontend-1', 'frontend-1', 'apps', 'frontend'),
      route('shared-route', 'shared.example.net', 'shared', [8443]),
      docker('shared-a', 'shared-a', 'one', 'shared'),
      docker('shared-b', 'shared-b', 'two', 'shared'),
      route('local-route', 'local.example.net', '', [3000], 'localhost:3000'),
    ],
  };
  const evidence = caddyRouteEvidence(hosts, enrolled, [discovery], now);
  assert.deepEqual(evidence.map(({ domain, port, targetID, target, targetKind, stale }) => [domain, port, targetID, target, targetKind, stale]), [
    ['app.example.net', 80, 'docker:edge-client:frontend-1', 'apps/frontend', 'docker', false],
    ['app.example.net', 443, 'docker:edge-client:frontend-1', 'apps/frontend', 'docker', false],
    ['shared.example.net', 8443, '', 'shared', 'docker', false],
    ['local.example.net', 3000, '', 'localhost:3000', 'upstream', false],
  ]);
  assert.deepEqual(caddyRouteEvidence(hosts, enrolled, [{ ...discovery, collectors: { caddy: 'error' } }], now), []);

  const stale = caddyRouteEvidence(hosts, enrolled, [{ ...discovery, collected_at: '2026-11-30T23:56:59Z' }], now);
  assert.equal(stale.every((item) => item.stale), true);
});
test('Caddy route evidence groups by source host without losing per-port details', () => {
  const route = (id, sourceID) => ({
    id, sourceID, serviceID: id, domain: `${id}.example.test`, port: 443,
    target: 'apps/frontend', targetKind: 'docker', targetID: '',
    collectedAt: '2026-12-01T00:00:00Z', stale: false,
  });
  const groups = groupCaddyRoutesByHost([
    route('a', 'host:alpha'),
    route('b', 'host:alpha'),
    route('c', 'host:beta'),
  ]);
  assert.deepEqual(groups.map(({ sourceID, routes }) => [sourceID, routes.map(({ id }) => id)]), [
    ['host:alpha', ['a', 'b']],
    ['host:beta', ['c']],
  ]);
});


test('observed TCP links require fresh unique IP and port matches and project to hosts', () => {
  const now = Date.parse('2026-12-01T00:00:00Z');
  const hosts = [
    { id: 'source', name: 'source' },
    { id: 'target', name: 'target', addresses: ['192.0.2.10', 'db.example.net'] },
  ];
  const services = [{ id: 'database', host_id: 'target', ports: [5432] }];
  const sockets = [{ protocol: 'tcp', state: 'established', remote_address: '192.0.2.10', remote_port: 5432, count: 2 }];
  const links = observedHostLinks(hosts, services, [{ id: 'source-node', name: 'source' }], [
    { host: 'source', collector_status: 'ok', collected_at: '2026-12-01T00:00:00Z', connections: [...sockets, { ...sockets[0], count: 3 }] },
    { host: 'source', collector_status: 'ok', collected_at: '2026-11-30T23:57:00Z', connections: [{ ...sockets[0], count: 1 }] },
    { host: 'source', collector_status: 'ok', collected_at: '2026-11-30T23:56:59Z', connections: sockets },
    { host: 'source', collector_status: 'error', collected_at: '2026-12-01T00:00:00Z', connections: sockets },
  ], now);
  assert.deepEqual(links, [{
    sourceHostID: 'source',
    sourceName: 'source',
    targetHostID: 'target',
    targetServiceID: 'database',
    protocol: 'tcp',
    port: 5432,
    count: 6,
    observedAt: '2026-12-01T00:00:00Z',
  }]);

  const ambiguous = observedHostLinks(hosts, [...services, { id: 'database-copy', host_id: 'target', ports: [5432] }], [], [
    { host: 'source', collector_status: 'ok', collected_at: '2026-12-01T00:00:00Z', connections: sockets },
  ], now);
  assert.deepEqual(ambiguous, []);
});

test('layout restoration preserves only current stable node IDs', () => {
  const nodes = [
    { id: 'host:nas', position: { x: 0, y: 0 } },
    { id: 'domain:photos.example', position: { x: 320, y: 0 } },
  ];
  const saved = {
    'host:nas': { x: 120, y: 80 },
    'domain:photos.example': { x: 480, y: 120 },
    'candidate:host:nas:old': { x: 900, y: 900 },
    'service:photos': { x: 700, y: 700 },
    'domain:removed.example': { x: 600, y: 600 },
  };
  const restored = restoreLayoutPositions(nodes, saved);
  assert.deepEqual(restored.map(({ id, position }) => [id, position]), [
    ['host:nas', { x: 120, y: 80 }],
    ['domain:photos.example', { x: 480, y: 120 }],
  ]);
  assert.deepEqual(topologyLayoutPositions(restored), {
    'host:nas': { x: 120, y: 80 },
    'domain:photos.example': { x: 480, y: 120 },
  });
});
test('topology refreshes detect only node membership changes', () => {
  assert.equal(topologyNodesChanged(['host:a', 'caddy:host:a'], ['caddy:host:a', 'host:a']), false);
  assert.equal(topologyNodesChanged(['host:a', 'caddy:host:a'], ['host:a', 'caddy:host:b']), true);
  assert.equal(topologyNodesChanged(['host:a'], ['host:a', 'caddy:host:a']), true);
});

test('force layout separates overlapping nodes and keeps fixed nodes still', () => {
  const nodes = [
    { id: 'fixed', position: { x: 0, y: 0 }, width: 100, height: 60, fixed: true },
    { id: 'free', position: { x: 0, y: 0 }, width: 100, height: 60 },
  ];
  const velocities = new Map();
  for (let step = 0; step < 24; step++) stepForceLayout(nodes, [], velocities, { x: 0, y: 0 }, 1);
  assert.deepEqual(nodes[0].position, { x: 0, y: 0 });
  assert.ok(Math.abs(nodes[1].position.y) >= 92);
});

test('force links pull nodes together while a pinned node stays fixed', () => {
  const nodes = [
    { id: 'fixed', position: { x: 0, y: 0 }, width: 100, height: 60, fixed: true },
    { id: 'free', position: { x: 500, y: 0 }, width: 100, height: 60 },
  ];
  const distanceBefore = Math.hypot(nodes[1].position.x - nodes[0].position.x, nodes[1].position.y - nodes[0].position.y);
  const speed = stepForceLayout(nodes, [['fixed', 'free']], new Map(), { x: 250, y: 0 }, 1);
  assert.deepEqual(nodes[0].position, { x: 0, y: 0 });
  assert.ok(Number.isFinite(speed));
  assert.ok(Math.hypot(nodes[1].position.x - nodes[0].position.x, nodes[1].position.y - nodes[0].position.y) < distanceBefore);
});

test('force layout cools center attraction but keeps collision correction active', () => {
  const nodes = [
    { id: 'left', position: { x: -200, y: 0 }, width: 100, height: 60 },
    { id: 'right', position: { x: 200, y: 0 }, width: 100, height: 60 },
  ];
  const velocities = new Map();
  stepForceLayout(nodes, [], velocities, { x: 0, y: 0 }, 0);
  assert.deepEqual(nodes.map((node) => node.position), [{ x: -200, y: 0 }, { x: 200, y: 0 }]);

  nodes[0].position = { x: 0, y: 0 };
  nodes[1].position = { x: 0, y: 0 };
  stepForceLayout(nodes, [], new Map(), { x: 0, y: 0 }, 0);
  assert.ok(Math.hypot(nodes[1].position.x - nodes[0].position.x, nodes[1].position.y - nodes[0].position.y) > 0);
});

test('force simulation cools to a stable, collision-free layout', () => {
  const nodes = [
    { id: 'a', position: { x: 0, y: 0 }, width: 100, height: 60 },
    { id: 'b', position: { x: 0, y: 0 }, width: 100, height: 60 },
    { id: 'c', position: { x: 350, y: 0 }, width: 100, height: 60 },
    { id: 'd', position: { x: 350, y: 0 }, width: 100, height: 60 },
  ];
  const links = [['a', 'c'], ['b', 'd']];
  const velocities = new Map();
  let alpha = 1;
  let speed = Infinity;
  for (let frame = 0; frame < 600 && (alpha > 0.025 || speed > 0.14); frame++) {
    speed = stepForceLayout(nodes, links, velocities, { x: 175, y: 0 }, alpha);
    alpha *= 0.975;
  }
  assert.ok(alpha <= 0.025);
  assert.ok(speed <= 0.14);
  for (let left = 0; left < nodes.length; left++) {
    for (let right = left + 1; right < nodes.length; right++) {
      const a = nodes[left];
      const b = nodes[right];
      const overlapX = (a.width + b.width) / 2 + 32 - Math.abs(a.position.x - b.position.x);
      const overlapY = (a.height + b.height) / 2 + 32 - Math.abs(a.position.y - b.position.y);
      assert.ok(overlapX <= 0 || overlapY <= 0);
    }
  }
});
