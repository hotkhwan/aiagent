// The relay test client: pair (IKpsk2), reconnect (IK), GET /me and /snapshot through the relay.
// TEST PATH ONLY (gate G1): off by default, no real customer data, GET of two routes, no mutation.
// Nothing here logs, and no secret (ticket, token, private key) is placed in state, errors or the DOM.
import { createDevice, RelayError, mux } from './relay.mjs';
import { generateStaticKey, wrapStaticKey, requireX25519 } from './webcrypto.mjs';
import { parsePairLink } from './link.mjs';
import { openChannel } from './channel.mjs';
import { createMuxClient } from './muxclient.mjs';

export const ROUTES = Object.freeze(['/me', '/snapshot']); // the relay's allowlist (A5); the client asks for no other
const PAIR_M1 = Uint8Array.of(0x01, 0x01);
const hasPrefix = (b, p) => b.length > p.length && p.every((x, i) => b[i] === x);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// State: unsupported | not_paired | pairing | sas | connecting | connected | revoked | failed
export function createRelayClient({ store, WebSocketImpl = globalThis.WebSocket, subtle = globalThis.crypto?.subtle, onState = () => {}, sasWaitMs = 6 * 60 * 1000, connectRetries = 1, pairTries = 20 } = {}) {
  let state = 'not_paired';
  let detail = { class: '', sas: '' };
  let mc = null;
  let rec = null; // the loaded pairing (token in memory only while connected)
  const set = (s, d = {}) => {
    state = s;
    detail = { class: d.class || '', sas: d.sas || '' };
    onState({ state, ...detail });
  };
  const failed = (e, s = 'failed') => {
    set(s, { class: e?.class || 'failed' });
    return e;
  };

  async function supported() {
    try {
      await requireX25519(subtle);
      return true;
    } catch (e) {
      set('unsupported', { class: e.class });
      return false;
    }
  }

  async function dialWithRetry(device, rec2, tries, wait = 500) {
    let last;
    for (let i = 0; i < tries; i++) {
      try {
        return await openChannel(rec2.relayUrl, rec2.serverId, device.hash, WebSocketImpl);
      } catch (e) {
        last = e;
        if (i + 1 < tries) await sleep(wait);
      }
    }
    throw last;
  }

  // init: decide the first state from storage and the browser.
  async function init() {
    if (!(await supported())) return state;
    rec = await store.load();
    set(rec ? 'connecting' : 'not_paired'); // paired: connect() is the next step
    return state;
  }

  async function pair(linkText, { onSas = () => {} } = {}) {
    let ch;
    try {
      if (!(await supported())) throw new RelayError('unsupported_browser', 'unsupported');
      const link = parsePairLink(linkText);
      set('pairing');
      const key = await generateStaticKey(subtle);
      const dev = createDevice({ staticKey: key, serverId: link.serverId, serverPublic: link.serverPublic, serverSigningPublic: link.serverSigningPublic });
      ch = await dialWithRetry(dev, { relayUrl: link.relayUrl, serverId: link.serverId }, pairTries);
      const st = await dev.startPairing(link.secret);
      const m1 = new Uint8Array(PAIR_M1.length + st.message1.length);
      m1.set(PAIR_M1);
      m1.set(st.message1, PAIR_M1.length);
      ch.send(m1);
      const m2 = await ch.recv();
      if (!hasPrefix(m2, [0x01, 0x02])) throw new RelayError('handshake', 'relay: unexpected pairing answer');
      const r = await st.finish(m2.subarray(2)).catch(() => {
        throw new RelayError('handshake', 'relay: pairing handshake failed (wrong or used code)');
      }).finally(() => link.secret.fill(0)); // the ticket is needed until the handshake ends
      ch.send(r.confirmFrame);
      set('sas', { sas: r.sas });
      onSas(r.sas);
      // the owner types the digits at the server; the token comes back as the first Noise frame
      const frame = await ch.recv(sasWaitMs);
      const reply = JSON.parse(new TextDecoder().decode(r.session.open(frame)));
      ch.close();
      if (!reply || reply.ok !== true || typeof reply.token !== 'string' || !reply.token) throw new RelayError('refused', 'relay: the server did not confirm the pairing');
      await store.save({ pair: key.pair, token: reply.token, deviceId: String(reply.deviceId || ''), serverId: link.serverId, serverPublic: link.serverPublic, serverSigningPublic: link.serverSigningPublic, relayUrl: link.relayUrl });
      reply.token = '';
      rec = await store.load();
      return await connect({ tries: 20 });
    } catch (e) {
      try { ch?.close(); } catch {}
      const err = e instanceof RelayError ? e : new RelayError('failed', 'relay: pairing failed');
      throw failed(err, err.class === 'unsupported_browser' ? 'unsupported' : 'failed');
    }
  }

  async function connect({ tries = connectRetries } = {}) {
    try {
      if (!(await supported())) throw new RelayError('unsupported_browser', 'unsupported');
      rec = await store.load(); // always from storage: a wiped record must stop the client
      if (!rec) {
        mc?.close();
        mc = null;
        set('not_paired');
        throw new RelayError('not_paired', 'relay: this browser is not paired');
      }
      set('connecting');
      const key = await wrapStaticKey(rec.pair, subtle);
      const dev = createDevice({ staticKey: key, serverId: rec.serverId, serverPublic: rec.serverPublic, serverSigningPublic: rec.serverSigningPublic });
      const ch = await dialWithRetry(dev, rec, tries);
      try {
        const st = await dev.startReconnect();
        ch.send(st.message1);
        const session = await st.finish(await ch.recv());
        mc = createMuxClient(session, ch);
      } catch (e) {
        ch.close();
        throw e;
      }
      set('connected');
      return state;
    } catch (e) {
      if (e?.class === 'not_paired') throw e;
      if (e?.class === 'unsupported_browser') throw failed(e, 'unsupported');
      // a refused or dropped IK is what a revoked device sees; a browser cannot tell that from a relay outage
      throw failed(e instanceof RelayError ? e : new RelayError('failed', 'relay: connect failed'), e?.class === 'connect' || e?.class === 'closed' || e?.class === 'timeout' ? 'revoked' : 'failed');
    }
  }

  // get: one allowlisted GET through the relay with the token inside the Noise frame.
  async function get(path) {
    if (!ROUTES.includes(path)) throw new RelayError('route', 'relay: this test client only reads /me and /snapshot');
    rec = await store.load();
    if (!rec) {
      mc?.close();
      mc = null;
      set('not_paired');
      throw new RelayError('not_paired', 'relay: this browser is not paired');
    }
    if (!mc || mc.dead) await connect();
    let res;
    try {
      res = await mc.get(path, { 'X-Aiagent-Token': rec.token });
    } catch (e) {
      mc = null;
      throw failed(e instanceof RelayError ? e : new RelayError('failed', 'relay: request failed'), 'revoked');
    }
    if (res.status === 401 || res.status === 403 || res.status === 404) {
      set('revoked', { class: 'status_' + res.status });
      throw new RelayError('revoked', `relay: the server answered ${res.status}`);
    }
    set('connected');
    let json = null;
    try { json = JSON.parse(new TextDecoder().decode(res.body)); } catch {}
    return { status: res.status, json };
  }

  async function forget() {
    mc?.close();
    mc = null;
    rec = null;
    await store.wipe();
    set('not_paired');
  }

  return { init, pair, connect, get, forget, close: () => { mc?.close(); mc = null; }, get state() { return state; }, get detail() { return detail; } };
}
