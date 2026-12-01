import assert from 'node:assert/strict';
import test from 'node:test';
import { connectionHealthProbeNames, dependencyLayers, healthProbeNames, healthState, nodeState, observedServiceLinks } from './topologyLayout.ts';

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
