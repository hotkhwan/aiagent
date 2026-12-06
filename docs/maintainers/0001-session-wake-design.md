# 0001 — Waking sessions without typing into tmux

Status: **proposal + prototype** on branch `feat/headless-wake` (2026-12-06).
Not merged, not released. The owner decides after reading this.

## สรุปสำหรับเจ้าของ (Thai summary)

- ปัญหาทั้งหมดช่วงหลัง (v1.17.4 paste ไม่ติด, v1.17.6 ถาม trust ทุกครั้งที่ปลุกใน /root,
  pane ถูกแทนที่ทุกครั้งที่ส่ง, "session นี้ไม่มีหน้าต่างที่เว็บเข้าถึงได้") มาจากทางเดียวกัน:
  aiagent ปลุก session ด้วย tmux แล้ว "พิมพ์" เข้าไปและ "อ่านหน้าจอ" ว่าพิมพ์ติดไหม
- ทางที่แนะนำ: session ที่จบแล้ว ให้ aiagent ปลุกเองเป็น `claude -p --resume <id>` แบบ
  stream-json แล้วเปิด stdin ค้างไว้ ข้อความจากเว็บ/แอปเป็นบรรทัด JSON และคำถามขอสิทธิ์
  มาเป็น JSON ตอบกลับเป็น JSON ไม่มีการพิมพ์ ไม่มีการอ่านหน้าจอ ไม่มีหน้า trust
- เมื่อเจ้าของเปิด session เดียวกันในเทอร์มินัล ตัว headless จะหลีกทางเองภายใน ~2 วินาที
  (Claude Code ไม่กันให้ จึงต้องกันเอง) และเทอร์มินัลเห็นประวัติครบ
- ต้นแบบอยู่หลัง `aiagent serve --wake=headless` (ค่าเริ่มต้นยังเป็น tmux เหมือนเดิม)
  ทดสอบจริงบน Mac แล้วครบทั้งวงจร
- ยังขาดก่อนใช้จริงบนเซิร์ฟเวอร์: systemd sandbox ของ example-aiagent-host-2 ทำให้ ~/.claude เขียนไม่ได้,
  restart service แล้ว turn ที่ค้างจะหยุด, AskUserQuestion, ปุ่ม stop/model/mode
  (รายละเอียดใน "Risks" และ "Migration")

## The problem, from this codebase

aiagent reaches a Claude Code session it does not run in an agcmd pane in one
of three ways (`internal/world/relay.go` `decideMessage`):

| how | what aiagent does | breaks because |
|---|---|---|
| `relay` (own `--bg` job) | private tmux session `aiagent-<short>` running `claude attach <short>`; types the message by bracketed paste and reads the input box back (`submit.go`); reads dialogs from the screen (`prompt.go`, `ask*.go`, `askrelay.go`) | every screen change of the CLI. Recent: paste verification false negatives (v1.17.4), folder-trust dialog on every wake in `/root` (v1.17.6), relay panes replaced on each send, `answerTarget` refusing a relay that is not `Live` ("session นี้ไม่มีหน้าต่างที่เว็บเข้าถึงได้") |
| wake of a session nobody holds | `claude --bg --resume <id>` run **inside tmux** (`runInTmux`, because the systemd unit makes `~/.claude` read-only), then the relay above | same as above, plus the CLI hands back a *copy* under a new id when someone else has the session open (`wakeInBackground`) |
| `channel` | `aiagent channel` MCP server pushes `notifications/claude/channel` into a live terminal session (`channels.go`, `channelmcp.go`, `docs/IDE_SESSIONS.md`) | only works for a session started with `--dangerously-load-development-channels server:aiagent` (warning at every start), research preview |

How widely `channel` is used (checked 2026-12-06): **nowhere**. Mac mini runs
`aiagent serve --listen 127.0.0.1:8890`, example-aiagent-host-2 and example-aiagent-host run the root
instance with `--os-users` and the rooms with `--listen systemd`; none passes
`--channels`, and `main.go` refuses `--channels` together with `--os-users`.
That is why the relay is still the path every background session takes.

