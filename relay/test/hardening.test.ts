// Regression tests for the independent QA review of relay v0 (2026-12-03).
import { describe, expect, it } from 'vitest';
import { env, runInDurableObject } from 'cloudflare:test';
import worker from '../src/index';
import type { Env, RateLimiter } from '../src/index';
import { Client, bytes, connectDevice, connectServer, dev, frameToServer, freshServerId, http } from './helpers';

const nowSec = () => Math.floor(Date.now() / 1000);

/** A RELAY namespace that records whether the Worker tried to reach a Durable Object. */
function spyRelay() {
  const seen = { reached: false };
  const ns = {
    idFromName: () => {
      seen.reached = true;
      return {};
    },
    get: () => {
      seen.reached = true;
      return { fetch: async () => new Response('reached the DO', { status: 200 }) };
    },
  };
  return { ns: ns as unknown as Env['RELAY'], seen };
}

function upgrade(serverId: string): Request {
  return new Request(`https://relay.test/v0/server/${serverId}`, {
    headers: { Upgrade: 'websocket', 'X-Relay-Server-Key': 'a'.repeat(64), 'CF-Connecting-IP': '203.0.113.9' },
  });
}

describe('per-IP connection limit fails closed', () => {
  it('a limiter that throws refuses with 503 and Retry-After, and never reaches the DO', async () => {
    const { ns, seen } = spyRelay();
    const throwing: RateLimiter = {
      limit: async () => {
        throw new Error('limiter down');
      },
    };
    const res = await worker.fetch(upgrade(freshServerId()), { RELAY: ns, CONNECT_LIMIT: throwing } as Env);
    expect(res.status).toBe(503);
    expect(res.headers.get('Retry-After')).toMatch(/^\d+$/);
    expect(seen.reached).toBe(false);
  });

  it('a missing limiter binding refuses with 503, and never reaches the DO', async () => {
    const { ns, seen } = spyRelay();
    const res = await worker.fetch(upgrade(freshServerId()), { RELAY: ns } as unknown as Env);
    expect(res.status).toBe(503);
    expect(res.headers.get('Retry-After')).toMatch(/^\d+$/);
    expect(seen.reached).toBe(false);
  });

  it('a limiter that says no is 429, and never reaches the DO', async () => {
    const { ns, seen } = spyRelay();
    const no: RateLimiter = { limit: async () => ({ success: false }) };
    const res = await worker.fetch(upgrade(freshServerId()), { RELAY: ns, CONNECT_LIMIT: no } as Env);
    expect(res.status).toBe(429);
    expect(seen.reached).toBe(false);
  });

  it('the test environment has a real CONNECT_LIMIT binding, so every other test passes through it', () => {
    expect(typeof (env as unknown as Env).CONNECT_LIMIT?.limit).toBe('function');
  });
});

/** Stands in for an event the runtime still delivers from a server socket that was already replaced. */
function staleServerSocket(gen: number) {
  const sent: (string | ArrayBuffer)[] = [];
  return {
    sent,
    ws: {
      deserializeAttachment: () => ({ role: 'server', gen }),
      send: (m: string | ArrayBuffer) => sent.push(m),
      close: () => {},
    } as unknown as WebSocket,
  };
}

describe('a replaced server socket has no effect', () => {
  it('allow, pair, close and binary from the old server are ignored', async () => {
    const id = freshServerId();
    const s1 = (await connectServer(id)).c!;
    s1.ws.send(JSON.stringify({ op: 'allow', devices: [dev(1)] }));
    let d1: Client | undefined;
    await expect.poll(async () => {
      const r = await connectDevice(id, dev(1));
      d1 = r.c;
      return r.res.status;
    }).toBe(101);
    const open1 = await s1.nextJson();
    const c1 = open1.conn as number;

    const s2 = (await connectServer(id)).c!; // replaces s1 (generation 1)
    expect((await s1.waitClosed()).code).toBe(4000);
    expect(await s2.nextJson()).toMatchObject({ op: 'open', conn: c1 });

    const stub = env.RELAY.get(env.RELAY.idFromName(id));
    const old = staleServerSocket(1);
    await runInDurableObject(stub, async (room) => {
      await room.webSocketMessage(old.ws, JSON.stringify({ op: 'allow', devices: [dev(66)] }));
      await room.webSocketMessage(old.ws, JSON.stringify({ op: 'pair', until: nowSec() + 60 }));
      await room.webSocketMessage(old.ws, JSON.stringify({ op: 'close', conn: c1 }));
      await room.webSocketMessage(old.ws, frameToServer(c1, new Uint8Array([6, 6])));
    });

    const state = await runInDurableObject(stub, async (_r, st) => ({
      allow: await st.storage.get<string[]>('allow'),
      pair: await st.storage.get<number>('pairUntil'),
    }));
    expect(state.allow).toEqual([dev(1)]);
    expect(state.pair).toBeUndefined();
    expect((await connectDevice(id, dev(66))).res.status).toBe(403);

    // d1 is still open and only the current server's frames reach it.
    s2.ws.send(frameToServer(c1, new Uint8Array([2])));
    expect([...new Uint8Array((await d1!.next()) as ArrayBuffer)]).toEqual([2]);
    expect(d1!.closed).toBeNull();
  });

  it('device frames go only to the current server, even while the old socket is still listed', async () => {
    const id = freshServerId();
    // The old server never accepts its end, so its close handshake never completes.
    const r1 = await http(`/v0/server/${id}`, { headers: { Upgrade: 'websocket', 'X-Relay-Server-Key': 'a'.repeat(64) } });
    expect(r1.status).toBe(101);
    const s2 = (await connectServer(id)).c!;
    s2.ws.send(JSON.stringify({ op: 'allow', devices: [dev(1)] }));
    let d1: Client | undefined;
    await expect.poll(async () => {
      const r = await connectDevice(id, dev(1));
      d1 = r.c;
      return r.res.status;
    }).toBe(101);
    const open = await s2.nextJson();
    expect(open).toMatchObject({ op: 'open', device: dev(1) });
    d1!.ws.send(bytes(4, 2));
    const got = (await s2.next()) as ArrayBuffer;
    expect(new DataView(got).getUint32(0, false)).toBe(open.conn);
    expect([...new Uint8Array(got, 4)]).toEqual([4, 2]);
  });

  it('the server generation lives in storage and in the socket attachment', async () => {
    const id = freshServerId();
    await connectServer(id);
    await connectServer(id);
    const stub = env.RELAY.get(env.RELAY.idFromName(id));
    const info = await runInDurableObject(stub, async (_r, st) => ({
      gen: await st.storage.get<number>('serverGen'),
      attachments: st.getWebSockets('server').map((w) => w.deserializeAttachment()),
    }));
    expect(info.gen).toBe(2);
    expect(info.attachments).toContainEqual({ role: 'server', gen: 2 });
  });
});

