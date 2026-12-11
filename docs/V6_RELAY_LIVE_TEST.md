# V6 relay: live smoke test against the deployed preview Worker

Test payloads only (`{"test":true,"relay":"noise-t1"}`), ephemeral keys, public WebSocket endpoints only. Nothing was
deployed, changed or read on Cloudflare. Test file: `internal/relayclient/live_test.go` (`TestLive`).

- Run: 2026-12-11 21:12:53 to 21:13:06 (+07), one run, from a Mac on Wi-Fi/Ethernet (`en1`) in Thailand.
- Worker: `https://aiagent-relay-v0.hotkhwan.workers.dev`, Cloudflare Worker `aiagent-relay-v0`, version id
  `5a037612-2220-445b-aa2e-c6b6880e2ce8` (as told by the owner: deployed from main d69fbc3; the test cannot read the
  version id, it only shows the Worker behaves like main d69fbc3, see the last rows).
- Edge: `cf-ray` header ends in `BKK` (Bangkok colo) on every answer seen. No external IP service was called.

## Rerun

```
AIAGENT_RELAY_LIVE_URL=wss://aiagent-relay-v0.hotkhwan.workers.dev go test -race -run TestLive -v ./internal/relayclient
```

Without the variable the test SKIPS (not run in CI). One run opens 11 rate-limited connections (limit: 20 per IP per
60 s); wait 60 s between runs. A 429 is waited out once (`Retry-After`), then the test fails with what it saw. Lines
beginning `LIVE|` in the `-v` output are the observations below.

## Expectation -> observed

| # | Expectation | Observed on the live Worker |
|---|---|---|
| a | Server connects outbound (WSS, ephemeral key, serverId from the key), announces the allowlist | OK. 1 dial, no reconnect during the run |
| b | Device connects with the subprotocol, Noise IK, right token -> 200 `{"test":true,"relay":"noise-t1"}`, wrong token -> 401 | OK. 200 with that body, 401. `DialDevice` accepted the selected subprotocol `aiagent.relay.v1`: Cloudflare's edge did not strip or alter `Sec-WebSocket-Protocol` |
| c1 | Device not in the allowlist is refused | HTTP 403 at the upgrade, no socket |
| c2 | Legacy `?device=<hash>` refused | HTTP 404 (production config: `LEGACY_DEVICE_QUERY` unset, ADR 0003) |
| c3 | Device pinned to another server key fails the handshake | The relay admits the upgrade (hash is allowlisted); handshake fails; the server wrote 0 frames |
| c4 | Replayed M1 gives no second session | New connection: closed by the server (`StatusNormalClosure`, reason `closed by server`), no M2. Replay on the live connection: same close. Server wrote 0 frames |
| c5 | Everything the Worker forwards is ciphertext | The token, the wrong token, `noise-t1`, `"test":true`, `/snapshot`, `X-Aiagent-Token`, `GET`, `"status"` appear in none of the 4553 bytes seen on the server socket and 4076 on the device socket; positive control: both captures non-empty and the server one holds `"op":"allow"`; only known control ops |
| d | Revoke (`DevicesRevoked` -> `deny`): live session closes, next IK refused | Live session closed 50 ms after the call (`StatusNormalClosure`, `closed by server`). Immediate reconnect: HTTP 403 from the relay (the deny had already reached the Worker). Relay confirmed `denied` 214 ms after the call; a further reconnect: HTTP 403. The stale-allowlist path (relay still admits, server refuses) is covered locally by `TestRevokeOverRealWorker`, not live |
| f | Clean shutdown | Server socket closed. The Durable Object for the test serverId stays until Cloudflare evicts it; it cannot be deleted without credentials. That is fine: no data beyond the allowlist and a key hash, nothing to clean by hand |
| p1 | Worker has round 5 strict control decoding (R5-2) | Yes. Probe on a throwaway serverId: `allow` with a repeated `devices` key was dropped (device dial 403), the same message with one key admitted the device (101). An older Worker would have applied it |
| p2 | Worker has R1 (subprotocol) and generations | Yes: the subprotocol dial worked, `?device=` is 404, and `NoiseHandler` (which fails closed without `gen` in `open`) served requests |
| p3 | Close codes, hibernation, 429 differ from `wrangler dev --local` | Not seen. All closes were 1000 with reason `closed by server`; no socket dropped; no 429 (11 connections in 13 s) |

One surprise, not a defect: a plain HTTPS GET of `/v0/device/<serverId>` without an offer is 404, not 426, because the
route needs a valid subprotocol offer (ADR 0003). Response header names seen on refusals: `Alt-Svc, Cf-Ray, Connection,
Content-Length, Content-Type, Date, Nel, Report-To, Server`.

## Latency and cost (one run, 2026-12-11 21:12 +07, Mac -> BKK edge -> Worker/DO -> Mac -> back)

| Measure | Value |
|---|---|
| WebSocket upgrade (TLS + HTTP) | 118 ms |
| Noise IK handshake (M1 out, M2 back) | 94 ms |
| Request round trip, 20 sequential | min 81 ms, p50 87 ms, p95 177 ms, max 183 ms |

The round trip crosses both sockets (device -> DO -> server client on this Mac -> DO -> device), so it includes two
trips to the edge. One sample of 20; not a statistical claim.

Cost counters for the whole run: 11 rate-limited upgrade requests (1 server socket, 7 device attempts, 3 for the
probe), of which the 404 legacy probe was not counted by the limiter. On the server socket (which carries every frame
once): 28 binary messages in, 25 out, 16 text control messages in both directions (allow, open, closed, deny, denied,
heartbeat). The device sockets carried the same binary frames, so a Durable Object sees about 4 WebSocket messages per
request (device in, server out, server in, device out). Cloudflare bills incoming WebSocket messages to a Durable
Object at a ratio (see their pricing page); the counts above are what the owner needs to estimate it.

## Not tested

- Cross-network from a second location or carrier (one Mac, one edge colo).
- Long idle and Durable Object hibernation (the run took 13 s; heartbeat at 30 s never fired).
- Load, many devices (`MAX_DEVICES` 8 per serverId), the per-IP limit itself, a 429 path.
- The stale-allowlist revoke path and pairing (not on the live Worker; pairing is out of scope).
- Cloudflare-side logs: whether the hash in the subprotocol reaches any log cannot be seen from the client.
