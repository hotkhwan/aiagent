# V6 relay slice A5: the HTTP bridge and `--relay-noise`

Status: branch `feat/relay-a5-bridge` (from main d69fbc3). Gate G1 is NOT passed: test payloads only,
nothing here is wired for real customer data. AI-assisted work, not an independent cryptographic audit.

## Flag

`aiagent serve --relay-url wss://... --relay-noise` (or `AIAGENT_RELAY_NOISE=1`). **Default OFF.** With the flag
off, `startRelay` calls `relayclient.Start` exactly as before A5: no Noise identity, no `relay-devices.json`, no
bridge, no hook on `world.Store`, no extra network. `--relay-noise` needs `--relay-url`, refuses `--relay-echo`,
and refuses a `--relay-server-id` that is not the identity's own id (leave it empty).

## What the bridge does (`internal/relayclient/bridge.go`)

- Allowlist, matched byte for byte: `GET /me`, `GET /snapshot`, `GET /events`. The client's bytes never reach the
  app's router; the app is called with a fixed path from the table. Anything else (other method, other path,
  query, trailing slash, encoded or case variants) is 404 `AIAGENT_RELAY_ROUTE`.
- `/events` is 501 `AIAGENT_RELAY_NOT_IMPLEMENTED` until slice A6 (SSE).
- Token binding first (`CheckTokenBinding`): the `X-Aiagent-Token` must be the token the Noise session's device
  was paired with, else 403 `AIAGENT_RELAY_DEVICE_MISMATCH`. The root admin token, another device's token, no
  token and a revoked device all end here, before any handler runs. Over plain HTTP nothing changes.
- Only the token (exactly once) and Accept (at most once) are forwarded; Host and `X-Forwarded-*` are dropped.
  A GET with a body is 400. Only Content-Type, Cache-Control and X-Content-Type-Options come back.
- Revoking a world device (`world.Store.OnDevicesRevoked` -> `DeviceRevoker`) ends the device's live relay
  sessions (mux closed, relay socket closed) and a request in flight delivers nothing.
- Logs carry a 8 character hash prefix and error classes only; never a token, header or payload.

## Tests

`bridge_test.go` (allowlist, binding, header rules, log hygiene), `bridge_parity_test.go` (status and body equal
over HTTP and bridge on the real world; root, other-device and revoked-device refusals), `bridge_mux_test.go`,
`bridge_wire_test.go` (revoke closes the session; revoke in flight), `startnoise_test.go`,
`e2e_bridge_test.go` (real Worker, `wrangler dev --local`; `AIAGENT_REQUIRE_WRANGLER=1` makes a skip a failure),
`cmd/aiagent/relay_noise_test.go` (flag off opens no connection and adds no hook).
