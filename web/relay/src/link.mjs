// The pairing link. Layout (W2 assumption: phase 0 owns the final one, docs/V6_RELAY_W2_NOTES.md):
//   https://www.joinanny.com/pair#v=1&s=<serverId>&k=<base64url, 64 bytes: X25519 public || Ed25519 public>&t=<pair_ ticket>&r=<relay URL>
// Everything is in the fragment, which a browser never sends to a server. The ticket is the IKpsk2
// pre-shared key and the only secret in it. Errors never repeat any part of the link.
import { RelayError } from './relay.mjs';

const bad = (why) => {
  throw new RelayError('bad_link', `This pairing link is not valid (${why}).`);
};

function unb64url(s, n) {
  if (!/^[A-Za-z0-9_-]+$/.test(s)) bad('encoding');
  const bin = atob(s.replace(/-/g, '+').replace(/_/g, '/'));
  if (bin.length !== n) bad('length');
  return Uint8Array.from(bin, (c) => c.charCodeAt(0));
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

// hasPairFragment says whether text looks like a pairing fragment, without parsing secrets out of it.
export const hasPairFragment = (hash) => typeof hash === 'string' && /^#?(?:.*&)?v=1(?:&|$)/.test(hash) && /(?:^|[#&])t=pair_/.test(hash);

// parsePairLink takes the whole link, or only its fragment.
export function parsePairLink(input) {
  if (typeof input !== 'string' || input.length > 2048) bad('size');
  const at = input.indexOf('#');
  const frag = at >= 0 ? input.slice(at + 1) : input.trim();
  const q = new URLSearchParams(frag);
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

// takePairFragment reads a pairing fragment off the address bar and removes it from the address bar and
// the history entry at once, so it is not left in the URL, the history list or a later Referer.
export function takePairFragment(loc = globalThis.location, hist = globalThis.history) {
  const hash = loc?.hash || '';
  if (!hasPairFragment(hash)) return null;
  hist.replaceState(null, '', loc.pathname + loc.search);
  return hash;
}
