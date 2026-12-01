import assert from 'node:assert/strict';
import test from 'node:test';
import { connectionHealthProbeNames, dependencyLayers, displayState, frpConfiguredLinks, healthProbeNames, healthState, linkRuntimeCandidates, nodeState, observedServiceLinks } from './topologyLayout.ts';

test('declared maintenance is displayed without changing observed health', () => {
  assert.equal(displayState(true, 'down'), 'maintenance');
  assert.equal(displayState(false, 'down'), 'down');
  assert.equal(displayState(false, ''), '');
});

test('node connectivity separates online, stale, and unknown observations', () => {
  const now = Date.parse('2026-12-01T00:00:00Z');
  assert.equal(nodeState({ connected: true, last_seen: '2026-11-30T00:00:00Z' }, now), 'online');
  assert.equal(nodeState({ connected: false, last_seen: '2026-11-30T23:57:59Z' }, now), 'stale');
  assert.equal(nodeState({ connected: false, last_seen: '2026-11-30T23:58:30Z' }, now), 'unknown');
  assert.equal(nodeState({ connected: false, last_seen: '2026-12-01T00:01:00Z' }, now), 'unknown');
  assert.equal(nodeState({ connected: false, last_seen: 'invalid' }, now), 'unknown');
});

test('health probes show declared host names and default to the service host', () => {
  const hosts = [{ id: 'cn', name: 'cn-vps' }, { id: 'us', name: 'us-vps' }];
  assert.deepEqual(healthProbeNames({ host_id: 'cn', health_check: {} }, hosts), ['cn-vps']);
  assert.deepEqual(healthProbeNames({ health_check: { probe_host_ids: ['us', 'missing'] } }, hosts), ['us-vps', 'missing']);
  assert.deepEqual(healthProbeNames({ health_check: { probe_host_ids: [], probe_host_id: 'cn' } }, hosts), ['cn-vps']);
});

test('connection probes default to the source host or source service host', () => {
  const hosts = [{ id: 'cn', name: 'cn-vps' }, { id: 'us', name: 'us-vps' }];
  const services = [{ id: 'web', host_id: 'cn' }, { id: 'external', external: true }];
  assert.deepEqual(connectionHealthProbeNames({ source: 'us', health_check: {} }, hosts, services), ['us-vps']);
  assert.deepEqual(connectionHealthProbeNames({ source: 'web', health_check: {} }, hosts, services), ['cn-vps']);
  assert.deepEqual(connectionHealthProbeNames({ source: 'external', health_check: {} }, hosts, services), []);
  assert.deepEqual(connectionHealthProbeNames({ source: 'external', health_check: { probe_host_id: 'cn' } }, hosts, services), ['cn-vps']);
});

test('health rollup preserves unknown, stale, and mixed vantage states', () => {
  const now = Date.parse('2026-12-01T00:00:00Z');
  assert.equal(healthState([], true, now), 'unknown');
  assert.equal(healthState([], false, now), '');
  assert.equal(healthState([{ state: 'unknown', checked_at: '2026-12-01T00:00:00Z' }], true, now), 'unknown');
  assert.equal(healthState([
    { state: 'healthy', checked_at: '2026-12-01T00:00:00Z' },
    { state: 'down', checked_at: '2026-12-01T00:00:00Z' },
  ], true, now), 'degraded');
  assert.equal(healthState([{ state: 'down', checked_at: '2026-12-01T00:00:00Z' }], true, now), 'down');
  assert.equal(healthState([{ state: 'healthy', checked_at: '2026-11-30T23:55:00Z' }], true, now), 'stale');
});

test('dependency layers place upstream nodes before their dependants', () => {
  const layers = dependencyLayers(['app', 'database', 'proxy', 'unrelated'], [['database', 'app'], ['app', 'proxy']]);
  assert.deepEqual([...layers], [['app', 1], ['database', 0], ['proxy', 2], ['unrelated', 0]]);
});

test('duplicate, missing and self links do not change the layout', () => {
  const layers = dependencyLayers(['a', 'b'], [['a', 'b'], ['a', 'b'], ['missing', 'b'], ['b', 'b']]);
  assert.equal(layers.get('a'), 0);
  assert.equal(layers.get('b'), 1);
});

test('cycles and the nodes blocked behind them share a stable final layer', () => {
  const layers = dependencyLayers(['root', 'loop-a', 'loop-b', 'child'], [['root', 'loop-a'], ['loop-a', 'loop-b'], ['loop-b', 'loop-a'], ['loop-b', 'child']]);
  assert.equal(layers.get('root'), 0);
  assert.deepEqual([layers.get('loop-a'), layers.get('loop-b'), layers.get('child')], [2, 2, 2]);
});

