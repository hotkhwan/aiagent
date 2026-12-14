# V6 relay slices V2 and W2: the browser Noise client behind "Relay (test)"

Status: branch `feat/relay-w2` (from main 17022ca, v1.32.26). Test path only. AI-assisted work, **AI-assisted review,
not an independent cryptographic audit**. Gates G1 to G3 are unchanged: the relay is off by default
(`--relay-noise`), the switch is off by default, test data only, no mutation route over the relay (the client can
only ask for `GET /me` and `GET /snapshot`), no production Worker, no token or credential file used, only
`wrangler dev --local`. No iOS or app change. No version bump.

## What exists

| Piece | Where |
|---|---|
| Noise IK / IKpsk2 state machine, relay ids, SAS, DATA wire, mux codec, non-extractable X25519 key (moved from the W1 spike, ADR 0004 decision W-B) | `web/relay/src/noise.mjs`, `relay.mjs`, `webcrypto.mjs` |
| Pairing link parser (fragment only), IndexedDB store, WebSocket channel, mux client (one GET at a time, window credit, PING/PONG), the client itself | `web/relay/src/link.mjs`, `store.mjs`, `channel.mjs`, `muxclient.mjs`, `client.mjs` |
| Shipped bundle (one classic IIFE, 62.7 KB min, about 23.6 KB gzip, noble 2.4.0), built by `web/relay/build.mjs` | `web/relay/relay-client.js` (committed) |
| The panel (plain DOM) and the switch | `web/relay/relay-ui.js`, `web/app.js` (Help menu, section "Relay (test)"), `web/styles.css` |
| V2: vector harness on the client, 68/68 | `web/relay/vectors.test.mjs`, `web/relay/test/harness.mjs` |
| Test-only code (server role, fixed ephemeral keys, fake relay) | `web/relay/test/` (never in the bundle; a test greps the bundle for it) |
| Routes and CSP | `GET /aiagent/relay/relay-client.js`, `/relay-ui.js` (no token, like `app.js`); `Service.RelayTestOrigin` |

### The switch

Help menu, row "Relay (test)" (a `role=switch`). Off by default; stored per user in this browser as
`localStorage['aiagentRelayTest:<name>']`. While it is off nothing of the client is fetched or defined (browser
test checks it). Turning it on loads the two scripts and opens the panel; with it on, a pairing link opened as the
page's own fragment starts the panel by itself.

### CSP

The page CSP is `connect-src 'self'`. A WebSocket to the relay is another origin, so the CSP gains exactly one
origin, `Service.RelayTestOrigin`, which `cmd/aiagent` sets from `--relay-url` only when `--relay-noise` is on
(`ws://`/`wss://`, from the URL's host). With the relay off the header is byte for byte what it was (test
`TestRelayTestOriginExtendsOnlyConnectSrc`). No `'unsafe-inline'`, no `'wasm-unsafe-eval'`, no scheme-wide `wss:`.
Consequence to know: the web client can only reach the relay the serving aiagent itself is configured with.
SRI is not added (scripts are same-origin, served by the same binary; a dedicated client origin with SRI is the
plan 5.2 hardening and is not done).

### Pairing link layout (a W2 assumption)

Phase 0 owns the final layout and has not delivered it. W2 reads this fragment (all of it after `#`, never sent
to a server, removed from the address bar by `history.replaceState` as soon as it is read):

```
https://www.joinanny.com/pair#v=1&s=<serverId>&k=<base64url, 64 bytes: X25519 public || Ed25519 public>&t=<pair_ ticket>&r=<relay URL>
```

The device recomputes `serverId` from both public keys and refuses a mismatch (vector
`identity/serverId_mismatch_refused`). `r` must be `wss://`, or `ws://` only to a loopback host; no path, query or
credentials. **No server code emits this link yet**: today `POST /connect/pair` returns the ticket for the phone
QR. The browser test builds the link itself from the server identity. A server-side "web link" is a follow-up.

### Flow

1. `parsePairLink`; `requireX25519()` (a browser without X25519 in WebCrypto is refused, no fallback).
2. A non-extractable X25519 key is generated; the WebSocket dials `/v0/device/<serverId>` offering
   `aiagent.relay.v1` and `aiagent.device.<hash>`; the device sends `01 01 || IKpsk2 message 1` (the ticket is the psk).
3. `01 02 || message 2` comes back; the device finishes, shows the 6-digit SAS, sends the key-confirmation frame.
4. The owner types the digits at `POST /aiagent/api/connect/pair/confirm`; the token comes back as the first
   Noise frame `{"ok":true,"token":...}`.
5. The device key (a `CryptoKey`, stored as such) and one record encrypted with a non-extractable AES-GCM key
   (token, device id, server pins, relay URL; AAD fixed) go to IndexedDB `aiagent-relay-test`. Both or neither.
6. Reconnect: IK from the stored key. `GET /me` and `/snapshot` carry `X-Aiagent-Token` inside the Noise frame.
   Every call reloads the record from storage first, so a wiped store stops the client.
7. A closed or refused connection, a mux error, or a 401/403/404 answer sets the state `revoked` ("Revoked or
   cannot connect") with an alert; a browser cannot tell a revoked device from a down relay (a refused upgrade is
   an opaque error event), so the message says both.

States in the panel: not paired, pairing, waiting for the owner (the 6 digits), connected, revoked or cannot connect,
failed, unsupported browser. Strings are in en, th, ja, ru, zh; **ja, ru and zh are machine translation** (like the
rest of those tables).

## Decisions taken

