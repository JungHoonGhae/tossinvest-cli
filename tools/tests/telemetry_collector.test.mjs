import assert from 'node:assert/strict';
import { execFile, execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import http from 'node:http';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { after, before, beforeEach, test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { collect, dayBucket } from '../../website-fumadocs/lib/telemetry.ts';

const repo = fileURLToPath(new URL('../..', import.meta.url));
const run = promisify(execFile);
// Synthetic values that must never reach storage, logs, or output.
const TOKEN = 'dummy-write-token';
const READ_TOKEN = 'dummy-read-token';
const CLIENT_IP = '203.0.113.7';
const CLIENT_UA = 'sentinel-agent';

/** The part of the Upstash REST API that the collector and the report use. */
class FakeRedis {
  hashes = new Map();
  expiry = new Map();
  calls = [];
  mode = '';
  apply([name, key, ...args]) {
    const hash = this.hashes.get(key) ?? new Map();
    switch (name) {
      case 'HINCRBY':
        hash.set(args[0], (hash.get(args[0]) ?? 0) + args[1]);
        this.hashes.set(key, hash);
        return hash.get(args[0]);
      case 'EXPIREAT':
        this.expiry.set(key, args[0]);
        return 1;
      case 'HLEN':
        return this.extraFields ?? hash.size;
      case 'HDEL':
        return hash.delete(args[0]) ? 1 : 0;
      case 'HGETALL':
        return [...hash].flatMap(([field, count]) => [field, String(count)]);
      default:
        throw new Error(`unexpected command ${name}`);
    }
  }
  reset() {
    this.hashes.clear();
    this.expiry.clear();
    this.calls = [];
    this.mode = '';
    this.extraFields = undefined;
  }
  counts() {
    return Object.fromEntries([...this.hashes.values()].flatMap((hash) => [...hash]));
  }
}

const redis = new FakeRedis();
const listen = (handler) =>
  new Promise((resolve) => {
    const server = http.createServer(handler);
    server.listen(0, '127.0.0.1', () => resolve({ server, url: `http://127.0.0.1:${server.address().port}` }));
  });
const readAll = async (request) => Buffer.concat(await request.toArray());

let store;
let env;
let logged;
const realError = console.error;
before(async () => {
  store = await listen(async (request, response) => {
    const commands = JSON.parse(await readAll(request));
    redis.calls.push({ url: request.url, headers: request.headers, commands });
    if (redis.mode === 'hang') return;
    if (redis.mode === 'drop') return request.socket.destroy();
    if (redis.mode === 'redirect') return response.writeHead(302, { Location: '/elsewhere' }).end();
    if (redis.mode === 'error') return response.writeHead(400).end(JSON.stringify({ error: 'ERR max requests limit exceeded' }));
    const token = request.headers.authorization;
    const readOnly = token === `Bearer ${READ_TOKEN}`;
    if (!readOnly && token !== `Bearer ${TOKEN}`) return response.writeHead(401).end(JSON.stringify({ error: 'WRONGPASS' }));
    if (readOnly && commands.some(([name]) => name !== 'HGETALL')) return response.writeHead(403).end('{"error":"NOPERM"}');
    response.end(JSON.stringify(commands.map((command) => ({ result: redis.apply(command) }))));
  });
  env = { KV_REST_API_URL: store.url, KV_REST_API_TOKEN: TOKEN };
  console.error = (...args) => logged.push(args.join(' '));
});
beforeEach(() => {
  redis.reset();
  logged = [];
});
after(() => {
  console.error = realError;
  store.server.closeAllConnections();
  store.server.close();
});

const valid = {
  schema: 1, version: '0.59.0', os: 'darwin', arch: 'arm64', surface: 'cli', command: 'quote get',
  backend: 'wts', ok: false, error: 'http_5xx', http_status: 503, duration: 'lt_3s',
};
const FIELD = '1|0.59.0|darwin|arm64|cli|quote get|wts|false|http_5xx|503|lt_3s';
const post = (body, headers = {}) =>
  new Request('https://site.example/api/telemetry', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'User-Agent': CLIENT_UA, 'X-Forwarded-For': CLIENT_IP, ...headers },
    body: typeof body === 'object' && !(body instanceof ReadableStream) ? JSON.stringify(body) : body,
    duplex: 'half',
  });