test('runtime candidates link to one declared service by host and stable identity', () => {
  const hosts = [{ id: 'nas', name: 'home-nas' }, { id: 'vps', name: 'cn-vps' }];
  const services = [
    { id: 'photos', host_id: 'nas', runtime: 'docker-compose', runtime_id: 'photos/web' },
    { id: 'ssh', host_id: 'nas', runtime: 'systemd', runtime_id: 'ssh.service' },
    { id: 'pm2-api', host_id: 'vps', runtime: 'pm2', runtime_id: 'apps/api' },
  ];
  const candidate = (id, name, runtime, runtime_id, extra = {}) => ({ id, name, runtime, runtime_id, state: 'running', observed_at: '2026-12-01T00:00:00Z', ...extra });
  const discoveries = [
    { host: 'home-nas', services: [
      candidate('compose-replica-1', 'photos-web-1', 'docker', 'container-1', { compose_project: 'photos', compose_service: 'web' }),
      candidate('ssh-candidate', 'ssh.service', 'systemd', 'ssh.service'),
    ] },
    { host: 'cn-vps', services: [candidate('pm2-candidate', 'api', 'pm2', 'apps/api')] },
  ];
  const links = linkRuntimeCandidates(hosts, services, discoveries);
  assert.equal(links.byCandidate.get('home-nas\0compose-replica-1'), 'photos');
  assert.equal(links.byCandidate.get('home-nas\0ssh-candidate'), 'ssh');
  assert.equal(links.byCandidate.get('cn-vps\0pm2-candidate'), 'pm2-api');
  assert.deepEqual(links.byService.get('photos').map((item) => item.id), ['compose-replica-1']);
});

test('ambiguous, cross-host, mismatched, and project-only multi-service candidates stay unlinked', () => {
  const hosts = [{ id: 'nas', name: 'home-nas' }, { id: 'vps', name: 'cn-vps' }];
  const services = [
    { id: 'one', host_id: 'nas', runtime: 'docker-compose', runtime_id: 'photos' },
    { id: 'two', host_id: 'nas', runtime: 'docker-compose', runtime_id: 'photos' },
    { id: 'wrong-host', host_id: 'vps', runtime: 'systemd', runtime_id: 'ssh.service' },
  ];
  const candidate = (id, name, runtime, runtime_id, extra = {}) => ({ id, name, runtime, runtime_id, state: 'running', observed_at: '2026-12-01T00:00:00Z', ...extra });
  const discoveries = [{ host: 'home-nas', services: [
    candidate('compose-a', 'web', 'docker', 'container-a', { compose_project: 'photos', compose_service: 'web' }),
    candidate('compose-b', 'db', 'docker', 'container-b', { compose_project: 'photos', compose_service: 'db' }),
    candidate('ssh', 'ssh.service', 'systemd', 'ssh.service'),
  ] }];
  const links = linkRuntimeCandidates(hosts, services, discoveries);
  assert.equal(links.byCandidate.size, 0);
});

test('observed TCP sockets link only fresh, unique declared service endpoints', () => {
  const now = Date.parse('2026-12-01T00:00:00Z');
  const links = observedServiceLinks(
    [{ id: 'cn', name: 'cn-vps' }, { id: 'nas', name: 'home-nas', addresses: ['192.0.2.10'] }],
    [{ id: 'db', host_id: 'nas', ports: [5432] }, { id: 'ambiguous', host_id: 'nas', ports: [5432] }, { id: 'external', external: true, ports: [443] }],
    [{ id: 'cn-node', name: 'cn-vps' }],
    [{ host: 'cn-vps', collector_status: 'ok', collected_at: '2026-12-01T00:00:00Z', connections: [
      { protocol: 'tcp', state: 'established', remote_address: '192.0.2.10', remote_port: 5432, count: 2 },
      { protocol: 'udp', state: 'connected', remote_address: '192.0.2.10', remote_port: 5432, count: 1 },
      { protocol: 'tcp', state: 'established', remote_address: '192.0.2.11', remote_port: 5432, count: 1 },
    ] }],
    now,
  );
  assert.deepEqual(links, []);

  const unique = observedServiceLinks(
    [{ id: 'cn', name: 'cn-vps' }, { id: 'nas', name: 'home-nas', addresses: ['192.0.2.10'] }],
    [{ id: 'db', host_id: 'nas', ports: [5432] }],
    [{ id: 'cn-node', name: 'cn-vps' }],
    [{ host: 'cn-vps', collector_status: 'ok', collected_at: '2026-12-01T00:00:00Z', connections: [
      { protocol: 'tcp', state: 'established', remote_address: '192.0.2.10', remote_port: 5432, count: 2 },
      { protocol: 'tcp', state: 'established', remote_address: '192.0.2.10', remote_port: 5432, count: 3 },
    ] }],
    now,
  );
  assert.deepEqual(unique, [{ sourceHostID: 'cn', sourceName: 'cn-vps', serviceID: 'db', protocol: 'tcp', port: 5432, count: 5, observedAt: '2026-12-01T00:00:00Z' }]);
});

