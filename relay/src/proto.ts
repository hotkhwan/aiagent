// Pure helpers for relay v0: routing, framing, control messages, attachments.
// No payload is ever inspected here beyond the 4-byte connId prefix.

export const MAX_FRAME = 64 * 1024;
export const MAX_ALLOW = 100;
export const MAX_DEVICES = 8;
export const MAX_PAIR_SECONDS = 600;
/** Server control text cap, checked before JSON.parse. A full 100-entry allow list is about 6.8 KB. */
export const MAX_CONTROL = 8 * 1024;

const SERVER_ID_RE = /^[a-z2-7]{26}$/;
const HASH_RE = /^[0-9a-f]{64}$/;

export const isHash = (s: unknown): s is string => typeof s === 'string' && HASH_RE.test(s);
const isUint32 = (n: unknown): n is number => typeof n === 'number' && Number.isInteger(n) && n >= 0 && n <= 0xffffffff;

export type Route = { kind: 'server'; serverId: string } | { kind: 'device'; serverId: string; device: string };

/**
 * deviceHash transport (ADR 0003). A device offers two WebSocket subprotocols: the fixed marker and
 * `aiagent.device.<64 hex>`. The URL carries nothing. The answer selects the marker only, so the hash is
 * never echoed. Anything else in the offer, a repeated marker or a second device entry is refused: one
 * request must never mean two devices.
 */
/** Internal Worker to Durable Object header carrying the device the Worker admitted. Not a client input. */
export const DEVICE_HEADER = 'X-Relay-Device';
export const DEVICE_MARKER = 'aiagent.relay.v1';
const DEVICE_PREFIX = 'aiagent.device.';

export function parseDeviceOffer(protocols: string | null | undefined): string | null {
  if (typeof protocols !== 'string' || protocols.length > 512) return null;
  let marker = 0;
  let device: string | null = null;
  for (const raw of protocols.split(',')) {
    const p = raw.trim();
    if (p === DEVICE_MARKER) marker++;
    else if (p.startsWith(DEVICE_PREFIX) && device === null && isHash(p.slice(DEVICE_PREFIX.length))) device = p.slice(DEVICE_PREFIX.length);
    else return null;
  }
  return marker === 1 ? device : null;
}

export interface RouteOptions {
  /** Value of the Sec-WebSocket-Protocol request header. */
  protocols?: string | null;
  /** Accept the old `?device=` query as well. Only for the echo/preview tests; never the default. */
  legacyQuery?: boolean;
}

/** The path part of a route: which kind and which serverId. The device is decided separately. */
export function routePath(method: string, url: URL): { kind: 'server' | 'device'; serverId: string } | null {
  if (method !== 'GET') return null;
  const m = /^\/v0\/(server|device)\/([^/]+)$/.exec(url.pathname);
  if (!m || !SERVER_ID_RE.test(m[2])) return null;
  return { kind: m[1] as 'server' | 'device', serverId: m[2] };
}

export function routeRequest(method: string, url: URL, opts: RouteOptions = {}): Route | null {
  const r = routePath(method, url);
  if (!r) return null;
  if (r.kind === 'server') return { kind: 'server', serverId: r.serverId };
  // Any spelling of the query key is a hash in the URL (it would end up in logs): refused with or without a
  // valid offer. The legacy path (echo/preview tests only) takes the exact lowercase `device`, never a case variant.
  let exact = 0;
  for (const k of url.searchParams.keys()) {
    if (k.toLowerCase() !== 'device') continue;
    if (k !== 'device') return null;
    exact++;
  }
  if (exact > 0) {
    if (!opts.legacyQuery || exact !== 1) return null;
    const q = url.searchParams.get('device');
    return isHash(q) ? { kind: 'device', serverId: r.serverId, device: q } : null;
  }
  const device = parseDeviceOffer(opts.protocols);
  return device ? { kind: 'device', serverId: r.serverId, device } : null;
}

/** Equal-length lowercase hex strings, compared without stopping at the first difference. */
export function ctEqualHex(a: string, b: string): boolean {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return diff === 0;
}

