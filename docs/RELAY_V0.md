# Relay v0 client (prototype)

Status: prototype. Off by default. **Not end-to-end encrypted. Test payloads
only.** Transport contract: `42-relay-v0-transport.md` (marketing folder).
Encryption (Noise) is a later step and must be reviewed before any real data.

## What it is

An outbound WebSocket from `aiagent serve` to a relay Worker, so a phone could
later reach a home server without an inbound port. v0 only proves routing,
reconnect and cost on a real network.

- Dials `wss://<relay>/v0/server/<serverId>` with header `X-Relay-Server-Key`
  (64 hex). The key is made with `crypto/rand` on first use and stored in
  `<state-dir>/relay-server.key` with mode 0600. A key file readable by others,
  or malformed, is refused. The key is never logged.
- Reconnects with exponential backoff and jitter, uniform in
  `[1 s, min(1 s * 2^n, 60 s)]`; the count resets after a connection lasted
  more than 60 s.
- Sends text `ping` every 30 s and drops the connection (then reconnects)
  after 90 s without any frame from the relay, `pong` or data. The contract
  says "no pong in 90 s"; any frame counts here on purpose: a frame that
  arrives proves the relay and the path are alive just as well as a `pong`,
  and a `pong` can queue behind data on a busy socket, so counting only
  `pong` would drop healthy, busy connections.
- On connect sends `{"op":"allow","devices":[...]}` (empty in v0).
- Binary frames are `connId` (4 bytes, big endian) + payload, payload at most
  64 KiB both ways. An oversize inbound frame drops the relay connection; an
  oversize reply closes that one relayed connection (`{"op":"close"}`).
- Each relayed connection (from `{"op":"open"}`) has its own bounded queue
  (16) and worker. A full queue closes that connection only; the read loop
  never blocks. At most 16 open connections.
- The only handler is `EchoHandler`, behind `--relay-echo`. Without it the
  client keeps the connection and serves nothing. It has no access to the API,
  sessions, shell or files.
- Runs in its own goroutine; a down relay never delays or stops local serving.
  Each failed attempt logs one line (no key, no payload).

Known limit: a handler stuck inside `Serve` cannot be interrupted, so stopping
waits for it. The echo handler never blocks.

## Flags (`aiagent serve`)

| Flag | Meaning |
| --- | --- |
| `--relay-url` | `wss://host` (or `ws://127.0.0.1` / `ws://localhost` for tests). Empty = relay off. See "URL rules" below. |
| `--relay-server-id` | 26 characters of `[a-z2-7]`; required with `--relay-url`. |
| `--relay-echo` | Echo every relayed payload back (test only). |

Invalid values stop start-up with a clear message.

### URL rules

The contract says "outbound WSS 443 only". The client does not pin the port:
`wss://` on any port is accepted (443 when none is given), because TLS is what
protects the key header and a self-hosted relay may sit on another HTTPS port.
Plain `ws://` is accepted only for a loopback host (`127.0.0.1`, `localhost`,
`::1`) and exists for local tests such as `wrangler dev`; it is never a
production setting.

### Server key file

Created once, with a temp file (0600) that is hard-linked into place, so two
starts racing on a fresh state dir both read the same complete key.

## Local echo test

1. In the relay branch: `cd relay && npx wrangler dev` (default `http://127.0.0.1:8787`).
2. `aiagent serve --relay-url ws://127.0.0.1:8787 --relay-server-id abcdefghijklmnopqrstuvwxyz --relay-echo`
3. Connect a test device socket to
   `ws://127.0.0.1:8787/v0/device/<serverId>?device=<64 hex>` while a pairing
   window is open (or after the hash is in the allow list), send a binary
   frame, and expect the same bytes back.

## Measurements to record

DO duration, WebSocket messages, reconnects, p50/p95 round trip (echo), idle
duration, payload sizes; date the Cloudflare pricing used. Do not claim any
per-day duration figure without measurement.

## Not verified

No real relay and no real network were available when this was written; tests
use an in-process WebSocket server.
