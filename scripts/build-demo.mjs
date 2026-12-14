import { execFileSync, spawnSync } from 'node:child_process';
import { createReadStream, createWriteStream, existsSync, mkdirSync, readFileSync, writeFileSync, rmSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { arch, platform } from 'node:process';
import { resolve, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { pipeline } from 'node:stream/promises';
import { Readable } from 'node:stream';

const required = '1.27.5';
// Pinned from https://go.dev/dl/?mode=json&include=all for this exact release.
const checksums = {
  "darwin-amd64": "830cfc7aa9cac957f03908131bee2a0e0e5d5b22f1596e2b5dcdd8740e1ee597",
  "darwin-arm64": "fc3e42ad253316ca380b8c79650e5949a2070035240bcba14020400eef19d2b0",
  "linux-amd64": "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91",
  "linux-arm64": "6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb"
};

function cmpVer(a, b) {
  const pa = a.split('.').map((n) => Number.parseInt(n, 10));
  const pb = b.split('.').map((n) => Number.parseInt(n, 10));
  for (let i = 0; i < 3; i += 1) {
    const d = (pa[i] || 0) - (pb[i] || 0);
    if (d !== 0) return d;
  }
  return 0;
}

function goVersion(bin) {
  const res = spawnSync(bin, ['env', 'GOVERSION'], { encoding: 'utf8' });
  if (res.status !== 0) return '';
  return res.stdout.trim().replace(/^go/, '');
}

async function sha256(file) {
  const hash = createHash('sha256');
  for await (const chunk of createReadStream(file)) hash.update(chunk);
  return hash.digest('hex');
}

export async function verifyCachedGo(directory, expected) {
  const manifest = JSON.parse(readFileSync(join(directory, 'go.verified.json'), 'utf8'));
  if (manifest.version !== required || manifest.archiveSha256 !== expected ||
      await sha256(join(directory, 'go.tgz')) !== expected ||
      await sha256(join(directory, 'go/bin/go')) !== manifest.binarySha256) {
    throw new Error('Cached Go checksum mismatch; refusing to execute');
  }
}

async function ensureGo() {
  const local = '.gotoolchain/go/bin/go';
  const goos = platform === 'linux' ? 'linux' : platform === 'darwin' ? 'darwin' : '';
  const goarch = arch === 'x64' ? 'amd64' : arch === 'arm64' ? 'arm64' : '';
  const expected = checksums[`${goos}-${goarch}`];
  if (existsSync(local)) {
    if (!expected) throw new Error('no pinned checksum for this platform');
    // Verify before executing even `go env`: a cached binary is executable code.
    await verifyCachedGo('.gotoolchain', expected);
    if (goVersion(local) !== required) throw new Error('Cached Go version mismatch');
    return local;
  }
  const system = goVersion('go');
  if (system && cmpVer(system, required) >= 0) return 'go';
  if (!expected) throw new Error(`cannot download Go for ${platform}/${arch}`);
  const url = `https://go.dev/dl/go${required}.${goos}-${goarch}.tar.gz`;
  console.log(`downloading Go ${required}`);
  const res = await fetch(url);
  if (!res.ok || !res.body) {
    throw new Error(`download ${url} failed: HTTP ${res.status}`);
  }
  mkdirSync('.gotoolchain', { recursive: true });
  const tar = '.gotoolchain/go.tgz';
  await pipeline(Readable.fromWeb(res.body), createWriteStream(tar));
  if (await sha256(tar) !== expected) {
    rmSync(tar, { force: true });
    throw new Error('Go archive SHA-256 mismatch; refusing to extract');
  }
  execFileSync('tar', ['-C', '.gotoolchain', '-xzf', tar], { stdio: 'inherit' });
  if (!existsSync(local)) {
    throw new Error('Go toolchain did not unpack');
  }
  writeFileSync('.gotoolchain/go.verified.json', JSON.stringify({
    version: required, archiveSha256: expected, binarySha256: await sha256(local),
  }) + '\n', { mode: 0o600 });
  return local;
}

if (process.argv[1] && fileURLToPath(import.meta.url) === resolve(process.argv[1])) {
  const go = await ensureGo();
  mkdirSync('bin', { recursive: true });
  execFileSync(go, ['build', '-trimpath', '-ldflags', '-s -w -X main.version=demo', '-o', 'bin/relay', './cmd/relay'], {
    stdio: 'inherit',
    env: { ...process.env, CGO_ENABLED: '0', GOTOOLCHAIN: 'local' },
  });

}
