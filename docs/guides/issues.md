---
title: Working an issue
---

# Working an issue

An issue is a project's unit of intent: a bug or a feature, filed in vincent or
[imported from GitHub](../features.md#start-from-an-issue) or
[Jira](jira.md). Work on it is done
by tasks created from it, and those tasks share **one main line of work** — a
main branch and a main worktree — so each task builds on what the last one
left instead of starting over from the project's base branch. This page
explains that model: where an issue sits on the board, what the main worktree
is and who holds it, how to run work beside it in a side task, and what to do
when that work merges back with a conflict.

The fields and routes are listed in the [issues reference](../reference/api.md#issues);
this page is the story behind them.

## Lanes

Every issue is on one of four lanes, derived by vincent from the issue and its
**root** tasks (fan-out lanes never count). A lane is never set by hand:
starting a task, finishing one, marking its work ready, or closing the issue
is what moves it. In the TUI, `m` [moves a card](tui.md#moving-an-issue-between-lanes--m)
by running that action for the lane you pick.

| Lane | When |
|---|---|
| `open` | The issue is open and no root task is unfinished or done: no task yet, or only cancelled ones. Also an issue a [handoff](handoff.md) delivered but left open: it was finished in part, and the rest is open work again |
| `in_progress` | The issue is open and some root task is not `done`, `aborted` or archived — `paused` included — or every root task has finished but the latest finished main task's work is not ready to hand off, or a [chat on the issue](#a-chat-on-the-issue) is its latest main-line work |
| `hand_off` | The issue is open, every root task has finished, and the latest finished main task's work is ready. The work is back with you: review it and close the issue. Nothing closes it for you |
| `done` | The issue is closed — completed, not planned or a duplicate, whatever its tasks are doing. Reopening it returns it to the lane its tasks give it |

Whether finished work is ready is the workflow's `hand_off:` key: `auto`, the
default, makes it ready when the task ends `done`; `explicit` leaves it not
ready unless a step ran `vincent task deliver --ready` (see the
[workflow schema](../reference/workflow-schema.md#hand_off)). Either way,
`vincent issue ready <id>` marks it ready and `vincent issue unready <id>`
sends a `hand_off` issue back to `in_progress`; both are refused while a root
task of the issue is still running. A newer finished task decides afresh.

Beside the lane, **attention** — the `!` badge — means one of the issue's root
tasks is waiting on you: `awaiting_input`, `awaiting_gate` or `blocked` — or
a chat on the issue is `awaiting_input` — or an imported issue's tracker
changed it since you last looked (its [upstream note](#imported-issues)). A
`paused` task carries none. Attention can show on any lane, `done` included.

The TUI's issues screen stacks the four lanes as foldable sections and hides
`done` until `s` shows it. Each card's task cell is worded for its lane — an
`in_progress` card names the task holding the main worktree and counts the
side tasks and merge-backs still running; its keys are in
[Using the TUI](tui.md#issues). From
a shell, `vincent issue ls --lane hand_off` lists one lane (the flag repeats);
the API takes `?lane=` on `GET /v1/issues`, and the MCP tool `issue_list` takes
`lane` in its `query`.

Beside its lane, an issue may carry a **handoff marker** — `pending` (a
handoff may claim it now), `claimed` or `waiting` (a handoff holds it),
`delivered` (handed off and left open) or `idle` (finished work that is not
ready). `vincent issue ls` prints it in the `LANE` cell, and
`--handoff pending` lists the issues with that marker; the API spells it
`handoff` on each row and takes `?handoff=`. The
[API reference](../reference/api.md#handoff-marker) has the full rule, and
[Handing work off](handoff.md) tells what a handoff does with the issue.

## The main worktree

A task created from an issue is the issue's **main** task unless you ask
otherwise. The first main task's branch becomes the issue's **main branch**,
and every later main task runs on that branch, in the same directory.

**One occupant at a time.** The main worktree is *occupied* while any of
these holds it:

- a main task that has started and not yet finished — even while it is
  `blocked`, `paused` or `awaiting_gate`;
- a main task that finished `done` or `aborted` but still has its worktree
  open in a [chat](../reference/api.md#a-chat-on-a-stopped-task) linked to it;
- a [chat opened on the issue](#a-chat-on-the-issue) that is not closed,
  archived or handed off.

A main task created while the worktree is occupied is **queued, never
refused**. It waits `queued` with no error and no reason, and is admitted once
the occupant lets go. `vincent task add` says so on stderr:

```sh
vincent task add --project 1 --issue 7
```

```
queued behind #61 (main worktree busy); pass --separate-worktree to run now
task 62 created: Crash on cold start (adhoc, branch vincent/61-crash-on-cold-start)
  from issue 7: Crash on cold start
```

The branch is task 61's: task 62 continues the issue's line rather than
cutting a new one.

**The hand-over.** When the next main task is admitted, the finished main task
before it hands over its worktree as it stands — **uncommitted changes
included**. The new task's `base_sha` is the branch's tip at that moment, and
the earlier task's commits and diff stop there, so each task shows its own
work.

A main task that blocks or waits at a gate keeps the worktree, so every main
task queued behind it waits too until you answer, retry, skip or cancel it.
If you need work done meanwhile, run it as a side task.

**Seeing the occupant.** In the TUI, an `in_progress` card on the issues
board reads `● #61 running` (or whichever state the occupant is in), and the
issue detail has a **Main worktree** section naming the branch and the task
holding it, or `free` — `enter` on it opens that task. See
[Using the TUI](tui.md#issues).

`vincent issue show 7 --json`, `GET /v1/issues/7` and the MCP tool
`issue_get` carry it too:

```json
"main_worktree": { "branch": "vincent/61-crash-on-cold-start", "occupant_task_id": 61, "occupant_state": "running" }
```

`occupant_task_id` and `occupant_state` are `null` when nothing holds the
worktree, and `main_worktree` is absent while the issue has no main branch.
The human output of `vincent issue show` does not print it. `vincent task
show` prints each task's role: a `worktree` row reading `main` or `side`, for
a side task a `merge` row reading `manual` or `agent`, and for a merge-back
task a `merge-back of` row naming the side task it merges.

## Side tasks and merge-back

A **side task** runs now, beside the main line: in a worktree of its own, cut
from the issue's main branch, and merged back into it when it is done. Ask for
one with `--separate-worktree`:

```sh
vincent task add --project 1 --issue 7 --separate-worktree
vincent task add --project 1 --issue 7 --separate-worktree --merge agent
```

`--merge` picks how the merge-back handles a conflict:

- **`block`** (the default, shown as `manual`) — the merge runs automatically;
  on a conflict it stops and blocks for you. This is the same behaviour as a
  `fan_out` step's [`on_conflict: block`](workflows.md#merge-and-conflicts).
- **`agent`** — a built-in resolver, run with the side task's agent, model and
  effort, tries to resolve the conflict first. If it fails, or leaves conflict
  markers behind, the merge-back blocks exactly as `block` does.

A side task needs a main branch to fork from. On an issue with no main task
yet it is refused (`issue 7 has no main branch yet; create a main task
first`), and while the first main task is still queued or paused its branch is
not in git yet, which is refused as a `base_branch` that does not resolve.
Start a main task first. The side task is cut from the main branch as it is
on your machine: nothing is fetched and the main worktree is not touched.

**The merge-back task.** When a side task finishes `done` with commits of its
own, vincent creates a **merge-back** task: a queued main task of the issue,
titled `Merge task {side} into issue #{issue}`, running the workflow
`__merge_back`. That title is how you recognise it on the board. It waits for
the main worktree like any main task, then merges the side branch with
`--no-ff`. A clean merge ends `done`.

- A side task with no commits past where it was cut creates no merge-back, and
  neither does one whose branch is already on the main branch.
- A side task has at most one pending merge-back. A follow-up that finishes it
  again while one is pending creates no second one; the pending one merges the
  side branch's tip as it is when it runs.

## When a merge-back blocks

A merge-back blocks with one of these reasons. Each is in the
[failure reasons table](../reference/task-lifecycle.md#failure-reasons).

- [`merge_conflict`](../reference/task-lifecycle.md#failure-reasons) — the
  merge conflicted, and the issue's main worktree is left mid-merge on
  purpose. Resolve the files there, stage them, and **retry**: the merge-back
  commits your resolution. Or **skip** it, ending it without merging, or
  **cancel** it. Both run `git merge --abort`, so the next main task gets a
  clean worktree; the side task's branch stays where it is.
- [`merge_source_missing`](../reference/task-lifecycle.md#failure-reasons) —
  the side task was deleted, or its branch is gone from git. There is nothing
  to merge: skip or cancel.
- [`merge_target_missing`](../reference/task-lifecycle.md#failure-reasons) —
  every main task of the issue was archived and the main branch was deleted
  too. There is nothing to merge into: skip or cancel.

Two more can block any main task, a merge-back included, as it takes over the
worktree:

- [`issue_branch_checked_out`](../reference/task-lifecycle.md#failure-reasons) —
  the issue's main branch is checked out in the project's own checkout. An
  issue's main tasks never run there. Switch that checkout to another branch,
  then retry.
- [`repo_operation_in_progress`](../reference/task-lifecycle.md#failure-reasons) —
  the previous main task left a merge, rebase, cherry-pick, revert or bisect
  half done in the worktree, so it keeps the directory. Finish or abort the
  operation there, then retry.

If a chat on the previous main task holds the directory instead, see
[Projects and worktrees](troubleshooting.md#projects-and-worktrees) in
Troubleshooting.

## A chat on the issue

`T` on the issues list or the issue detail in the TUI, `vincent chat start
TITLE --project ID --issue ID`, or `POST /v1/chats` with `issue_id` opens a
chat that works the issue's main line itself, in the main
worktree, the way a main task does. An issue with no main branch yet gets one
cut for the chat; otherwise the chat takes the main branch and receives the
directory from the main task or chat before it, uncommitted work included.
The issue moves to `in_progress`, and the chat's first turn carries the
issue's title, body and comments.

The chat is an occupant like any other: it is refused
`409 issue_worktree_occupied` while a main task holds the worktree, and
`409 issue_has_live_chat` while another chat on the issue is open; a main task
created while the chat holds it — a merge-back included — waits `queued`.
`vincent chat close` lets go of the worktree and leaves the directory, as it
stands, for the next main task or chat; archiving lets go too. The branch
stays the issue's main branch either way, so archiving every main task no
longer drops it while such a chat carries it, and
`DELETE /v1/chats/{id}?delete_branch=true` is refused with
`409 issue_chat_branch`. The issue stays `in_progress` until a main task finishes
after the chat. `vincent chat handoff` turns the chat into the issue's next
main task in the same worktree. See
[A chat on an issue](../reference/api.md#a-chat-on-an-issue) for the full
rule.

In the TUI the issue detail's **Work** tab lists every task and chat the issue
has, newest first, archived and closed ones included: a chat opened on the
issue, one opened on any of its tasks, and one handed off into one. `tab` or
`]` switches to it from the description, and `enter` on a row opens the task
or the chat. See [Issues](tui.md#issues) in the TUI guide.

## Imported issues

An issue imported from [GitHub](../features.md#start-from-an-issue) or
[Jira](jira.md) is a **snapshot**: the import copies its title, description,
labels, state and comment thread, and from then on it is vincent's own
issue. You and your agents edit, label, close, reopen and comment on it
exactly as on an issue filed in vincent, and **nothing is ever written back
to the tracker** — closing it here leaves the GitHub issue or Jira ticket
open, and a comment here is never posted there. The issue keeps its source
reference and link, so you can always go and look.

The other direction is a note, not a change. The sync keeps watching each
imported issue, and when its tracker closes it, reopens it, or edits its
title, description or labels, vincent records what it saw and raises the
issue's **upstream note** — the issue itself stays as it is. The note sets
the issue's `!` [attention](#lanes) badge, shows as the `upstream` line on
the issue's page (`closed upstream (Done · Won't Do)`, `reopened upstream`,
`changed upstream`), appears as `source.note` in the API, and fires the
`upstream_changed` action of an [`issues` trigger](triggers.md#issues-watch-the-projects-issues).
A GitHub close shows its reason (`not_planned`); a Jira one its status and
resolution.

Three things clear the note:

- **Dismiss it** — you have seen it and the issue stays as it is: `u` on the
  issue in the TUI, `vincent issue dismiss <id>`, or
  `POST /v1/issues/{id}/upstream/dismiss`.
- **Re-pull** — take the tracker's version in: `P` in the TUI (it asks
  first), `vincent issue refresh <id>` (asks on a terminal; pass `--yes`
  from a script), or `POST /v1/issues/{id}/refresh`. The title, description
  and labels are replaced with the tracker's, comments added there since the
  import are appended (ones already copied are updated), and your own
  comments and the issue's state are left alone. A tracker close is
  therefore never copied: close the issue here if you agree.
- **Close or reopen the issue here** — that is your answer to it.

The next change upstream raises the note again. An agent may do any of the
three; a re-pull reads the tracker and writes only to vincent.

A re-pull is refused, and changes nothing, when the issue was never imported
or a rebind left it unbound (`issue_not_imported`), when the provider is
switched off or has no client (`source_unavailable`), when the tracker no
longer lets vincent read the issue — deleted, hidden or moved out of reach
(`upstream_unreadable`) — or when the read fails (`upstream_failed`, with
the reason). An issue that moved on its tracker to a place vincent can still
read is followed silently; one that disappeared is simply left as it is.

## Follow-ups, chats, deleting and archiving

**A predecessor is history.** Once a finished main task has handed the
worktree to a later one, a follow-up on it is refused, and so is opening a
chat on it: [`409 issue_worktree_moved`](../reference/api.md#errors), with
`holder_task_id` naming the task that holds the worktree now. The CLI names
it too. Continue in that task, or start a new main task.

**Deleting an issue** is refused with `409 issue_has_live_main_task` while any
of its main or side tasks has not finished — a side task's completion creates
a merge-back on the issue, so the issue must still be there. Finish or cancel
the task named in the error, then delete again. It is refused with
`409 issue_has_live_chat` while a chat on the issue is open; close or archive
it first.

**Archiving.** While another unarchived main task carries the main branch,
archiving a main task never deletes the branch. When every main task of the
issue has been archived, and no [chat on the issue](#a-chat-on-the-issue)
carries the branch, the issue has no main branch any more and the next main
task cuts a fresh one. A merge-back created before that checks the old
branch out again and merges into it, or blocks `merge_target_missing` if it
was deleted.

## Closing an issue archives its tasks

When an issue closes — from vincent or by a delivery — the daemon archives the issue's finished tasks once nothing on
the issue is still working: side tasks and merge-backs first, the main tasks
last, so no merge-back loses the branch it lands on. If a side task or merge-back cannot be archived, the main tasks
wait with it. It waits for every task of the issue to finish and for any chat
on the issue to close, and while a [handoff](handoff.md) still holds
the issue. Only tasks that existed when the issue closed are archived. It never
forces: a task with uncommitted changes, or one locked by an open linked chat,
is left as it is with a warning in `daemon.log`. Closing the linked chat
retries it. Committing or discarding the changes does not, since the daemon
sees no event for that: archive the task yourself — archiving a side task
or merge-back by hand also retries the main tasks waiting on it — or it waits
for a later event on the issue. Chats are never archived, and a closed chat on the issue may still
name the issue's worktree directory afterwards; nothing reclaims it yet.
[`vincent doctor`](../reference/cli.md#vincent-doctor)'s Issue archive group
lists every such task with the reasons holding it, and any such directory.
Reopen the issue before it happens and nothing is archived. A close on an
imported issue's tracker closes nothing here: it raises the issue's
[upstream note](#imported-issues), and the archive follows only when you
close the issue in vincent.

### What auto-archive never touches

The auto-archive acts only on tasks started from an issue, and only once that
issue is closed. These are out of its scope by design, and it never archives
them. Each of them is still archived once it has sat finished for
[`archive_finished_tasks_after`](../reference/configuration.md#archive_finished_tasks_after)
(12 hours by default), which is a separate clock that does not care about the
issue:

- **A task with no issue.** Only tasks started from an issue are archived when
  it closes. That includes a task started on its own, a task that files issues
  or starts tasks on them but has no issue itself, and a
  [handoff](handoff.md)'s own task.
- **A task whose issue is still open.** A task can be `done` long before its
  issue closes — for example while a handoff delivers its work. The issue's
  main task stays on the board while a handoff holds the issue; the rest go on
  the clock above.
- **A task started after the issue closed.** Someone chose to work there, so the
  close leaves it alone.

### What auto-archive waits for

These tasks are in scope, but held: each is archived later, once something
on its issue moves, or when you archive it yourself.

- **Every task of an issue that still has unfinished work.** One task of the
  issue left `blocked`, `paused`, or waiting at a gate or for an answer — even
  an attempt you abandoned — holds all of them, as an open chat on the issue
  does. Cancel or finish it, and the archive follows on its own.
- **Tasks of an issue closed before you upgraded, or while
  `archive_tasks_on_issue_close` was off.** There is no catch-up. Such an issue
  is archived only if something later happens on it — a task of it finishing,
  or one archived by hand, for example. Otherwise archive its tasks yourself.
- **A task with uncommitted changes.** It is never forced, and committing or
  discarding the changes records no event, so only a later event on the issue
  retries it. Clean the worktree, then archive it yourself
  (`vincent task archive <id>`, or `--force` to discard the changes).
  Archiving a held side task or merge-back by hand also releases the main
  tasks waiting on it.

### Finding out why a task is held

With `archive_tasks_on_issue_close` on, [`vincent doctor`](../reference/cli.md#vincent-doctor)
prints an **Issue archive** group whenever something is held. Each `held` row
names one task and every reason holding it; the reasons are listed under
[`vincent doctor`](../reference/cli.md#vincent-doctor), and what to do about
each is in [A closed issue's tasks are still on the board](troubleshooting.md#a-closed-issues-tasks-are-still-on-the-board).
The group only reports: it never archives anything. A finished task that is
*not* listed is one of the three cases under
[What auto-archive never touches](#what-auto-archive-never-touches) — out of
scope, not a stuck archive.

Turn this off with
[`archive_tasks_on_issue_close: false`](../reference/configuration.md#archive_tasks_on_issue_close).

## From the API, MCP, triggers, a chat and the TUI

Everything above is available from every surface:

- **API.** `POST /v1/tasks` with `issue_id` creates a main task; add
  `"merge_back": {"on_conflict": "block"}` or `"agent"` for a side task. A
  task reads back `issue_worktree` (`main` or `side`) and `merge_back`; a
  main task created behind an occupant names it in the `201` as
  `main_worktree_occupant_task_id` (or `main_worktree_occupant_chat_id` behind
  a chat on the issue); an issue carries `main_worktree`. See
  [The issue's main branch](../reference/api.md#the-issues-main-branch).
- **MCP.** `task_create` takes the same body, and `issue_get` returns the
  same issue, `main_worktree` included. See
  [What the tools are](mcp.md#what-the-tools-are).
- **Triggers.** A [`create_task`](triggers.md#create_task) action with
  `issue` takes `merge_back: {on_conflict: block|agent}`.
- **A chat handoff.** [`vincent chat handoff --issue ID`](../reference/cli.md#vincent-chat-handoff)
  on an issue that already has a main branch makes the task a side task,
  merged back with `block` unless `--merge agent` asks for the resolver. On an
  issue with no main branch yet, the chat's branch becomes the main branch,
  the task is the issue's main task, and `--merge` does nothing. A chat
  started with `--issue` hands off into the issue's next main task, with no
  flag needed.

- **The TUI.** Once the issue has a main branch, the new-task form opened
  with `a` has a **worktree** row, `main` or `separate`, preselecting
  `separate` while the main worktree is busy and naming the task that holds
  it. `separate` adds a **merge back** row, `manual` (`block`) or `agent`.
  An issue with no main branch yet shows neither row: the task is its first
  main task. `T` on either issue screen opens a chat on the issue, or reopens
  the one holding its main worktree; a chat occupant is named on the row and
  in the Main worktree section. See [Using the TUI](tui.md#issues).