## Measurements (Claude Code 2.1.325 on this Mac, throwaway sessions in /tmp)

All flags below exist in `claude --help` on 2.1.325; example-aiagent-host-2 runs 2.1.332 and
example-aiagent-host 2.1.334 (both `--help` list `--input-format`, `--output-format`,
`--replay-user-messages`, `--permission-prompts`). `--permission-prompt-tool`
itself is not listed as its own entry; the `--permission-prompts` help names it
("the SDK host or --permission-prompt-tool"), and it is what the Agent SDK passes.

1. `claude -p --resume <id> --input-format stream-json --output-format
   stream-json --verbose --permission-prompt-tool stdio`:
   - keeps reading stdin: a second `{"type":"user",...}` line after the first
     `result` starts a second turn on the same process; EOF ends it with exit 0.
   - continues the **same session id** and appends to the same
     `~/.claude/projects/<slug>/<id>.jsonl` (no copy, unlike `--bg --resume`).
   - a tool needing approval arrives on stdout as
     `{"type":"control_request","request_id":"<uuid>","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{...},"description":"...","permission_suggestions":[...]}}`;
     answering on stdin with
     `{"type":"control_response","response":{"subtype":"success","request_id":"<uuid>","response":{"behavior":"allow","updatedInput":{...}}}}`
     runs the tool (`deny` + `message` refuses it).
   - `{"type":"control_request","request_id":"x","request":{"subtype":"interrupt"}}`
     stops the turn in progress (answered `success`, then a `result` with
     `subtype: error_during_execution`), like Esc.
   - no `initialize` control request is needed before the first user line.
2. **Workspace trust is not asked in `-p`**: a first run in a fresh, never
   trusted `/tmp/hw-e2e` worked at once, and `~/.claude.json` recorded no
   trust for it. (The v1.17.6 `/root` trust problem cannot happen on this path.)
3. The `-p` process registers in `~/.claude/sessions/<pid>.json` with
   `"kind":"interactive","entrypoint":"sdk-cli"`, and its transcript lines carry
   `entrypoint: "sdk-cli"`. Today's collector **hides** `sdk*` registry entries
   and `whyNotWakeable` refuses sessions whose last entrypoint is `sdk*`; both
   needed an exception for sessions aiagent itself woke.
4. **Claude Code does not stop a second writer.** With the `-p` process idle on
   its stdin, `claude --resume <id>` in a terminal opened the same session id
   without any "running in another terminal" refusal; both registered. Two
   writers would fork the transcript. aiagent must enforce single-writer itself.

## Options

### (a) Live interactive session → MCP channel push

Already built (`aiagent channel`). No typing, no scraping, permission relay
included. But: research preview, opt-in **per start** with a development flag
and a warning screen, the development flag is ignored in `-p` and through the
SDK (so not for VS Code's panel), Team/Enterprise orgs need `channelsEnabled`,
AskUserQuestion is not relayed, and the server is refused with `--os-users`
today. It is the right tool for "a terminal session the owner is sitting at"
and nothing else; it cannot wake anything. Keep it, opt-in.

### (b) Not-live session → wake headless (prototyped)

`claude -p --resume <id>` as above, started by aiagent, stdin held open.

- Message from web/app → one `streamUserLine` on stdin (queued by the CLI if a
  turn is running). Reply → the transcript the web already reads.
- Permission question → `can_use_tool` → the session's `prompt` (Yes/No, input
  preview), the same shape the web and app already render for channel prompts;
  `POST /sessions/:id/answer {"option":n}` → `control_response`.
