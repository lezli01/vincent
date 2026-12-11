# Task 143 gate — auto-archive on issue close

**Acceptance (task 143.5):** when an issue reaches `closed`, by the API or by
a sync from GitHub or Jira, the daemon archives the settled tasks it started, with
`archived_by: "issue_closed"` on the archive event; the unattended archive
deletes an empty branch locally and never on the remote, never forces a dirty
worktree — which `vincent doctor` then reports as held, without a problem —
archives a task that was unsettled at the close once it settles, archives
nothing of an issue reopened before its task settled, and does nothing at
all with `archive_tasks_on_issue_close: false`.

**Amended 2026-12-11 (task 172):** a sync no longer closes an issue — a
close on GitHub or in Jira only raises the issue's upstream note — so it no
longer archives anything. Scenarios 4 and 7 now prove that negative.

## Scripted: `scripts/143-gate.sh`

Seven scenarios over curl, `vincent doctor --json` and git, each with its own
daemon, run in `ci.yml`'s `gate-group` (group 1) on Linux, macOS and Windows.
No agent CLI is involved: every step is an `exit 0` command step or a manual
gate, the GitHub half is `cmd/fakegh` installed as `gh`, and the Jira half
is `cmd/fakejira` on a loopback port, edited only through its REST routes.

| # | Scenario | Asserts |
|---|---|---|
| 1 | close by API | `delete_remote_branch_on_archive: true`; a done main task with no commits, its branch pushed to a bare `origin`, reaches `archived` after `POST /v1/issues/{id}/close`; its `task.state_changed → archived` event carries `archived_by: "issue_closed"` and the `issue_id`; the local branch is gone and `git ls-remote origin` still lists it (decision 6) |
| 2 | close while running | a task waiting at a manual gate is still `awaiting_gate` after the close (ordering barrier); approved, it reaches `archived` from `done` |
| 3 | dirty worktree | an untracked file in a done task's worktree: after the close and the barrier the task is still `done`, doctor's `issue_archive.held` lists it with `dirty` among its `reasons`, `problems` is empty and doctor exits 0 (decision 16), and the file is still there |
| 4 | closed on GitHub | an issue imported from the fake GitHub is closed in its corpus; after `POST /v1/projects/{id}/issues/sync` it reads `open` with `source.note.state: closed`, its done task is still `done` once the barrier is archived, and the fake's argv log shows no write; closed here afterwards, the task is `archived` with `archived_by: "issue_closed"` |
| 5 | reopen before settle | closed then reopened while its task waits at a manual gate; approved, the task reaches `done` and is still `done` once the barrier is archived |
| 6 | key off | with `archive_tasks_on_issue_close: false` a closed issue's done task stays `done` over a 10 s window, and doctor's `issue_archive` is `enabled: false` with both lists empty |
| 7 | closed in Jira (Won't Do) | an issue imported from the fake Jira (VIN-1) has a done task; the gate POSTs transition `31` (Done) with resolution "Won't Do" to the fake's REST API, then `POST /v1/projects/{id}/issues/sync`; the issue reads `open` with a note saying `closed` and `Done · Won't Do`, the task is still `done` once the barrier is archived, and the fake's request log has no write addressed by an issue id ([#988](https://github.com/lezli01/vincent/issues/988)) |

The **ordering barrier** in scenarios 2, 3, 4, 5 and 7 is a second issue of the
same project whose done task must archive: closed after the asserted event
and waited for. The worker walks the event table in order from one cursor,
so once the barrier is archived the earlier events have been processed.
Scenario 6 has no barrier — with the key off the worker reads nothing — and
is the gate's one bounded-window negative assertion.

Scenarios 4 and 7's "no write" is the fake's request log alone: since task
172 nothing writes to an issue tracker, so there is no outbox to settle
first.

## Runs

| Date | Where | Result | By |
|---|---|---|---|
| 2026-11-05 | `scripts/143-gate.sh` on macOS (darwin/arm64) | PASS, all six scenarios | task 143.5 |
| 2026-11-17 | `scripts/143-gate.sh` on macOS (darwin/arm64) | PASS, all seven scenarios; scenario 7 also alone (`VINCENT_GATE_SCENARIO=7`) | #988 |
