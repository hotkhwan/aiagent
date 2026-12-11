// One Durable Object per serverId, WebSocket Hibernation API. No timers, no polling.
// Per-socket metadata lives in attachments; keys/lists/counters in storage.
// Payloads are forwarded as opaque bytes: never inspected, logged or stored.
import { DurableObject } from 'cloudflare:workers';
import {
  BUDGET_BYTES,
  BUDGET_FRAMES,
  DEVICE_HEADER,
  DEVICE_MARKER,
  CLOSE_OVER_BUDGET,
  MAX_CONTROL,
  MAX_DEVICES,
  MAX_FRAME,
  MAX_QUEUED,
  NOSERVER,
  SERVER_BUDGET_BYTES,
  SERVER_BUDGET_FRAMES,
  SERVER_MAX_QUEUED,
  type Attachment,
  charge,
  ctEqualHex,
  ctIncludes,
  isHash,
  parseAttachment,
  parseControl,
  parseServerFrame,
  prefixFrame,
  routePath,
} from './proto';

async function sha256Hex(s: string): Promise<string> {
  const d = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(s));
  return [...new Uint8Array(d)].map((b) => b.toString(16).padStart(2, '0')).join('');
}

function attachmentOf(ws: WebSocket): Attachment | null {
  return parseAttachment(ws.deserializeAttachment());
}

function safeClose(ws: WebSocket, code: number, reason: string) {
  try {
    ws.close(code, reason);
  } catch {
    try {
      ws.close(1000, reason);
    } catch {
      /* already closed */
    }
  }
}

const DEVICE_LIMITS = { frames: BUDGET_FRAMES, bytes: BUDGET_BYTES };
const SERVER_LIMITS = { frames: SERVER_BUDGET_FRAMES, bytes: SERVER_BUDGET_BYTES };

/**
 * Charges one frame to the socket's `up` or `down` window and stores it in the attachment, so the
 * count survives hibernation. Over budget: the socket is closed with 1013 and the frame is dropped.
 * Returns true when the frame may be forwarded.
 */
function withinBudget(ws: WebSocket, a: Attachment, dir: 'up' | 'down', bytes: number): boolean {
  const limits = a.role === 'server' ? SERVER_LIMITS : DEVICE_LIMITS;
  const r = charge(dir === 'up' ? a.up : a.role === 'device' ? a.down : undefined, Date.now(), bytes, limits);
  ws.serializeAttachment({ ...a, [dir]: r.w } satisfies Attachment);
  if (!r.ok) safeClose(ws, CLOSE_OVER_BUDGET, 'over budget');
  return r.ok;
}

/**
 * Sends to a peer unless more than `cap` bytes already wait for it; then the peer is closed with
 * 1013 and the frame dropped (returns false). Runtimes that do not report `bufferedAmount` rely on the window only.
 */
function relayTo(ws: WebSocket, data: ArrayBuffer, cap: number): boolean {
  const queued: unknown = ws.bufferedAmount;
  if (typeof queued === 'number' && queued + data.byteLength > cap) {
    safeClose(ws, CLOSE_OVER_BUDGET, 'peer too slow');
    return false;
  }
  safeSend(ws, data);
  return true;
}

const sizeOf = (m: string | ArrayBuffer) => (typeof m === 'string' ? m.length : m.byteLength);

function safeSend(ws: WebSocket, data: string | ArrayBuffer) {
  try {
    ws.send(data);
  } catch {
    /* socket is gone */
  }
}

export class RelayRoom extends DurableObject<Record<string, unknown>> {
  constructor(ctx: DurableObjectState, env: Record<string, unknown>) {
    super(ctx, env);
    // Answered by the runtime without waking the object.
    this.ctx.setWebSocketAutoResponse(new WebSocketRequestResponsePair('ping', 'pong'));
  }

  async fetch(request: Request): Promise<Response> {
    // Only the Worker reaches this object; it sets DEVICE_HEADER from the offer it validated.
    const route = routePath(request.method, new URL(request.url));
    const device = request.headers.get(DEVICE_HEADER);
    if (!route || (route.kind === 'device' && !isHash(device))) return new Response('not found', { status: 404 });
    if (request.headers.get('Upgrade')?.toLowerCase() !== 'websocket') {
      return new Response('websocket upgrade required', { status: 426 });
    }
    return route.kind === 'server' ? this.acceptServer(request) : this.acceptDevice(device as string);
  }

