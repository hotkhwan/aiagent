// One Durable Object per serverId, WebSocket Hibernation API. No timers, no polling.
// Per-socket metadata lives in attachments; keys/lists/counters in storage.
// Payloads are forwarded as opaque bytes: never inspected, logged or stored.
import { DurableObject } from 'cloudflare:workers';
import {
  MAX_DEVICES,
  MAX_FRAME,
  NOSERVER,
  type Attachment,
  isHash,
  parseAttachment,
  parseControl,
  parseServerFrame,
  prefixFrame,
  routeRequest,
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
    const route = routeRequest(request.method, new URL(request.url));
    if (!route) return new Response('not found', { status: 404 });
    if (request.headers.get('Upgrade')?.toLowerCase() !== 'websocket') {
      return new Response('websocket upgrade required', { status: 426 });
    }
    return route.kind === 'server' ? this.acceptServer(request) : this.acceptDevice(route.device);
  }

  private server(): WebSocket | undefined {
    return this.ctx.getWebSockets('server')[0];
  }

  private async acceptServer(request: Request): Promise<Response> {
    const key = request.headers.get('X-Relay-Server-Key');
    if (!isHash(key)) return new Response('unauthorized', { status: 401 });
    const hash = await sha256Hex(key);
    const stored = await this.ctx.storage.get<string>('serverKeyHash');
    if (stored === undefined) await this.ctx.storage.put('serverKeyHash', hash);
    else if (stored !== hash) return new Response('unauthorized', { status: 401 });

    for (const old of this.ctx.getWebSockets('server')) safeClose(old, 4000, 'replaced');

    const pair = new WebSocketPair();
    const [client, ws] = [pair[0], pair[1]];
    this.ctx.acceptWebSocket(ws, ['server']);
    ws.serializeAttachment({ role: 'server' } satisfies Attachment);

    // Tell the new server about devices that are still connected (after a server reconnect).
    for (const d of this.ctx.getWebSockets('device')) {
      const a = attachmentOf(d);
      if (a?.role === 'device') safeSend(ws, JSON.stringify({ op: 'open', conn: a.connId, device: a.device }));
    }
    return new Response(null, { status: 101, webSocket: client });
  }

  private async acceptDevice(device: string): Promise<Response> {
    const allow = (await this.ctx.storage.get<string[]>('allow')) ?? [];
    const pairUntil = (await this.ctx.storage.get<number>('pairUntil')) ?? 0;
    if (!allow.includes(device) && !(Date.now() < pairUntil * 1000)) {
      return new Response('forbidden', { status: 403 });
    }
    if (this.ctx.getWebSockets('device').length >= MAX_DEVICES) {
      return new Response('too many devices', { status: 429 });
    }
    const connId = ((await this.ctx.storage.get<number>('nextConnId')) ?? 1) >>> 0;
    await this.ctx.storage.put('nextConnId', connId + 1);

    const pair = new WebSocketPair();
    const [client, ws] = [pair[0], pair[1]];
    this.ctx.acceptWebSocket(ws, ['device', `c${connId}`]);
    ws.serializeAttachment({ role: 'device', connId, device } satisfies Attachment);

    const server = this.server();
    if (server) safeSend(server, JSON.stringify({ op: 'open', conn: connId, device }));
    else safeSend(ws, NOSERVER);
    return new Response(null, { status: 101, webSocket: client });
  }

  async webSocketMessage(ws: WebSocket, message: string | ArrayBuffer): Promise<void> {
    const a = attachmentOf(ws);
    if (!a) return;
    if (a.role === 'device') return this.fromDevice(ws, a.connId, message);
    return this.fromServer(ws, message);
  }

  private fromDevice(ws: WebSocket, connId: number, message: string | ArrayBuffer) {
    if (typeof message === 'string') return; // devices speak binary only
    if (message.byteLength > MAX_FRAME) return safeClose(ws, 1009, 'frame too big');
    const server = this.server();
    if (!server) return safeSend(ws, NOSERVER);
    safeSend(server, prefixFrame(connId, message));
  }

  private async fromServer(ws: WebSocket, message: string | ArrayBuffer) {
    if (typeof message === 'string') {
      const c = parseControl(message, Math.floor(Date.now() / 1000));
      if (!c) return;
      if (c.op === 'allow') await this.ctx.storage.put('allow', c.devices);
      else if (c.op === 'pair') await this.ctx.storage.put('pairUntil', c.until);
      else {
        for (const d of this.ctx.getWebSockets(`c${c.conn}`)) safeClose(d, 1000, 'closed by server');
      }
      return;
    }
    if (message.byteLength > MAX_FRAME + 4) return safeClose(ws, 1009, 'frame too big');
    const f = parseServerFrame(message);
    if (!f) return;
    const target = this.ctx.getWebSockets(`c${f.connId}`)[0];
    if (target) safeSend(target, f.payload);
  }

  async webSocketClose(ws: WebSocket, code: number, reason: string): Promise<void> {
    const a = attachmentOf(ws);
    safeClose(ws, code >= 1000 && code !== 1005 && code !== 1006 && code !== 1015 ? code : 1000, reason);
    if (a?.role === 'device') {
      const server = this.server();
      if (server) safeSend(server, JSON.stringify({ op: 'closed', conn: a.connId }));
    }
  }

  async webSocketError(ws: WebSocket): Promise<void> {
    await this.webSocketClose(ws, 1011, 'error');
  }
}
