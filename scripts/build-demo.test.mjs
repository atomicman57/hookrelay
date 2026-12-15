import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, readFile, rm, access } from 'node:fs/promises';
import { execFileSync, spawn } from 'node:child_process';
import { tmpdir } from 'node:os';
import { join, dirname } from 'node:path';
import { once } from 'node:events';
import { fileURLToPath } from 'node:url';
import { createHash } from 'node:crypto';
import { prepareCachedGo, rejectMissingExtractor } from './build-demo.mjs';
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
test('a signal removes the unpacked toolchain and still terminates with that signal', async () => {
  const { dir, expected } = await fixture();
  const module = fileURLToPath(new URL('./build-demo.mjs', import.meta.url));
  try {
    for (const signal of ['SIGINT', 'SIGTERM']) {
      const child = spawn(process.execPath, ['--input-type=module', '-e', `
        import { cleanupOnSignal, prepareCachedGo } from ${JSON.stringify(module)};
        cleanupOnSignal();
        const prepared = await prepareCachedGo(${JSON.stringify(dir)}, ${JSON.stringify(expected)});
        console.log(prepared.binary);
        setInterval(() => {}, 1000);
      `], { stdio: ['ignore', 'pipe', 'inherit'] });
      const [line] = await once(child.stdout.setEncoding('utf8'), 'data');
      const root = dirname(dirname(dirname(line.trim())));
      await access(root);
      child.kill(signal);
      const [code, received] = await once(child, 'exit');
      assert.equal(code, null);
      assert.equal(received, signal);
      await assert.rejects(access(root), /ENOENT/);
    }
  } finally { await rm(dir, { recursive: true, force: true }); }
});

test('missing tar is not treated as a missing cached archive', async () => {
  const { dir, expected } = await fixture();
  const module = fileURLToPath(new URL('./build-demo.mjs', import.meta.url));
  try {
    const child = spawn(process.execPath, ['--input-type=module', '-e', `
      import assert from 'node:assert/strict';
      import { prepareCachedGo, rejectMissingExtractor } from ${JSON.stringify(module)};
      try {
        await prepareCachedGo(${JSON.stringify(dir)}, ${JSON.stringify(expected)});
        assert.fail('missing tar must fail');
      } catch (error) {
        assert.equal(error.code, 'ENOENT');
        assert.match(error.syscall, /^spawn/);
        assert.throws(() => rejectMissingExtractor(error), /tar is required/);
      }
    `], { env: { ...process.env, PATH: '' }, stdio: ['ignore', 'pipe', 'pipe'] });
    const [code] = await once(child, 'exit');
    assert.equal(code, 0);
    // The valid cache is still available after the prerequisite failure.
    await access(join(dir, 'go.tgz'));
    assert.doesNotThrow(() => rejectMissingExtractor({ code: 'ENOENT', syscall: 'copyfile' }));
  } finally { await rm(dir, { recursive: true, force: true }); }
});
