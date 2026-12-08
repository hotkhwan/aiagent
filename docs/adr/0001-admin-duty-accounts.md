# 0001: Admin-duty accounts, personal AI sign-ins, background sessions across rooms

Status: accepted (v1.24.0, 2026-12-08)

## Context

On an `--os-users` host the owner made a user token with duty `admin`
(`aom0admin`). Until now a duty only put the room's sessions on the guard's
admin list (`roomduties.go`, `adminlist.go`); the token itself stayed a user
token, held to `userRoutes`, so it could not manage tokens, rooms, devices or
the shared Claude sign-in. Room users could sign in their own AI accounts only
when the admin turned Business Mode on, and the room's main Claude session
then still ran on the shared token (`/etc/aiagent/claude.env`) unless Business
Mode was on for Claude. Background jobs were sometimes missing from the List,
and a send to one was sometimes "no open session".

## Decision

### Admin-duty account = an admin with its own account

A user token whose room has duty `admin` is identified as `Role: admin`
(`Store.withDuty`, `Identity.RoomAdmin()`). The duty is read from the
root-owned duties file at every request: taking it away ends the powers at
once, its phones included. A room's own instance cannot set it.

Shared with the root admin: every route and action the admin has (tokens,
duties, Business Mode, the shared Claude token, vault, environments, policy,
PM, tasks, updates, every room's sessions).

Its own, as for any user token: its OS user, room and instance (the web
starts there; "back" shows the whole machine as the admin sees it), its photo
faces, its write and upload limits, its phones and QR-signed browsers (kept
under its token id, never as the root admin's), its AI sign-ins (those of its
room), and its audit name (`aiagent-admin:<name>@<addr>`).

Root admin only:

- the root admin token: made, rotated and disabled on the host only
  (`aiagent enable|rotate-token|disable`); no web route exists;
- the root admin's own duty (`/tokens/self/duty` is refused for everyone);
- the root admin's phones and browsers: an admin-duty account cannot revoke
  them (404), so it cannot lock the root admin out of its devices.

Phones: an admin-duty account lists its own phones, and every user's with
`GET /connect/devices?scope=all` (never the root admin's); it may revoke any
user's phone. The root admin lists and revokes all.

A new token always writes its duty, `""` included, so a stale `admin` line
left for a reused name is never inherited.

### Personal AI sign-in in every room

With `--os-users` every room is its own OS user with its own home, so a room
user may always sign in, out, paste a code and cancel for Claude, Codex and
Antigravity from the web (`GET /accounts`, `POST /accounts/:p/...`, sent to
their own instance), whatever Business Mode says. Business Mode now only
decides who may pick their own model. Phones and QR-signed browsers stay off
these routes (device allowlist).

Claude precedence in a room: the room's own sign-in wins over the shared
token. When the room has a saved login (`~/.claude/.credentials.json`) or
Business Mode gives rooms their own Claude, `CLAUDE_CODE_OAUTH_TOKEN` is left
out of what the room starts (new sessions, `--bg --resume`, `auth status`);
sign-in and sign-out always run without it. `agent-loop.sh` decides it again
at every start, so a web sign-in reaches the room's main session at its next
start and a sign-out brings the shared token back. The Accounts card says
when the shared token is in use (`shared`). Codex and Antigravity had no
shared sign-in: each room's home always held its own.

### Background sessions across rooms

Visible and sendable rules:

- a background job with no process (done, parked) is known only from
  `claude agents`; one failed read keeps the last good list for up to
  `daemonStale` (2 min) instead of emptying it for 10 s, and is logged;
- a room that answers its list late keeps its last good list for up to
  `mateStale` (30 s), so its sessions stay listed and an admin's send to one
  is still forwarded to that room rather than handled by the main service;
- a session belongs to the instance whose list names it; an id two rooms both
  list goes to neither (unchanged).

Known and not fixed here: a job whose conversation moved on (`--resume` under
a new session id) is still looked up by its first id from an open chat; and a
room's sandbox cannot start a Claude daemon (`/tmp` is read-only) if none is
running.

## Consequences

- An admin-duty account can command the root admin's agents, which run as
  root: giving the duty is giving root. The Accounts page's duty picker is the
  only way to grant it, and only an admin can use it.
- The rule is enforced at one place (identification), so every existing
  admin check covers admin-duty accounts with no route-by-route list.

## Open questions for the owner

- Should an admin-duty account's phone default to its own room (today the
  app has no room picker, so a phone sees the machine as the admin does)?
- Should a room user's phone or QR-signed browser be allowed to sign in AI
  accounts (kept off, like every account route on phones)?
- Should a personal Claude sign-in restart the room's main session at once
  (today: at its next start)?
