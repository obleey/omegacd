import { test } from 'node:test';
import assert from 'node:assert/strict';
import { pathRegex, peopleFor, shortKey, sopsYaml } from './hostkeys.ts';

const r = 'age1qyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqs3290gq';
const keys = [
	{ name: 'ana', recipient: 'age1ana', allHosts: true, hosts: [] },
	{ name: 'bo', recipient: 'age1bo', allHosts: false, hosts: ['prod'] }
];

test('one creation rule per Host, for its Host Key and the people covering it; a Host whose Agent has not enrolled has no key yet', () => {
	const y = sopsYaml([
		{ name: 'local', recipient: r, paths: ['apps/hello'] },
		{ name: 'prod', recipient: 'age1prod', paths: [] },
		{ name: 'edge', recipient: '', paths: [] }
	], keys);
	assert.equal(
		y,
		'creation_rules:\n' +
			'  # Host local: the files of its Applications; add the folders of Applications deployed to it later\n' +
			'  # omegacd: Host local\n' +
			`  - path_regex: ^apps/hello/.*\\.sops\\.\n    age: ${r},age1ana\n` +
			"  # Host prod: every .sops. file; narrow it to this Host's folders once several Hosts share the repository\n" +
			'  # omegacd: Host prod\n' +
			'  - path_regex: \\.sops\\.\n    age: age1prod,age1ana,age1bo\n' +
			'  # Host edge has no Host Key yet: its Agent makes one when it enrolls\n'
	);
});

test("pathRegex covers the Host's Applications' folders, as secrets init's rules do (Q367)", () => {
	assert.equal(pathRegex(['apps/hello']), '^apps/hello/.*\\.sops\\.');
	assert.equal(pathRegex(['/apps/web/', 'apps/hello', 'apps/web']), '^(apps/hello|apps/web)/.*\\.sops\\.');
	assert.equal(pathRegex(['my.app+1']), '^my\\.app\\+1/.*\\.sops\\.');
	assert.equal(pathRegex([]), '', 'no Applications: every .sops. file');
	assert.equal(pathRegex(['apps/a', '']), '', 'one at the root: every .sops. file');
	assert.equal(pathRegex(['.']), '');
	const re = new RegExp(pathRegex(['apps/hello', 'apps/web']));
	assert.ok(re.test('apps/hello/secrets.sops.env') && re.test('apps/web/conf/app.sops.yaml'));
	assert.ok(!re.test('apps/other/secrets.sops.env') && !re.test('x/apps/hello/secrets.sops.env'));
});

test('peopleFor: keys for all Hosts and the ones naming it', () => {
	assert.deepEqual(peopleFor('prod', keys), ['age1ana', 'age1bo']);
	assert.deepEqual(peopleFor('edge', keys), ['age1ana']);
	assert.deepEqual(peopleFor('edge', []), []);
});

test('shortKey keeps both ends', () => {
	assert.equal(shortKey(r), 'age1qyqszq…3290gq');
	assert.equal(shortKey('age1short'), 'age1short');
});
