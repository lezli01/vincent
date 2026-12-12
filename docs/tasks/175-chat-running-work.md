# 175 — What a chat is running

**Status:** ✅ done (6/6) · **Opened:** 2026-12-12

"Make sure the chat TUI shows subagents and commands being executed and being
waited on by the main thread, and make them selectable to see details about
them." A turn held open by background work (task 133) showed `working` beside an
answer that was already on screen, and nothing named what it was waiting for.
Task 133 left that as an open question. The decisions below were settled with
the author on 2026-12-12; 11 and 12 were made while building.

Conventions for this file are in [the tasks README](README.md).

## What this changes

- **Task 160 decision 4** — **amended**. `enter` or a click on a subagent or a
  shell command opens its details; every other call still expands in place.
- **Task 133's open question** on showing the hold — **settled**.
- **Task 109's "background shells are out of scope"** (§9.2) — **superseded**.
  Their start and end lines are `agent.task` records. The rail is unchanged.

## Tasks

All land in one pull request, at the author's request.

- [x] **175.1** The agent layer: `EventTask`, `TaskController`, `WorkSet`, the
  shell commands and bodies of all four dialects, claude's `stop_task` and
  `get_task_output`, the 2.1.346 capture. ✓ 2026-12-12
- [x] **175.2** The runner: the live list, the waiting state,
  `chat.work_changed`, `chat.work`, `vincent.work_finished`. ✓ 2026-12-12
- [x] **175.3** The API and client: the list, the stop, one call's details,
  `waiting_on`. ✓ 2026-12-12
- [x] **175.4** The TUI: the strip, the details pane, the stop, `alt+j`, the
  board's card. ✓ 2026-12-12
- [x] **175.5** Spec, guides and references. ✓ 2026-12-12
- [x] **175.6** `scripts/175-gate.sh`, over the fake agent. ✓ 2026-12-12

## Decisions

1. **A strip above the composer**, not a side panel and not a pinned line in
   the conversation. It takes rows only while something runs.
2. **A row is a subagent or a command the main agent started.** File reads and
   edits last milliseconds; a subagent's own command is part of its row.
3. **Four rows, then a count.** Finished rows disappear at once: the
   conversation already has the ending.
4. **Waiting is said, not inferred.** The spinner and the board's card name it.
   It is not a new chat state: every rule about a live turn still holds.
5. **`alt+j` hands the strip the keyboard**; `↑` in an empty composer was taken
   by the prompt history.
6. **Details replace the conversation**, as the diff does. A popup would hide
   the composer, and an in-place expansion cannot hold a subagent's whole run.
7. **The same details open from the conversation**, for work that has ended.
8. **One background task can be stopped**, after a `y`, where the agent has a
   request for it. Claude does. Blocking work cannot be stopped alone.
9. **The daemon owns the list.** A client that joins late cannot rebuild it from
   a transcript tail. The chunk says only that it changed, so the wire shape
   has one definition.
10. **Chats only.** The events and records are shared with task steps, whose
    view is a later question.
11. **A blocking command waits one second for its row.** Most end sooner, and a
    row for each would move the conversation up and down. With the keyboard in
    the strip every command is listed, so a selection never depends on the
    clock.
12. **TUI only, with no `vincent chat` counterpart.** The list is a live view
    and is of no use printed once. The three routes are open to curl.

## Evidence

Claude 2.1.346, live, 2026-12-12: `stop_task` ends one task and does **not**
wake the model, so a run held only for it closes after 3 s; a task that finishes
by itself wakes it within about 0.2 s. `get_task_output` answers during the run
and after the command ended. `Monitor` is a `local_bash` task. A subagent's
shell is marked `owned_by_subagent`.

## Follow-ups

- Task steps could show the same strip; the parsing is shared already.
- Screenshots are regenerated at the next release.
