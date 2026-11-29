# Quota runbook: when an agent runs out of quota

Goal: work does not sit idle while a plan resets. Nothing here switches a model
by itself: aiagent removed the automatic downgrade in v0.45.0, so a model changes
only when a person (or the PM, on the admin's word) changes it.

## Who does what

| Role | Responsible for |
|---|---|
| **Admin** (the owner of the install) | The only one who changes model settings or the auto-approve switch. Decides between "wait", "switch model" and "hand over". Gets the PM's report. Approves anything that leaves the machine (push, release, deploy). |
| **PM session** (the one session the admin marked PM) | Looks at quota **before every dispatch**, picks the worker, reroutes work when a worker stops for quota, reports to the admin. Does not spawn sub-agents: it sends work to other sessions. |
| **Worker session** | Stops at low quota: commits what it has to its own branch, pushes that branch, writes its done marker with `stopped: quota` and the reset time, and starts nothing new. |

## Where the numbers come from (what exists today)

- The dashboard **Quota N%** pill and the **AI energy** panel. `packaging/ai-quota.py`
  (timer `aiagent-quota@.timer`, every 5 minutes) reads Claude with `claude -p /usage`
  and Antigravity's Gemini **5-hour** and **weekly** pools with agy's `/usage`
  (through `agent-box.sh agy usage`); both spend no tokens.
- **Codex** shows in the panel only when the host has a Codex rate-limit reading;
  without one the panel says so, and the "5h limit: N% left" line in Codex's own
  screen is the number to read.
- **Not in the panel:** Antigravity's separate **Claude and GPT** pool (read it in
  Antigravity's Models & Usage screen). The two Antigravity pools are separate:
  one can be empty while the other is full.
- The CLI's own message in the pane ("quota reached ... resets in ...") and the
  worker's marker `stopped: quota`.
- **No push notification for quota exists.** The PM and the admin look at the
  pill; this is the gap to close if it keeps costing time.

## Steps

Suggested thresholds (the admin may change them):

| Quota left for a provider | Action |
|---|---|
| 40% or more | Normal. |
| 15% to 40% | Short, well-bounded tasks only; no long or open-ended work for that provider. |
| under 15%, or "quota reached" | Stop dispatching to it. Do steps 1 to 4. |

1. **Save the work.** The worker commits to its own branch, pushes the branch and
   writes `stopped: quota` (with the reset time) in its marker. If it cannot, the PM
   reads the worktree's state and commits for it. Never leave uncommitted work in
   a worktree of a stopped worker.
2. **Notify.** The PM tells the admin in one short message: which provider, the
   reset time, the branch that holds the work, what waits. A worker that cannot
   talk (quota reached) is noticed by the PM through the pill or the marker.
3. **Choose** (the admin, or the PM on the admin's word):
   - *Same vendor, other model or pool:* switch by hand (next section).
   - *Other vendor:* the PM sends the next small piece to a worker on another
     provider (`agcmd dispatch <workspace> "<task>"`), starting from the stopped
     worker's branch in a new worktree: `git worktree add -b <new-branch> <path> <branch>`.
   - *Wait:* when the reset is close and nothing is urgent.
4. **Resume.** After the reset the PM checks the pill, then continues from the
   branch. A task that was handed over is not also continued by the first worker.

## Switching a model by hand

| What | How |
|---|---|
| A running **Claude** session | Web: the session's model control (admin; `POST /aiagent/api/sessions/:id/model` types `/model <opus\|sonnet\|haiku>` into it) or type `/model ...` in the session. |
| **New** Claude sessions | Settings, default models: `claudeAdmin` (the admin's own) and `claudeNew` (rooms and new sessions), `POST /aiagent/api/policy/defaults`; the main PM model is `POST /aiagent/api/policy/model`. A user with Business Mode for Claude picks their own. |
| **Codex** | Default for new sessions: settings, or `POST /aiagent/api/codex/model` (passed as `-m`). A running Codex keeps its model: restart it with `codex -m <id>`. |
| **Antigravity (agy)** | Default for new sessions: settings (`agy`). A running agy: restart it with `agy --model <id>` (ids from `agy models`). To use the other pool, pick an id from the other family (Gemini ids against `claude-...` or `gpt-...` ids). |

A model change reaches only sessions that start afterwards, except the Claude
`/model` control. Auto-approve is separate: see `docs/AUTO_APPROVE.md`.

## After the reset

Check the pill, tell the admin the provider is available again, and (admin's call)
put the defaults back. Record anything that cost time in this file.
