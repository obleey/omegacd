// Nothing fails silently (Q62): a promise's error dropped on the floor says why on its line, as Go's
// "coverage: unreachable" does; everything else shows or logs what failed.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

const src = join(import.meta.dirname, '..');
const files = (dir: string): string[] =>
	readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
		e.isDirectory() ? files(join(dir, e.name)) : /\.(svelte|ts)$/.test(e.name) && !e.name.endsWith('.test.ts') ? [join(dir, e.name)] : []
	);

test('every dropped error says why', () => {
	const bare = files(src).flatMap((f) =>
		readFileSync(f, 'utf8')
			.split('\n')
			.map((line, i) => ({ where: `${f.slice(src.length + 1)}:${i + 1}`, line }))
			.filter(({ line }) => /\.catch\(\(\) => (\{\}|undefined|null)\)/.test(line) && !/\/\/ \S/.test(line))
			.map(({ where }) => where)
	);
	assert.deepEqual(bare, [], 'a .catch(() => {}) with no "// why" on its line: show the error, or say why it may be dropped');
});
