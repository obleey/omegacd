import { test } from 'node:test';
import assert from 'node:assert/strict';
import { merge } from './merge.ts';

const a = (name: string, health: string) => ({ name, health });

test('a list that comes back keeps what events changed while it was in flight', () => {
	const list = [a('web', 'Healthy'), a('db', 'Healthy'), a('old', 'Healthy')];
	// while it was in flight: web went Degraded, new was created, old was deleted
	const current = { web: a('web', 'Degraded'), new: a('new', 'Progressing') };
	assert.deepEqual(merge(list, current, new Set(['web', 'new', 'old'])), {
		web: a('web', 'Degraded'),
		db: a('db', 'Healthy'),
		new: a('new', 'Progressing')
	});
});

test('with no event meanwhile the list is taken as it is', () => {
	assert.deepEqual(merge([a('web', 'Healthy')], { web: a('web', 'Degraded'), gone: a('gone', 'Healthy') }, new Set()), {
		web: a('web', 'Healthy')
	});
});
