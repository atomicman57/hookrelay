import { spawn } from 'node:child_process';
import { existsSync } from 'node:fs';

const bin = 'bin/relay';
if (!existsSync(bin)) {
  console.error('bin/relay is missing. Run npm run build first.');
  process.exit(1);
}

const env = { ...process.env };
const database = env.RELAY_DATABASE_URL || env.DATABASE_URL_UNPOOLED || env.DATABASE_URL || '';
if (!env.RELAY_DATABASE_URL && database) {
  env.RELAY_DATABASE_URL = database;
}
if (!env.RELAY_DATABASE_URL) {
  console.error('RELAY_DATABASE_URL or DATABASE_URL is required');
  process.exit(1);
}

// The published process is always the sandbox. These overrides are the
// public-demo lock; the binary also refuses insecure targets in this mode.
env.RELAY_DEMO = 'on';
env.RELAY_ALLOW_INSECURE_TARGETS = 'off';
env.RELAY_HTTP_ADDR = '0.0.0.0:' + (env.PORT || '8080');
if (!env.RELAY_RETRY_SCHEDULE) env.RELAY_RETRY_SCHEDULE = '0s,3s,6s,12s,24s';
if (!env.RELAY_RATE_LIMIT_RPS) env.RELAY_RATE_LIMIT_RPS = '2';
if (!env.RELAY_RATE_LIMIT_BURST) env.RELAY_RATE_LIMIT_BURST = '8';
if (!env.RELAY_RETAIN_SUCCEEDED) env.RELAY_RETAIN_SUCCEEDED = '15m';
if (!env.RELAY_RETAIN_DEAD) env.RELAY_RETAIN_DEAD = '1h';
if (!env.RELAY_RETRY_AFTER_CAP) env.RELAY_RETRY_AFTER_CAP = '15s';
if (!env.RELAY_CONCURRENCY) env.RELAY_CONCURRENCY = '4';
if (!env.RELAY_NOTIFY) env.RELAY_NOTIFY = 'off';

const child = spawn(bin, ['serve'], { env, stdio: 'inherit' });
const stop = (signal) => {
  if (!child.killed) child.kill(signal);
};
process.on('SIGTERM', () => stop('SIGTERM'));
process.on('SIGINT', () => stop('SIGINT'));
child.on('exit', (code, signal) => {
  if (signal) process.exit(1);
  process.exit(code ?? 1);
});
