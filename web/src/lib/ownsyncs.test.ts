import { test } from 'node:test';
import assert from 'node:assert/strict';
import { ownSync, startedSync } from './ownsyncs.ts';
import type { SyncOperation } from './api.ts';

const op = (id: number, phase: SyncOperation['phase'], message = ''): SyncOperation => ({
	id,
	app: 'web',
	revision: 'abcdef1234',
	treeHash: '',
	phase,
	message,
	trigger: 'manual',
	startedAt: ''
});

test('your own Sync toasts only when it goes wrong (Q446)', () => {
	startedSync(1);
	assert.equal(ownSync(op(1, 'Running')), null);
	assert.deepEqual(ownSync(op(1, 'Waiting', 'its Agent is not connected')), {
		tone: 'yellow',
		title: 'Sync waiting for its Host: web',
		body: 'its Agent is not connected',
		href: '/apps/web'
	});
	assert.deepEqual(ownSync(op(1, 'Failed')), { tone: 'red', title: 'Sync failed: web', body: 'Revision abcdef1', href: '/apps/web' });
	assert.equal(ownSync(op(1, 'Failed')), null, 'once: it is no longer followed');
	startedSync(2);
	assert.equal(ownSync(op(2, 'Succeeded')), null);
	assert.equal(ownSync(op(2, 'Failed')), null, 'a succeeded Sync is no longer followed');
});

test("a Sync this tab didn't start never toasts (Q491)", () => {
	for (const phase of ['Running', 'Waiting', 'Failed', 'Succeeded'] as const) assert.equal(ownSync(op(7, phase)), null);
});

test('a Sync that ended before its request returned toasts then (Q491)', () => {
	assert.equal(ownSync(op(3, 'Failed', 'pull refused')), null);
	assert.deepEqual(startedSync(3, op(3, 'Failed', 'pull refused')), {
		tone: 'red',
		title: 'Sync failed: web',
		body: 'pull refused',
		href: '/apps/web'
	});
	assert.equal(startedSync(4, op(4, 'Succeeded')), null);
	assert.equal(startedSync(5, op(4, 'Failed')), null, "another Sync's phase");
	assert.equal(ownSync(op(4, 'Failed')), null, 'a Sync that already ended is not followed');
	assert.equal(startedSync(6, op(6, 'Running')), null);
	assert.notEqual(ownSync(op(6, 'Failed')), null, 'still running: followed');
});
