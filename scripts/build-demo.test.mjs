import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createHash } from 'node:crypto';
import { verifyCachedGo } from './build-demo.mjs';
const hash = (value) => createHash('sha256').update(value).digest('hex');
test('cached toolchain verifies pinned archive and extracted executable before reuse', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'go-cache-test-'));
  try {
    await mkdir(join(dir, 'go/bin'), { recursive: true });
    const archive = 'synthetic archive';
    const binary = 'synthetic executable';
    const expected = hash(archive);
    await writeFile(join(dir, 'go.tgz'), archive);
    await writeFile(join(dir, 'go/bin/go'), binary);
    await writeFile(join(dir, 'go.verified.json'), JSON.stringify({
      version: '1.27.5', archiveSha256: expected, binarySha256: hash(binary),
    }));
    await verifyCachedGo(dir, expected);
    await writeFile(join(dir, 'go/bin/go'), 'tampered');
    await assert.rejects(verifyCachedGo(dir, expected), /checksum mismatch/);
    await writeFile(join(dir, 'go/bin/go'), binary);
    await writeFile(join(dir, 'go.tgz'), 'tampered');
    await assert.rejects(verifyCachedGo(dir, expected), /checksum mismatch/);
    await writeFile(join(dir, 'go.tgz'), archive);
    await assert.rejects(verifyCachedGo(dir, hash('different pinned archive')), /checksum mismatch/);
    await rm(join(dir, 'go.verified.json'));
    await assert.rejects(verifyCachedGo(dir, expected));
  } finally { await rm(dir, { recursive: true, force: true }); }
});
