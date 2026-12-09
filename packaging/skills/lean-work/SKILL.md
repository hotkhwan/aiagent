---
name: lean-work
description: How to spend few tokens on this machine. Read before you spawn a subagent or hand work to another session, before you read a large file, log or test output, and when a session has grown long.
---

# Lean work

Every token in your context is sent again on each turn, and a subagent starts
with none of yours: it reads again whatever it needs. So the cost of a task is
mostly what gets read, how often, and by how many agents. These rules hold for
Claude Code, Codex and Antigravity alike.

## Before you delegate

Do it yourself when it is a lookup, one file, or under about five tool calls.
A subagent costs tens of thousands of tokens before it has done anything
useful, and you still have to read its report.

Delegate when the work is self-contained and its output is large but its
answer is small: running a test suite, reading logs, sweeping many files for
one fact, a build. Two to four agents at once is the useful range; more than
that and you spend the saving on reading their reports.

## The brief you give

A subagent knows only what you write. A vague brief makes it explore, and
exploring is the expensive part.

- Name the files, functions and line numbers. Paste a snippet when it is under
  about 50 lines instead of making the agent find it.
- Say what is already known and already ruled out.
- State one goal and what "done" looks like.
- Say what to return and how long: "the failing test names and the first error
  line of each, under 150 words", "paths and line numbers only".
- Give it the smallest model that can do the job. Mechanical work (search,
  list, run, collect) does not need the model you use for design.
- Give it only the tools the job needs.

## Reading

- Search first (`grep -n`, `rg`, a symbol lookup), then read the lines around
  the hit. Read a whole file only when you will change most of it.
- Never read the same file twice in one session. Note what you need the first
  time.
- Do not print a command's full output into your context. Send it to a file
  and look at the end or the failing part:
  `go test ./... > /tmp/t.log 2>&1; grep -E "^(--- FAIL|FAIL|ok)" /tmp/t.log | tail -20`
- For JSON, logs and diffs, ask for the field, the count or the `--stat`, not
  the body.
- Generated files, lockfiles, `node_modules`, build output and binaries are
  never worth reading.

## Writing

- Change with an edit, not by rewriting the file.
- Answer the person in a few lines: what changed, where, what you ran and its
  result. Do not paste code back that is already in the file.
- Do not restate the task, your plan or earlier results on every turn.

## Keeping a session small

- One task per session. When the task changes, the old context is dead weight
  on every later turn.
- For work that spans sessions, keep a short state file in the work folder
  (`HANDOFF.md`: goal, what is done, what is next, files touched, what failed
  and why). Start the next session by reading that file, not by scrolling back.
- Put a lasting fact (a path, a command, a decision) in the state file or the
  project's notes the moment you learn it, so no one has to find it again.
- A long pause empties the provider's prompt cache; the next turn then pays for
  the whole context at full price. Finish a step before you wait, and prefer a
  fresh session with the state file after a long break.

## What does not save anything

- Asking a subagent to "summarise the codebase" for you: you pay for its
  reading and for the summary, and still read the files you change.
- Spawning an agent to check what one command would show.
- Re-running the full test suite after each small edit when one package's
  tests answer the question; run the full suite once before you hand in.
