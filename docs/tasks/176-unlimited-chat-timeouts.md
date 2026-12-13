# 176 — No time limits on a chat by default

**Status:** ✅ done (3/3) · **Opened:** 2026-12-12

"I want to modify the timeouts which are relevant to chat sessions to be
unlimited by default." A chat turn ran on a task step's clocks: 60 minutes of
work, 24 hours for an answer, 30 minutes for background work. A shell command in
a chat had a fixed 2 minutes.

Conventions for this file are in [the tasks README](README.md).

## What this changes

- **[Task 067](067-chats-in-the-tui.md) decision 1**, "no new `defaults.*` key" —
  **superseded**. It held while the two numbers were the same. Now they are not.
- **[Task 170](170-chat-polish.md) decision 3**, the fixed 2-minute timeout —
  **superseded**. The 256 KiB output cap stands.
- **[Task 133](133-background-work-across-a-result.md) decision 3** — **amended**
  for chats only. A step keeps its 30 minutes.

## Tasks

- [x] **176.1** The `chat:` block in config, API, client, CLI and the settings
  screen, and the chat runner on it. ✓ 2026-12-12
- [x] **176.2** `ctrl+x` stops a shell command in a chat with no turn running.
  ✓ 2026-12-12
- [x] **176.3** Spec and references. ✓ 2026-12-12

## Decisions

1. **A `chat:` block, not larger `defaults:`.** Raising the shared keys would
   have taken the limit off unattended task steps, which have nobody to stop
   them. Inheriting from `defaults:` when the file sets it was also rejected:
   the generated file writes those keys out, so no existing installation would
   have changed.
   *Amended 2026-12-13 by [task 177](177-unlimited-step-timeouts.md): a task step
   has no limit by default either. The two blocks stay apart.*
2. **No limit is the word `unlimited`.** `0` already means "end at the first
   answer" on `background_wait`, the opposite. On the other three `0` is
   refused rather than given a second spelling.
3. **All four limits, background work and the shell included.** The cost is
   known: a server the agent leaves running holds the turn, and later messages
   queue behind it, until it is stopped. Task 175 made that visible and, on
   claude, stoppable on its own.
4. **What can run forever must be stoppable where it runs.** `ctrl+x` refused
   when no turn was running, so a command in an idle chat could only be stopped
   from the CLI.
5. **The other bounds stay:** `transcript_max_bytes`, the shell output cap and
   `max_parallel_chats`.
