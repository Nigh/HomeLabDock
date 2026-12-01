import test from 'node:test';
import assert from 'node:assert/strict';
import { relatedActiveIssues, relatedOperationalKnowledge } from './operationLinks.ts';

test('active issues link by exact affected host or service identity', () => {
  const files = [
    { path: 'active/nas-disk.md', affected: ['host-home-nas'], updated_at: '', size: 0 },
    { path: 'active/photos.md', affected: ['service-photos-web'], updated_at: '', size: 0 },
    { path: 'active/unrelated.md', affected: ['host-home-nas-backup'], updated_at: '', size: 0 },
    { path: 'runbooks/restore.md', affected: ['host-home-nas'], updated_at: '', size: 0 },
  ];
  assert.deepEqual(relatedActiveIssues(files, ['HOST-HOME-NAS', undefined]).map((file) => file.path), ['active/nas-disk.md']);
  assert.deepEqual(relatedActiveIssues(files, ['service-photos-web']).map((file) => file.path), ['active/photos.md']);
  assert.deepEqual(relatedActiveIssues(files, [undefined, '']).map((file) => file.path), []);
  assert.deepEqual(relatedOperationalKnowledge(files, ['host-home-nas']).map((file) => file.path), ['active/nas-disk.md', 'runbooks/restore.md']);
});
