import assert from 'node:assert/strict';
import { readdir, readFile } from 'node:fs/promises';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const dist = resolve(dirname(fileURLToPath(import.meta.url)), '../../internal/site/dist');

test('static build contains an SPA fallback and the initial screen bundle', async () => {
	const fallback = await readFile(join(dist, '200.html'), 'utf8');
	assert.match(fallback, /immutable\/entry\/start\./);

	const nodeDirectory = join(dist, '_app', 'immutable', 'nodes');
	const nodeFiles = await readdir(nodeDirectory);
	const bundles = await Promise.all(
		nodeFiles.filter((name) => name.endsWith('.js')).map((name) => readFile(join(nodeDirectory, name), 'utf8')),
	);
	assert.ok(bundles.some((bundle) => bundle.includes('Ordior') && bundle.includes('未実装')));
});
