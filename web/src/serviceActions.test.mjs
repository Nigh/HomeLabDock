import assert from 'node:assert/strict';
import test from 'node:test';
import { availableServiceActions } from './serviceActions.ts';

test('service actions require runtime capability and valid observed state', () => {
  const docker = [
    'service_action_docker_start',
    'service_action_docker_stop',
    'service_action_docker_restart',
  ];
  assert.deepEqual(availableServiceActions(docker, 'docker', 'exited'), ['start']);
  assert.deepEqual(availableServiceActions(docker, 'docker', 'running'), ['stop', 'restart']);
  assert.deepEqual(availableServiceActions(['service_action_docker_start'], 'docker', 'running'), []);
  assert.deepEqual(availableServiceActions(docker, 'systemd', 'running'), []);
  assert.deepEqual(availableServiceActions([], 'pm2', 'online'), []);
});
