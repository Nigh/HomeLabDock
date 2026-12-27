import assert from 'node:assert/strict';
import test from 'node:test';
import { buildFleet, controlBlock } from './fleet.ts';

const at = '2026-01-01T00:00:00Z';
const now = Date.parse(at);
const edge = { id: '1', name: 'edge', declared: { id: 'gw', name: 'edge' } };
const nas = { id: '2', name: 'nas', connected: true, docker_control: true, declared: { id: 'home', name: 'nas', addresses: ['192.0.2.1'] } };
const web = { id: 'web', name: 'photos-web-1', runtime: 'docker', runtime_id: 'a'.repeat(64), compose_project: 'photos', compose_service: 'web', ports: [80], published_ports: [8888], state: 'running', observed_at: at };
const service = { id: 'photos', host_id: 'home', name: 'Photos', runtime: 'docker-compose', runtime_id: 'photos/web', endpoints: ['https://photos.example.org/p', 'https://user:password@private.example.org'] };
const snapshot = { host: 'nas', collected_at: at, collector_status: 'ok', services: [web] };

test('Caddyfile cross-host routes use published ports and never private ports; ambiguous aliases stay unresolved', () => {
  const routes = ['192.0.2.1:8888', '192.0.2.1:80'].map((upstream, i) => ({ domain: `r${i}.example.org`, upstream }));
  const [gateway, backend] = buildFleet([edge, nas], [service], [], [
    { host: 'edge', services: [], proxy_routes: routes },
    { ...snapshot, services: [web, { ...web, id: 'other', name: 'other-web', compose_project: 'other', published_ports: [] }], proxy_routes: [{ domain: 'ambiguous.example.org', upstream: 'web:80' }] }
  ], [], now);
  assert.equal(gateway.routes[0].targets[0].observed.runtime_id, web.runtime_id);
  assert.deepEqual(gateway.routes[1].targets, []);
  assert.deepEqual(backend.routes.find(item => item.domain === 'ambiguous.example.org').targets, []);
  assert.deepEqual(backend.rows.find(item => item.name === web.name).domains, ['r0.example.org', 'photos.example.org']);
  assert.equal(backend.rows.length, 2);
});

test('trace Docker labels, FRP, inventory reverse proxy and PM2 metrics without crossing hosts', () => {
  const app = { ...web, proxy_domains: [{ source: 'traefik', domain: 'lab.example.org' }, { source: 'caddy', domain: 'test.example.org' }] };
  const pm2 = { name: 'api', id: 'pm2/api', runtime: 'pm2', state: 'running', runtime_id: 'apps/api', restart_count: 2 };
  const frp = { name: 'frpc', id: 'frp', runtime: 'frp', frp: { role: 'client', local_port: 8888, domains: ['relay.example.org'] } };
  const [gateway, backend] = buildFleet([edge, nas], [service, { id: 'front', name: 'front', host_id: 'gw', endpoints: ['https://front.example.org'] }],
    [{ type: 'reverse_proxy', source: 'front', destination: service.id }],
    [{ ...snapshot, services: [app, pm2, frp], service_metrics: [{ service_id: pm2.id, cpu_percent: 0 }] }], [], now);
  assert.equal(gateway.rows[0].state, 'unobserved');
  assert.deepEqual(backend.rows[0].domains.sort(), ['front','lab','photos','relay','test'].map(name => `${name}.example.org`));
  const worker = backend.rows.find(row => row.runtime === 'pm2');
  assert.equal(worker.metric.cpu_percent, 0);
  assert.equal(worker.state, 'running');
  assert.equal(worker.observed.restart_count, 2);
});

test('Docker is read only when not opted in, disconnected, disabled, stale or retained after failure', () => {
  assert.equal(controlBlock(nas, snapshot, now), '');
  assert.ok(controlBlock({ ...nas, docker_control: false }, snapshot, now));
  assert.ok(controlBlock({ ...nas, connected: false }, snapshot, now));
  assert.ok(controlBlock(nas, snapshot, now + 180001));
  assert.ok(controlBlock(nas, { ...snapshot, collector_status: 'disabled' }, now));
  const partial = { ...snapshot, collector_status: 'error', collectors: { docker: 'ok', pm2: 'error' }, last_attempt_at: at };
  assert.equal(controlBlock(nas, partial, now), '');
  assert.ok(controlBlock(nas, { ...partial, last_attempt_at: '2026-01-01T00:01:00Z' }, now));
});
