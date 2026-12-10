# V6 relay slice T1: Noise IK through the real Worker

Status: built on branch `feat/relay-noise-t1` (from v1.32.12 + V6 docs). Server and Worker side only.
Not wired into `cmd/aiagent`, no CLI flag, no app change, no pairing contract change. Gate G1 applies:
test payloads only. AI-assisted work, not an independent cryptographic audit.

## What it is

- `internal/relayclient/noisehandler.go`: `NoiseHandler`, a `relayclient.Handler`. Per relayed connection:
  first payload = Noise IK message 1, answered with message 2; every later payload = one Noise transport
  frame holding one request, answered with one frame holding the response.
- Request (JSON, inside the frame): `{"method":"GET","path":"/snapshot","headers":{"X-Aiagent-Token":"..."}}`.
  Response: `{"status":200,"body":{"test":true,"relay":"noise-t1"}}`.
  200 only if the token equals the configured token (SHA-256 of both, then `subtle.ConstantTimeCompare`;
  an empty configured token never matches), 401 otherwise, 404 for any other path, 405 for a non-GET on
  `/snapshot`, 400 for unparsable JSON. Order: path, method, token.
- Any handshake or frame error returns an error: that one connection is closed (the client sends `close`
  to the Worker). Nothing logs keys, tokens or payloads. The handler imports no `internal/world`, no API,
  no files, no shell.
- Replay memory: SHA-256 of every message 1 seen (4096, FIFO). A repeated M1 is refused before any
  handshake work, so it creates no session and no reply.
- `relayclient.ConnCloser` (optional Handler extension) lets the handler drop per-connection state when
  a connection ends, including when the whole relay connection drops (connIds are only valid inside one
  relay connection, so stale state must not survive a reconnect).
- Test device: `internal/relayclient/testdevice_test.go` (dials `/v0/device/<sid>?device=<hash>`, runs IK
  with `relaycrypto.Device`, seals requests). Recorder wraps both WebSockets and keeps every message in
  both directions, decoded from the WebSocket frame (so WebSocket masking cannot hide plaintext).

## Changes to `internal/relaycrypto` (for the crypto reviewers)

Only one, plus its test:

- `handshake.go`: `func (s *Server) AllowDevice(devicePub []byte) (string, error)`. Adds a 32-byte X25519
  key to the allowlist without pairing (T1 has no pairing); returns the deviceHash. Why: the allowlist map
  is private and pairing is the only other way in. It does no key confirmation: the caller vouches for the
  key. `Revoke` undoes it. No handshake, cipher or key-schedule code was touched.
- `relaycrypto_test.go`: `TestAllowDeviceProvisionsAllowlist` (admits the provisioned key, refuses a
  short key, refuses an unprovisioned device, refuses again after `Revoke`).

Also `internal/relayclient/client.go`: `ConnCloser` hook (called from `drop` and when a relay session
ends). The Worker (`relay/`) is unchanged.

## How to run

```
cd relay && npm ci                                  # once; provides wrangler 4.135.0
go test -race ./internal/relaycrypto ./internal/relayclient
go test -race -run 'E2ENoise|NoiseHandler' -v ./internal/relayclient
```

`TestE2ENoiseSnapshotThroughRelay` starts `relay/node_modules/.bin/wrangler dev --local` on a free
127.0.0.1 port with temp persistence (`--persist-to`, `WRANGLER_SEND_METRICS=false`, no account token) and
kills it at the end. It skips with a reason when node or relay/node_modules is missing, in `-short`, or if
the Worker cannot start in 90 s. It never runs `wrangler deploy` and touches no account resource.
One deviation from the real config, in a temp copy of `relay/wrangler.toml`: the per-IP connection limit is
raised from 20/min to 100000/min (the test opens dozens of sockets from 127.0.0.1; the limit itself is
covered by `relay/test`). The preview Worker run is for the owner.

## Wire, one request (bytes the Worker carries)

Device WebSocket (binary messages, no prefix) and server WebSocket (binary messages, 4-byte big-endian
connId prefix; text messages are relay control JSON).

