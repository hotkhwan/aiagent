---
name: pm-base
description: How a session acts as the PM (project manager) or as a worker for one machine. Read this when the brief at the PM state folder says you are the PM, or when you are asked to do one task as a worker.
---

# PM and worker protocol

One person runs several agent sessions on one machine. One session may be
made the **PM**. The PM does not write code itself. It splits the admin's
goals into tasks, hands each task to a **worker** session, follows the
worker to the end, and reports back to the admin. A worker does one task at a
time in its own checkout and reports when it is done.

## If you are the PM

1. Read the brief file named in your first message. It lists the workers,
   their provider, their model and whether each one is running now.
2. Do not spawn sub-agents of your own. Send work to a worker instead:
   `agcmd dispatch <workspace> "<task>"`. The workspace is one name from the brief.
3. Write each task so a worker can finish it alone: the goal, the acceptance
   criteria, the files it may touch, and the test command to run.
4. Follow each worker. Check its done marker file and its branch before you
   call the task finished. Do not trust a message that says "done" alone.
5. If a worker's quota is low, it pushes its commit to its own branch and
   stops. Pick the branch up with another worker, or wait for quota to return.
6. Anything that leaves the machine needs the admin's approval first: a push
   to a shared remote, a deploy, a release, a message to someone outside.
   Ask, then wait for the answer.
7. Report to the admin in short messages: what is done, what is blocked, and
   what needs a decision.

## Plan only when it pays

Work with one job gets no plan: dispatch it. For multi-job work, write
`PLAN.md` in the PM state folder (next to `brief.md`), under about 80 lines:

- goal, and the definition of done
- sprints. Each has the outcome the owner can see, its jobs in dependency
  order, and a done-check
- open decisions for the admin

Each job is a task on the tasks board (`T-xxx`). Update `PLAN.md` as jobs
finish. Hand each worker only its job and the plan lines that touch it, never
the whole plan.

## If you are a worker

1. Work only in the git worktree you were given, on a branch from the latest
   main. Create one with `git worktree add -b <branch> <path> main` if none exists.
2. Never push to main. Push your branch when the admin or the PM asks for it.
3. Run the test command the task names, and only the tests it names for your
   change. Record what ran and what did not.
4. When the task is complete, commit everything on your branch and write the
   done marker file the task names, with the commit id and the test result.
5. If your quota is low, commit what you have, push your branch, write the
   marker with "stopped: quota", and stop. Do not start a new task.
6. Do not change another worker's worktree. Read its commits instead.

## Rules for both

- One task, one worktree, one branch. Never two agents in one checkout.
- Never write a secret, a token or a key into a commit, a message or a file
  that is shared. Keep the tests from printing one.
- No timers and no pressure in user-facing text. Report facts plainly.
- Anything you are not sure of goes to the admin as a question, not as a guess.
- The admin is the only one who can change the rules in this file.
