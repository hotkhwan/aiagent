# AI Agent World context standard

The rules this product follows so that agents spend tokens well. They hold for
Claude Code, Codex and Antigravity alike. Two shipped skills carry the working
detail for agents: `lean-work` (what to read, how to delegate, when to clear)
and `right-model` (which model tier for which work). This page is the standard
behind them, for admins and for anyone changing the product.

Why it matters: everything in a session's context is sent again on every turn,
and a subagent starts with none of it. Cost is what gets read, how often, by
how many agents, on which model.

## 1. The always-loaded rules file

`CLAUDE.md`, `AGENTS.md` and `GEMINI.md` (and a room's base rules) are loaded
into every session and paid for on every turn.

- **Budget: at most 150 lines / about 8 KB** per file, base rules included.
- It holds only **binding rules** (what must or must not be done in every
  task), **where things are**, and the **build and test commands**.
- Everything else is a **pointer**: one line naming a skill or a doc.
- No procedures, no history, no examples longer than a line, no copies of
  text that lives elsewhere.
- One source for all three CLIs: `AGENTS.md` and `GEMINI.md` carry the same
  rules as `CLAUDE.md` (in a room they are generated or linked, not edited
  apart).

## 2. Skills

A skill is a procedure for one kind of task, read **on demand**.

- The skills index (name + description of every skill) is loaded everywhere,
  so a **description is at most 300 characters** and says when to read the
  skill, not what is in it.
- The body is short too (aim for under 100 lines); long reference material
  goes in a file next to `SKILL.md` that the skill points to.
- Generic and CLI-neutral unless it is about one CLI. No invented flags or
  model ids: name the tier and point to the model list in aiagent.
- Shipped skills live in `packaging/skills/`; a host's own in
  `~/.claude/skills`. Rooms get them through the room share.
- Shipped list. Context: `lean-work`, `right-model`, `send-review`, `pm-base`.
  Software work: `tdd-loop`, `diagnose-bug`, `self-review`, `security-check`,
  `safe-git`, `check-frontend`, `receiving-review`, `finish-branch`,
  `frontend-design`, `ux-ui`. Flow: `choose-flow`, `create-art-assets`. `tdd-loop` and `diagnose-bug` are adapted from
  mattpocock/skills (MIT), `receiving-review` and `finish-branch` from
  obra/superpowers (MIT), `frontend-design` from anthropics/skills
  (Apache-2.0); their folder keeps a `NOTICE` with the license and
  source. The others are written for this product.
- A skill is copied into `packaging/skills` only if its license allows
  redistribution (MIT, Apache-2.0, BSD, CC-BY) and its `NOTICE` stays with it.
  Unclear or source-available licenses (check each skill folder's own LICENSE): write an
  original skill instead. Never ship a bundled script that installs from the
  network. Names must not collide with skills in rooms (`diagram-design`,
  `find-skills`, `oil-ui`, `example-assistant-*`).

## 3. Memory

Memory is for **facts that outlive a task**: a path, a command, a decision, a
preference of the owner.

- One fact per note, **dated**, with the reason when it is a decision.
- Delete a note when it stops being true. Memory is not a log.
- What belongs to one piece of work goes in the state file (below), not here.
- Never a secret, a token or a person's private data.

## 4. `HANDOFF.md`, then clear

A room's main session is long-lived; its context must not be.

- When a task is done and reported, write what must survive to `HANDOFF.md`
  in the work folder: goal, what is done, what is next, files touched, what
  failed and why.
- Then **clear the context** before the next task. Start the next one from
  `HANDOFF.md` and memory, not by scrolling back.
- Never clear mid-task or while a question is waiting for an answer.
- Before a long wait, do the same: an idle prompt cache expires and the next
  turn pays for the whole context at full price.

## 5. Model tiers

Three tiers per CLI. The admin sets them in settings ("Model tiers"); `GET
/models` returns them as `tiers` (`top`, `mid`, `small` per provider).

| Tier | For | Seeded |
|---|---|---|
| mid | a session's default: ordinary work | Claude Sonnet 5.5, `gpt-6.1-terra`, `gemini-4-hydrogen-medium` |
| top | architecture, hard debugging, security review | Claude Opus 5.5; Codex and Antigravity: not set until the admin picks |
| small | subagents and mechanical work | Claude Haiku 5.5; Codex and Antigravity: not set until the admin picks |

- A session starts on mid. A person raises it (web or app model picker, or in
  the CLI) for hard work; an agent asks, it does not raise itself.
- **Return to the default.** A session whose model ranks above its default
  goes back at exactly two points: its **context is cleared**, or it **hands
  work in for review** (`aiagent review`). There is **no timer**; a session
  left alone keeps its model. It is only ever lowered, never raised, never
  while working or waiting for an answer, and a model no tier names is left
  alone.
- The return is typed into a Claude Code session the service can type into
  (`/model <default>`). Codex, Antigravity and a session in a terminal cannot
  be changed while running: they are told, and start on the default next time.
- Each return is audited (`aiagent.modelRevert`) and shown on the session:
  "ปรับ model กลับเป็นค่าเริ่มต้น (X → Y)" (`modelRevert` on the session in
  the API: `from`, `to`, `at`, `applied` = `now` | `nextStart`).

## 6. Subagents

- Do it yourself under about five tool calls; delegate work whose output is
  large and whose answer is small.
- **Brief:** the files and lines, what is known and ruled out, one goal, what
  "done" looks like, what to return. Name the **model** explicitly (small by
  default) and give only the tools the job needs.
- **Report cap:** say the length in the brief. Default: under 150 words for a
  check or a search, under 300 for a piece of work; paths and line numbers,
  not pasted code.
- Two to four at once is the useful range.

## 7. How an admin measures

- **Rules file size:** `wc -lc` on each room's `CLAUDE.md` (and the base
  rules it includes) against the budget in section 1.
- **A session's context:** `/context` in Claude Code (the equivalent status
  command in Codex or Antigravity) shows what fills it: rules, skills index,
  memory, tools, conversation. Look after a fresh start: that is the fixed
  cost of every turn.