- **Vendored as a committed bundle, not as modules.** The page is plain embedded JS with a strict CSP; noble's files
  import each other by bare name. One esbuild IIFE (`relay-client.js`) is committed; a test fails when it differs
  from what `build.mjs` makes from `src/` (CI runs `npm ci --ignore-scripts` then `npm test`). esbuild is 0.28.1,
  the version the Worker already uses; noble stays 2.4.0 (ADR 0004 condition 3).
- **The spike stays as the record**; `web/relay/src` is a copy with the changes below, not a move.
- **`testEphemeral` removed from the shipped API** (ADR 0004). Fixed ephemeral keys exist only through
  `makeInitiator(randomSecretKey)` (called by `test/candidate.mjs`); the responder role moved to
  `test/noise-responder.mjs`. The bundle's only global is a frozen `AiagentRelay` with six functions; a test checks
  that the bundle contains none of `testEphemeral`, `responderIK`, `createTestServer`.
- **The device key is only a non-extractable `CryptoKey`.** It cannot be wrapped by AES-GCM (wrapping needs an
  extractable key), so the AES-GCM key wraps the token and pins. Honest limit: the AES-GCM key is in the same
  origin storage; this protects a copied record or a raw database dump, not script running in the page.
- **One request at a time** in the mux client (a queue); streams, windows (credit returned as data is consumed),
  PING/PONG are handled; 4 MiB response cap; 30 s response timeout then CANCEL. No SSE (that is W3).
- **No auto-retry of a failed pairing**; dial retries (20 x 500 ms) only cover the Worker learning the pair window or allow list.
- The 6-digit code and status are shown; the ticket, token and keys are never put in the DOM, logs or URL.

## Tests

| Test | What |
|---|---|
| `node --test web/relay/vectors.test.mjs` (V2) | 68/68 results of `internal/relaycrypto/testdata/vectors.json` on the shipped client code, plus harness self-tests (a one-byte difference, a wrong handshake byte, a lax decoder must fail by name) |
| `web/relay/test/client.test.mjs` | client against a fake relay on the real wire: pair + SAS + store + `/snapshot` + `/me`; no clear token in the store or on the wire; reconnect after reload; revoke; wrong ticket; wrong digits; used link; wiped store; forget; route allowlist; no-X25519 refusal; tampered server frame |
| `web/relay/test/link-bundle.test.mjs` | link parsing and refusal (no echo of the link), fragment removal, committed bundle is current, no test hooks in the bundle, no storage/console use in sources |
| `go test ./web` -> `TestRelayClientNodeTests`, `TestRelayClientIsEmbeddedAndOnlyLoadedBySwitch`, `TestRelayUIIsCSPSafeAndTranslated` | runs the node tests (fails when node or `web/relay/node_modules` is missing and `AIAGENT_REQUIRE_WRANGLER=1`), embed list, index.html never names the client, CSP-safe UI, strings in all tables |
| `internal/world` `TestRelayTestOriginExtendsOnlyConnectSrc`, `cmd/aiagent` `TestRelayTestOrigin`; allowlist tests extended with the two new static files | CSP and routes |
| `go test -tags browser -run InBrowser ./internal/relayclient` -> `TestRelayTestClientInBrowser` | headless Chrome, the real page and world app, real `wrangler dev --local`, Go server as `--relay-noise`: off by default; switch loads the client; wrong ticket fails and stores nothing; wrong digits refused; good pairing (pasted link) then `/snapshot` (has `version`) and `/me`; no secret in URL, cookie, localStorage, sessionStorage, DOM, console; device key non-extractable; reload reconnects with IK; forget then the used link is refused; link as page fragment is removed from the address bar and pairs; revoke at the server then the next call fails with an alert; IndexedDB deleted then the next call says not paired |

Screenshots (360, 768, 1280 px; local, not committed) were taken by the browser test with `RELAY_W2_SHOTS=<dir>`.

## NOT verified, and limits

- **Never on a real Worker**, never over the internet, never on a phone, **never in Safari or Firefox**. Only headless
  Chrome 159-class and Node 24 (WebCrypto X25519). Whether other browsers have non-extractable X25519 in WebCrypto
  is unchecked; they are refused if they do not.
- **The JavaScript Noise implementation has not been independently audited** and is a second implementation next to Go's.
  Only the vectors, the fake relay and the live Go server say it interoperates. The condition "more than one
  positive IKpsk2 vector in `vectors.json`" (ADR 0004 condition 2) is **not done**: the Go generator was not touched,
  so one vector still carries the whole pairing path (the W1 mutation check). Condition 4 (JS Noise in the review pack
  before G1) is still open: no review page was filed here.
- **Replay and tamper**: replay of a DATA frame, a flipped byte and wrong-direction frames are vector cases and a
  node test (tampered frame closes the session). A replayed IKpsk2 message 1 is covered by the Go side (A3); in the
  browser the replay case is "the same link a second time", which the server refuses.
- **No server-emitted pairing link and no phase 0 layout** (see above). The panel takes a pasted link or a page fragment.
- The server's idle limit gives the owner about 5 minutes after the device's confirm frame; the client waits 6 minutes then fails.
- The web client reaches only the relay the serving aiagent is configured with (CSP). Browser WebSocket errors are
  opaque, so "revoked" and "relay down" look the same.
- Timing and key wiping in JavaScript are best effort (ADR 0004). Web-served JavaScript is trusted code.
- `npm audit` was not run on `web/relay` in this slice (the lock is the spike's, plus esbuild 0.28.1).
- The CI step runs `npm test` in `web/relay`; the browser test is run by hand (`-tags browser`, needs Chrome), not in CI.
