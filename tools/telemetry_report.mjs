#!/usr/bin/env node
// Prints the weekly telemetry tables described in docs/telemetry.md. Read-only:
// the only Redis command it sends is HGETALL.
//
//   KV_REST_API_URL=... KV_REST_API_READ_ONLY_TOKEN=... node tools/telemetry_report.mjs [--days 7]
import { parseArgs } from 'node:util';
import { FIELDS, dayBucket } from '../website-fumadocs/lib/telemetry.ts';

const DAY_MS = 86_400_000;
const MIN_SAMPLE = 30;
// Input mistakes and safety gates doing their job, not tool failures.
const NOT_FAILURES = new Set(['usage', 'canceled', 'trading_gate']);

function fail(message) {
  console.error(`telemetry_report: ${message}`);
  process.exit(1);
}

let days;
try {
  days = Number(parseArgs({ options: { days: { type: 'string', default: '7' } } }).values.days);
} catch {
  fail('사용법: node tools/telemetry_report.mjs [--days 1..180]');
}
if (!Number.isInteger(days) || days < 1 || days > 180) fail('--days 는 1부터 180까지의 정수여야 합니다');
const url = process.env.KV_REST_API_URL;
const token = process.env.KV_REST_API_READ_ONLY_TOKEN;
if (!url || !token) fail('환경 변수 KV_REST_API_URL 과 KV_REST_API_READ_ONLY_TOKEN 이 필요합니다');

const now = Date.now();
const keys = Array.from({ length: days }, (_, i) => dayBucket(now - (days - 1 - i) * DAY_MS).key);
let replies;
try {
  const response = await fetch(`${url.replace(/\/+$/, '')}/pipeline`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
    body: JSON.stringify(keys.map((key) => ['HGETALL', key])),
    redirect: 'error',
    signal: AbortSignal.timeout(30_000),
  });
  replies = await response.json();
  if (!response.ok || !Array.isArray(replies) || replies.some((reply) => 'error' in reply)) throw new Error();
} catch {
  // The original error may contain the address, so it is not shown.
  fail('Redis 에서 읽지 못했습니다. 주소와 읽기 전용 토큰을 확인하세요');
}

const rows = [];
replies.forEach(({ result }, i) => {
  const flat = result ?? [];
  for (let j = 0; j < flat.length; j += 2) {
    const values = flat[j].split('|');
    const event = Object.fromEntries(FIELDS.map((name, k) => [name, values[k]]));
    rows.push({ ...event, day: keys[i].split(':').at(-1), count: Number(flat[j + 1]) });
  }
});

function group(items, keyOf) {
  const groups = new Map();
  for (const row of items) {
    const key = keyOf(row);
    const total = groups.get(key) ?? { runs: 0, failures: 0 };
    total.runs += row.count;
    if (row.ok === 'false') total.failures += row.count;
    groups.set(key, total);
  }
  return groups;
}
const rate = ({ runs, failures }) => (runs < MIN_SAMPLE ? null : failures / runs);
const percent = (value) => (value === null ? `표본 ${MIN_SAMPLE}건 미만` : `${(value * 100).toFixed(1)}%`);
function table(title, header, lines) {
  console.log(`\n## ${title}\n`);
  if (lines.length === 0) return console.log('기록 없음');
  for (const line of [header, header.map(() => '---'), ...lines]) console.log(`| ${line.join(' | ')} |`);
}

console.log(`# 텔레메트리 ${keys[0].split(':').at(-1)} ~ ${keys.at(-1).split(':').at(-1)} (한국 날짜, 오늘 포함)`);
console.log('\n동의한 사용자의 실행 횟수이며 사용자 수가 아닙니다. 공개된 주소라 가짜 요청이 섞일 수 있습니다.');

const outcomes = rows.filter((row) => !NOT_FAILURES.has(row.error));
table(
  '오류가 많은 명령',
  ['경로', '명령', '실패', '실행', '실패율'],
  [...group(outcomes, (row) => `${row.surface}|${row.command}`)]
    .filter(([, total]) => total.failures > 0)
    .sort(([a, x], [b, y]) => y.failures - x.failures || (a < b ? -1 : 1))
    .slice(0, 20)
    .map(([key, total]) => [...key.split('|'), total.failures, total.runs, percent(rate(total))]),
);

let previous = null;
table(
  '버전별 실패율',
  ['버전', '실패', '실행', '실패율', '확인'],
  [...group(outcomes, (row) => row.version)]
    .sort(([a], [b]) => a.localeCompare(b, 'en', { numeric: true }))
    .map(([version, total]) => {
      const current = rate(total);
      const doubled = version !== 'other' && previous !== null && current !== null && current > 0 && current >= previous * 2;
      if (version !== 'other' && current !== null) previous = current;
      return [version, total.failures, total.runs, percent(current), doubled ? '직전 버전의 2배 이상' : ''];
    }),
);

const errors = rows.filter((row) => row.ok === 'false');
const classes = [...group(errors, (row) => row.error)].sort(([a, x], [b, y]) => y.failures - x.failures || (a < b ? -1 : 1)).map(([name]) => name);
const daily = group(errors, (row) => `${row.day}|${row.error}`);
table(
  '오류 분류 추이',
  ['날짜', ...classes],
  classes.length === 0 ? [] : keys.map((key) => {
    const day = key.split(':').at(-1);
    return [day, ...classes.map((name) => daily.get(`${day}|${name}`)?.failures ?? 0)];
  }),
);