async function status(request, environment = env, now) {
  const response = await collect(request, environment, now);
  assert.equal(await response.text(), '', 'no response may carry a body');
  return response.status;
}

test('valid events become one daily counter and nothing else', async () => {
  const now = Date.UTC(2027, 0, 1, 3);
  assert.equal(await status(post(valid), env, now), 204);
  assert.equal(await status(post(valid), env, now), 204);
  const { error, http_status, ...rest } = valid;
  assert.equal(await status(post({ ...rest, ok: true, surface: 'mcp', command: 'auth_status', backend: 'local' }), env, now), 204);
  assert.deepEqual([...redis.hashes.keys()], ['tossctl:telemetry:v1:2027-01-01']);
  assert.deepEqual(redis.counts(), { [FIELD]: 2, '1|0.59.0|darwin|arm64|mcp|auth_status|local|true|||lt_3s': 1 });
  const seen = JSON.stringify(redis.calls) + logged.join();
  for (const secret of [CLIENT_IP, CLIENT_UA]) assert.ok(!seen.includes(secret), `${secret} left the collector`);
  assert.deepEqual(logged, []);
});

test('malformed and out-of-schema bodies are refused without storing', async () => {
  const cases = {
    'not json': '{', 'array': '[]', 'null': 'null', 'empty': '',
    'unknown field': { ...valid, account: '999-99-999999' },
    'prototype field': '{"__proto__":{},"schema":1}',
    'missing field': (({ duration, ...rest }) => rest)(valid),
    'free version': { ...valid, version: '1.2.3-someone' },
    'version with newline': { ...valid, version: '1.2.3\n' },
    'wrong type': { ...valid, ok: 'false' },
    'number as command': { ...valid, command: 1 },
    'free error': { ...valid, error: 'account 999-99-999999' },
    'fractional status': { ...valid, http_status: 503.5 },
    'status out of range': { ...valid, http_status: 999 },
    'ok with error': { ...valid, ok: true },
    'failure without error': (({ error, ...rest }) => rest)(valid),
    'unknown command': { ...valid, command: 'zz sentinel' },
    'mcp name on cli': { ...valid, command: 'auth_status' },
    'schema 2': { ...valid, schema: 2 },
  };
  for (const [name, body] of Object.entries(cases)) assert.equal(await status(post(body)), 400, name);
  assert.equal(await status(post(valid, { 'Content-Type': 'text/plain' })), 415);
  assert.deepEqual(redis.calls, []);
  assert.deepEqual(logged, []);
});

test('large bodies are refused, declared or streamed', async () => {
  const large = JSON.stringify(valid) + ' '.repeat(1024);
  assert.equal(await status(post(large, { 'Content-Length': String(large.length) })), 413);
  let pulled = 0;
  const endless = new ReadableStream({ pull: (controller) => controller.enqueue(new Uint8Array(512).fill(32, pulled++ * 0)) });
  assert.equal(await status(post(endless)), 413);
  assert.ok(pulled < 10, `read ${pulled} chunks of an endless body`);
  assert.deepEqual(redis.calls, []);
});

test('storage trouble is answered with 204 and logs one fixed line', async () => {
  for (const mode of ['error', 'drop', 'redirect', 'hang']) {
    redis.reset();
    logged = [];
    redis.mode = mode;
    const begin = Date.now();
    assert.equal(await status(post(valid)), 204, mode);
    assert.ok(Date.now() - begin < 2000, `${mode}: slower than the client waits`);
    assert.equal(redis.calls.length, 1, `${mode}: must not retry`);
    assert.deepEqual(logged, ['telemetry: storing an event failed'], mode);
  }
  logged = [];
  assert.equal(await status(post(valid), { ...env, KV_REST_API_URL: 'not a url' }), 204);
  assert.deepEqual(logged, ['telemetry: storing an event failed']);
});

