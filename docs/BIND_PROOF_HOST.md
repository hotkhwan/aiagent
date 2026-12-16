# Host bind proof route

`POST /aiagent/api/relay/bind-proof` lets the aiagent server (the host) sign the ownership proof that the push
Worker's `POST /v1/host/bind` requires, so a store subscription can be bound to this host's `serverId`. The proof
format and the known-answer vector are in `internal/relaycrypto/bindproof.go` and the Worker repo's
`relay/docs/BIND_PROOF.md`.

## Request and answer

    POST /aiagent/api/relay/bind-proof          header X-Aiagent-Token: <admin web token>
    {"store":"apple"|"google","sid":"<string>"}

- `store` is exactly `apple` or `google`.
- `sid` is the Apple originalTransactionId (1 to 20 digits) or, for Google, the lower-case SHA-256 hex (64
  characters) of the purchase token. Anything else is 400. Unknown JSON fields are 400. A body over 256 bytes is 413.

Answer (`details` of the usual envelope, `Cache-Control: no-store`), the `hostProof` the phone posts to the Worker:

    {"x25519":"..","ed25519":"..","issuedAt":<ms>,"nonce":"..","sig":".."}

All base64url, no padding. `issuedAt` is the server clock, `nonce` is 16 bytes from `crypto/rand`. The signature
is made by `ServerIdentity.NewBindProof`, with the identity `--relay-noise` already loads (`relay-identity.json`
in the state dir). No second key is created; no private key is returned or logged. The audit log records who asked and
the result, never the `sid` or the proof.

## Who may call it

- Admin web token only. No token is 401. A user token and a paired phone's token (even an admin's phone) are 403: the
  route is on neither `userRoutes` nor `deviceRoutes`, and the handler checks the role again.
- 5 proofs a minute per caller (only valid requests count). The sixth is 429.
- Without a relay identity (`--relay-noise` off) the route answers 503 `AIAGENT_RELAY_OFF`.

## Why not over the relay

The relay allowlist is `GET /me`, `/snapshot`, `/events`; no mutation travels over the relay until gate G2
(`docs/V6_RELAY_PHASE1_BACKLOG.md`). A proof lets whoever holds it bind the host to a subscription, so it is a
mutation of what the Worker accepts. The route is not on the allowlist, so the bridge answers 404 before the app is
reached. As a second layer the bridge sets `X-Aiagent-Via-Relay: 1` on every request it forwards (the bridge keeps
no client headers except the token and Accept, so a client cannot remove it) and the handler refuses a request that
carries it with 403. A direct HTTP caller that sets the header only gets refused.

## Clock skew

The Worker accepts `issuedAt` from 5 minutes in the past to 60 seconds in the future, by the Worker's clock. The
host stamps the time with its own clock, so a host whose clock is off by more than that gets `stale_proof` from the
Worker. Keep the host on NTP.

## Not done

A paired phone cannot call this route (it is not in `deviceRoutes`), so the phone-asks-the-host flow of
`BIND_PROOF.md` still needs a decision: allow a phone's token here, or carry the request over the paired channel
(which would be a mutation over the relay and is closed by G2).