/** Whether `list` holds `x`; every entry is compared, so the time does not say where (or whether) it matched. */
export function ctIncludes(list: readonly string[], x: string): boolean {
  let found = 0;
  for (const e of list) found |= ctEqualHex(e, x) ? 1 : 0;
  return found === 1;
}

/** connId (uint32 big endian) + payload, for device to server frames. */
export function prefixFrame(connId: number, payload: ArrayBuffer): ArrayBuffer {
  const out = new Uint8Array(4 + payload.byteLength);
  new DataView(out.buffer).setUint32(0, connId, false);
  out.set(new Uint8Array(payload), 4);
  return out.buffer;
}

export function parseServerFrame(frame: ArrayBuffer): { connId: number; payload: ArrayBuffer } | null {
  if (frame.byteLength < 4) return null;
  return { connId: new DataView(frame).getUint32(0, false), payload: frame.slice(4) };
}

export type Control =
  | { op: 'allow'; devices: string[] }
  | { op: 'pair'; until: number }
  | { op: 'deny'; device: string }
  | { op: 'close'; conn: number; gen?: number };

const CONTROL_KEYS = new Set(['op', 'devices', 'device', 'until', 'conn', 'gen']);

/**
 * Top-level keys of a JSON object text that JSON.parse already accepted, decoded (so "\u0067en" is "gen"),
 * in order. Only depth 1 is read: nested objects belong to ignored values. Valid JSON is assumed, so a
 * string starts at a quote and ends at the next unescaped quote.
 */
function topLevelKeys(text: string): string[] {
  const keys: string[] = [];
  let depth = 0;
  let expectKey = false;
  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (ch === '"') {
      let j = i + 1;
      while (text[j] !== '"') j += text[j] === '\\' ? 2 : 1;
      if (depth === 1 && expectKey) keys.push(JSON.parse(text.slice(i, j + 1)) as string);
      expectKey = false;
      i = j;
    } else if (ch === '{' || ch === '[') {
      depth++;
      expectKey = ch === '{' && depth === 1;
    } else if (ch === '}' || ch === ']') {
      depth--;
    } else if (ch === ',') {
      expectKey = depth === 1;
    }
  }
  return keys;
}

/**
 * R5-2: JSON.parse is case-sensitive and last-key-wins, the Go client's reader is not the same, so a
 * message with a repeated known key, or a known key in another case ("GEN"), could mean two things.
 * Such text is refused whole.
 */
function hasAmbiguousKeys(text: string): boolean {
  const seen = new Set<string>();
  for (const k of topLevelKeys(text)) {
    const lower = k.toLowerCase();
    if (!CONTROL_KEYS.has(lower)) continue;
    if (k !== lower || seen.has(k)) return true;
    seen.add(k);
  }
  return false;
}

/** Server to relay control message. Anything malformed is null (ignored by the caller). */
export function parseControl(text: string, nowSeconds: number): Control | null {
  let v: unknown;
  try {
    v = JSON.parse(text);
  } catch {
    return null;
  }
  if (hasAmbiguousKeys(text)) return null;
  if (typeof v !== 'object' || v === null || Array.isArray(v)) return null;
  const o = v as Record<string, unknown>;
  switch (o.op) {
    case 'allow': {
      if (!Array.isArray(o.devices) || o.devices.length > MAX_ALLOW || !o.devices.every(isHash)) return null;
      return { op: 'allow', devices: [...new Set(o.devices as string[])] };
    }
    case 'pair': {
      const u = o.until;
      if (typeof u !== 'number' || !Number.isInteger(u) || u < 0 || u > nowSeconds + MAX_PAIR_SECONDS) return null;
      return { op: 'pair', until: u };
    }
    case 'deny': {
      // Takes one device out of the allow list at once (A4 revoke); an unknown hash is fine (idempotent).
      return isHash(o.device) ? { op: 'deny', device: o.device } : null;
    }
    case 'close': {
      if (!isUint32(o.conn)) return null;
      if (o.gen === undefined) return { op: 'close', conn: o.conn };
      // 0 is reserved for "absent"; a present but invalid gen must never widen into an id-only close.
      return isUint32(o.gen) && o.gen >= 1 ? { op: 'close', conn: o.conn, gen: o.gen } : null;
    }
    default:
      return null;
  }
}