test('no connection settings or the off switch store nothing', async () => {
  for (const off of [{}, { KV_REST_API_URL: store.url }, { KV_REST_API_TOKEN: TOKEN }, { ...env, TELEMETRY_DISABLED: '1' }, { ...env, TELEMETRY_DISABLED: 'true' }]) {
    assert.equal(await status(post(valid), off), 204);
    assert.equal(await status(post('garbage'), off), 204);
  }
  assert.deepEqual(redis.calls, []);
  assert.deepEqual(logged, []);
  assert.equal(await status(post(valid), { ...env, TELEMETRY_DISABLED: '0' }), 204);
  assert.equal(redis.calls.length > 0, true);
});

test('expiry follows the day, not the last write', async () => {
  // 2027-01-01 00:00 and 23:59:59 in Korea.
  const first = Date.UTC(2026, 11, 31, 15);
  const last = first + 86_399_000;
  const midnight180DaysLater = first / 1000 + 180 * 86_400;
  for (const now of [first, first + 3_600_000, last]) {
    await status(post(valid), env, now);
    assert.deepEqual([...redis.expiry], [['tossctl:telemetry:v1:2027-01-01', midnight180DaysLater]]);
  }
  await status(post(valid), env, last + 1000);
  assert.equal(redis.expiry.get('tossctl:telemetry:v1:2027-01-02'), midnight180DaysLater + 86_400);
  // The counter and its expiry are one transaction, so neither exists alone.
  for (const { url, commands } of redis.calls.filter(({ commands }) => commands[0][0] === 'HINCRBY')) {
    assert.equal(url, '/multi-exec');
    assert.deepEqual(commands.map(([name]) => name), ['HINCRBY', 'EXPIREAT']);
  }
});

test('made-up combinations cannot grow a day without limit', async () => {
  await status(post(valid));
  redis.extraFields = 5001;
  await status(post({ ...valid, version: '9.9.9' }));
  await status(post(valid));
  assert.deepEqual(redis.counts(), { [FIELD]: 2 });
});

test('the validator understands every keyword the schema uses', () => {
  const { schema } = JSON.parse(readFileSync(path.join(repo, 'website-fumadocs/lib/telemetry-contract.json'), 'utf8'));
  const known = ['type', 'const', 'enum', 'pattern', 'maxLength', 'minimum', 'maximum', 'description'];
  for (const [name, rule] of Object.entries(schema.properties)) {
    for (const keyword of Object.keys(rule)) assert.ok(known.includes(keyword), `${name}: ${keyword} is not enforced`);
  }
  assert.equal(schema.additionalProperties, false);
});

const report = (environment, ...args) =>
  run(process.execPath, [path.join(repo, 'tools/telemetry_report.mjs'), ...args], {
    env: { PATH: process.env.PATH, ...environment },
  });

