---
name: token-budget
description: How to keep the plan's tokens lasting through both the 5-hour and the 7-day window. Read before you delegate to a subagent, before you accept or start a big task, and when the person asks how much quota is left.
---

# Token budget

The plan has two windows, 5 hours and 7 days. Running out of either stops all
work, so spend so that both last. When the week is running ahead of the clock,
work is scaled down before new work is handed out, not after the cut-off.

## Read the budget

`/run/aiagent-room/quota.json` (the server writes it every minute; numbers
only). One entry per CLI that has data: `claude`, `codex`, `agy`. Use the entry
for the CLI you run as.

```
{"claude": {"fiveHour": {"usedPercent": 40, "resetsAt": "..."},
            "sevenDay": {"usedPercent": 75, "resetsAt": "..."},
            "observedAt": "...",
            "budget": {"paceSevenDay": 50, "ahead": 25, "mode": "tight"}}}
```

`paceSevenDay` is how much of the week has passed; `ahead` is the 7-day use
minus that (negative is good). Read `budget.mode`. If the file or your CLI's
entry is missing, say you cannot see the quota and act as `careful`.

Check before you delegate and before you accept a big task. Never spend quota
to measure quota: no `/usage` runs, no test prompts, no subagent to look it up.

## Cost classes

Use the classes from `lean-work` and `right-model`, not a guess of your own: a
subagent costs tens of thousands of tokens before it has done anything and
more as it works; a top-model turn costs several times a mid one; a full test
run costs its whole output. Prefer the cheapest class that does the job.

## Modes

**normal** - the usual rules (`lean-work`, `right-model`).

**careful** (also `unknown`, stale numbers) -
- No top-model subagents. At most 2 subagents at once.
- The small model for all mechanical work.
- Run only the affected package's tests until the final run.

**tight** -
- No subagents except `finder` and `runner` on the small model.
- No full-suite reruns.
- Finish the current step, write `HANDOFF.md`, then `/clear`.
- Say it plainly to the person: "quota is tight: <5h or 7d %> resets at
  <time>", and suggest what can wait.

**stop** -
- Do not start new work.
- Hand in what is half-done only if that is cheap; otherwise leave it in
  `HANDOFF.md`.
- Tell the person the reset time of the window that is full.

## When a task arrives

In `careful` or worse, estimate the task's cost class first. If it does not fit
the mode, say so and offer a smaller slice or a later start, instead of
starting it and stopping half way. A fresh `normal` still asks for lean work:
a window that is spent early leaves nothing for later in the week.
