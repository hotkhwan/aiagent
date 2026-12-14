# V6 relay slice "pairlink": the server makes the pairing link, the owner's page takes the 6 digits

Status: branch `feat/relay-pairlink` (from main 8e40cee, v1.32.28). Test path only. **AI-assisted work and AI-assisted
review, not an independent cryptographic audit.** Gates G1 to G3 unchanged: `--relay-noise` stays default off, test
data only, no mutation route over the relay, no production Worker, only `wrangler dev --local`. No iOS or app change:
the phone app does not get relay pairing here; the browser client of W2 is the consumer. No version bump.

## What exists

| Piece | Where |
|---|---|
| Canonical encoder `PairLinkFragment` and origin check `PairLinkRelayOrigin` | `internal/relaycrypto/pairlink.go`, `Server.PublicKeys` in `handshake.go` |
| Shared known answers (5 valid, 20 encoder refusals, 14 parser refusals) | `internal/relaycrypto/testdata/pairlink.json`; read by `internal/relaycrypto/pairlink_test.go` (Go) and `web/relay/test/pairlink-vectors.test.mjs` (the shipped JS parser) |
| `PairGate.PairLink` (keys of the server's own identity) and the optional `world.RelayPairLinker` | `internal/relayclient/pairing.go`, `internal/world/pair_relay.go` |
| `relayLink` and `relayQr` in the `POST /connect/pair` answer | `internal/world/pair.go` (`addRelayLink`) |
| Owner UI (link, QR, "test only", the 6-digit step) | `web/app.js` (`relayOwnerBox`, section "Relay (test)"), `web/styles.css`, strings in `web/i18n*.js` |
| Browser test | `internal/relayclient/browser_pairlink_test.go` (`-tags browser`) |

## The link

```
<page origin>/#v=1&s=<serverId>&k=<base64url(X25519 pub || Ed25519 pub)>&t=<pair_ ticket>&r=<relay origin>
```

Fixed field order, no percent-encoding, no padding. Sizes: `s` 26, `k` 86, `t` 48 characters, `r` is the relay origin
(about 20 to 40), so the fragment is about 190 to 230 characters (198 for a plain `wss://host`); the whole link
with a page origin is about 230 to 260, well under the parser's 2048 and a QR at level M. The server id is
derived from both keys inside the encoder, so a link cannot name another server than its keys. The ticket is the only
secret; the link never carries the root, a user or a device token (a test checks it). Errors never repeat the link.

Encoder rules (the same in `PairLinkRelayOrigin`): `wss://host[:port]`, or `ws://` only to `localhost`, `127.0.0.1`,
`::1`; lowercase DNS name, IPv4 or bracketed IPv6; port 1 to 65535 without leading zero; no path (not even `/`), query,
fragment or credentials; no `;`, `,`, quotes, spaces or `*`. The same origin is the one `--relay-url` puts in the CSP
(`relayTestOrigin`, which validates; an empty result means no link). Known gap: `relayTestOrigin` lets an upper-case
host through to the CSP, the link encoder refuses it, so such a configuration gives a CSP entry and no link.

### Who gets it

Only the response of `POST /connect/pair` to an **admin page** that asked for the ticket (the creator). It is never
returned again (cancel, the device list and every other route are tested to carry none) and a second ticket has its
own link. A user page gets none (a user cannot confirm the digits, which is admin only). `POST /tokens/<id>/pair` (an
admin issuing a code for a user) does not return a link. With the flag off (no `RelayPairing`), no relay origin, a
`RelayPairing` that cannot build links, or an encoder refusal, the answer has exactly the four fields of before
(`TestRelayLinkIsInTheIssueAnswerOnlyWhenTheRelayIsOn`); an encoder refusal never breaks the phone's code.

Lifetime: the link is the ticket, so it lives as long as the ticket: 10 minutes, once. "New code", closing the dialog
or a redeem cancels it (the relay's pair window closes with it).

## Decisions

1. **Link host = the page's own origin, not `www.joinanny.com`.** I fetched the live `https://www.joinanny.com/pair`
   (2026-12-14): its script `parseFragment` accepts only `c` and `u` (the `aiagent://pair` phone link), caps the
   fragment at 300 characters and answers "unknown parameter" for `v`, `s`, `k`, `t`, `r`. So that page does **not**
   handle this link and was not changed (it is another repository's job). The aiagent web reads a fragment
   `v=1...t=pair_...` at load (W2), removes it from the address bar and shows it for a click. The origin is the one
   the page already sends for the phone QR (`location.origin`, https or loopback http), validated by the same code.
   The owner confirmed the fragment format, not the host; if the owner wants `joinanny.com/pair` to host the link,
   that page needs a new parser first (owner decision below).
2. **The receiving browser must be signed in** to that aiagent page and have "Relay (test)" on (the W2 behaviour: the
   switch is per user, the panel waits for a click). A browser with no login cannot use the link.
3. **Admin pages only**, because only an admin can confirm the digits.
4. **One try.** The server answers every refusal (wrong digits, expired ticket, no pairing waiting) with the same
   generic 404 `AIAGENT_PAIR_INVALID`, on purpose (A3: no oracle), and a wrong try ends that pairing. So the page
   cannot say "N tries remain": there is exactly one try per code, and it says so. It knows one reason by itself
   (the ticket's clock ran out) and says "expired" without sending anything.
5. **The digits.** The input has `autocomplete=off`, is read once at submit, emptied in a `finally`, dropped on dialog
   close and on sign-out/switch off (`clearRelayOwner`); never in `st`, storage, URL, DOM text or console (the browser
   test checks all of them after typing).

## Tests (what ran)

See the report of the run for exact results. Names:

- Go: `TestPairLinkFragmentKnownAnswers`, `TestPairLinkFragmentRefusals` (relaycrypto);
  `TestPairGateLinkNamesTheServersOwnKeys` (relayclient); `TestRelayLinkIsInTheIssueAnswerOnlyWhenTheRelayIsOn`,
  `TestRelayLinkIsBuiltFromTheTicketOriginAndConfiguredRelay`, `TestRelayLinkRefusedBuildAddsNoFieldAndNeverBreaksTheCode`,
  `TestRelayLinkOnlyForAnAdminPage` (world).
- JS: `web/relay/test/pairlink-vectors.test.mjs` (the shipped parser reads every Go fragment and refuses every bad
  one; expected keys, ticket and id come from the file's hex fields, and the file's fragments were also decoded and
  the server id recomputed by an independent Python check when the file was made).
- `go test ./web` (translations in five languages, CSP-safe UI, node suites).
- Browser: `TestPairLinkInBrowser`: two Chrome instances (own profiles), the real page, the real world app, a real
  `wrangler dev --local` Worker. Owner page: switch off shows no relay step; on shows the link; the second browser
  opens it, confirms, shows the digits, the owner types them in the dialog, the second browser gets `/snapshot`.
  Negative: wrong digits, tampered ticket, tampered key (refused before anything is sent), link used twice, a
  replaced code (old link dead), the owner's page seeing the code expire, digits typed while nobody waits, hygiene.
  A mutation check (the clearing of the input removed) turned the test red.

Screenshots at 360, 768 and 1280 px were taken with `RELAY_PAIRLINK_SHOTS=<dir>` (not committed).

## NOT verified

- **Never on a real Worker**, never over the internet, never on a phone, **never in Safari or Firefox** (only
  headless Chrome and Node).
- The real clock expiry of a ticket (10 minutes) was not waited for in the browser; the owner page's local expiry
  was exercised by moving `Date.now` in the page, and the server's expiry is covered by the A3 tests
  (`TestPairOverRelayExpiredOrClosedWindowIsRefused`).
- A non-admin page was not driven in a browser; the server test covers that no link is sent to a user, and the page
  also hides the step for `role=user`.
- `joinanny.com/pair` does not handle this link (above); a link opened there would be refused.
- The QR of the link was not scanned by a camera; its content is the same string as the text field.
- The idle limit (about 5 minutes after the device's confirm frame, A3 decision 4) is not shown to the owner.
- No review round (Codex, agy) ran on this slice; no review page was filed. The review pack items 4 and 11 of the
  backlog apply (key confusion, web client).
- The CSP and the CDP-driven tests assume the relay URL in `--relay-url` is the one the page may reach.

## Decisions for the owner

1. Keep the link on the aiagent's own origin, or give `joinanny.com/pair` a parser for `v=1&s=&k=&t=&r=` (it would
   then hand over to the aiagent page; today it only knows `c` and `u`).
2. A receiving browser must be signed in. Should a link also work for a first, signed-out browser (pair first, sign in
   never)? That changes what the relay client may store.
3. Show the owner the confirm window (5 minutes after the device's proof) in the dialog.
