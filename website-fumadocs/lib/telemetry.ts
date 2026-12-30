// Receives the anonymous usage events tossctl users opted in to and adds them to
// per-day counters. docs/telemetry.md states what this file must keep true:
// nothing from the request except the validated event is read into storage or
// logs, and no response carries a body.
import contract from './telemetry-contract.json' with { type: 'json' };

const MAX_BODY_BYTES = 1024;
const RETENTION_DAYS = 180;
// Distinct events per day. Anyone can post here, and made-up versions would
// otherwise grow storage without limit.
const MAX_FIELDS_PER_DAY = 5000;
// The client gives up after 2 seconds.
const STORE_TIMEOUT_MS = 1500;
const DAY_MS = 86_400_000;
const KST_OFFSET_MS = 9 * 3_600_000;

type Rule = {
  type?: string;
  const?: unknown;
  enum?: unknown[];
  pattern?: string;
  maxLength?: number;
  minimum?: number;
  maximum?: number;
};
type Event = Record<string, string | number | boolean>;
type Env = Record<string, string | undefined>;

const properties = contract.schema.properties as Record<string, Rule>;
export const FIELDS = Object.keys(properties);
const registered: Record<string, Set<string>> = {
  cli: new Set(contract.commands.cli),
  mcp: new Set(contract.commands.mcp),
};

function matches(value: unknown, rule: Rule): boolean {
  if (rule.type === 'integer' ? !Number.isInteger(value) : rule.type && typeof value !== rule.type) return false;
  if ('const' in rule && value !== rule.const) return false;
  if (rule.enum && !rule.enum.includes(value)) return false;
  if (rule.pattern && !new RegExp(rule.pattern).test(value as string)) return false;
  if (rule.maxLength !== undefined && (value as string).length > rule.maxLength) return false;
  if (rule.minimum !== undefined && (value as number) < rule.minimum) return false;
  if (rule.maximum !== undefined && (value as number) > rule.maximum) return false;
  return true;
}

export function parseEvent(text: string): Event | null {
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return null;
  }
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return null;
  const event = value as Event;
  if (Object.keys(event).some((key) => !Object.hasOwn(properties, key) || !matches(event[key], properties[key]))) return null;
  if (contract.schema.required.some((key) => !Object.hasOwn(event, key))) return null;
  // Rules the client enforces but JSON Schema keywords above do not express.
  if (event.ok === 'error' in event || (event.ok && 'http_status' in event)) return null;
  return registered[event.surface as string].has(event.command as string) ? event : null;
}

/** Counter field: the event's values in schema order. No allowed value contains "|". */
export const fieldOf = (event: Event) => FIELDS.map((name) => event[name] ?? '').join('|');

/** The Korean calendar day, and the moment that day's counters disappear. */
export function dayBucket(now: number) {
  const start = Math.floor((now + KST_OFFSET_MS) / DAY_MS) * DAY_MS;
  return {
    key: `tossctl:telemetry:v1:${new Date(start).toISOString().slice(0, 10)}`,
    // Derived from the day, not from the write, so writing never extends it.
    expiresAt: (start - KST_OFFSET_MS + RETENTION_DAYS * DAY_MS) / 1000,
  };
}

async function transaction(env: Env, commands: (string | number)[][]): Promise<unknown[]> {
  const response = await fetch(`${env.KV_REST_API_URL!.replace(/\/+$/, '')}/multi-exec`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${env.KV_REST_API_TOKEN}`, 'Content-Type': 'application/json' },
    body: JSON.stringify(commands),
    cache: 'no-store',
    redirect: 'error',
    signal: AbortSignal.timeout(STORE_TIMEOUT_MS),
  });
  const results: unknown = await response.json();
  if (!response.ok || !Array.isArray(results) || results.some((item) => 'error' in item)) throw new Error('store');
  return results.map((item) => item.result);
}

async function store(env: Env, event: Event, now: number) {
  const { key, expiresAt } = dayBucket(now);
  const field = fieldOf(event);
  const [count] = await transaction(env, [
    ['HINCRBY', key, field, 1],
    ['EXPIREAT', key, expiresAt],
  ]);
  if (count !== 1) return;
  const [fields] = await transaction(env, [['HLEN', key]]);
  if ((fields as number) > MAX_FIELDS_PER_DAY) await transaction(env, [['HDEL', key, field]]);
}

/** Reads at most MAX_BODY_BYTES; null means the body is larger. */
async function readBody(request: Request): Promise<string | null> {
  if (Number(request.headers.get('content-length')) > MAX_BODY_BYTES) return null;
  const reader = request.body?.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  while (reader) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.length;
    if (size > MAX_BODY_BYTES) {
      await reader.cancel();
      return null;
    }
    chunks.push(value);
  }
  return Buffer.concat(chunks).toString('utf8');
}

const empty = (status: number) => new Response(null, { status, headers: { 'Cache-Control': 'no-store' } });

export async function collect(request: Request, env: Env, now = Date.now()): Promise<Response> {
  // Off until storage is connected, and again whenever the owner says so.
  const disabled = !['', '0', 'false'].includes((env.TELEMETRY_DISABLED ?? '').trim().toLowerCase());
  if (disabled || !env.KV_REST_API_URL || !env.KV_REST_API_TOKEN) return empty(204);

  const mediaType = request.headers.get('content-type')?.split(';')[0].trim().toLowerCase();
  if (mediaType !== 'application/json') return empty(415);
  let text: string | null;
  try {
    text = await readBody(request);
  } catch {
    return empty(400);
  }
  if (text === null) return empty(413);
  const event = parseEvent(text);
  if (!event) return empty(400);

  try {
    await store(env, event, now);
  } catch {
    // A fixed line only: the error could carry the storage address. The client
    // never retries, so it is not told either.
    console.error('telemetry: storing an event failed');
  }
  return empty(204);
}