test('the report prints three tables from read-only access', async () => {
  const add = (event, count, daysAgo = 0) => {
    const { key } = dayBucket(Date.now() - daysAgo * 86_400_000);
    const merged = { ...valid, ...event };
    if (merged.ok) merged.error = merged.http_status = '';
    redis.apply(['HINCRBY', key, Object.values(merged).join('|'), count]);
  };
  add({ version: '0.59.0', ok: true }, 90);
  add({ version: '0.59.0' }, 10);
  add({ version: '0.60.0', ok: true }, 60);
  add({ version: '0.60.0', error: 'decode' }, 40, 1);
  add({ version: '0.60.0', error: 'usage' }, 500);
  add({ version: '0.60.0', command: 'order place', error: 'network' }, 5);
  add({ command: 'account list' }, 7, 20);
  const read = { KV_REST_API_URL: store.url, KV_REST_API_READ_ONLY_TOKEN: READ_TOKEN };
  const { stdout } = await report(read);
  assert.match(stdout, /\| cli \| quote get \| 50 \| 200 \| 25\.0% \|/);
  assert.match(stdout, /\| cli \| order place \| 5 \| 5 \| 표본 30건 미만 \|/);
  assert.match(stdout, /\| 0\.59\.0 \| 10 \| 100 \| 10\.0% \|  \|/);
  assert.match(stdout, /\| 0\.60\.0 \| 45 \| 105 \| 42\.9% \| 직전 버전의 2배 이상 \|/);
  assert.match(stdout, /\| 날짜 \| usage \| decode \| http_5xx \| network \|/);
  assert.ok(!stdout.includes('account list'), 'outside the 7 days');
  assert.match((await report(read, '--days', '30')).stdout, /account list/);
  assert.ok(redis.calls.every(({ commands }) => commands.every(([name]) => name === 'HGETALL')));
});

test('the report never shows its connection settings', async () => {
  redis.mode = 'error';
  for (const [environment, ...args] of [
    [{ KV_REST_API_URL: store.url, KV_REST_API_READ_ONLY_TOKEN: READ_TOKEN }],
    [{ KV_REST_API_URL: 'http://127.0.0.1:1/private', KV_REST_API_READ_ONLY_TOKEN: READ_TOKEN }],
    [{ KV_REST_API_URL: store.url }],
    [{ KV_REST_API_URL: store.url, KV_REST_API_READ_ONLY_TOKEN: READ_TOKEN }, '--days', '0'],
    [{ KV_REST_API_URL: store.url, KV_REST_API_READ_ONLY_TOKEN: READ_TOKEN }, '--nope'],
  ]) {
    await assert.rejects(report(environment, ...args), (error) => {
      assert.equal(error.code, 1);
      const shown = error.stdout + error.stderr;
      for (const secret of [READ_TOKEN, '127.0.0.1', 'private']) assert.ok(!shown.includes(secret), shown);
      return true;
    });
  }
});

test('a real tossctl binary reaches the counters', async (t) => {
  const site = await listen(async (request, response) => {
    const body = await readAll(request);
    const reply = await collect(
      new Request(`http://site.example${request.url}`, { method: request.method, headers: request.headers, body }), env,
    );
    response.writeHead(reply.status).end();
  });
  const home = mkdtempSync(path.join(tmpdir(), 'tossctl-telemetry-'));
  t.after(() => {
    site.server.closeAllConnections();
    site.server.close();
    rmSync(home, { recursive: true, force: true });
  });
  // Not "tossctl": on Linux that is the config folder's name inside XDG_CONFIG_HOME.
  const binary = path.join(home, 'tossctl-bin');
  const pkg = 'github.com/JungHoonGhae/tossinvest-cli/internal';
  execFileSync('go', ['build', '-o', binary, '-ldflags',
    `-X ${pkg}/telemetry.Endpoint=${site.url}/api/telemetry -X ${pkg}/version.Version=0.59.0`, './cmd/tossctl'], { cwd: repo });
  // Anything but the loopback collector meets a dead proxy.
  const clean = { HOME: home, XDG_CONFIG_HOME: home, XDG_CACHE_HOME: home, HTTPS_PROXY: 'http://127.0.0.1:1', HTTP_PROXY: 'http://127.0.0.1:1' };
  await run(binary, ['telemetry', 'on'], { env: clean });
  await run(binary, ['config', 'show'], { env: clean });
  for (let i = 0; i < 100 && redis.hashes.size === 0; i++) await new Promise((resolve) => setTimeout(resolve, 50));
  const [[field, count]] = Object.entries(redis.counts());
  assert.match(field, /^1\|0\.59\.0\|\w+\|\w+\|cli\|config show\|local\|true\|\|\|lt_\w+$/);
  assert.equal(count, 1);
});
