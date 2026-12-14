import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, readFile, rm, access } from 'node:fs/promises';
import { execFileSync } from 'node:child_process';
import { tmpdir } from 'node:os';
import { join, dirname } from 'node:path';
import { createHash } from 'node:crypto';
import { prepareCachedGo } from './build-demo.mjs';
const hash = (value) => createHash('sha256').update(value).digest('hex');
async function fixture() {
  const dir = await mkdtemp(join(tmpdir(), 'go-cache-test-'));
  const source = join(dir, 'source');
  for (const file of ['bin/go', 'pkg/tool/compiler', 'src/runtime.go']) {
    await mkdir(dirname(join(source, 'go', file)), { recursive: true });
    await writeFile(join(source, 'go', file), `verified ${file}`);
  }
  execFileSync('tar', ['-czf', join(dir, 'go.tgz'), '-C', source, 'go']);
  return { dir, expected: hash(await readFile(join(dir, 'go.tgz'))) };
}
test('rebuilds swapped binary, source and compiler despite a rewritten manifest', async () => {
  const { dir, expected } = await fixture();
  let prepared;
  try {
    for (const file of ['bin/go', 'pkg/tool/compiler', 'src/runtime.go']) {
      await mkdir(dirname(join(dir, 'go', file)), { recursive: true });
      await writeFile(join(dir, 'go', file), 'swapped');
    }
    await writeFile(join(dir, 'go.verified.json'), JSON.stringify({ version: '1.27.5', archiveSha256: expected, binarySha256: hash('swapped') }));
    prepared = await prepareCachedGo(dir, expected);
    assert.equal(await readFile(prepared.binary, 'utf8'), 'verified bin/go');
    const root = dirname(dirname(prepared.binary));
    assert.equal(await readFile(join(root, 'pkg/tool/compiler'), 'utf8'), 'verified pkg/tool/compiler');
    assert.equal(await readFile(join(root, 'src/runtime.go'), 'utf8'), 'verified src/runtime.go');
    await assert.rejects(access(join(dir, 'go')));
    await assert.rejects(access(join(dir, 'go.verified.json')));
    // Replacing the cache after verification cannot change what will execute.
    await writeFile(join(dir, 'go.tgz'), 'changed after verify');
    assert.equal(await readFile(prepared.binary, 'utf8'), 'verified bin/go');
  } finally { prepared?.cleanup(); await rm(dir, { recursive: true, force: true }); }
});
test('legacy caches need no manifest; malformed manifests are discarded', async () => {
  const { dir, expected } = await fixture();
  try {
    for (const manifest of [undefined, '{']) {
      if (manifest) await writeFile(join(dir, 'go.verified.json'), manifest);
      const prepared = await prepareCachedGo(dir, expected);
      prepared.cleanup();
    }
  } finally { await rm(dir, { recursive: true, force: true }); }
});
test('rejects tampered or missing archive before extraction or execution', async () => {
  const { dir, expected } = await fixture();
  try {
    await writeFile(join(dir, 'go.tgz'), 'tampered');
    await assert.rejects(prepareCachedGo(dir, expected), /SHA-256 mismatch/);
    await rm(join(dir, 'go.tgz'));
    await assert.rejects(prepareCachedGo(dir, expected), /ENOENT/);
  } finally { await rm(dir, { recursive: true, force: true }); }
});