- No trust dialog, no paste verification, no pane geometry, no relay pane.
- **Single writer** (`internal/world/headlesswake.go`):
  1. one wake per session in the service (`runs` map) and an `flock` on
     `<state>/headless/<id>.lock` across aiagent processes sharing a state dir;
  2. no start while any other live process holds the session in
     `~/.claude/sessions` (terminal, VS Code, daemon job);
  3. **handover**: every 2 s the wake looks at that registry; as soon as
     another process holds the session it denies an open question, interrupts
     a running turn, closes stdin and waits up to 10 s (then kills). Measured:
     the headless process was gone 2 s after `claude --resume` opened in a
     terminal, and the terminal showed the whole conversation;
  4. idle wakes (no turn, no question) close after 15 min; the next message
     wakes again (~3 s measured).
- Cost: one `claude` process per woken session while in use (an interactive
  CLI here sits at ~150 MB RSS), torn down after 15 idle minutes. Tokens: the
  same as today (resume reloads the conversation through the prompt cache,
  as `claude attach` waking a job does).

### (c) Codex CLI (0.172.0 here)

- `codex exec resume <id> [prompt] --json`: one process per message, events
  as JSONL; approvals cannot be asked mid-turn (exec runs non-interactively).
  Usable for "send one message to a finished thread" with a fixed sandbox
  policy, not for owner-approved commands.
- `codex app-server` (experimental; `generate-json-schema` lists
  `thread/resume`, `turn/start`, `turn/steer`, `turn/interrupt`,
  `turn/completed`, and server requests `item/commandExecution/requestApproval`,
  `item/fileChange/requestApproval`, `item/permissions/requestApproval`,
  `ToolRequestUserInput`): the real equivalent of (b): JSON-RPC over stdio, one
  process holding many threads, approvals as requests aiagent answers. There
  is also a daemon (`codex app-server daemon`) and `codex queue --thread
  --message --resume`. Experimental flags, not checked on the servers.
- Recommendation: same architecture as (b) later, on `codex app-server`
  stdio; keep the current tmux path for Codex until then.

### (d) tmux relay stays as the fallback

Unchanged and still the default. It remains the only path for agy, for Codex,
for agcmd workspaces, and for Claude Code when the headless start fails (for
example a CLI too old for the flags).

## Recommendation

Make **(b) headless wake the way a finished Claude Code session is woken**,
keep **(a) channels** opt-in for live terminal sessions, keep **(d) tmux** as
the fallback and for the other CLIs, and do **(c)** for Codex on `app-server`
after (b) has run for a while.

## Risks

1. **systemd sandbox (blocks servers today).** `packaging/aiagent@.service`
   has `ProtectSystem=strict` + `ProtectHome=read-only`; the root instance on
   example-aiagent-host-2 cannot write `~/.claude`, which is why `wakeInBackground` already
   runs `claude --bg` inside tmux. A `-p` child of the service would fail the
   same way. Rooms (`aiagent-user@`) have `ReadWritePaths=/home/%i`, so they
   probably work; unverified. Fix (phase 1): a small `aiagent wake-host`
   started in the service's tmux server (outside the sandbox, like
   `runInTmux`) that owns the `claude -p` child and talks to the service over
   a 0600 unix socket in the state dir. That also fixes risk 2.
2. **Service restart ends a turn.** A wake is the service's child: restarting
   aiagent closes its stdin. The relay's `claude attach` survives a restart.
   Fixed by the wake-host above (the service reconnects to it).
3. **Handover window.** Detection polls every 2 s; a terminal user who types
   within that window while a headless turn is still writing can fork the
   transcript. Mitigations: shorter poll, or fsnotify on `~/.claude/sessions`.
   Claude Code itself gives no lock.
4. **AskUserQuestion / ExitPlanMode** arrive as `can_use_tool` too; the
   prototype only offers Yes/No (allow echoes the input unchanged), which
   does not answer a question. Must map to the existing ask UI
   (`updatedInput.answers`) before rollout.
5. **Controls not wired for headless sessions:** stop button, model switch and
   mode cycle type into a pane today; they need `interrupt`, and the
   `set_model` / `set_permission_mode` control requests (to be verified).
