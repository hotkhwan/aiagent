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

Its own, as for any user token: its OS user, room and instance, its photo
faces, its write and upload limits, its phones and QR-signed browsers (kept
under its token id, never as the root admin's), its AI sign-ins (those of its
room), and its audit name (`aiagent-admin:<name>@<addr>`).

Home room (owner, 2026-12-08). With no `X-Aiagent-As`, on the web and on
its phones alike (the app sends no room header), an admin-duty account works
from its own room: the List carries its room's workspaces, and new sessions,
uploads, its AI accounts and model lists go to its room (`homePath`). Every
other session on the machine is added to the List writable, and a session or
review page is sent to the room that holds it, or handled by the main service
when it is the root admin's: cross-room control, as the admin has. Machine
routes (policy, PM, tasks, updates, CLIs, usage) stay the main service's.
With `X-Aiagent-As` it acts in that room, as the admin does. A plain user
never crosses rooms (teammates are read-only).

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
decides who may pick their own model. Phones and QR-signed browsers may do
the same for their own room (owner, 2026-12-08): a user's device its own
room, an admin-duty account's device its home room (or a room it names);
never the main service's own accounts, which stay on the web with the admin
token (`deviceRoomAccounts`). The request is forwarded, audited as
`aiagent.forward`. Room users may also sign out a Codex or Antigravity
login an admin made for them (owner, accepted).

Claude precedence in a room: the room's own sign-in wins over the shared
token. When the room has a saved login (`~/.claude/.credentials.json`) or
Business Mode gives rooms their own Claude, `CLAUDE_CODE_OAUTH_TOKEN` is left
out of what the room starts (new sessions, `--bg --resume`, `auth status`);
sign-in and sign-out always run without it. `agent-loop.sh` decides it again
at every start, and watches the room's own sign-in while the session runs:
when it comes or goes (a web sign-in or sign-out) the room's main session is
restarted at once, on the account now in use (owner, 2026-12-08). Only that
room's: each loop watches only its own home. Every switch, own ↔ shared,
restarts it again; a restarted `--continue` continues the same conversation.
The web says so (`roomRestart`). The Accounts card says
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

## Owner's answers (2026-12-08)

1. An admin-duty phone opens in its own room and keeps cross-room control:
   the home room above, server side, so the app needs no change for it.
2. Phones and QR-signed browsers sign their own room's AI accounts in and
   out (above).
3. A sign-in or sign-out of a room's own Claude restarts that room's main
   session at once (above).
4. Room users may sign out a Codex or Antigravity login the admin made.

App follow-up (not in this change): the app has AI sign-in only in its
admin setup wizard; a room's "my AI accounts" screen needs `GET /accounts`,
`POST /accounts/:p/login|code|cancel|logout` (a `logout` call is new), and
the `shared` and `roomRestart` notes. Optionally it can put the sessions
whose `room` is the profile's `osUser` (`GET /me`) first.
