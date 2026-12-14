import { execFileSync, spawnSync } from 'node:child_process';
import { createWriteStream, existsSync, mkdirSync } from 'node:fs';
import { arch, platform } from 'node:process';
import { pipeline } from 'node:stream/promises';
import { Readable } from 'node:stream';

const required = '1.27.5';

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

async function ensureGo() {
  const local = '.gotoolchain/go/bin/go';
  if (existsSync(local) && cmpVer(goVersion(local), required) >= 0) return local;
  const system = goVersion('go');
  if (system && cmpVer(system, required) >= 0) return 'go';
  const goos = platform === 'linux' ? 'linux' : platform === 'darwin' ? 'darwin' : '';
  const goarch = arch === 'x64' ? 'amd64' : arch === 'arm64' ? 'arm64' : '';
  if (!goos || !goarch) {
    throw new Error(`cannot download Go for ${platform}/${arch}`);
  }
  const url = `https://go.dev/dl/go${required}.${goos}-${goarch}.tar.gz`;
  console.log(`downloading Go ${required}`);
  const res = await fetch(url);
  if (!res.ok || !res.body) {
    throw new Error(`download ${url} failed: HTTP ${res.status}`);
  }
  mkdirSync('.gotoolchain', { recursive: true });
  const tar = '.gotoolchain/go.tgz';
  await pipeline(Readable.fromWeb(res.body), createWriteStream(tar));
  execFileSync('tar', ['-C', '.gotoolchain', '-xzf', tar], { stdio: 'inherit' });
  if (!existsSync(local)) {
    throw new Error('Go toolchain did not unpack');
  }
  return local;
}

const go = await ensureGo();
mkdirSync('bin', { recursive: true });
execFileSync(go, ['build', '-trimpath', '-ldflags', '-s -w -X main.version=demo', '-o', 'bin/relay', './cmd/relay'], {
  stdio: 'inherit',
  env: { ...process.env, CGO_ENABLED: '0', GOTOOLCHAIN: 'local' },
});