- **Spend:** the usage ledger (dashboard, by session, room and model) shows
  tokens per model. Top-model tokens outside hard tasks, or a session whose
  input grows turn after turn, are the two things to look for.
- **Returns:** `aiagent.modelRevert` records in the audit log, and the notice
  on each session.

Review these when a rules file is edited, a skill is added, or the ledger
shows a room spending more for the same work.

## 8. Hooks: controls that do not depend on the model remembering

A rule in a rules file is followed when the model remembers it. A hook is a
script the CLI itself runs before a tool call, so it holds either way. Two
shared scripts (`packaging/hooks/`, stdlib Python 3, no logging of values):

- `trim-output`: a shell command's output goes to a file under the room's work
  dir (`~/ai-work/.tool-output/`, kept two days); the model gets the last 120
  lines (`AIAGENT_TRIM_LINES`), the lines matching `FAIL|ERROR|panic`, and
  `[trimmed N lines — full output in <file>]`. The command's exit status is
  kept; a command with `exit`/`exec` or run in the background is left alone.
- `guard-secrets`: blocks reading, printing or writing `.env`, `~/.ssh`,
  `~/.config/aiagent/env`, `*.pem` and other key/sign-in files, `*token*`
  files (not source files, except for external rooms), environment dumps, and
  secret values going into git (`git add -A` with one in the tree, a staged
  one, a Write of one into a tracked file). It fails closed and says only the
  category. For an `external` room (listed in `hooks/external.list`) it is
  stricter: any token file, `.env.example`, `/etc/aiagent`.

`room-share.py` copies them root-owned, `0755`, to `ROOM/hooks/` (source
`/usr/local/lib/aiagent/hooks`, installed by `install.sh`); a room runs them and
cannot change them. A hook only adds a block or trims: the admin's rules and
the room's permission settings still apply on top.

