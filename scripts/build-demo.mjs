import { execFileSync, spawnSync } from 'node:child_process';
import { createReadStream, createWriteStream, existsSync, mkdirSync, copyFileSync, mkdtempSync, rmSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { arch, platform } from 'node:process';
import { tmpdir } from 'node:os';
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
  const res = spawnSync(bin, ['env', 'GOVERSION'], { encoding: 'utf8', env: { ...process.env, GOTOOLCHAIN: 'local' } });
  if (res.status !== 0) return '';
  return res.stdout.trim().replace(/^go/, '');
}

async function sha256(file) {
  const hash = createHash('sha256');
  for await (const chunk of createReadStream(file)) hash.update(chunk);
  return hash.digest('hex');
}

// Private toolchain snapshots (~250 MB) still on disk. A signal skips `finally`
// blocks, so the signal handler below removes whatever is left.
const scratch = new Set();

/** On SIGINT/SIGTERM, delete unfinished snapshots, then re-raise the signal so
 * the exit status still reports it. Signals that arrive while a synchronous
 * child (tar, go build) runs are handled once it returns.
 */
export function cleanupOnSignal() {
  for (const signal of ['SIGINT', 'SIGTERM']) {
    process.once(signal, () => {
      try {
        for (const directory of scratch) rmSync(directory, { recursive: true, force: true });
      } finally {
        process.kill(process.pid, signal);
      }
    });
  }
}

/** Never trust the writable extracted cache or its old self-authored manifest.
 * Snapshot the archive into a private random directory BEFORE hashing, then
 * extract and execute only that snapshot. Cache edits after verification cannot
 * change the source, compiler tools, or executable used by this build.
 */
export async function prepareCachedGo(directory, expected) {
  rmSync(join(directory, 'go'), { recursive: true, force: true });
  rmSync(join(directory, 'go.verified.json'), { force: true });
  const fresh = mkdtempSync(join(tmpdir(), 'hookrelay-go-'));
  // Both calls are synchronous. JS signal handlers run on a later event-loop
  // turn, so the directory is tracked before cleanupOnSignal can observe it.
  scratch.add(fresh);
  const cleanup = () => {
    rmSync(fresh, { recursive: true, force: true });
    scratch.delete(fresh);
  };
  try {
    const archive = join(fresh, 'go.tgz');
    copyFileSync(join(directory, 'go.tgz'), archive);
    if (await sha256(archive) !== expected)
      throw new Error('Go archive SHA-256 mismatch; refusing to extract');
    execFileSync('tar', ['-C', fresh, '-xzf', archive], { stdio: 'inherit' });
    const binary = join(fresh, 'go/bin/go');
    if (!existsSync(binary)) throw new Error('Go toolchain did not unpack');
    return { binary, cleanup };
  } catch (error) {
    cleanup();
    throw error;
  }
}

/** ENOENT can mean either a missing archive or a missing extraction executable.
 * Only copyfile's ENOENT is a cache miss; never delete/re-download for missing tar. */
export function rejectMissingExtractor(error) {
  if (error.code === 'ENOENT' && typeof error.syscall === 'string' && error.syscall.startsWith('spawn'))
    throw new Error('tar is required to extract the Go toolchain', { cause: error });
}

async function ensureGo() {
  // A suitable system installation is preferred and never triggers a download.
  const system = goVersion('go');
  if (system && cmpVer(system, required) >= 0)
    return { binary: 'go', cleanup() {} };
  const goos = platform === 'linux' ? 'linux' : platform === 'darwin' ? 'darwin' : '';
  const goarch = arch === 'x64' ? 'amd64' : arch === 'arm64' ? 'arm64' : '';
  const expected = checksums[`${goos}-${goarch}`];
  if (!expected) throw new Error(`cannot download Go for ${platform}/${arch}`);
  const directory = '.gotoolchain';
  try {
    return await prepareCachedGo(directory, expected);
  } catch (error) {
    // #19 caches may lack a manifest/archive, or have corrupt cached contents.
    // No extracted code was executed. Rebuild from a pinned download below.
    rejectMissingExtractor(error);
    if (error.code === 'ENOENT' && error.syscall === 'copyfile') console.log('no cached Go archive; downloading');
    else console.warn(`cached Go toolchain rejected: ${error.message}`);
    rmSync(join(directory, 'go.tgz'), { force: true });
  }
  const url = `https://go.dev/dl/go${required}.${goos}-${goarch}.tar.gz`;
  console.log(`downloading Go ${required}`);
  const res = await fetch(url);
  if (!res.ok || !res.body)
    throw new Error(`download ${url} failed: HTTP ${res.status}`);
  mkdirSync(directory, { recursive: true });
  const tar = join(directory, 'go.tgz');
  await pipeline(Readable.fromWeb(res.body), createWriteStream(tar));
  try {
    return await prepareCachedGo(directory, expected);
  } catch (error) {
    rmSync(tar, { force: true });
    throw error;
  }
}

if (process.argv[1] && fileURLToPath(import.meta.url) === resolve(process.argv[1])) {
  cleanupOnSignal();
  const toolchain = await ensureGo();
  try {
    mkdirSync('bin', { recursive: true });
    execFileSync(toolchain.binary, ['build', '-trimpath', '-ldflags', '-s -w -X main.version=demo', '-o', 'bin/relay', './cmd/relay'], {
      stdio: 'inherit',
      env: { ...process.env, CGO_ENABLED: '0', GOTOOLCHAIN: 'local',
        ...(toolchain.binary === 'go' ? {} : { GOROOT: resolve(toolchain.binary, '../..') }) },
    });
  } finally {
    toolchain.cleanup();
  }
}
