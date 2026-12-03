import { describe, expect, it } from 'vitest';
import {
  MAX_ALLOW,
  MAX_FRAME,
  MAX_PAIR_SECONDS,
  parseAttachment,
  parseControl,
  parseServerFrame,
  prefixFrame,
  routeRequest,
} from '../src/proto';

const SID = 'a'.repeat(26);
const HASH = 'f'.repeat(64);

describe('routeRequest', () => {
  it('accepts the two documented routes', () => {
    expect(routeRequest('GET', new URL(`https://x/v0/server/${SID}`))).toEqual({ kind: 'server', serverId: SID });
    expect(routeRequest('GET', new URL(`https://x/v0/device/${SID}?device=${HASH}`))).toEqual({
      kind: 'device',
      serverId: SID,
      device: HASH,
    });
  });
  it.each([
    ['POST', `/v0/server/${SID}`],
    ['GET', `/v0/server/${'a'.repeat(25)}`],
    ['GET', `/v0/server/${'a'.repeat(27)}`],
    ['GET', `/v0/server/${'A'.repeat(26)}`],
    ['GET', `/v0/server/${'1'.repeat(26)}`], // 1 is not base32 [a-z2-7]
    ['GET', `/v0/server/${SID}/extra`],
    ['GET', `/v0/server/${SID}/`],
    ['GET', `/v0/device/${SID}`],
    ['GET', `/v0/device/${SID}?device=${'F'.repeat(64)}`],
    ['GET', `/v0/device/${SID}?device=${'f'.repeat(63)}`],
    ['GET', `/v1/server/${SID}`],
    ['GET', '/'],
  ])('rejects %s %s', (method, path) => {
    expect(routeRequest(method, new URL('https://x' + path))).toBeNull();
  });
});

describe('framing', () => {
  it('prefixes a 4-byte big-endian connId and parses it back', () => {
    const f = prefixFrame(0x01020304, new Uint8Array([9, 8, 7]).buffer);
    expect([...new Uint8Array(f)]).toEqual([1, 2, 3, 4, 9, 8, 7]);
    const p = parseServerFrame(f)!;
    expect(p.connId).toBe(0x01020304);
    expect([...new Uint8Array(p.payload)]).toEqual([9, 8, 7]);
  });
  it('handles connId above 2^31', () => {
    const p = parseServerFrame(prefixFrame(0xffffffff, new ArrayBuffer(0)))!;
    expect(p.connId).toBe(0xffffffff);
  });
  it('drops frames shorter than 4 bytes', () => {
    expect(parseServerFrame(new ArrayBuffer(3))).toBeNull();
  });
  it('limits are the contract values', () => {
    expect(MAX_FRAME).toBe(65536);
    expect(MAX_ALLOW).toBe(100);
    expect(MAX_PAIR_SECONDS).toBe(600);
  });
});

describe('parseControl', () => {
  const now = 1_000_000;
  it('allow: replaces list, dedupes, caps at 100', () => {
    expect(parseControl(JSON.stringify({ op: 'allow', devices: [HASH, HASH] }), now)).toEqual({ op: 'allow', devices: [HASH] });
    const many = Array.from({ length: 100 }, (_, i) => i.toString(16).padStart(64, '0'));
    expect(parseControl(JSON.stringify({ op: 'allow', devices: many }), now)).toMatchObject({ op: 'allow' });
    const tooMany = [...many, 'e'.repeat(64)];
    expect(parseControl(JSON.stringify({ op: 'allow', devices: tooMany }), now)).toBeNull();
    expect(parseControl(JSON.stringify({ op: 'allow', devices: ['nothex'] }), now)).toBeNull();
    expect(parseControl(JSON.stringify({ op: 'allow', devices: 'x' }), now)).toBeNull();
  });
  it('pair: until must be an integer at most now+600', () => {
    expect(parseControl(JSON.stringify({ op: 'pair', until: now + 600 }), now)).toEqual({ op: 'pair', until: now + 600 });
    expect(parseControl(JSON.stringify({ op: 'pair', until: now + 601 }), now)).toBeNull();
    expect(parseControl(JSON.stringify({ op: 'pair', until: 1.5 }), now)).toBeNull();
    expect(parseControl(JSON.stringify({ op: 'pair', until: 0 }), now)).toEqual({ op: 'pair', until: 0 });
    expect(parseControl(JSON.stringify({ op: 'pair' }), now)).toBeNull();
  });
  it('close: conn must be a uint32', () => {
    expect(parseControl('{"op":"close","conn":5}', now)).toEqual({ op: 'close', conn: 5 });
    expect(parseControl('{"op":"close","conn":-1}', now)).toBeNull();
    expect(parseControl('{"op":"close","conn":4294967296}', now)).toBeNull();
  });
  it('junk is null', () => {
    expect(parseControl('not json', now)).toBeNull();
    expect(parseControl('{"op":"shell"}', now)).toBeNull();
    expect(parseControl('null', now)).toBeNull();
    expect(parseControl('[]', now)).toBeNull();
  });
});

describe('attachment (hibernation-safe state)', () => {
  it('round-trips through structured clone', () => {
    const a = { role: 'device', connId: 7, device: HASH } as const;
    expect(parseAttachment(structuredClone(a))).toEqual(a);
    expect(parseAttachment(structuredClone({ role: 'server', gen: 3 }))).toEqual({ role: 'server', gen: 3 });
  });
  it('a server attachment without a valid generation is refused (cannot act)', () => {
    expect(parseAttachment({ role: 'server' })).toBeNull();
    expect(parseAttachment({ role: 'server', gen: 0 })).toBeNull();
    expect(parseAttachment({ role: 'server', gen: 1.5 })).toBeNull();
  });
  it('rejects malformed attachments', () => {
    expect(parseAttachment(null)).toBeNull();
    expect(parseAttachment({ role: 'device', connId: -1, device: HASH })).toBeNull();
    expect(parseAttachment({ role: 'device', connId: 1, device: 'x' })).toBeNull();
    expect(parseAttachment({ role: 'root' })).toBeNull();
  });
});