// Flood budget (see docs/RELAY_V0.md "Flood budget"). The relay cannot rely on the runtime to say
// how much a slow peer has queued, so it counts what it forwards instead: per socket and
// direction, in a fixed window. Going over closes that one socket with 1013 (try again later).
export const BUDGET_WINDOW_MS = 10_000;
/** Per device socket and direction, per window. */
export const BUDGET_FRAMES = 256;
export const BUDGET_BYTES = 4 * 1024 * 1024;
/** The server socket carries every device, so its own budget is the sum of theirs. */
export const SERVER_BUDGET_FRAMES = BUDGET_FRAMES * MAX_DEVICES;
export const SERVER_BUDGET_BYTES = BUDGET_BYTES * MAX_DEVICES;
export const CLOSE_OVER_BUDGET = 1013;
/**
 * Bytes allowed to wait unsent for one device (16 full frames, the Go client's per-connection
 * queue). The window budget alone lets a peer that never reads collect 4 MiB every window, so
 * when the runtime reports `bufferedAmount` the relay also closes a socket whose queue is over this.
 */
export const MAX_QUEUED = 16 * MAX_FRAME;
export const SERVER_MAX_QUEUED = MAX_QUEUED * MAX_DEVICES;

export type Window = { start: number; frames: number; bytes: number };

/**
 * Adds one frame of `bytes` to the window. A window older than BUDGET_WINDOW_MS (or one that
 * starts in the future, after a clock step) restarts. Once over, the socket stays over until the
 * window ends, so frames still in flight after the close are dropped too.
 */
export function charge(
  w: Window | undefined,
  now: number,
  bytes: number,
  limits: { frames: number; bytes: number },
): { ok: boolean; w: Window } {
  const fresh = !w || now < w.start || now - w.start >= BUDGET_WINDOW_MS;
  const next = fresh ? { start: now, frames: 1, bytes } : { start: w.start, frames: w.frames + 1, bytes: w.bytes + bytes };
  return { ok: next.frames <= limits.frames && next.bytes <= limits.bytes, w: next };
}

const isCount = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n >= 0;

function parseWindow(raw: unknown): Window | undefined {
  if (typeof raw !== 'object' || raw === null) return undefined;
  const o = raw as Record<string, unknown>;
  return isCount(o.start) && isCount(o.frames) && isCount(o.bytes)
    ? { start: o.start, frames: o.frames, bytes: o.bytes }
    : undefined;
}

/**
 * Device `gen` is a per-connection generation (uint32, 1..2^32-1, 0 is reserved for "absent"): the relay
 * puts it in `open`/`closed`, the server echoes it in `close`, so a close for connection g never closes
 * a later connection that reused the same connId.
 *
 * Server `gen` is the server generation: only the socket whose gen matches storage `serverGen` may act.
 * `up` counts frames this socket sent to the relay; `down` (devices only) counts frames the relay
 * forwarded to it from the server.
 */
export type Attachment =
  | { role: 'server'; gen: number; up?: Window }
  | { role: 'device'; connId: number; gen?: number; device: string; up?: Window; down?: Window };

/** Validates what deserializeAttachment() returned after hibernation. A malformed window is dropped (restarts). */
export function parseAttachment(raw: unknown): Attachment | null {
  if (typeof raw !== 'object' || raw === null) return null;
  const o = raw as Record<string, unknown>;
  const up = parseWindow(o.up);
  if (o.role === 'server') {
    if (!Number.isSafeInteger(o.gen) || (o.gen as number) <= 0) return null;
    return { role: 'server', gen: o.gen as number, ...(up && { up }) };
  }
  if (o.role === 'device' && isUint32(o.connId) && isHash(o.device)) {
    const down = parseWindow(o.down);
    // gen is absent only on a socket accepted before this field existed (hibernated across a deploy).
    const gen = isUint32(o.gen) && o.gen >= 1 ? { gen: o.gen } : {};
    return { role: 'device', connId: o.connId, ...gen, device: o.device, ...(up && { up }), ...(down && { down }) };
  }
  return null;
}

export const NOSERVER = JSON.stringify({ op: 'noserver' });