  /** Generation of the current server socket (0 = never connected). Kept in storage so it survives hibernation. */
  private async serverGen(): Promise<number> {
    return (await this.ctx.storage.get<number>('serverGen')) ?? 0;
  }

  /**
   * The DO closed this server socket itself (frame too big, over budget, peer too slow). A stalled peer may never
   * answer the close, so webSocketClose is not relied on: the ticket window that socket opened ends here.
   */
  private async serverDropped(ws: WebSocket) {
    const a = attachmentOf(ws);
    if (a?.role === 'server' && a.gen === (await this.serverGen())) await this.ctx.storage.delete('pairUntil');
  }

  private async dropServer(ws: WebSocket, reason: string) {
    safeClose(ws, 1009, reason);
    await this.serverDropped(ws);
  }

  /** The socket of the current generation only; a replaced socket that is still listed is never returned. */
  private async server(): Promise<WebSocket | undefined> {
    const gen = await this.serverGen();
    return gen > 0 ? this.ctx.getWebSockets(`s${gen}`)[0] : undefined;
  }

  private async acceptServer(request: Request): Promise<Response> {
    const key = request.headers.get('X-Relay-Server-Key');
    if (!isHash(key)) return new Response('unauthorized', { status: 401 });
    const hash = await sha256Hex(key);
    const stored = await this.ctx.storage.get<string>('serverKeyHash');
    if (stored === undefined) await this.ctx.storage.put('serverKeyHash', hash);
    else if (!ctEqualHex(stored, hash)) return new Response('unauthorized', { status: 401 });

    // Bump the generation before closing the old socket: from here on nothing it sends has any effect.
    const gen = (await this.serverGen()) + 1;
    await this.ctx.storage.put('serverGen', gen);
    // A pair window belongs to one server connection: a new one must say again that a ticket is open.
    await this.ctx.storage.delete('pairUntil');
    for (const old of this.ctx.getWebSockets('server')) safeClose(old, 4000, 'replaced');

    const pair = new WebSocketPair();
    const [client, ws] = [pair[0], pair[1]];
    this.ctx.acceptWebSocket(ws, ['server', `s${gen}`]);
    ws.serializeAttachment({ role: 'server', gen } satisfies Attachment);

    // Tell the new server about devices that are still connected (after a server reconnect).
    for (const d of this.ctx.getWebSockets('device')) {
      const a = attachmentOf(d);
      if (a?.role === 'device') safeSend(ws, JSON.stringify({ op: 'open', conn: a.connId, device: a.device, gen: a.gen }));
    }
    return new Response(null, { status: 101, webSocket: client });
  }

  private async acceptDevice(device: string): Promise<Response> {
    const allow = (await this.ctx.storage.get<string[]>('allow')) ?? [];
    const pairUntil = (await this.ctx.storage.get<number>('pairUntil')) ?? 0;
    if (!ctIncludes(allow, device) && !(Date.now() < pairUntil * 1000)) {
      return new Response('forbidden', { status: 403 });
    }
    if (this.ctx.getWebSockets('device').length >= MAX_DEVICES) {
      return new Response('too many devices', { status: 429 });
    }
    // Between this cap check and acceptWebSocket only storage is awaited, so the input gate keeps
    // concurrent upgrades out until the slot is taken. Never await anything else here (a timer or a
    // fetch opens the gate and lets more than MAX_DEVICES in); test 'concurrent device admission'.
    // connId is uint32 on the wire, so it wraps; it never goes to an id a listed device socket
    // still holds. At most MAX_DEVICES ids are held, so the loop is short.
    let connId = ((await this.ctx.storage.get<number>('nextConnId')) ?? 1) >>> 0;
    while (this.ctx.getWebSockets(`c${connId}`).length > 0) connId = (connId + 1) >>> 0;
    await this.ctx.storage.put('nextConnId', (connId + 1) >>> 0);
    // Per-connection generation, uint32 like connId but 0 is never issued (it means "absent").
    let gen = ((await this.ctx.storage.get<number>('nextGen')) ?? 1) >>> 0;
    if (gen === 0) gen = 1;
    await this.ctx.storage.put('nextGen', ((gen + 1) >>> 0) || 1);

    const pair = new WebSocketPair();
    const [client, ws] = [pair[0], pair[1]];
    this.ctx.acceptWebSocket(ws, ['device', `c${connId}`]);
    ws.serializeAttachment({ role: 'device', connId, gen, device } satisfies Attachment);

    const server = await this.server();
    if (server) safeSend(server, JSON.stringify({ op: 'open', conn: connId, device, gen }));
    else safeSend(ws, NOSERVER);
    // Selects the marker only: the offer's device entry (the hash) is never echoed.
    return new Response(null, { status: 101, webSocket: client, headers: { 'Sec-WebSocket-Protocol': DEVICE_MARKER } });
  }