test('observed sockets use a declared process service as source only on one exact owner match', () => {
  const hosts = [{ id: 'client', name: 'client' }, { id: 'db-host', name: 'db-host', addresses: ['192.0.2.20'] }];
  const services = [
    { id: 'worker', host_id: 'client', runtime: 'process', runtime_id: 'queue-worker' },
    { id: 'db', host_id: 'db-host', ports: [5432] },
  ];
  const snapshots = [{ host: 'client', collector_status: 'ok', collected_at: '2026-12-01T00:00:00Z', connections: [
    { protocol: 'tcp', state: 'established', remote_address: '192.0.2.20', remote_port: 5432, count: 1, processes: ['queue-worker'] },
  ] }];
  const now = Date.parse('2026-12-01T00:00:00Z');
  const links = observedServiceLinks(hosts, services, [], snapshots, now);
  assert.equal(links.length, 1);
  assert.equal(links[0].sourceServiceID, 'worker');
  assert.equal(links[0].processName, 'queue-worker');

  services.push({ id: 'worker-copy', host_id: 'client', runtime: 'process', runtime_id: 'queue-worker' });
  const ambiguous = observedServiceLinks(hosts, services, [], snapshots, now);
  assert.equal(ambiguous.length, 1);
  assert.equal(ambiguous[0].sourceServiceID, undefined);
});

test('observed links ignore stale, failed and future snapshots', () => {
  const links = observedServiceLinks(
    [{ id: 'source', name: 'source' }, { id: 'target', name: 'target', addresses: ['2001:0DB8:0:0:0:0:0:10'] }],
    [{ id: 'api', host_id: 'target', ports: [443] }],
    [],
    ['2026-11-30T23:56:00Z', '2026-12-01T00:02:00Z'].map((collected_at) => ({ host: 'source', collector_status: 'ok', collected_at, connections: [{ protocol: 'tcp', state: 'established', remote_address: '2001:db8::10', remote_port: 443, count: 1 }] }))
      .concat([{ host: 'source', collector_status: 'error', collected_at: '2026-12-01T00:00:00Z', connections: [{ protocol: 'tcp', state: 'established', remote_address: '2001:db8::10', remote_port: 443, count: 1 }] }]),
    Date.parse('2026-12-01T00:00:00Z'),
  );
  assert.deepEqual(links, []);

  const ipv6 = observedServiceLinks(
    [{ id: 'source', name: 'source' }, { id: 'target', name: 'target', addresses: ['2001:0DB8:0:0:0:0:0:10'] }],
    [{ id: 'api', host_id: 'target', ports: [443] }],
    [],
    [{ host: 'source', collector_status: 'ok', collected_at: '2026-12-01T00:00:00Z', connections: [{ protocol: 'tcp', state: 'established', remote_address: '2001:db8::10', remote_port: 443, count: 1 }] }],
    Date.parse('2026-12-01T00:00:00Z'),
  );
  assert.equal(ipv6.length, 1);
  assert.equal(ipv6[0].serviceID, 'api');
});

test('FRP config links require one exact declared target and a client candidate', () => {
  const hosts = [
    { id: 'cn', name: 'cn-vps' },
    { id: 'us', name: 'us-vps', hostname: 'US-VPS.EXAMPLE.', addresses: ['192.0.2.20'] },
    { id: 'duplicate', name: 'backup', addresses: ['192.0.2.20'] },
  ];
  const enrolled = [{ id: 'cn-node', name: 'cn-vps' }, { id: 'nas-node', name: 'home-nas' }];
  const discovery = (host, services) => ({ host, collected_at: '2026-12-01T00:00:00Z', services });
  const frp = (id, server_address, role = 'client') => ({ id, frp: { role, server_address, server_port: 7000, remote_port: 443, local_address: '127.0.0.1', local_port: 8443 } });
  const links = frpConfiguredLinks(hosts, enrolled, [
    discovery('cn-vps', [frp('proxy-1', 'us-vps.example')]),
    discovery('home-nas', [frp('proxy-2', 'us-vps.example')]),
    discovery('cn-vps', [frp('ambiguous', '192.0.2.20'), frp('unknown', 'missing.example'), frp('self', 'cn-vps'), frp('server', 'us-vps.example', 'server')]),
  ]);
  assert.deepEqual(links, [{
    sourceHost: 'cn-vps', sourceHostID: 'cn', targetHostID: 'us', candidateID: 'proxy-1',
    serverAddress: 'us-vps.example', serverPort: 7000, remotePort: 443, localAddress: '127.0.0.1', localPort: 8443,
    observedAt: '2026-12-01T00:00:00Z',
  }, {
    sourceHost: 'home-nas', sourceHostID: 'nas-node', targetHostID: 'us', candidateID: 'proxy-2',
    serverAddress: 'us-vps.example', serverPort: 7000, remotePort: 443, localAddress: '127.0.0.1', localPort: 8443,
    observedAt: '2026-12-01T00:00:00Z',
  }]);
});
