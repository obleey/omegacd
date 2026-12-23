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
// a handler that does nothing, however it's written and over however many lines; then the rest of its last line
const dropped = /\.catch\(\s*(?:\(\s*\w*\s*\)|\w+)\s*=>\s*(?:\{\s*\}|void 0|undefined|null)\s*\)([^\n]*)/g;

const bare = (path: string, text: string): string[] =>
	[...text.matchAll(dropped)].filter((m) => !/\/\/ \S/.test(m[1])).map((m) => `${path}:${text.slice(0, m.index).split('\n').length}`);

test('the pattern finds every way of writing a dropped error, and passes one with its reason', () => {
	const cases = ['.catch(() => {})', '.catch(()=>{})', '.catch(() => { })', '.catch((e) => {})', '.catch(e => undefined)', '.catch(() => void 0)', '.catch(() => null)', '.catch(() => {\n\t})'];
	for (const c of cases) assert.equal(bare('f', `x${c};`).length, 1, c);
	assert.deepEqual(bare('f', 'a\nx.catch(() => {}); // the image is then :latest'), []);
	assert.deepEqual(bare('f', 'a\nx.catch(() => {});'), ['f:2']);
	assert.deepEqual(bare('f', 'x.catch((e) => (error = errMsg(e)));'), []);
});

test('every dropped error in the UI says why', () => {
	const found = files(src).flatMap((f) => bare(f.slice(src.length + 1), readFileSync(f, 'utf8')));
	assert.deepEqual(found, [], 'a .catch that drops the error with no "// why" on its line: show the error, or say why it may be dropped');
});