  async webSocketMessage(ws: WebSocket, message: string | ArrayBuffer): Promise<void> {
    const a = attachmentOf(ws);
    if (!a) return;
    if (a.role === 'device') {
      if (!withinBudget(ws, a, 'up', sizeOf(message))) return;
      return this.fromDevice(ws, a.connId, message);
    }
    // A replaced server socket may still deliver events; none of them may act.
    if (a.gen !== (await this.serverGen())) return safeClose(ws, 4000, 'replaced');
    if (!withinBudget(ws, a, 'up', sizeOf(message))) return this.serverDropped(ws);
    return this.fromServer(ws, message);
  }

  private async fromDevice(ws: WebSocket, connId: number, message: string | ArrayBuffer) {
    if (typeof message === 'string') return; // devices speak binary only
    if (message.byteLength > MAX_FRAME) return safeClose(ws, 1009, 'frame too big');
    const server = await this.server();
    if (!server) return safeSend(ws, NOSERVER);
    if (!relayTo(server, prefixFrame(connId, message), SERVER_MAX_QUEUED)) await this.serverDropped(server);
  }

  private async fromServer(ws: WebSocket, message: string | ArrayBuffer) {
    if (typeof message === 'string') {
      if (message.length > MAX_CONTROL) return this.dropServer(ws, 'control too big');
      const c = parseControl(message, Math.floor(Date.now() / 1000));
      if (!c) return;
      if (c.op === 'allow') await this.ctx.storage.put('allow', c.devices);
      else if (c.op === 'pair') await this.ctx.storage.put('pairUntil', c.until);
      else if (c.op === 'deny') await this.deny(ws, c.device);
      else {
        // With a gen only that generation closes; without one (echo clients) every socket on the id does.
        for (const d of this.ctx.getWebSockets(`c${c.conn}`)) {
          const da = attachmentOf(d);
          if (c.gen === undefined || (da?.role === 'device' && da.gen === c.gen)) safeClose(d, 1000, 'closed by server');
        }
      }
      return;
    }
    if (message.byteLength > MAX_FRAME + 4) return this.dropServer(ws, 'frame too big');
    const f = parseServerFrame(message);
    if (!f) return;
    const target = this.ctx.getWebSockets(`c${f.connId}`)[0];
    if (!target) return;
    // A slow or flooded device is closed on its own; the server and other devices are untouched.
    const ta = attachmentOf(target);
    if (ta && !withinBudget(target, ta, 'down', f.payload.byteLength)) return;
    relayTo(target, f.payload, MAX_QUEUED);
  }

  /** A4: drop one device from the allow list, close its live sockets (1008), then tell the server it is done. */
  private async deny(server: WebSocket, device: string) {
    const allow = (await this.ctx.storage.get<string[]>('allow')) ?? [];
    await this.ctx.storage.put('allow', allow.filter((h) => !ctEqualHex(h, device)));
    for (const d of this.ctx.getWebSockets('device')) {
      const da = attachmentOf(d);
      if (da?.role === 'device' && ctEqualHex(da.device, device)) safeClose(d, 1008, 'revoked');
    }
    safeSend(server, JSON.stringify({ op: 'denied', device }));
  }

  async webSocketClose(ws: WebSocket, code: number, reason: string): Promise<void> {
    const a = attachmentOf(ws);
    safeClose(ws, code >= 1000 && code !== 1005 && code !== 1006 && code !== 1015 ? code : 1000, reason);
    if (a?.role === 'device') {
      const server = await this.server();
      if (server) safeSend(server, JSON.stringify({ op: 'closed', conn: a.connId, gen: a.gen }));
    } else if (a?.role === 'server' && a.gen === (await this.serverGen())) {
      // The server that said a ticket was open is gone; nobody can complete a pairing now.
      await this.ctx.storage.delete('pairUntil');
    }
  }

  async webSocketError(ws: WebSocket): Promise<void> {
    await this.webSocketClose(ws, 1011, 'error');
  }
}