1. Server -> Worker (text): `{"op":"allow","devices":["<deviceHash>",...]}` (plaintext, relay-level allowlist).
2. Device -> Worker: GET `/v0/device/<serverId>?device=<deviceHash>` (WebSocket upgrade; hash visible).
3. Worker -> Server (text): `{"op":"open","conn":N,"device":"<hash>"}`.
4. Device -> Worker -> Server: **M1** = Noise `IK` message 1, 96 bytes (`e` 32 + encrypted `s` 48 + encrypted empty payload 16), prologue `aiagent-relay-v1\0<serverId>`; server side gets `[connId(4)] ++ M1`.
5. Server -> Worker -> Device: `[connId(4)] ++ M2`, M2 = 48 bytes (`e` 32 + 16 tag). Both sides now hold two ChaChaPoly CipherStates (implicit counters).
6. Device -> server: frame = `AEAD(JSON request) ` = len(JSON)+16 bytes, e.g. request JSON ~90 bytes -> ~106 bytes.
7. Server -> device: frame = `AEAD(JSON response)`, response JSON `{"status":200,"body":{"test":true,"relay":"noise-t1"}}` (~55 bytes) -> ~71 bytes.
8. Close: either side; Worker sends `{"op":"closed","conn":N}` or the server sends `{"op":"close","conn":N}`.

The relay sees: serverId, deviceHash, sizes, timing, the allow list, M1/M2 (public keys and ciphertext) and
opaque frames. It must not see the token, the path, the method or the body (the test greps for them).

## Test table (all real, against the Worker unless noted)

| Test | What it proves |
|---|---|
| right token / wrong token / POST / other path (subtest 1) | 200 + fixed body; 401 with no body; 405; 404 |
| same subtest, capture | token, `noise-t1`, `"test":true`, `/snapshot`, `GET`, header name appear in NO byte either WebSocket carried; positive control: capture is non-empty and contains the plaintext `"op":"allow"` |
| device not on the Noise allowlist (relay lets it in) | no M2, no binary frame ever written by the server |
| device not on the relay allowlist | upgrade refused (403) |
| wrong server key (device pinned to another server) | handshake fails, server writes nothing |
| tampered ciphertext (one byte flipped) | connection closed, no reply; a later valid frame also gets nothing |
| replayed M1 (new connection and live connection) | new connection closed, no M2, server wrote 0 more frames |
| frame of 64 KiB + 1 (Worker limit) and exactly 64 KiB (over Noise limit) | connection closed, no reply |
| two serverIds | device allowlisted at A works at A, is refused at B by the relay list, and with B's relay list naming it, fails B's handshake |
| `NoiseHandler*` unit tests (no relay) | same cases at handler level incl. case-insensitive header, empty/prefix token, empty configured token, closed connection forgets session |
| `TestConnCloserHearsClosedAndSessionEnd` | hook fires on `closed` and at relay session end |

Mutation check done by hand: disabling the M1 replay memory fails the replay tests; the dedicated checks
do detect it.

## Known gaps vs the plan (nothing here is production)

- No pairing (IKpsk2 + SAS): keys are provisioned by the test via `AllowDevice`.
- No mux: one request per round trip; no streams, no flow control, no SSE.
- No revocation wiring: `Server.Revoke` exists in relaycrypto but nothing calls it from the handler, and
  the relay-level allowlist is only what the client sent at connect time.
- GET only, one path, fixed document; no real `X-Aiagent-Token` store, no `devicegate` routes (A5).
- Replay memory is in-process and bounded (4096); a restart forgets it (a replayed M1 still cannot yield
  a response: the replayer lacks the device ephemeral key, it can only cost one handshake).
- Server identity in the test is generated in memory; `LoadOrCreateServerIdentity` is not exercised here.
- Preview Worker run (owner), interop with Node/Dart clients (X1), rate-limit/DoS review (review pack 7).

G1 items still open: P1 review pack zero open High; owner signature; `--relay-noise` flag (default off)
does not exist yet; no real customer data over the relay.
