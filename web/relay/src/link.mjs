// The pairing link. Layout (W2 assumption: phase 0 owns the final one, docs/V6_RELAY_W2_NOTES.md):
//   https://www.joinanny.com/pair#v=1&s=<serverId>&k=<base64url, 64 bytes: X25519 public || Ed25519 public>&t=<pair_ ticket>&r=<relay URL>
// Everything is in the fragment, which a browser never sends to a server. The ticket is the IKpsk2
// pre-shared key and the only secret in it. Errors never repeat any part of the link.
import { RelayError } from './relay.mjs';

const bad = (why) => {
  throw new RelayError('bad_link', `This pairing link is not valid (${why}).`);
};

const B64URL = /^[A-Za-z0-9_-]+$/;
const ALPHA = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';

// unb64url decodes canonical unpadded base64url of exactly n bytes: the unused trailing bits must be zero, so
// one secret has one spelling.
function unb64url(s, n) {
  if (!B64URL.test(s) || s.length !== Math.ceil((n * 8) / 6)) bad('encoding');
  const out = new Uint8Array(n);
  let acc = 0;
  let bits = 0;
  let o = 0;
  for (const ch of s) {
    acc = (acc << 6) | ALPHA.indexOf(ch);
    bits += 6;
    if (bits >= 8) {
      bits -= 8;
      out[o++] = (acc >> bits) & 255;
      acc &= (1 << bits) - 1;
    }
  }
  if (acc !== 0) bad('encoding');
  return out;
}

// relayOrigin accepts wss://, and ws:// only to a loopback host (a local test Worker).
function relayOrigin(raw) {
  let u;
  try {
    u = new URL(raw);
  } catch {
    bad('relay address');
  }
  const loop = ['127.0.0.1', 'localhost', '[::1]'].includes(u.hostname);
  if (!(u.protocol === 'wss:' || (u.protocol === 'ws:' && loop))) bad('relay address');
  if (u.username || u.password || u.search || u.hash || (u.pathname !== '/' && u.pathname !== '')) bad('relay address');
  return u.origin.replace(/^http/, 'ws');
}

// splitLink returns the parameters of a pairing link or fragment. Anything before '#' must be empty or an
// https URL without credentials; duplicate parameters are refused.
function params(input) {
  if (typeof input !== 'string' || input.length > 2048) bad('size');
  const at = input.indexOf('#');
  const prefix = at >= 0 ? input.slice(0, at).trim() : '';
  if (prefix) {
    let u;
    try {
      u = new URL(prefix);
    } catch {
      bad('address');
    }
    if (u.protocol !== 'https:' || u.username || u.password) bad('address');
  }
  const q = new URLSearchParams(at >= 0 ? input.slice(at + 1) : input.trim());
  const seen = new Set();
  for (const k of q.keys()) {
    if (seen.has(k)) bad('duplicate field');
    seen.add(k);
  }
  return q;
}

// parsePairLink takes the whole link, or only its fragment.
export function parsePairLink(input) {
  const q = params(input);
  if (q.get('v') !== '1') bad('version');
  const serverId = q.get('s') || '';
  if (!/^[a-z2-7]{26}$/.test(serverId)) bad('server id');
  const keys = unb64url(q.get('k') || '', 64);
  const t = q.get('t') || '';
  if (!/^pair_[A-Za-z0-9_-]{43}$/.test(t)) bad('ticket');
  return {
    serverId,
    serverPublic: keys.slice(0, 32),
    serverSigningPublic: keys.slice(32),
    secret: unb64url(t.slice(5), 32),
    relayUrl: relayOrigin(q.get('r') || ''),
  };
}

// previewPairLink is what the person is shown before anything is sent: the server id and the relay host. The
// ticket and keys are parsed (to validate the link) and dropped.
export function previewPairLink(input) {
  const l = parsePairLink(input);
  l.secret.fill(0);
  return { serverId: l.serverId, relayHost: new URL(l.relayUrl.replace(/^ws/, 'http')).host };
}
