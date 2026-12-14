// Key storage. The device static key is a NON-EXTRACTABLE X25519 CryptoKey kept in IndexedDB as is (it can
// be used, not copied out). The minted token and the server pins are encrypted with a non-extractable
// AES-GCM key (generated once, also kept in IndexedDB) before they are written. Honest limit: the AES-GCM
// key sits in the same origin storage, so this protects against a copied record or a raw dump of the
// database file, NOT against script running in the page (docs/V6_RELAY_PHASE1.md 5.2). Nothing is ever
// put in page-level storage, a cookie or the URL.
import { RelayError } from './relay.mjs';

const AAD = new TextEncoder().encode('aiagent-relay-test-secrets-v1');
const GCM = { name: 'AES-GCM', length: 256 };

// browserBackend is IndexedDB: one database, one object store, values stored by structured clone.
export function browserBackend(idb = globalThis.indexedDB, name = 'aiagent-relay-test') {
  const open = () =>
    new Promise((res, rej) => {
      const r = idb.open(name, 1);
      r.onupgradeneeded = () => r.result.createObjectStore('kv');
      r.onsuccess = () => res(r.result);
      r.onerror = () => rej(new RelayError('storage', 'relay: browser storage is not available'));
      r.onblocked = () => rej(new RelayError('storage', 'relay: browser storage is blocked'));
    });
  const tx = async (mode, fn) => {
    const db = await open();
    try {
      return await new Promise((res, rej) => {
        const t = db.transaction('kv', mode);
        const out = fn(t.objectStore('kv'));
        t.oncomplete = () => res(out.result);
        t.onerror = t.onabort = () => rej(new RelayError('storage', 'relay: browser storage failed'));
      });
    } finally {
      db.close();
    }
  };
  return {
    get: (k) => tx('readonly', (s) => s.get(k)),
    put: (k, v) => tx('readwrite', (s) => s.put(v, k)),
    del: (k) => tx('readwrite', (s) => s.delete(k)),
    clear: () => tx('readwrite', (s) => s.clear()),
  };
}

// memoryBackend is for tests (it stores CryptoKey objects by reference, as a structured clone would).
export function memoryBackend() {
  const m = new Map();
  return { get: async (k) => m.get(k), put: async (k, v) => void m.set(k, v), del: async (k) => void m.delete(k), clear: async () => m.clear(), _map: m };
}

const hex = (b) => Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
const unhex = (s) => Uint8Array.from(s.match(/../g) || [], (h) => parseInt(h, 16));

export function createStore(backend, subtle = globalThis.crypto.subtle) {
  const wrapKey = async () => {
    let k = await backend.get('wrap');
    if (!k) {
      k = await subtle.generateKey(GCM, false, ['encrypt', 'decrypt']); // non-extractable
      await backend.put('wrap', k);
    }
    return k;
  };
  return {
    // save keeps the device key pair and the encrypted record together: both or neither.
    async save({ pair, token, deviceId, serverId, serverPublic, serverSigningPublic, relayUrl }) {
      const k = await wrapKey();
      const iv = crypto.getRandomValues(new Uint8Array(12));
      const plain = new TextEncoder().encode(JSON.stringify({ token, deviceId, serverId, serverPublic: hex(serverPublic), serverSigningPublic: hex(serverSigningPublic), relayUrl }));
      const ct = new Uint8Array(await subtle.encrypt({ name: 'AES-GCM', iv, additionalData: AAD }, k, plain));
      plain.fill(0);
      await backend.put('device', { privateKey: pair.privateKey, publicKey: pair.publicKey });
      await backend.put('secret', { iv, ct });
    },
    // load returns null when nothing is paired. A record that does not decrypt (another wrap key, a
    // tampered record) is treated as wiped, never as a half-working pairing.
    async load() {
      const dev = await backend.get('device');
      const rec = await backend.get('secret');
      const k = await backend.get('wrap');
      if (!dev || !rec || !k) return null;
      try {
        const plain = await subtle.decrypt({ name: 'AES-GCM', iv: rec.iv, additionalData: AAD }, k, rec.ct);
        const o = JSON.parse(new TextDecoder().decode(plain));
        return { pair: dev, token: o.token, deviceId: o.deviceId, serverId: o.serverId, serverPublic: unhex(o.serverPublic), serverSigningPublic: unhex(o.serverSigningPublic), relayUrl: o.relayUrl };
      } catch {
        return null;
      }
    },
    async wipe() {
      await backend.clear();
    },
  };
}
