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

export function routeRequest(method: string, url: URL): Route | null {
  if (method !== 'GET') return null;
  const m = /^\/v0\/(server|device)\/([^/]+)$/.exec(url.pathname);
  if (!m || !SERVER_ID_RE.test(m[2])) return null;
  if (m[1] === 'server') return { kind: 'server', serverId: m[2] };
  const device = url.searchParams.get('device');
  if (!isHash(device)) return null;
  return { kind: 'device', serverId: m[2], device };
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
  | { op: 'close'; conn: number };

/** Server to relay control message. Anything malformed is null (ignored by the caller). */
export function parseControl(text: string, nowSeconds: number): Control | null {
  let v: unknown;
  try {
    v = JSON.parse(text);
  } catch {
    return null;
  }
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
    case 'close':
      return isUint32(o.conn) ? { op: 'close', conn: o.conn } : null;
    default:
      return null;
  }
}

/** `gen` is the server generation: only the socket whose gen matches storage `serverGen` may act. */
export type Attachment = { role: 'server'; gen: number } | { role: 'device'; connId: number; device: string };

/** Validates what deserializeAttachment() returned after hibernation. */
export function parseAttachment(raw: unknown): Attachment | null {
  if (typeof raw !== 'object' || raw === null) return null;
  const o = raw as Record<string, unknown>;
  if (o.role === 'server') {
    return Number.isSafeInteger(o.gen) && (o.gen as number) > 0 ? { role: 'server', gen: o.gen as number } : null;
  }
  if (o.role === 'device' && isUint32(o.connId) && isHash(o.device)) {
    return { role: 'device', connId: o.connId, device: o.device };
  }
  return null;
}

export const NOSERVER = JSON.stringify({ op: 'noserver' });