describe('connId wrap never collides with a live device', () => {
  it('after 4294967295 the next id skips ids still held by open devices', async () => {
    const id = freshServerId();
    const s = (await connectServer(id)).c!;
    s.ws.send(JSON.stringify({ op: 'pair', until: nowSec() + 60 }));
    const stub = env.RELAY.get(env.RELAY.idFromName(id));
    const seed = (n: number) => runInDurableObject(stub, async (_r, st) => st.storage.put('nextConnId', n));

    // Wait for the pairing window, then put live devices on ids 0 and 1.
    await expect.poll(async () => (await runInDurableObject(stub, async (_r, st) => st.storage.get('pairUntil'))) !== undefined).toBe(true);
    await seed(0);
    const a = (await connectDevice(id, dev(1))).c!;
    const b = (await connectDevice(id, dev(2))).c!;
    const ids = [(await s.nextJson()).conn, (await s.nextJson()).conn];
    expect(ids).toEqual([0, 1]);

    await seed(4294967295);
    const c = (await connectDevice(id, dev(3))).c!;
    const d = (await connectDevice(id, dev(4))).c!;
    const more = [(await s.nextJson()).conn, (await s.nextJson()).conn];
    expect(more[0]).toBe(4294967295);
    expect(more[1]).toBe(2); // 0 and 1 are still open
    expect(new Set([...ids, ...more]).size).toBe(4);

    // A frame for the new id reaches only that device.
    s.ws.send(frameToServer(more[1] as number, new Uint8Array([9])));
    expect([...new Uint8Array((await d.next()) as ArrayBuffer)]).toEqual([9]);
    expect(a.inbox.length).toBe(0);
    expect(b.inbox.length).toBe(0);
    expect(c.inbox.length).toBe(0);
  });
});

describe('control text size', () => {
  it('a control message over the cap closes the server with 1009 and is not applied', async () => {
    const id = freshServerId();
    const s = (await connectServer(id)).c!;
    const padded = JSON.stringify({ op: 'allow', devices: [dev(1)] }).replace('{', '{' + ' '.repeat(9000));
    s.ws.send(padded);
    expect((await s.waitClosed()).code).toBe(1009);
    const stub = env.RELAY.get(env.RELAY.idFromName(id));
    expect(await runInDurableObject(stub, async (_r, st) => st.storage.get('allow'))).toBeUndefined();
  });

  it('a full 100-entry allow list still fits under the cap', async () => {
    const id = freshServerId();
    const s = (await connectServer(id)).c!;
    const devices = Array.from({ length: 100 }, (_, i) => dev(500 + i));
    s.ws.send(JSON.stringify({ op: 'allow', devices }));
    await expect.poll(async () => (await connectDevice(id, dev(599))).res.status).toBe(101);
    expect(s.closed).toBeNull();
  });
});

describe('concurrent device admission', () => {
  it('12 device upgrades fired at once: exactly 8 are accepted, the rest 429, every connId unique', async () => {
    const id = freshServerId();
    const s = (await connectServer(id)).c!;
    s.ws.send(JSON.stringify({ op: 'pair', until: nowSec() + 60 }));
    const stub = env.RELAY.get(env.RELAY.idFromName(id));
    await expect.poll(async () => (await runInDurableObject(stub, async (_r, st) => st.storage.get('pairUntil'))) !== undefined).toBe(true);

    const results = await Promise.all(Array.from({ length: 12 }, (_, i) => connectDevice(id, dev(100 + i))));
    const statuses = results.map((r) => r.res.status);
    expect(statuses.filter((x) => x === 101).length).toBe(8);
    expect(statuses.filter((x) => x === 429).length).toBe(4);

    const opens: number[] = [];
    for (let i = 0; i < 8; i++) opens.push((await s.nextJson()).conn as number);
    expect(new Set(opens).size).toBe(8);
    const attached = await runInDurableObject(stub, async (_r, st) =>
      st.getWebSockets('device').map((w) => (w.deserializeAttachment() as { connId: number }).connId),
    );
    expect(attached.length).toBe(8);
    expect(new Set(attached).size).toBe(8);
    expect([...attached].sort((x, y) => x - y)).toEqual([...opens].sort((x, y) => x - y));
  });
});
