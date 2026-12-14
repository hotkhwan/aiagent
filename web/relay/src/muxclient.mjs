// The client end of the mux over one Noise session: one request at a time (GET only), with the
// receive window credited as data is consumed and PING answered. Streams, windows and limits follow
// docs/V6_RELAY_PHASE1.md 4.3 and internal/relaymux. The response head is the JSON {status, ...}.
import { mux, Kind, FLAG_END_STREAM, RelayError } from './relay.mjs';

const MAX_RESPONSE = 4 * 1024 * 1024;
const u32 = (n) => Uint8Array.of(n >>> 24, (n >>> 16) & 255, (n >>> 8) & 255, n & 255);
const enc = new TextEncoder();
const dec = new TextDecoder();

export function createMuxClient(session, channel, { responseTimeoutMs = 30000 } = {}) {
  let nextStream = 1;
  let dead = null;
  let inflight = null; // {streamId, status, chunks, size, res, rej, timer}
  let chain = Promise.resolve();

  const send = (frame) => channel.send(session.sealData(mux.encode(frame)));
  const die = (e) => {
    if (dead) return;
    dead = e;
    session.close();
    channel.close();
    if (inflight) { clearTimeout(inflight.timer); inflight.rej(e); inflight = null; }
  };

  (async () => {
    try {
      for (;;) {
        const f = mux.decode(session.openData(await channel.recv(24 * 3600 * 1000)));
        if (f.kind === Kind.PING) send({ kind: Kind.PONG, streamId: 0, body: f.body });
        else if (f.kind === Kind.PONG || f.kind === Kind.WINDOW_UPDATE) continue;
        else if (f.kind === Kind.ERROR && f.streamId === 0) throw new RelayError('server_error', 'relay: the server ended the session');
        else if (inflight && f.streamId === inflight.streamId) onStreamFrame(f);
      }
    } catch (e) {
      die(e instanceof RelayError ? e : new RelayError('closed', 'relay: connection closed'));
    }
  })();

  function onStreamFrame(f) {
    const r = inflight;
    if (f.kind === Kind.HEADERS) {
      try { r.status = JSON.parse(dec.decode(f.body)).status; } catch { return die(new RelayError('bad_response', 'relay: bad response head')); }
      if (!Number.isInteger(r.status)) return die(new RelayError('bad_response', 'relay: bad response head'));
    } else if (f.kind === Kind.DATA) {
      r.size += f.body.length;
      if (r.size > MAX_RESPONSE) return die(new RelayError('oversize', 'relay: response too large'));
      r.chunks.push(f.body.slice());
      if (f.body.length && !(f.flags & FLAG_END_STREAM)) {
        send({ kind: Kind.WINDOW_UPDATE, streamId: 0, body: u32(f.body.length) });
        send({ kind: Kind.WINDOW_UPDATE, streamId: r.streamId, body: u32(f.body.length) });
      }
    } else if (f.kind === Kind.CANCEL || f.kind === Kind.ERROR) {
      clearTimeout(r.timer);
      inflight = null;
      return r.rej(new RelayError('stream_error', 'relay: the server ended the request'));
    }
    if (f.flags & FLAG_END_STREAM && (f.kind === Kind.HEADERS || f.kind === Kind.DATA)) {
      clearTimeout(r.timer);
      inflight = null;
      if (r.status === undefined) return r.rej(new RelayError('bad_response', 'relay: response without a head'));
      const body = new Uint8Array(r.size);
      let o = 0;
      for (const c of r.chunks) { body.set(c, o); o += c.length; }
      r.res({ status: r.status, body });
    }
  }

  // get sends one GET and resolves {status, body: Uint8Array}. headers carry the X-Aiagent-Token.
  const get = (path, headers) => {
    const run = () =>
      new Promise((res, rej) => {
        if (dead) return rej(dead);
        const streamId = nextStream;
        nextStream += 2;
        const timer = setTimeout(() => {
          try { send({ kind: Kind.CANCEL, streamId }); } catch {}
          inflight = null;
          rej(new RelayError('timeout', 'relay: no answer in time'));
        }, responseTimeoutMs);
        inflight = { streamId, status: undefined, chunks: [], size: 0, res, rej, timer };
        try {
          send({ kind: Kind.HEADERS, streamId, flags: FLAG_END_STREAM, body: enc.encode(JSON.stringify({ method: 'GET', path, headers })) });
        } catch (e) {
          clearTimeout(timer);
          inflight = null;
          rej(e instanceof RelayError ? e : new RelayError('closed', 'relay: connection closed'));
        }
      });
    const p = chain.then(run, run);
    chain = p.catch(() => {});
    return p;
  };
  return { get, close: () => die(new RelayError('closed', 'relay: connection closed')), get dead() { return dead; } };
}
