// Known answers for the pairing link, shared with Go: internal/relaycrypto/testdata/pairlink.json is written for
// the Go encoder (PairLinkFragment) and read here against the shipped parser, so the two cannot drift. The expected
// values are not computed from the parser's own output: keys, ticket and server id come from the file's hex fields.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { parsePairLink, previewPairLink } from '../src/link.mjs';

const path = fileURLToPath(new URL('../../../internal/relaycrypto/testdata/pairlink.json', import.meta.url));
const v = JSON.parse(readFileSync(path, 'utf8'));
const hex = (u8) => Buffer.from(u8).toString('hex');
const b64u = (s) => Buffer.from(s, 'base64url');

test('the vector file has the classes the Go side checks', () => {
  assert.equal(v.version, 1);
  assert.ok(v.valid.length >= 5 && v.parserRefuses.length >= 10 && v.encoderRefuses.length >= 10);
});

for (const c of v.valid) {
  test(`parser reads the Go fragment: ${c.name}`, () => {
    for (const input of [c.fragment, '#' + c.fragment, 'https://aiagent.example.com/#' + c.fragment]) {
      const l = parsePairLink(input);
      assert.equal(l.serverId, c.serverId);
      assert.equal(hex(l.serverPublic), c.x25519);
      assert.equal(hex(l.serverSigningPublic), c.ed25519);
      assert.equal(hex(l.secret), hex(b64u(c.ticket.slice(5))));
      assert.equal(l.relayUrl, c.relayParsed);
    }
    assert.equal(previewPairLink(c.fragment).serverId, c.serverId);
  });
}

for (const c of v.parserRefuses) {
  test(`parser refuses: ${c.name}, and the error repeats nothing of the link`, () => {
    assert.throws(() => parsePairLink(c.fragment), (e) => {
      assert.equal(e.class, 'bad_link');
      const m = String(e.message);
      assert.ok(!m.includes('pair_') && !m.includes(c.fragment.slice(0, 20)));
      return true;
    });
  });
}