| control | Claude Code | Codex 0.175 | Antigravity (agy 1.5) |
|---|---|---|---|
| block secret reads/writes | `hooks.PreToolUse` in `--settings` (exit 2) | `-c hooks.PreToolUse=[...]` + `--dangerously-bypass-hook-trust` (exit 2) | `~/.gemini/config/hooks.json` `PreToolUse` (`{"decision":"deny"}`) |
| trim long shell output | PreToolUse `updatedInput` (verified live) | not available: PreToolUse can block, not rewrite (verified: the rewrite fails) | `PreToolUse` `overwrite` of `CommandLine` (per its docs; not run live) |
| deny rules, no push/curl | `permissions.deny` in `settings.json` | sandbox + `approval_policy` | `--sandbox` |
| rules text (same wording) | `CLAUDE.md` + `--append-system-prompt-file` | `developer_instructions` | `GEMINI.md` |

Where a control is "not available", only the rules text in `room-base.md`
holds ("send long output to a file and read the tail"). Notes: Claude Code
keeps only the last `--settings`, so aiagent merges the hooks into the one it
passes; Codex runs a `-c` hook only with `--dangerously-bypass-hook-trust`
(there is nobody to review a hook in a room), and that flag also lets a hook in
a project folder the room opens run; agy has no flag for hooks, so the file sits
in the room user's own home, where the agent could edit it.

## 9. What each CLI gets

Audited for v1.31.0 against `internal/world/sessions_spawn.go`,
`internal/world/userrules.go`, `packaging/room-share.py` and
`packaging/agent-loop.sh`. "Room" is a user token's own room; "root" is the
admin's own session.

| | Claude Code | Codex | Antigravity |
|---|---|---|---|
| Always-loaded rules, room | room rules file via `--append-system-prompt-file`, plus `~/.claude/CLAUDE.md` linked to the shared base (rules, skills index, memory index) | room rules, then the shared `AGENTS.md`, as `developer_instructions` (cut at 12 KB, tail first) | `~/.gemini/GEMINI.md` written by `agent-loop.sh` from the room rules and the shared text, rewritten when skills change |
| Always-loaded rules, root | the host's own `~/.claude/CLAUDE.md` | the host's own `~/.codex/AGENTS.md` | the host's own `~/.gemini/GEMINI.md` |
| Skills index | native, from `~/.claude/skills` (shipped skills are copied in by `install-skills.sh`, shared to rooms by `room-share.py`) | a list of path and description inside the shared text; the agent reads the file | the same list, inside GEMINI.md |
| Skills index, root | native | none from aiagent | none from aiagent |
| Agents (subagent definitions `finder`, `runner`) | `~/.claude/agents`, shared to rooms | none: Codex has no shipped definitions | none |
| Model tiers | mid is the default; top and small seeded | mid seeded; top and small set by the admin | mid seeded; top and small set by the admin |
| Subagent default model | small tier through `CLAUDE_CODE_SUBAGENT_MODEL`, set at each room start | not set: the brief names it (section 6) | not set: the brief names it |
| Memory | shared notes marked `share: rooms` are indexed in the shared text; the CLI's own memory stays its own | the same index, inside the shared text | the same index, inside GEMINI.md |
| Hooks | added in v1.31.0 by the hooks work (`packaging/hooks`); see its docs | see the hooks docs | see the hooks docs |

Gaps left open, and why:

- **Agent definitions for Codex and Antigravity.** Their CLIs have no shared
  folder of subagent definitions that aiagent can fill; the brief of a
  subagent carries the same content instead (section 6).
- **Subagent default model for Codex and Antigravity.** Neither CLI has a
  setting like `CLAUDE_CODE_SUBAGENT_MODEL` we can rely on; model tiers apply
  to the session only.
- **Skills index at root for Codex and Antigravity.** Root runs on the host's
  own files; writing into them would change a person's own setup. The skills
  are in `~/.claude/skills`, and `AGENTS.md` can point to them (admin's choice).
- **Top and small tiers for Codex and Antigravity** stay unset until the admin
  picks a model; aiagent does not guess a model id.
- **Codex cut at 12 KB.** The rules go in argv, so the shared text is cut at its
  end; the cut text names the full file.
