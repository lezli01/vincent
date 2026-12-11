# Task 142 gate — Jira issue sync

**Acceptance (task 142.18):** a project bound to a Jira Cloud site imports
its open issues, keeps them in sync both ways through the durable outbox,
refuses what must be refused, and reports what went wrong — proved over curl
against a real daemon and `cmd/fakejira`, on Linux, macOS and Windows.

**Amended 2026-12-11 (task 172):** an imported issue is now vincent's own
and nothing is written to Jira. The gate was rewritten to prove that and has
twelve scenarios; the outbox, read-only, conflict, no-transition and
granted-write scenarios are gone with the code they tested.

## Scripted: `scripts/142-gate.sh`

Each scenario runs its own daemon and its own fake Jira over its own files;
`VINCENT_GATE_SCENARIO=N` runs one alone. The fake serves the built-in
corpus (project `VIN` with VIN-1 *To Do*, VIN-2 *In Progress* and VIN-3
*Done*, and a second project `OPS`) on a port it chooses and writes to a
file. The project is bound to it over the API as
`issue_source: {provider: jira, jira: {site: http://127.0.0.1:<port>,
projects: [{key: VIN}]}}` (the list form since task 146) — plain `http` is accepted for a loopback host only —
and the daemon reads the credential from `JIRA_USER` and `JIRA_API_TOKEN`.
What the daemon sent is read from the fake's request log.

| # | Scenario | Asserts |
|---|---|---|
| 1 | the import | VIN-1 and VIN-2 imported, open, `source.provider: jira`, keyed, with no note; the Done VIN-3 not imported; the sync status `jira`, ok, import complete |
| 2 | idle sync | a forced sync over an unchanged corpus asks Jira and records no `issue.updated`, and no issue's version moves |
| 3 | closed in Jira | Done transitions POSTed to the fake leave VIN-1 and VIN-2 open, each with a note in Jira's words (`Done · Won't Do`, `Done · Done`) and one `issue.upstream_changed` by `sync`; no `issue.state_changed` |
| 4 | human close | a local close and comment on VIN-1 send no request to Jira, and leave no note |
| 5 | re-pull | a comment and a close in Jira raise VIN-2's note; `POST /v1/issues/{id}/refresh` appends the comment beside the local one, keeps the issue open, clears the note and writes nothing |
| 6 | `jira.enabled: false` | set over `PATCH /v1/config`, the sync status says `disabled`, a sync and a local close make no request, and a re-pull is a 409 `source_unavailable` |
| 7 | moved and deleted | after `fakejira move VIN-1 OPS OPS-7` and `fakejira delete VIN-2` and a sync now, VIN-1 is followed to `OPS`/7 with the `OPS-7` URL, silently; VIN-2 is left as it was; a re-pull of it is a 409 `upstream_unreadable` |
| 8 | agent close | an agent's `issue_close` on VIN-1 over MCP succeeds, and no request reaches Jira |
| 9 | the thread | the import copies the public comment only; a later public comment waits for a re-pull, which takes it; restricted comments — the corpus's own, and one POSTed during the run — are never copied |
| 10 | handoff | a `role: handoff` task comments on and closes VIN-2 through the CLI, here only; its retired `issue.comment`/`issue.close` grant is dropped; no request reaches Jira |
| 11 | missing credential | the daemon restarted without `JIRA_API_TOKEN` reports `no_credential` and sends no request |
| 12 | GitHub origin | a Jira-bound project whose origin is GitHub resolves to `jira`; `vincent github pr link` still links a pull request through `gh`, and `gh` is never asked for issues |

Scenario 9 proves only that a comment restricted *before* it is read is
never copied. A comment copied while public and restricted afterwards is
task 142's open question 12, which this gate deliberately does not settle.

Scenario 7 asserts the moved issue's new location through `source.repo`,
`source.number` and `source.url`. Its `source.key` and `source.ref` still
read `VIN-1` after the move at the time of writing; that is recorded for a
follow-up rather than asserted here.

A run against a real Jira site is not part of this gate: the real-site facts
are task 142.3's (#899).

## Platforms

`ci.yml`'s `gate-group` runs it in group 1 on Linux, macOS and Windows. It is
the first gate with a background HTTP server: the fake binds `:0` and writes
its port to a file the gate polls for, and the gate stops it with
`POST /_fake/shutdown` and waits for it to exit before removing its
directory, because Windows has no graceful signal for a console-less child.

## Runs

| Date | Where | Result | By |
|---|---|---|---|
| 2026-11-06 | `scripts/142-gate.sh` on macOS (darwin/arm64) | PASS, all fifteen scenarios, and scenario 10 alone | task 142.18 |
| — | Linux and Windows | not yet run: the first run there is the gate's pull request's CI | |
