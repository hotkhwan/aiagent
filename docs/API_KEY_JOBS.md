# Anthropic API key for research and review jobs

Design note and threat model. Code: `internal/apijob`, `internal/world/apijobs_http.go`,
`cmd/aiagent/research.go`, the "API key for research and review jobs" card in the
Accounts dialog of the web page.

## Why

An Anthropic promotional API credit is billed only to headless `claude -p`;
interactive and background Claude Code sessions are refused with "Credit balance
is too low". So the key is used for exactly one kind of work: one-shot,
read-only research and review jobs run as `claude -p`. Every other session keeps
the login subscription. With no key set, the same jobs run `claude -p` on the
login subscription (no `apiKeyHelper` in the settings).

## What it does

- Key store: `<state dir>/api-jobs/key` (dir 0700, file 0600, atomic write).
  `PUT /aiagent/api/api-jobs/key {"key"}` sets it (must start `sk-ant-`, 60 to
  300 characters, only `[A-Za-z0-9_-]`, no whitespace); `DELETE` removes it;
  `GET /aiagent/api/api-jobs` answers `{keySet, last4}` and never the key.
  Root admin token only (see below). Every write is audited (who, when, `set` or
  `remove`; the value is never in the audit parameters).
- Runner: builds an argv for `claude -p` (no shell), exec with separate args,
  prompt on stdin. The key reaches Claude Code only through `apiKeyHelper`
  (`cat '<key file>'` in a 0600 temp settings file that is removed afterwards).
  It is never in the argv, the environment (`ANTHROPIC_API_KEY` and
  `ANTHROPIC_AUTH_TOKEN` are removed from the child's environment while a key
  is set) or the settings file.
- Tools: `Read,Grep,Glob,WebFetch,WebSearch` only (`--no-web` drops the last
  two). No Bash, Edit or Write: there is no edit mode. Read is allowed only
  under the workspace root; deny rules cover `~/.ssh`, `~/.aws`,
  `~/.config/gcloud`, `~/.claude/.credentials*`, the service state dir and any
  `**/joinanny-keys/**`.
- Limits: per-job budget (`--max-budget-usd`, default 5, admin-set, hard max 25),
  a daily cap (default 20, hard max 100) summed from `total_cost_usd` in a
  persisted ledger (`api-jobs/ledger.json`, flock), at most N concurrent jobs
  (default 2, max 4), a timeout (default 20 minutes, max 60). Only jobs billed
  to the key count against the caps; if a key-billed job's cost cannot be read
  the job's whole budget is charged.
- Result: `<workspace>/.aiagent/jobs/<id>/result.json` (0600) with the key
  redacted (the exact key and any `sk-ant-...` shape).
- Working directory: must resolve (symlinks followed) to inside a workspace
  root. HTTP names a configured workspace plus an optional sub folder; the CLI
  takes the configured workspace that contains `--dir`.
- Entry points: HTTP (`POST /api-jobs`, `GET /api-jobs/:id`) and
  `aiagent research --dir DIR --prompt-file FILE [--model opus] [--budget N] [--no-web]`.
  The CLI runs the job in its own process on the same state dir (the pattern of
  `aiagent records`: who can write the state dir is who may use it) and waits.

## Threat model

Assets: the API key and the credit ($100, expires 2026-12-25).

| Threat | Defence | Residual |
|---|---|---|
| A room user (token user, external user) reads the key | The key lives in the admin service's state dir (0700, owned by the admin service's user; root on a `--os-users` host). Rooms run their own instance as their own OS user and cannot open it. Room instances do not mount the routes and do not create the store; the HTTP routes are not in `userRoutes` (403) and phones are refused. | A room can **not** run these jobs in v1. Sharing the key with a room's OS user cannot be made safe, so v1 limits jobs to sessions served by the service that holds the key (the admin service's own sessions). |
| A room session asks the admin service for a job | Not offered: there is no room-to-admin job request. | Documented limit. |
| Admin-duty account (a user token with admin duty) sets or reads the key | The key routes require the root admin token (`Role admin`, no user id, no device). | None known. |
| Key in logs, snapshot, SSE, errors, API response | Key is never a parameter of the audit, never in an error string, GET returns last4 only; result and stderr are redacted; tests grep these outputs. | A crash dump of the service process contains it in memory. |
| Job output contains the key | The key is only readable through `apiKeyHelper`, outside the model's tools; redaction on the result as a second line. | Redaction cannot catch an encoded (base64) key. |
| Session on the same OS user as the service reads the key file | none by design: the admin's own sessions run as the same user and already have Bash. | Anything that runs as the admin's user can read the key; same as `~/joinanny-keys`. |
| Prompt injection: a repo file tells the job to leak data | Read-only tools, Read limited to the workspace, credential deny rules, budget and timeout. The key is not reachable by the tools. | **Residual:** the job can still read every file in the workspace and, with `WebFetch`/`WebSearch`, send what it read to an arbitrary URL. Use `--no-web` for private code. Deny-rule syntax (`//abs/path/**`) follows Claude Code's documented form but was not run against a real `claude` here. |
| Runaway cost | Per-job `--max-budget-usd`, daily cap, concurrency cap, timeout. | The budget cap is checked by Claude Code between turns and can be exceeded by one turn. |
| Path escape (`..`, symlink) | Both root and dir are resolved with `EvalSymlinks`; the dir must lie inside the root. | A symlink swapped after the check (time-of-check) is possible by a user who can already write the workspace. |

## Per host

- Mac (single user): works as is; state dir `~/.local/state/aiagent`.
- Linux with `--os-users` (example-aiagent-host-2, example-aiagent-host): the admin service runs as root,
  the key sits under root's state dir; jobs run as root with root's `claude`
  login. A room's `aiagent research` finds no store in its own state dir and
  refuses.
