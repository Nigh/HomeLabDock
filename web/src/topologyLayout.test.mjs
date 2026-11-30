import assert from 'node:assert/strict';
import test from 'node:test';
import { dependencyLayers } from './topologyLayout.ts';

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