6. **`entrypoint: sdk-cli`** in the transcript after a wake. aiagent now
   remembers sessions it woke (`<state>/headless/<id>.woken`); other tools
   that filter `sdk*` (Claude Code's own agent view?) may hide them.
7. **Undocumented surface.** `--permission-prompt-tool stdio` and the control
   protocol are what the Agent SDK uses, not a documented CLI contract. Pin the
   tested CLI versions; fall back to tmux when the `init` line does not come.
8. **Unmasked tool input on the web.** The prompt's detail is the tool input
   as the CLI sent it; a channel's `input_preview` is credential-masked by
   Claude Code. The relay shows the same command on the screen it reads, so
   this is no worse than today, but a mask (or Claude Code's own
   `description` only) should come before rollout.
9. **Background jobs kept "done" by the daemon** are still reached by the relay
   (`reachable()`); the prototype only replaces the wake of sessions nobody
   lists. Moving them over is phase 1 (the handover rule already yields to a
   daemon job that resumes).

## Migration

0. **This branch** — `serve --wake=headless`, default `tmux`, refused with
   `--os-users`. Mac mini only, by hand.
1. **Hardening**: `aiagent wake-host` in tmux (risks 1, 2); AskUserQuestion
   (4); stop/model/mode (5); route daemon "done" jobs to headless (8); fall
   back to tmux on a failed start (7). Run on the Mac mini for a week.
2. **Servers**: enable in rooms (`--listen systemd`), then the root
   instance; lift the `--os-users` refusal. Make `headless` the default for
   Claude Code; `--wake=tmux` stays as the switch back.
3. **Clean-up**: after a release without relay use for Claude Code, retire the
   Claude Code paste/scrape paths that only served the relay; Codex on
   `app-server` with the same handover rules.

## Prototype: what is in the branch

- `internal/world/headlesswake_frame.go` — the stream-json lines (user turn,
  allow/deny, control error, interrupt), parsing of stdout lines.
- `internal/world/headlesswake.go` — `HeadlessWake`: start, send, prompt,
  answer, lock, handover, idle stop, woken marks.
- Wiring: `Collector.Headless`; `decideMessage` gives a woken session
  `messageVia: "headless"`; `SendToSession`, `AnswerPrompt`, `WakeSession`,
  `ResumeSession` use it when on; the collector lists aiagent's own `sdk-cli`
  wake and `whyNotWakeable` accepts sessions it woke; `serve --wake`.
- Tests: framing against lines captured from 2.1.325
  (`headlesswake_frame_test.go`); lock, handover (busy → interrupt, open
  question → deny), idle stop, restart memory, argv guard
  (`headlesswake_test.go`, with a fake CLI helper process).

### End-to-end run (2026-12-06, this Mac, Claude Code 2.1.325, model haiku)

A separate `aiagent serve --listen 127.0.0.1:8899 --state-dir /tmp/hw-state
--wake=headless` on a throwaway session started in `/tmp/hw-e2e2` (one turn
in a terminal, "remember PELICAN-42", then `/exit`). Nothing touched the
owner's sessions or panes.

1. `POST /sessions/<id>/message` "What codeword…" → `via: "headless",
   woken: true` in 2.9 s; `GET /messages` showed the reply `PELICAN-42`.
2. Message "run `echo e2e-ok > proof.txt`" → the session's `prompt` became
   "Claude ขอใช้ Bash: Write e2e-ok into proof.txt" (Yes/No, command in the
   detail); `POST /answer {"option":1}` → `proof.txt` = `e2e-ok`, reply `DONE`.
3. `claude --resume <id>` in a terminal → headless process gone after 2 s; the
   terminal showed all turns (PELICAN-42, the Bash run, DONE) and took a new
   turn (`TERM-OK`); the web then showed the session read-only and refused a
   message instead of waking a second writer; the transcript has no forked
   parent.
4. `/exit` in the terminal, message from the web again → woken again,
   `WEB-AGAIN`.
5. Stopping the test service left no `claude -p` process behind.
