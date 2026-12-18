import { test } from 'node:test';
import assert from 'node:assert/strict';
import { activeHeaders, activeWindow, markActive } from './activity.ts';

test('requests within a minute of a user action are marked, not later (Q429)', () => {
	assert.deepEqual(activeHeaders(1_000_000), {}); // nobody has done anything yet
	markActive(1_000_000);
	assert.deepEqual(activeHeaders(1_000_000 + activeWindow - 1), { 'X-Omegacd-Active': '1' });
	assert.deepEqual(activeHeaders(1_000_000 + activeWindow), {});
});
