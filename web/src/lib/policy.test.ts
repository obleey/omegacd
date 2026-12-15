import { test } from 'node:test';
import assert from 'node:assert/strict';
import { policyPatch } from './policy.ts';

test('a sub-option goes off with its option (Q479)', () => {
	assert.deepEqual(policyPatch('autoSync', false), { autoSync: false, selfHeal: false });
	assert.deepEqual(policyPatch('prune', false), { prune: false, pruneVolumes: false });
});

test('anything else changes only itself', () => {
	assert.deepEqual(policyPatch('autoSync', true), { autoSync: true });
	assert.deepEqual(policyPatch('selfHeal', true), { selfHeal: true });
	assert.deepEqual(policyPatch('selfHeal', false), { selfHeal: false });
	assert.deepEqual(policyPatch('pruneVolumes', true), { pruneVolumes: true });
});
