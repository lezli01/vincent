{% raw %}

# HTTP API

The daemon serves REST + SSE on loopback. Every client — the TUI, the
`vincent` subcommands, your script — uses this and nothing else.

- [Transport and auth](#transport-and-auth)
- [Errors](#errors)
- [Request bodies](#request-bodies)
- [Daemon](#daemon)
- [Doctor](#doctor)
- [Projects](#projects)
- [Workflows](#workflows)
- [Triggers](#triggers)
- [Tasks](#tasks)
- [Chats](#chats)
- [Transcripts and diffs](#transcripts-and-diffs)
- [Events (SSE)](#events-sse)
- [MCP](#mcp)

---

## Transport and auth

- HTTP/1.1 + JSON on `127.0.0.1` only. **No TLS** — it is loopback.
- Every request needs `Authorization: Bearer {token}`, where the token is the
  contents of `{data_dir}/token` (created `0600`). This is what keeps other
  local users and drive-by browser requests out; CORS is additionally disabled.
- **Discovery:** read `{data_dir}/daemon.json` for the port, then
  `GET /v1/health`.
- **Versioning:** path-prefixed (`/v1`), additive changes only within a version.
- **`Idempotency-Key`** (optional, `POST /v1/tasks` and `POST /v1/issues`
  only) makes a create replayable: if the daemon committed the task or issue but
  you never saw the response, re-sending the *same body* under the *same key*
  returns it instead of making a second one. Up to 255 bytes of printable
  ASCII; anything else is `400 validation_failed`. Keys are scoped to the route and kept for **24
  hours**, which is fixed rather than configurable. Every other mutating route
  is already replay-safe and ignores the header — see
  [`POST /v1/tasks`](#tasks) for what a replay returns.

```sh
DATA_DIR=${VINCENT_DATA_DIR:-$HOME/.local/share/vincent}
PORT=$(jq -r .port "$DATA_DIR/daemon.json")
TOKEN=$(cat "$DATA_DIR/token")
curl -s -H "Authorization: Bearer $TOKEN" "http://127.0.0.1:$PORT/v1/info" | jq
```

## Errors

```json
{ "error": { "code": "invalid_state",
             "message": "task 7 is running, not queued",
             "details": { "state": "running" } } }
```

Codes are stable `snake_case` strings; HTTP status codes are used properly.
`details` is optional and carries values a client should branch on rather than
parse out of prose — an invalid state transition is always `409` with
`details.state` set to the state actually found. It is omitted when empty.

Almost every `409` carries the code `invalid_state`; what varies is `details`. A
conflict that is not about a task's state names itself in `details.reason` —
`idempotency_key_reused` when an `Idempotency-Key` is re-sent with a different
body, the GitHub integration's reasons on the issue routes, and why a trigger
is not armed on its [ingress](#pushing-an-event). Branch on `details`, not on a
per-case code.

The exceptions are the chat conflicts and the issue main-worktree conflicts,
which have codes of their own because a client does something different for
each:

| Code | Means | `details` |
|---|---|---|
| `chat_cap_reached` | A chat turn was refused because `max_parallel_chats` chats already hold a live process ([Sending a turn](#sending-a-turn)) | `state` |
| `repo_operation_in_progress` | A chat hand-off was refused because its worktree is partway through a git operation | `operation` |
| `task_locked_by_chat` | A task action was refused because a [chat linked to the task](#a-chat-on-a-stopped-task) is open. Close that chat, or `cancel` the task | `chat_id` |
| `task_has_no_worktree` | A chat cannot be opened on this task: it never got a worktree, and vincent does not create one for a chat. Also a chat on a task that has lost its worktree, asked for its [skills](#skills) | `state`, `action`; `task_id` from the skills route |
| `chat_linked_to_task` | Archive, hand-off, or a delete with `delete_branch=true` on a chat linked to a task. The worktree and branch are that task's | `task_id`, `state`, `action` |
| `issue_worktree_moved` | A `follow_up` or chat on an issue's main task that finished and handed the issue's worktree to a later main task. Continue in that task, or start a new main task | `holder_task_id`, `state` |
| `issue_has_live_main_task` | An issue delete was refused because one of the issue's main or side tasks has not finished. Finish or cancel it, then delete again | `task_id` |
| `issue_worktree_occupied` | A [chat on an issue](#a-chat-on-an-issue) was refused because a main task, or another chat, holds the issue's main worktree | `task_id` or `chat_id` |
| `issue_has_live_chat` | A second chat on an issue, or an issue delete, was refused because a [chat on the issue](#a-chat-on-an-issue) is open. Close or archive it first | `chat_id` |
| `issue_chat_branch` | `DELETE /v1/chats/{id}?delete_branch=true` on a chat opened on an issue: its branch is the issue's main branch | `issue_id`, `branch` |
| `handoff_item_resolved` | A handoff item verb named an item already `delivered`, `returned` or `released` with another outcome, or — on a settled handoff — one that is not `waiting`. Nothing was recorded for any item of the call. Repeating an item's own outcome is not refused: it changes nothing | `outcome`, `issue_id` |
| `issue_in_handoff` | A task create, a chat hand-off or a `follow_up` would add work to an issue a handoff has claimed. Only the handoff's own task may add work to it until the handoff returns or releases the issue | `handoff_id` |
| `issue_not_eligible` | [`POST /v1/handoffs`](#handoffs) named an issue it may not claim: missing, in another project, closed, not in `hand_off`, already claimed, or already delivered. Nothing was created | `issue_id`, and `handoff_id` when a handoff in the same project claims it |
| `step_range_unrecorded` | [`GET …/diff?step_run=`](#transcripts-and-diffs) named a step run with no recorded commit range. Show the whole-task diff instead | |
| `nothing_to_hand_off` | A handoff's `select` found no eligible issue. Nothing was created | |
| `grant_needs_human` | An agent — an MCP call, or a request from a workflow step or chat agent — asked for a handoff with a grant. Only a human gives one; the same request without `grant` succeeds | |

## Request bodies

Three rules apply to every request body, before the endpoint sees it.

**One JSON document.** A body is one JSON value followed only by whitespace.
Two concatenated documents — a retry that rewrites the body, a `jq -c` loop
piped into one `curl -d @-` — are `400 invalid_json`. Nothing after the first
document is ever acted on, and nothing is silently discarded.

**Bounded.** Bodies are read up to a fixed limit and no further. Over it is
`413 payload_too_large` with a message naming the limit; the body is never
echoed back.

| Limit | Bytes | Applies to |
|---|---|---|
| Ordinary request body | 64 KiB | every route not listed below |
| Large request body | 4 MiB | `POST /v1/tasks`, `POST /v1/resolve`, `POST /v1/tasks/{id}/retry`, `/repair`, `/answer`, `POST /v1/workflows/validate`, `PATCH /v1/workflows`, `POST /v1/triggers/validate`, `PATCH /v1/triggers/{id}`, `POST /v1/triggers/{id}/test`, `POST /v1/triggers/{id}/events` — the bodies that carry a prompt, a workflow or trigger source, or a vendor's event payload |
| `yaml` in `POST /v1/workflows/validate` | 1 MiB | the same bound a workflow file gets when the registry loads it |

Individual fields are bounded too — over one is `400 validation_failed` naming
the field and the limit:

| Field | Bytes / count |
|---|---|
| `title` | 1 KiB |
| `description` | 64 KiB |
| project `name`, `branch_name`, `base_branch`, `branch_override` | 512 B |
| `prompt`, `prompt_override` | 1 MiB |
| `run_override` | 16 KiB |
| one `fields` key | 256 B |
| one `answers` key | 64 KiB |
| one `fields` / `answers` value | 64 KiB |
| `fields` / `answers` entries, values per answer | 100 |
| `ops` entries in one `PATCH /v1/workflows` or `PATCH /v1/triggers/{id}` | 512 |

The two keys differ because they are different kinds of thing. A `fields` key is
a short identifier you choose. An `answers` key is not yours to choose at all: it
is the agent's question text, which the answer is keyed by and which the daemon
hands back to the CLI unchanged, so it is bounded like the prose it is.

These are fixed constants, not configuration: a body larger than one of them is
a buggy client rather than a workload to tune for.

**Labelled JSON, leniently.** Send `Content-Type: application/json`. A body with
*no* `Content-Type` is accepted (so `curl --data-binary @file.json` with no
header still works), as is any `*/json` or `*+json` type with any parameters. A
non-empty body labelled something clearly not JSON — `text/html`, or the
`application/x-www-form-urlencoded` that a plain `curl -d` sends without `-H` —
is `415 unsupported_media_type`.

The server also bounds how long a request may take to arrive (read-header, whole
request, and idle-connection timeouts). Responses are not bounded: SSE streams
are long-lived by contract and no write deadline is set.

---

## Daemon

| Method | Path | Notes |
|---|---|---|
| `GET` | `/v1/health` | Liveness → `{ status, version }`. **Unauthenticated** |
| `GET` | `/v1/info` | Version, uptime, agent availability, caps in effect, `slots`, `orphans`, the database's byte footprint, and the container runtime |
| `GET` | `/v1/config` | The effective global config — **every** key in `config.yaml`, including the `tui` section the daemon only relays |
| `POST` | `/v1/config/branch-preview` | Renders a candidate `branch_template` for a sample task and writes nothing. Answers `{branch, task_id, title}`, or `{error, task_id, title}` for a template that does not render |
| `PATCH` | `/v1/config` | Partial, snake_case, mirroring the read shape. Validates, writes `config.yaml` comment-preservingly, and applies the result before answering → the config in force. An invalid patch is `400 validation_failed` with the file byte-identical |
| `GET` | `/v1/agents` | Per-adapter availability plus model/effort options. `?refresh=true` forces a re-probe — including the reported [usage quota](#usage-quota) |
| `POST` | `/v1/agents/{name}/quota` | Pushes a usage reading for one adapter → `204`. What [`vincent statusline`](cli.md#vincent-statusline) posts from Claude Code's status line. Not an MCP tool |
| `GET` | `/v1/doctor` | The whole diagnostic report. Read-only. `?probe=false` skips the forced adapter re-probe — see [Doctor](#doctor) |
| `POST` | `/v1/doctor/fix` | Removes orphaned worktrees and compacts the database |
| `GET` | `/v1/update` | The daemon's **cached** release check — see [Update check](#update-check). Never polls |
| `POST` | `/v1/daemon/stop` | Graceful shutdown → `202`, then the daemon exits |
| `POST` | `/v1/daemon/backup` | `{ path }` — writes a `.tar.gz` of daemon state to `path`. See [Backup](#backup) |
| `GET` | `/v1/daemon/pause` | The global pause → `{ state, paused_at, reason, running, awaiting_input, queued, held }`. See [Global pause](#global-pause) |
| `POST` | `/v1/daemon/pause` | `{ reason? }` — pause all work → the same body. Not an MCP tool |
| `POST` | `/v1/daemon/continue` | Lift the pause and resume the tasks it parked → the same body plus `resumed`. Not an MCP tool |
| `GET` | `/v1/maintenance/orphans` | Directories under the data dir no task claims, with sizes. Removes nothing |
| `POST` | `/v1/maintenance/gc` | `{ force?, dry_run? }` — reclaims them. Same body shape as the list |

`GET /v1/agents` is the option catalog the TUI's pickers render:

```json
{ "agents": [ {
    "name": "claude", "available": true, "path": "…", "version": "2.1.224",
    "supports_input": true, "input_verdict": "supported", "logged_in": true,
    "supports_resume": true, "supports_resume_settings_change": true,
    "supports_restricted_resume": true,
    "supports_skill_listing": true, "skill_sigil": "/", "skill_position": "leading",
    "supports_file_mentions": true, "file_mention_sigil": "@",
    "file_mention_position": "anywhere", "file_mention_expands": true,
    "compact_command": "/compact",
    "version_verdict": "tested", "tested_versions": "2.1.224, 2.1.226, 2.1.268, 2.1.277",
    "restricted_verdict": "supported",
    "models":  [ { "value": "sonnet", "source": "cli" } ],
    "efforts": [ { "value": "max",    "source": "cli" } ],
    "default_model": "", "default_effort": "",
    "probed_at": "2026-08-07T10:00:00Z", "probe_error": null,
    "quota": null } ] }
```

`source` is provenance: `cli` was discovered from the installed binary,
`curated` comes from vincent's own floor. Results are cached by **binary
identity** (path + mtime + version), so upgrading a CLI invalidates the cache by
construction. `logged_in` is a definite boolean from each adapter's own
authentication probe — **claude** via `auth status`, **codex** via
`login status`, **cursor** via `status` — because an installed-but-unauthenticated
CLI probes as healthy and then fails every run. It is never guessed: a probe
that times out, cannot be spawned or answers something unreadable reports
`null`, not `false`. claude is asked only on builds from 2.1.41 (where
`auth status` was introduced) up to, not including, 3.0.0; any other claude
reports `null`. `true` means the CLI found credentials configured — a login, an
API key, a cloud-provider switch — not that they were checked, for every
adapter. **copilot** has no authentication probe, so its `logged_in` is
always `null`; a logged-out copilot is found by its first run failing.

Adapter health is five separate facets, and each has exactly one field:

| Facet | Field | Notes |
|---|---|---|
| installed | `available`, `path` | |
| authenticated | `logged_in` | `null` = the probe could not tell; never a guess |
| protocol-compatible | `supports_input`, `version_verdict` | |
| permission-compatible | `restricted_verdict` | |
| model-catalog | `probe_error` | non-null = you are reading the curated catalog |

`version_verdict` is `tested`, `untested`, `incompatible`, or `""` when nothing
is installed to judge, and `tested_versions` is the build list it was compared
against — whole-string equality, since cursor's calver-plus-sha version admits
no range. It is **advisory**: no endpoint refuses anything on account of it, and
`untested` is the normal answer for a current CLI.

`restricted_verdict` is `supported`, `unsupported` or `unknown`, and it is the
one verdict here that refuses something: `POST /v1/tasks` answers `400
validation_failed` when a step running `permission_mode: restricted` resolves to
an adapter reported `unsupported` (cursor on Windows). It needs no installed
binary — it is a fact about the adapter and the operating system — so it is
answered even for a CLI that is missing.

`version_verdict`, `tested_versions` and `restricted_verdict` also ride
`GET /v1/info`'s and `GET /v1/doctor`'s `agents[]`, beside `supports_input`.

`supports_resume` is whether the adapter can resume its own session, and so
whether it may hold a [chat](cli.md#vincent-chat): `true` for all four shipped
adapters. It is the same answer `POST /v1/chats` gates on, so a
picker built on it and the `agent_cannot_resume` refusal cannot disagree, and
like `restricted_verdict` it is answered for a CLI that is missing. It is
`null` — never `false` — when the daemon has no adapter registry to ask, and a
daemon that predates the field omits it: both mean "no judgement", and nothing
may be filtered out on either. It rides this route only.

`supports_resume_settings_change` is whether a chat on the adapter may change
its model or effort after its first turn — `true` for claude, the one adapter
a capture shows honouring a changed model on a resumed session, and `false`
for codex, cursor and copilot. It is the same answer
[`PATCH /v1/chats/{id}`](#changing-a-chats-settings) and a send's overrides
gate on, so a picker built on it and the `agent_cannot_change_on_resume`
refusal cannot disagree. It is `null` when the daemon has no adapter registry
to ask, as `supports_resume` is, and rides this route only.

`supports_restricted_resume` is whether a resumed chat turn on the adapter can
be kept `restricted` — `false` for codex, whose `exec resume` has no sandbox
flag, and `true` for the others. It is the adapter's half of the
`agent_cannot_restrict_resume` refusal; the host's half (cursor on Windows) is
`restricted_verdict`. It is `null` with no adapter registry to ask, as
`supports_resume` is, and the TUI's permission-mode toggle reads it rather
than knowing which adapter it is.

`supports_skill_listing`, `skill_sigil` and `skill_position` describe the
adapter's skills. `supports_skill_listing` is whether the adapter can list the
skills its CLI would load at all — `true` for claude and codex, `false` for
cursor and copilot today. It is a fact about the adapter, not about the installed build: `true`
does not promise that the build you have will list, and a build that cannot is
found out only when a chat's skills are read. `skill_sigil` (`/` or `$`) and
`skill_position` (`leading`: only at the start of the message; `anywhere`) are
how a chat message names a skill — claude `/` `leading`, codex `$` `anywhere`,
cursor `/` `anywhere` — and both are `""` for an adapter that cannot invoke
skills, which copilot cannot: its CLI leaves a `/name` in the message to the
model. All three are `null` when the daemon has no adapter registry to ask, as
`supports_resume` is, and ride this route only. The per-directory skill list is
not here: this answer is cached by binary identity, and a skill list also
depends on the directory the agent runs in.

`supports_images` is whether a chat turn on the adapter can be given an image
file by path (task 170): `true` for codex (`-i`) and copilot (`--attachment`),
`false` for claude and cursor, whose CLIs take no local image path. `null`
with no registry. A chat on a containerized task is refused images whatever it
says. See [Shell commands and images](#shell-commands-and-images).

`supports_file_mentions`, `file_mention_sigil`, `file_mention_position` and
`file_mention_expands` describe how a message names a workspace file.
`supports_file_mentions` is whether the adapter can do it at all — `true` for
all four shipped adapters, so it tells them apart from nothing; it is here so
a client can tell "cannot mention" from "nobody can say". **The one that
differs is `file_mention_expands`**: `true` means the CLI itself puts the
mentioned file in front of the model, `false` means the path arrives as prose
and the model reads it with a tool — a hint rather than guaranteed context.
claude expands, codex, cursor and copilot do not, which is what `vincent agents` notes
as `no @ file expansion`. `file_mention_sigil` (`@`) and
`file_mention_position` (`leading`: only at the start of the message;
`anywhere`) are the syntax, and both are `""` for an adapter that cannot
mention. All four are `null` when the daemon has no adapter registry to ask,
as `supports_resume` is. They are the answer for a client that has **no chat
yet** — `vincent agents`, and any agent picker; a client that already has a
chat reads the same facts from that chat, so it needs only one call.

`compact_command` is the message that compacts the adapter's session context,
verbatim: `"/compact"` for claude and `""` for codex, cursor and copilot, which
cannot compact. A client offers compaction only when it is non-empty — the TUI
chat's context gauge does, past 80% — and it is `null` when the daemon has no
adapter registry to ask, as `supports_resume` is.

### Global pause

`POST /v1/daemon/pause` pauses all work, for maintenance: the scheduler admits
nothing, and every running task finishes its current step and then parks as
`paused` — §6's soft pause, never a kill. Tasks waiting on a human stay where
they are and chats are not affected. The pause is durable across a daemon
restart. The body is optional; `reason` is one line of at most 200 characters,
else `400 validation_failed`.

All three routes answer with the same shape:

```json
{ "state": "pausing", "paused_at": "2026-11-17T08:30:00Z", "reason": "upgrading",
  "running": 2, "awaiting_input": 0, "queued": 4, "held": 1 }
```

| Field | Meaning |
|---|---|
| `state` | `active` (no pause), `pausing` (a pause, with tasks still finishing a step) or `paused` |
| `paused_at`, `reason` | When and why; `null` and `""` while active |
| `running` | Tasks still executing a step; each parks at its next step boundary |
| `awaiting_input` | Tasks holding an agent idle on a question; not waited on, they park after the answer |
| `queued` | Tasks admission is holding back |
| `held` | Tasks the pause parked — the ones `continue` resumes |
| `resumed` | On `POST /v1/daemon/continue` only: how many it resumed |

Pausing a paused daemon is a `200` that keeps the first time and reason.
`POST /v1/daemon/continue` lifts the pause, withdraws the pause requests that
had not taken effect, and resumes exactly the tasks the pause parked — a task
paused by hand, before or during the pause, stays paused. Every task carries
`global_pause`, true while its pause (pending or taken) is the global pause's.
Each change is announced as [`daemon.pause_changed`](#events-sse).

### Backup

`POST /v1/daemon/backup` writes one archive of everything the daemon owns and
answers with what it wrote:

```json
{ "path": "/home/you/vincent-2026-08-25.tar.gz",
  "bytes": 1503238553,
  "database_bytes": 8601600,
  "transcript_bytes": 1494360064,
  "schema_version": 13,
  "created_at": "2026-08-25T14:05:00.000000000Z" }
```

- `path` must be **absolute** and must not exist. The daemon resolves it
  against its own working directory, not the caller's, and it never overwrites
  a file that is by construction somebody's backup. A path inside
  `{data_dir}/transcripts` is refused too — the archive would read itself.
  Every one of these is a `400 validation_failed`.
- The **daemon** assembles the whole archive: the database copy *and* the two
  directory trees. That keeps exactly one process walking daemon-owned state,
  and it is why there is no cold-copy mode — only the daemon opens SQLite.
- The database copy is `VACUUM INTO`, which runs in a read transaction, so a
  backup may be taken **while tasks are running**. It costs the store's single
  connection for the duration of the copy: other queries queue behind it,
  bounded by the size of the database.
- The archive layout, what it excludes, and the restore rules are in
  [Files](files.md#backup-and-restore). There is no restore endpoint —
  `vincent daemon restore` runs client-side, because the daemon it would
  overwrite has to be down.
- The daemon can also take this archive **on a schedule**, set by
  [`backup`](configuration.md#backup) in `config.yaml`. There is no endpoint
  for it: `PATCH /v1/config` turns it on, and the timer's state is the `backup`
  group of [`GET /v1/doctor`](#doctor).

### Usage quota

`quota` is one adapter's usage window, and it is one of two different facts.
A **reported reading** is a measurement of a window still open, taken from the
adapter's own surface. An **observation** is what the daemon watched happen —
the `usage_limit` stops it has seen for itself. `source` says which you are
holding, a reading wins where there is one, and `null` — never a zeroed block —
means neither exists, which is the normal state.

```json
"quota": {
  "spent": false,
  "used_percent": 53,
  "window": "7d",
  "observed_at": "2026-09-02T09:14:00Z",
  "resets_at": "2026-09-06T11:00:00Z",
  "resets_at_reported": true,
  "source": "codex_app_server",
  "windows": [
    { "name": "primary",   "used_percent": 28, "window": "5h",
      "resets_at": "2026-09-02T13:00:00Z", "resets_at_reported": true },
    { "name": "secondary", "used_percent": 53, "window": "7d",
      "resets_at": "2026-09-06T11:00:00Z", "resets_at_reported": true }
  ]
}
```

- `source` is `observed`, `codex_app_server` (codex answers
  `account/rateLimits/read` over `codex app-server --stdio`) or
  `claude_status_line` (Claude Code pushes through
  [`vincent statusline`](cli.md#vincent-statusline)). **cursor** has no quota
  surface at all and reports nothing, which is unchanged.
- `windows[]` is every window the source named — always an array, never `null`,
  and empty for an observation. Names are the source's own vocabulary
  (`primary`/`secondary`, `five_hour`/`seven_day`) and are not normalized
  across vendors, because two vendors' windows are not the same thing.
- `used_percent`, `window`, `resets_at` and `resets_at_reported` carry the
  **tightest** window of a reading: the highest percentage, ties broken by the
  earliest reset. They stay `null`/empty for an observation, which measures
  nothing. A client written before `windows[]` existed keeps working and gets
  the number that matters.
- `spent` is derived per request, and how depends on the source. An observation
  is spent while `now < resets_at`; a window that has reset does **not** delete
  it, so `spent: false` with the timestamps intact is how "this adapter ran out
  at 14:05 and has since recovered" is said. A reading is spent at
  `used_percent >= 100` — its reset is always in the future, so the
  observation's rule would light a badge permanently.
- `resets_at_reported` separates a fact from an estimate. `true` means the
  source named the reset; `false` means
  [`usage_limit_recheck_interval`](configuration.md) supplied it, or that a
  reported window named no reset at all — in which case `resets_at` is the zero
  time and must not be rendered as a time.
- A reading is held **in memory**, not in the database: it is exactly as
  durable as the daemon, and a restart drops it until the next probe or push.
  A reading is refreshed at most every five minutes on an ordinary request, and
  unconditionally by [`GET /v1/doctor`](#doctor).
- An observation is **retired by evidence**: the next successful agent step on
  that adapter deletes it. That rule is about observations only — a step
  completing says nothing about a percentage a vendor reported. Nothing sweeps
  either on a timer.
- Nothing here can fail a probe. A missing CLI, an unauthenticated account, a
  handshake that times out or a malformed answer all degrade to the observation
  behaviour, and `probe_error` keeps meaning only "the option probe failed".

The same block rides `GET /v1/info` per adapter, so a client rendering a badge
from `/v1/info` needs no second fetch. Both are served from one read, so the two
endpoints can never disagree. Changes are announced by the
[`agent.quota_changed`](#events-sse) event.

`POST /v1/agents/{name}/quota` is how a reading that cannot be fetched arrives
instead:

```json
{ "source": "claude_status_line",
  "windows": [ { "name": "five_hour", "used_percent": 28, "window": "5h",
                 "resets_at": "2026-09-02T13:00:00Z" } ] }
```

It answers `204`, `404` for an adapter this daemon does not have, and `400` for
a body naming no window. `resets_at` is optional — omit it rather than sending a
zero time. It is **not** an MCP tool: an agent must not be able to forge a
daemon-level fact about the host it runs on.

## Update check

`GET /v1/update` serves the release check
[`update`](configuration.md#update) governs:

```json
{
  "enabled": true,
  "current_version": "v0.4.1",
  "latest_version": "v0.5.0",
  "update_available": true,
  "published_at": "2026-08-21T09:31:07Z",
  "release_url": "https://github.com/lezli01/vincent/releases/tag/v0.5.0",
  "checked_at": "2026-08-29T10:00:00Z"
}
```

It serves **the cache and nothing else**. There is deliberately no `?refresh`:
`update.check: false` promises the daemon makes no outbound request, and a
parameter that made one on demand would hand any client the ability to break
that. [`vincent update --check`](cli.md#vincent-update) queries the release feed
itself instead, which is also why it works before the first poll and with no
daemon running.

- `checked_at` is `null` and `latest_version` empty until a poll succeeds. That
  is the **never-polled** state and it is not the same answer as "no update
  available" — a daemon that started ten seconds ago does not know yet.
- `update_available` is the daemon's verdict, computed server-side, so every
  client agrees. A `dev` build is never reported as behind, and neither is a
  build from source stamped by `git describe`, such as `v0.13.0-46-gabc1234`,
  against the release it is past: it is behind only a later release.
- `current_version` is the **daemon's** build. The binary that made the request
  may be a newer one, which is exactly what `vincent daemon status` reports
  after an update.
- `error` carries why the last poll failed and is **absent** when it worked, as
  above. A quietly failing check would otherwise look identical to one with
  nothing to report.
- A prerelease never appears here, and neither does the rolling master build
  [`vincent update --master`](cli.md#vincent-update) installs. A daemon running
  a master build is reported behind once a release newer than its build is
  out.

## Doctor

`GET /v1/doctor` is one read-only body carrying every group
[`vincent doctor`](cli.md#vincent-doctor) renders:

```json
{
  "generated_at": "2026-08-15T10:00:00Z",
  "paths":    { "config_dir": "…", "data_dir": "…", "config_file": "…",
                "config_file_exists": true, "config_parses": true,
                "config_permissions": [], "keymap_warnings": [],
                "config_warnings": [] },
  "daemon":   { "status": "running", "pid": 4021, "port": 51234,
                "started_at": "2026-08-15T09:00:00Z", "uptime_seconds": 3600,
                "version": "0.1.1" },
  "log":      { "path": "…", "exists": true, "size_bytes": 18244,
                "mod_time": "…", "tail": ["…"] },
  "database": { "path": "…", "known": true, "size_bytes": 262144,
                "wal_bytes": 4136960, "shm_bytes": 32768,
                "total_bytes": 4431872,
                "schema_version": 13, "newest_migration": 13,
                "integrity_check": "ok",
                "table_rows": { "events": 91234, "step_runs": 812, "tasks": 140,
                                "projects": 7, "agent_quota": 0,
                                "schema_migrations": 13 },
                "oldest_event_at": "2025-06-02T09:11:04Z",
                "workflow_snapshot_bytes": 2179072 },
  "agents":   [ { "name": "codex", "available": true, "path": "…",
                  "version": "0.147.0", "logged_in": true,
                  "supports_input": false, "version_verdict": "tested",
                  "tested_versions": "0.142.5, 0.147.0, 0.150.1, 0.154.0",
                  "restricted_verdict": "supported" } ],
  "jira":     { "enabled": true,
                "credential": { "user_env": "JIRA_USER", "token_env": "JIRA_API_TOKEN",
                                "user_present": true, "token_present": true },
                "sites": [ { "url": "https://acme.atlassian.net", "reachable": true,
                             "authenticated": true, "as": "Ada Lovelace" } ],
                "sync": [ { "project_id": 3, "project": "web", "ok": true,
                            "last_synced_at": "2026-11-05T09:58:00Z",
                            "import_complete": true } ] },
  "skills":   [ { "name": "vincent-workflows",
                  "description": "Create, edit, review, and validate vincent workflow YAML…",
                  "shipped_version": "1.0.0", "installed_version": "1.0.0",
                  "state": "current",
                  "store_path": "/home/you/.agents/skills/vincent-workflows",
                  "links": [ { "agent": "claude", "adapter": "claude",
                               "path": "/home/you/.claude/skills/vincent-workflows",
                               "symlink": true } ] } ],
  "backup":   { "known": true, "enabled": true,
                "dir": "/home/you/.local/share/vincent/backups",
                "interval": "24h0m0s", "keep": 7,
                "last_success_at": "2026-09-17T03:00:00Z",
                "last_attempt_at": "2026-09-17T03:00:00Z",
                "next_due_at": "2026-09-18T03:00:00Z",
                "last_bytes": 1503238553, "retained": 7 },
  "storage":  { "worktrees_dir": "…", "disk_free_bytes": 127310651392,
                "disk_total_bytes": 494384795648,
                "worktree_count": 3, "worktree_bytes": 8412736,
                "orphans_known": true, "orphans": [] },
  "tasks":    { "known": true, "total": 14,
                "counts": { "queued": 1, "running": 1, "blocked": 12, "…": 0 },
                "unreconciled": [] },
  "issue_archive": { "known": true, "enabled": true,
                     "held": [ { "task_id": 412, "issue_id": 37,
                                 "title": "Fix the login redirect",
                                 "state": "done", "role": "main",
                                 "reasons": ["dirty", "locked_by_chat"] } ],
                     "chat_dirs": [ { "issue_id": 37, "chat_id": 19,
                                      "path": "…/worktrees/chat-19" } ] },
  "problems": []
}
```

- **`problems[]` is the daemon's verdict**, not something a client re-derives:
  it is the closed set that makes the CLI exit `1` (config that does not parse,
  an unresponsive daemon, a failed `integrity_check`, a schema newer than the
  binary, orphaned worktrees, a failed scheduled backup, or an unreconciled
  task). A missing or logged-out
  agent CLI and any number of blocked tasks are reported and never appear here.
- **`paths.config_permissions[]` is a warning, not a verdict.** Each entry is a
  config path whose mode grants group or other access — `{ "path", "mode",
  "expected_mode", "remediation" }`, where `remediation` is the exact `chmod`.
  It never reaches `problems[]` and never changes the CLI's exit code: the
  daemon re-tightens both paths on every start, so an entry means no daemon has
  started on this config or something widened it since. Always empty on Windows,
  where modes carry no access control.
- **`paths.keymap_warnings[]` is a warning, not a verdict** (task 128): one
  string per thing the lenient load of `tui.keys` let through — a retired
  operation id ignored, an operation's default left unbound by a user binding,
  a fixed key shadowed. It never reaches `problems[]`.
- **`paths.config_warnings[]` is a warning, not a verdict** (task 132.9): one
  string per setting that loads and takes effect but cannot do what it asks —
  a deprecated `tui.board.group_by` level stripped on load, a half-written
  `notify` block, an unreachable `delete_remote_branch_on_archive`. The same
  lines the daemon logs as `config warning`. It never reaches `problems[]`.
- **`tasks.unreconciled[]`** is the §12.4 contradiction: a task holding a step
  run still marked `running` while sitting in a state that cannot be executing
  one — `queued`, `done`, `aborted` or `archived`. Each entry carries `task_id`,
  `state` and `open_step_runs`. Such a task is refused by admission and will not
  run until crash recovery reconciles it, so it also raises a `tasks` problem.
  The waiting states are deliberately absent: an open run is correct under
  `awaiting_input` and `awaiting_gate`. `fan_out` rows are excluded for the same
  reason in the other direction: a fan-out round's row is opened by the park and
  finalized by the merge admission (§7.6), so the parent is `queued` between the
  two holding a row that is this round's rather than an unfinalized previous
  attempt. Admission skips it too, so such a task is not refused.
- **Agent availability is re-probed by default**, unlike `GET /v1/agents`.
  Authentication is not a function of the binary, so a cached `logged_in: false`
  would survive the user logging in — which would break the endpoint in the loop
  it exists for. Pass **`?probe=false`** to be served from the same cache
  `/v1/agents` uses instead: it is for a caller that is not in that loop and
  wants the rest of the report cheaply — the TUI's daemon panel, which opens on
  a keypress, is the one in the tree. `vincent doctor` always forces.
- **`jira` is a row, not a verdict** (task 142.15): the
  [`jira.enabled`](configuration.md#jira) switch; `credential`, the two
  variable **names** with `user_present`/`token_present` — whether the
  daemon's environment, as [`environment`](configuration.md#environment)
  shapes it, sets each, `null` in a report composed with no daemon — and never
  a value; `message`, naming a missing variable and the `environment.set` fix;
  `sites[]`, one per distinct site a Jira-bound project names, with
  `reachable` and `authenticated` (`null` when unknown), `as` (the display
  name the credential authenticated as) and, when not usable, `reason` and
  `message`; and `sync[]`, the Jira projects' sync rows in `github.sync`'s
  shape. `github.sync` holds GitHub projects only. Each site gets exactly one
  `GET /rest/api/3/myself`, in parallel under one 8 s budget — no other call,
  no retry, so a bad token is refused once per site and does not trip Jira's
  CAPTCHA lockout — and only when probed: **`?probe=false` makes no Jira
  call**, and every site then reads `null`. No call is made either with
  `jira.enabled` false, with no Jira-bound project, or with a variable unset
  (the site's `reason` is then `disabled` or `no_credential`). Nothing in it
  reaches `problems[]`.
- **`skills[]` is one row per published skill**, never one per agent. The
  `skills` CLI keeps a single copy in a global store, `~/.agents/skills/`, and
  links it into each agent's directory, so a per-agent version would be the same
  string on every row. `installed_version` is absent for a copy that carries no
  `metadata.version` — every copy installed before that marker existed — and
  such a copy is `older`, not `unreadable`. `state` is one of `absent`,
  `current`, `older`, `newer`,
  `differs` (unequal and at least one side is not semver, so no direction is
  claimed) and `unreadable`. `links[]` is what is on disk and can name agents
  vincent does not drive; an entry with `"store": true` is an agent that reads
  the store copy itself and holds no link — copilot, when `~/.copilot` exists,
  and codex, when `~/.codex` does — and its `path` is the store path. Nothing here ever reaches `problems[]` — see
  [`vincent skills`](cli.md#vincent-skills).
- **The database group measures growth** and changes nothing about it.
  `total_bytes` is the file plus its WAL and SHM sidecars, which is the honest
  figure: the store runs in WAL mode, so `size_bytes` alone understates the
  footprint between checkpoints, and a missing sidecar counts as zero.
  `table_rows` is enumerated from the schema itself rather than from a fixed
  list, so its key set describes the database this binary is talking to and a
  later migration's table appears with no client change. `oldest_event_at` is
  `null` on an install that has not recorded an event yet.
  `workflow_snapshot_bytes` totals the per-task workflow YAML — the second
  growth driver beside `events`, reported separately because one byte total
  cannot tell "many small events" from "a few enormous snapshots". Nothing here
  prunes, warns, or moves the exit code.
- **`backup` is the scheduled-backup timer's state** (see
  [`backup`](configuration.md#backup)). `enabled`, `dir` (resolved, so `""`
  reads as `{data_dir}/backups`), `interval` and `keep` are the settings in
  effect. `last_success_at` comes from the newest scheduled archive's name, so
  it survives a restart. `last_attempt_at`, `next_due_at`, `last_bytes` and
  `retained` (how many scheduled archives are in `dir`) describe the timer's
  latest check. Timestamps are `null` when there is nothing to report.
  `last_error` and `prune_error` are omitted when empty. A `last_error` while
  `enabled` is `true` puts a `backup` entry in `problems[]`, with the message
  `the last scheduled backup failed: <error>`, until an attempt succeeds. A
  `prune_error`, an old archive that could not be deleted after a successful
  run, never does, and neither does a `next_due_at` in the past. Reading this
  group never takes a backup.
- **`issue_archive` is what the auto-archive left on the board** (task 143.4,
  see [`archive_tasks_on_issue_close`](configuration.md)). `held[]` lists
  every done or aborted root task of a closed issue, created at or before the
  close (a merge-back by its side task's creation), that is not archived — by
  issue, then in archive order — with `role` (`main`, `side` or `""`) and
  **every** reason that holds it in `reasons[]`, in this order: `dirty` (its
  worktree, or an unarchived lane's, has local changes, untracked included),
  `project_path_missing` (the project's directory is gone while such a
  worktree is still on disk), `locked_by_chat` (an open linked chat on it, or
  on an unarchived lane), `unfinished_lane` (a lane is not settled), `held_for_side_work` (a main task waiting for a held side task or
  merge-back of its issue), `issue_not_quiescent` (another root of the issue
  is unsettled, or an issue chat is live), `handoff_claimed` (a handoff item
  claims the issue). `awaiting_retry` appears alone when nothing holds the
  task now: the auto-archive acts only when an event touches the issue.
  `chat_dirs[]` lists, per closed issue, the closed or archived issue chat
  that still names the issue's main-worktree directory, while that directory
  exists. Both lists are empty when `enabled` (the key) is `false`. `error`
  is omitted when empty. Nothing here reaches `problems[]`, and
  `POST /v1/doctor/fix` never acts on it.
- `known: false` on `database`, `tasks`, `backup` or `issue_archive` means the report was
  composed without a daemon (the CLI's degraded path); over this endpoint they
  are always `true`. A `backup` group with `known: false` still carries its
  settings, read from `config.yaml`, and never raises a problem.
- An **orphan** is an entry under a data root that no task row claims — the same
  set `GET /v1/maintenance/orphans` returns, from the same scan. Each carries
  `kind` (`worktree` or `transcript`), `task_id`, `size_bytes`, and `skip` when
  gc would leave it alone (`worktree_dirty`, `dirty_unknown`, `not_a_directory`).
  `orphans_known` is `false` only when the daemon has no reclaimer wired.

`POST /v1/doctor/fix` takes `{ "force": true }` or `?force` and answers with
what it did plus a report taken afterwards. That report is always probed, and
it is the only one: each bound Jira site is still asked one `myself` per fix.

```json
{ "actions": [
    { "action": "remove_worktree", "target": "…/worktrees/41",
      "status": "done", "freed_bytes": 2113536,
      "detail": "run `git worktree prune` in the project repo to clear its stale registration" },
    { "action": "compact_database", "target": "…/vincent.db",
      "status": "skipped", "detail": "2 task(s) in flight; a VACUUM would stall them mid-step" } ],
  "report": { "…": "…" } }
```

`status` is `done`, `skipped` or `failed`, and a skip always carries its reason.
It is a separate method from the `GET` on purpose: a call that deletes
directories is a different promise from a report.

`orphans` on `GET /v1/info` counts directories under `{data_dir}/worktrees` and
`{data_dir}/transcripts` that no task row claims. It is computed per request from
a readdir and one id query — no size walk, no git — so it is cheap and drops the
moment `gc` runs. It is deliberately **not** on `/v1/health`, which stays
`{ status, version }` and is the one unauthenticated endpoint.

`slots` on `GET /v1/info` is how much of `max_parallel_tasks` is in use right
now, counted the way the scheduler counts it when it decides whether one more
task may start:

```json
{ "max_parallel_tasks": 6,
  "slots": { "used": 3, "lanes": 2, "awaiting_input": 1 } }
```

A task holds a slot while it is `running` **or** `awaiting_input` — a task
parked on a question still owns a live agent process, so it costs a slot like a
working one — and the count is over every task row, fan-out lanes included.
That is why it is served rather than derived: `GET /v1/tasks` omits descendants
by default, so a client walking its own list cannot see a lane at all, and a
client matching `state == "running"` misses the questions too. `lanes` and
`awaiting_input` are subsets of `used`, published so a client can explain a
number that does not match the rows it is showing — the TUI renders the
`daemon 5/8 · 2 lanes · 1 on input` end of its board header from exactly these
three fields, after the selected project's `slots_used` and cap from
`GET /v1/projects`. It is one
indexed `COUNT` over a human-sized table, and the same one the scheduler already
runs on every admission pass.

`container` on `GET /v1/info` reports the container runtime the way `agents[]`
reports the adapters — presence, never a verdict on an image:

```json
{ "container": { "enabled": true, "image": "ghcr.io/acme/dev:latest",
                 "runtime": "docker", "available": true } }
```

`enabled` is whether `container.image` names an image at all; `available` is
whether that runtime binary answered, which is probed either way so a client can
say "this would work if you turned it on". A failure adds `error` with the
runtime's own words, and on a Windows daemon `available` is `false` with an
`error` saying containerized tasks are not supported there. Whether a particular
image exists is **not** here: that is a registry pull, and it happens when a task
is admitted.

`database` on `GET /v1/info` carries the byte figures and **only** those:

```json
{ "database": { "path": "…/vincent.db", "size_bytes": 262144,
                "wal_bytes": 4136960, "shm_bytes": 32768,
                "total_bytes": 4431872 } }
```

Three `os.Stat` calls per request, which is the same cheapness rule that admits
`orphans` here. The row counts, the retention span and the workflow-snapshot
total are scans and are on `GET /v1/doctor` instead — this endpoint is polled by
the board, the projects view and the daemon view on every debounced refresh, and
a `COUNT(*)` over a multi-million-row `events` table does not belong on that
path. Nothing is cached, so nothing is stale. Like `orphans`, none of it goes on
`/v1/health`.

The two maintenance endpoints share one body, so a dry run and a real run are
compared field by field:

```json
{ "orphans": [ { "path": "/home/u/.local/share/vincent/worktrees/41",
                 "kind": "worktree", "task_id": 41, "bytes": 13010000,
                 "skip_reason": "dirty_unknown", "removed": false } ],
  "mismatches": [ { "task_id": 58, "path": "…/worktrees/58", "state": "blocked" } ],
  "bytes": 13010000, "reclaimed": 0, "reclaimed_bytes": 0,
  "dry_run": false, "force": false }
```

`kind` is `worktree` or `transcript`. `task_id` is `null` when the directory's
name is not an id — the claim decides, not the name. `skip_reason` is why gc
declined (`worktree_dirty`, `dirty_unknown`, `not_a_directory`); `error` is a
removal that was attempted and failed, and the run continues past it, so
`reclaimed` and `reclaimed_bytes` count only what actually went. `mismatches[]`
is the reverse case — rows whose `worktree_path` points at a directory that is
gone — reported only; gc modifies no row and deletes nothing outside the two data
roots.

See [`vincent gc`](cli.md#vincent-gc) for the command over these endpoints.

## Projects

| Method | Path | Body / notes |
|---|---|---|
| `GET` | `/v1/projects` | List — `?stats=true` adds per-project counts |
| `POST` | `/v1/projects` | `{ path, name?, default_branch?, default_workflow?, max_parallel_tasks?, branch_template?, issue_source? }` |
| `GET` | `/v1/projects/{id}` | `?stats=true` adds its counts |
| `PATCH` | `/v1/projects/{id}` | Any mutable field, including re-pointing `path` |
| `DELETE` | `/v1/projects/{id}` | Hard-deletes the project and its task rows |
| `GET` | `/v1/projects/{id}/branches` | Its local git branches, each with the working tree holding it |
| `GET` | `/v1/projects/{id}/github` | Can this project's GitHub issues be read? |
| `GET` | `/v1/projects/{id}/github/issues` | Its issues, newest first — `?state=`, `?limit=` |
| `GET` | `/v1/projects/{id}/jira` | Can this project's Jira binding be read? |
| `GET` | `/v1/projects/{id}/github/pulls` | Its pull requests, newest first — `?state=`, `?limit=`, `?workflow=` |
| `GET` | `/v1/projects/{id}/issues/sync` | How its issue sync is going |
| `POST` | `/v1/projects/{id}/issues/sync` | Sync now — `202` with the same body |

`DELETE` succeeds only when no non-archived tasks remain. `?force` archives them
first (force-removing worktrees), and is refused while any task is running.
Before the rows go, every branch that has no commits past its base is deleted —
archived rows included, because the cascade erases the branch names for good.
**A branch carrying a commit is never deleted**, and no remote is ever touched
here; failures are logged and the delete proceeds. Set
[`delete_empty_branch_on_archive: false`](configuration.md#delete_empty_branch_on_archive)
to disable the sweep.

Every project object carries `slots_used`: how many of that project's tasks hold
a concurrency slot right now, by the same definition `slots` on `GET /v1/info`
uses — `running` or `awaiting_input`, fan-out lanes included. It is the
numerator that project's `max_parallel_tasks` is applied against, so a client
renders `slots_used / max_parallel_tasks` without counting rows itself. A
project holding none reads `0`, never absent, and a project created a moment ago
reads `0` because it owns no task yet.

### Issue source

Every project object carries `issue_source`, where the project's issues come
from:

```json
"issue_source": { "provider": "jira", "effective": "jira",
  "jira": { "site": "https://acme.atlassian.net",
            "projects": [ { "key": "ENG", "jql": "labels = backend" },
                          { "key": "OPS", "jql": "" } ] } }
```

`provider` is what is stored: `derive` (the default), `none`, `github` or
`jira`. `effective` is what the daemon resolves it to. A derived project is
`github` when its `origin` is a github.com repository and `none` otherwise.
A project rendering may reuse an `origin` read up to ten seconds old, so a
re-pointed `origin` can take that long to show; a rebind is always decided
from a fresh read. `jira` is `null` unless `provider` is `jira`. The binding is daemon state: it
is never read from a file in the repository.

`POST` and `PATCH` take `issue_source` as `{ provider, jira? }`. It replaces
the whole binding, and `null` resets it to `derive`. With `jira`, `jira` is
required; with any other provider it is refused, and the stored Jira fields
are cleared. These are checked, each failure a `400 validation_failed` that
names the field:

| Field | Rule |
|---|---|
| `jira.site` | An absolute `https://` base URL, or `http://` on `localhost`, 127.0.0.0/8 or `[::1]`. No user or password, path, query or fragment. Stored with a lower-cased host and no trailing slash |
| `jira.projects` | One to 50 Jira projects on the site, each key once. The site and the credential are shared |
| `jira.projects[i].key` | An uppercase letter, then uppercase letters, digits or underscores |
| `jira.projects[i].jql` | Optional. One line, no `ORDER BY`, at most 2000 characters. It narrows that project's issues only, and never replaces the project |
| `jira.mapping` | **Deprecated, ignored.** It configured how vincent wrote closes back to Jira, and nothing is written back any more. A request that still sends it is accepted, the field dropped and a warning logged; responses no longer carry it, and a later release will refuse it |

The single-project spelling, `jira.project_key` with an optional `jira.jql`,
is still accepted and read as a one-project list. Sending it beside
`jira.projects` is refused, and responses carry `projects` only.

No field holds a credential. The daemon reads the Jira credential from the
environment variables [`jira.user_env` and `jira.token_env`](configuration.md#jira)
name — `JIRA_USER` and `JIRA_API_TOKEN` by default.

Changing the effective provider, `jira.site` or the set of Jira project keys
is a **rebind**, applied in the update's own transaction. The previous
source's imported issues are marked `unbound` (`source.status`): no longer
watched for upstream changes and not re-pullable — except, when the binding
stays on the same Jira site, the issues of every project it still names,
which stay live. The project's [sync status](#issue-sync) starts over, so an
added project is imported from scratch, and each touched issue sends
`issue.updated` with `changed: ["remote_status"]`. No issue is deleted, and
binding back marks them live again. Changing only a `jql` or the projects'
order is not a rebind. A project bound to `none` or
`jira` is skipped by the GitHub issue import, and its pull requests are still
linked. A `none` project's sync status reports `source_not_github`; a `jira`
project is synced by the Jira pass instead.

### Project stats

`?stats=true` on the list or on one project adds a `stats` object to each row,
so a project picker can rank and badge projects without listing every task,
issue and chat:

```json
"stats": {
  "tasks": { "by_state": { "queued": 1, "running": 2, "blocked": 1 }, "active": 4, "attention": 1 },
  "issues": { "open": 37, "open_imported": 30, "active": 3,
              "lanes": { "open": 30, "in_progress": 3, "hand_off": 4, "done": 112 } },
  "chats": { "live": 2, "awaiting_input": 1 },
  "issue_sync": { "enabled": true, "ok": true, "reason": "", "last_synced_at": "2026-10-04T09:12:00Z" },
  "last_activity_at": "2026-10-04T09:40:13Z"
}
```

| Field | Counts |
|---|---|
| `tasks.by_state` | Non-archived tasks per state, fan-out lanes included. States with no task are omitted, and `archived` never appears |
| `tasks.active` | Tasks not yet `done` or `aborted`, fan-out lanes included — counted over the same rows as `slots_used` (every task, not only roots), so the two agree about lanes. It is not `slots_used`: a `queued` or `blocked` task is active without holding a slot. This is **not** an issue's `active`, which counts only root tasks |
| `tasks.attention` | Tasks in `awaiting_input`, `awaiting_gate` or `blocked`, lanes included. A fan-out parent in `awaiting_children` is not counted; its lane that needs you is |
| `issues.open` | Open issues |
| `issues.open_imported` | Open issues imported from GitHub or Jira |
| `issues.active` | Open issues with an unfinished root task, as on the issue itself |
| `issues.lanes` | Issues per [lane](#issues) — `open`, `in_progress`, `hand_off` and `done`, every key always present. Closed issues are counted, as `done`, which the three figures above never count |
| `chats.live` | Chats in `idle`, `running` or `awaiting_input` |
| `chats.awaiting_input` | Chats waiting on an answer. It is kept apart from `tasks.attention` |
| `issue_sync` | The stored import health: the `enabled`, `ok`, `reason` and `last_synced_at` of [`GET /v1/projects/{id}/issues/sync`](#github-issues), read without asking git for the repository |
| `last_activity_at` | The newest change to any of the project's tasks, issues or chats; `null` when it has none |

Without `stats`, or with `stats=false`, the response is exactly the default
shape and has no `stats` key. Any other value is `400 validation_failed`. The
counts cost the daemon a fixed handful of queries however many projects are
registered. If they cannot be read, each row carries `"stats": null` and the
request still succeeds.

`GET /v1/projects/{id}/branches` lists the project's **local** branches, so a
client can offer them where a branch name is asked for instead of making a user
remember one:

```json
{ "branches": [
  { "name": "main", "checked_out_in": "/home/me/code/app",
    "main_checkout": true, "current": true },
  { "name": "feat/OPS-412", "checked_out_in": "/home/me/.local/share/vincent/worktrees/12" },
  { "name": "spike/parser", "ahead": 3, "ahead_of": "main" }
] }
```

`checked_out_in` is the working tree holding the branch and is absent when none
does; `main_checkout` says that tree is the project itself, computed server-side
so a client never compares two paths git and the project record may spell
differently; `current` marks the branch the project's own checkout has at HEAD.
Remote-tracking refs are deliberately not listed — `git worktree add` cannot
adopt one. It is a listing, not a validator: free text is still accepted
wherever a branch is named, and a name not in this list is the ordinary
cut-a-new-branch mode. A project path that has gone missing is a
`400 validation_failed`.

### GitHub issues

`GET /v1/projects/{id}/github` is the capability probe. It is a separate call
rather than three fields on the project object because the board lists projects
constantly, and answering it there would run `gh auth status` per project on
every refresh:

```json
{ "enabled": true, "repo": "lezli01/vincent", "available": true, "via": "gh" }
```

`enabled` is [`github.enabled`](configuration.md#github). `repo` is derived from
the project's `origin` remote at the moment you ask, and is absent when that
remote is not a github.com URL. `via` is `gh` or `token`. When `available` is
false the body carries a `reason` and a human-readable `message`:

| `reason` | Meaning |
|---|---|
| `disabled` | `github.enabled` is false |
| `not_github` | No `origin`, or one that is not a github.com repository |
| `no_credential` | `gh` is absent or logged out, and neither `GITHUB_TOKEN` nor `GH_TOKEN` is set |
| `unauthorized` | GitHub rejected the credential |
| `forbidden` | Authenticated, but not permitted to read this repository's issues or pull requests. The same 403 on a write is `no_write_scope` |
| `not_found` | No such repository, issue, pull request or check run. GitHub also answers 404 to some writes the credential may not make, and that is still `not_found` |
| `rate_limited` | The API rate limit is spent |
| `timeout` | GitHub did not answer in time |
| `unreachable` | The call failed, or the API answered something with no more specific meaning |
| `bad_response` | The answer arrived and did not parse |
| `pull_exists` | A pull request for this branch and base already exists (pull request creation only) |
| `bad_request` | GitHub refused the values as unusable — a base branch that does not exist, say — or vincent refused them before sending, such as a re-run of a run that is not a failed Actions check on the head (pull request creation and re-run) |
| `no_write_scope` | The credential may read this repository but not write to it: a 403 on any write that is not a spent rate limit |
| `not_mergeable` | GitHub will not merge the pull request as it stands — closed or already merged, a draft, conflicted, or blocked by something other than a running check (merge only) |
| `checks_running` | The merge is blocked and a check on the head commit has not finished (merge only) |
| `branch_behind` | The branch is behind its base and the repository requires it to be up to date (merge only) |
| `head_changed` | The pull request's head is not the commit the merge was confirmed for, so nothing was merged (merge only) |
| `gone` | GitHub answered 410: the issue was deleted |
| `moved` | GitHub answered 301: the issue was transferred, or its repository renamed. vincent never follows the redirect |

Those reasons are the whole client-facing vocabulary. `gone` and `moved` come
from the issue sync's per-issue reads, which record nothing for them, and
from a [re-pull](#issues), which answers `upstream_unreadable` with the
reason in `details.why`; everything else from `pull_exists` down comes only from a write —
`POST /v1/tasks/{id}/github/pull/create` or one of the routes that
[act on a linked pull request](#acting-on-a-linked-pull-request). `gh`'s stderr and the
API's response body never appear in any of these fields — they go to the daemon
log.

`GET /v1/projects/{id}/github/issues` lists the repository's issues, newest
first. Pull requests are never included. `?state=` takes `open` (the default),
`closed` or `all`; `?limit=` caps the rows. There is no `?q=` — narrow the list
client-side. Any other parameter is ignored.

```json
[
  {
    "repo": "lezli01/vincent", "number": 200,
    "title": "GitHub integration: select a GitHub issue when creating a task",
    "body": "### Problem\n\n…", "url": "https://github.com/lezli01/vincent/issues/200",
    "state": "open", "labels": ["enhancement"], "author": "lezli01",
    "created_at": "2026-08-26T19:21:29Z", "updated_at": "2026-08-26T19:30:00Z",
    "fetched_at": "2026-08-26T20:04:11Z"
  }
]
```

The listing is a remote browse and nothing more. It carries no prefill, and a
GitHub issue reaches a task only once the project has imported it: create the
task from the imported issue with [`issue_id`](#creating-a-task-from-an-issue)
on `POST /v1/tasks`, finding its id with
[`GET /v1/issues?project_id=P&remote_number=N`](#issues) (or
`remote_key=N`);
`GET /v1/issues/{id}?workflow=` previews the prefill that create applies. The
`?workflow=` parameter this listing used to take, and `github_issue` on
`POST /v1/tasks`, were removed (tasks 130.11 and 130.13); the parameter is
ignored now, like any unknown one.

### Jira probe

`GET /v1/projects/{id}/jira` is the Jira counterpart of the GitHub probe. It
asks Jira three questions on demand, in order: `serverInfo` (is the site
reachable), `myself` (is the credential accepted) and each bound project in
order (does it exist and can the credential see it). It stores nothing and
never syncs:

```json
{ "enabled": true, "available": true, "reason": "",
  "site": "https://acme.atlassian.net",
  "projects": [ { "key": "ENG", "project_id": "10000" }, { "key": "OPS", "project_id": "10001" } ],
  "server": { "version": "1001.0.0", "deployment_type": "Cloud" },
  "account": { "display_name": "Ada Lovelace" } }
```

`enabled` is [`jira.enabled`](configuration.md#jira). A project's `project_id`,
`server` and `account` appear once the check that answers them has passed.
When a project's check fails, `message` ends with that project's key. When `available`
is false, `reason` names the first check that failed and `message` says it as
a sentence:

| `reason` | Meaning |
|---|---|
| `not_jira` | The project's [issue source](#issue-source) does not resolve to Jira. No call is made |
| `disabled` | `jira.enabled` is false. No call is made |
| `no_credential` | The variable named by `jira.user_env` or `jira.token_env` is unset in the daemon's environment |
| `unreachable` | The site could not be reached, or the three calls together took longer than 8 seconds |
| `unauthorized` | Jira rejected the credential (401) |
| `forbidden` | The credential may not read a bound project (403) |
| `not_found` | A bound project does not exist or is not visible to the credential |
| `rate_limited` | Jira is rate limiting the credential |
| `bad_request` | Jira refused the request |
| `bad_response` | The answer arrived and did not parse |

Neither the body nor any error this route writes carries the API token, the
user variable's value or an `Authorization` header. `vincent jira status` is
the [CLI](cli.md) for it, and `project_jira` the MCP tool.

### Issue sync

The daemon syncs each project's issues into its [backlog](#issues) from the
provider its [issue source](#issue-source) resolves to: a GitHub-based project's
on every [`github.poll_interval`](configuration.md#github), a Jira-bound
project's on every [`jira.poll_interval`](configuration.md#jira), each on its
own loop. `GET /v1/projects/{id}/issues/sync` reads how that is going; it never
calls a provider, and never starts a sync:

```json
{ "enabled": true, "provider": "github", "repo": "lezli01/vincent",
  "source": "lezli01/vincent", "provider_name": "GitHub",
  "last_synced_at": "2026-10-02T09:15:00Z", "ok": false,
  "reason": "rate_limited", "import_complete": true,
  "rate_limited_until": "2026-10-02T10:00:00Z" }
```

`provider` is `github`, `jira` or `none`. `enabled` is that provider's
`enabled` and a non-zero `poll_interval` together — `github.*` for a GitHub
project, `jira.*` for a Jira one — and `false` for `none`.
`site` is present only for a project bound to Jira: the site its issues would
come from, shown here so a binding to the wrong site is visible.
`source` and `provider_name` are the display fields, rendered by the daemon so
no client builds them: `source` is the bound source as a person reads it —
`owner/repo` for GitHub (the `repo` below), `<site host>/<PROJECTKEY>` for Jira,
such as `acme.atlassian.net/PROJ` — and `provider_name` is `GitHub` or `Jira`.
Both are absent for `none`, and `source` is absent while no repository is known.
`repo` is the repository the project's first successful sync bound it to, or
the one its `origin` names until then. `last_synced_at` is the last successful
sync and is absent when none has been. `import_complete` turns `true` once the
first import of the open issues has finished; it runs at most 500 issues a tick
and resumes where it stopped. `rate_limited_until`, present only while backing
off, is the provider's reset time (GitHub's reset, or Jira's `Retry-After`): no call is made, sync-now included, until then.
When `ok` is false, `reason` says why:

| `reason` | Meaning |
|---|---|
| `github_disabled` | A GitHub project, and `github.enabled` is false |
| `disabled` | A Jira project, and `jira.enabled` is false |
| `poll_disabled` | The provider's `poll_interval` is `0`: the integration is on, the background tick is not |
| `pending` | The importer has not attempted this project yet |
| `not_github` | The issue source is derived and `origin` is missing or not a github.com repository, or it is pinned to `github` on such an origin. Such a project has no sync row — one whose `origin` moves off github.com loses the row it had on the next pass — and the reason is derived when it is read |
| `source_not_github` | The project's [issue source](#issue-source) is pinned to `none`. It has no sync row either |
| `no_credential` | A Jira project, and the variable named by `jira.user_env` or `jira.token_env` is unset |
| `no_client` | The daemon has no client wired for the provider |
| `binding_changed` | A Jira project one of whose bound project keys now resolves to a different Jira project id than the one recorded on its first successful sync. Sync stops and the issues are never re-keyed; re-bind the project to start over |
| `origin_changed` | `origin` now names a different repository than the one the project is bound to. Sync stops and is never re-keyed; a rename GitHub redirects is not this |
| any [GitHub reason](#github-issues) or [Jira reason](#jira-probe) | The last attempt failed with it — `rate_limited`, `no_credential`, `unauthorized`, `forbidden`, `not_found`, `unreachable`, … |

Tasks created from a GitHub issue before the issue set existed (task 035's
`github_issue` snapshots) were backfilled into it when the daemon was upgraded:
one imported issue per repository and number, linked to every such task, its
title, body, labels and state taken from the newest snapshot. Those issues have
never been synced. The first sync that sees each one on GitHub adopts it,
keeping its backfilled content and state and recording GitHub's as its
upstream snapshot, so a difference raises its upstream note. A
backfilled issue whose repository is not the one the project is bound to —
`origin` was re-pointed since the task was created — is never matched by a
sync, and stays as it was backfilled.

A sync **imports** the issues it has not seen, with their whole comment
thread, and only **observes** the ones it has: an imported issue's title,
body, labels, state and thread are its own from then on, and nothing is
written back to the tracker (see [Imported issues](#imported-issues)). An
observation that finds the issue closed, reopened or edited upstream raises
its upstream note.

Once a day, and on every sync now, the importer also sweeps: each imported
issue that was open upstream when it last looked, and that the provider no
longer lists as open, is read on its own. Closed there raises the note; one
moved where the provider can still read it (a Jira issue moved to another
project) is followed silently, its key and URL rewritten; one it cannot read
— transferred out of reach, deleted, hidden, 404 or 410 — is left exactly as
it is, and nothing is deleted.

The two config switches take precedence over whatever the importer last
recorded. None of these is a task's `block_reason`: a sync is not a task, and
nothing about it blocks one.

`POST /v1/projects/{id}/issues/sync` is sync now. It records the request, wakes
the importer — whose sync then includes the sweep, without waiting out the
day — and answers **`202`** at once with the status as it stands, not
the outcome of this sync, which lands on the importer's goroutine and announces
itself with [`issue.sync_changed`](#state-events--durable) when it flips the
verdict. The request is stamped with the provider the project resolves to and
served under that provider's switches alone. With a switch off the request is
recorded, `reason` names the switch, and nothing is imported until it is turned
back on. A project resolving to `none`, or pinned to `github` on an origin
that is not a github.com repository, records nothing, and the answer carries
its derived `not_github` or `source_not_github`. It is not an
[MCP](#mcp) tool. An unknown project is `404` on both.

<a id="state-write-back"></a>
<a id="jira-write-back"></a>

#### Imported issues

An issue imported from GitHub or Jira is a snapshot that lives its own
lifecycle in vincent. **Nothing is written back**: a close, reopen, edit or
comment — by a person, an agent or a handoff — changes vincent's issue
only, so there is no write-back state, no `sync` block on an issue and no
write count on the project. (Releases before this one wrote a person's close
or reopen back; any write still queued at the upgrade was dropped.)

What the tracker does since is recorded on the issue's `source`:
`remote_state` and `remote_status` are what upstream last showed, and
`note` is the **upstream note**, raised when the tracker closed, reopened or
edited the issue since the import or the last re-pull:

```json
"note": { "state": "closed", "status": "Done · Won't Do",
          "changed": false, "at": "2026-12-11T14:04:00Z" }
```

`state` is `closed` (closed upstream) or `open` (reopened upstream), and
absent when the state did not move; `status` is the tracker's own words for
a close — GitHub's `state_reason` (`not_planned`), or Jira's status and
resolution; `changed` is whether the title, body or labels moved. A raised
note sets the issue's `attention`, and is announced as
[`issue.upstream_changed`](#state-events--durable). Three things clear it:
`POST /v1/issues/{id}/upstream/dismiss`, a re-pull
(`POST /v1/issues/{id}/refresh`, [below](#issues)), and a local close or
reopen. The next change upstream raises it again.

### GitHub pull requests

`GET /v1/projects/{id}/github/pulls` lists the repository's pull requests,
newest first. `?state=` is `open` (the default), `closed` or `all`; `?limit=`
caps the rows; `?workflow=` adds a computed `prefill` per row —
`{ title, description, fields }`, the same one `POST /v1/tasks` applies when you
name a pull request. It goes through the same capability gate as the issue
listing, so a disabled integration or a project whose `origin` is not a
github.com repository makes no call at all.

The default stays open-only on purpose: it is the question the screen usually
asks, and pulling a repository's whole pull-request history to answer it would
be paid for by everyone. Reaching a closed or merged one is a choice you make.

It is a pure read: it fetches, normalizes, sorts and returns, and **persists
nothing**. Linking is the daemon's own job (below).

```json
[
  {
    "repo": "lezli01/vincent", "number": 412,
    "title": "List a GitHub project's open pull requests",
    "url": "https://github.com/lezli01/vincent/pull/412",
    "state": "open", "draft": false, "merged": false,
    "head_branch": "vincent/231-list-open-pull-requests", "base_branch": "master",
    "author": "lezli01",
    "created_at": "2026-08-26T19:21:29Z", "updated_at": "2026-08-27T09:02:11Z",
    "fetched_at": "2026-08-29T12:00:00Z",
    "task_id": 61, "link_source": "auto"
  }
]
```

`state` is `open` or `closed`; a merged pull request is closed and carries
`merged: true`. `task_id` and `link_source` are present on the rows a task
claims — `auto` when the daemon matched the head branch, `human` when a person
said so.

Nothing about a pull request is ever stored. What a task keeps is a *pointer* —
`github_pull`, holding `{repo, number, source, suppressed, linked_at, branch,
fork}` — and everything renderable is re-read on every request, because draft,
state and merged status are live by nature and a snapshot of them would read
exactly like a current one while being wrong. `branch` and `fork` are not
renderable either: `branch: true` says this task's `branch_name` **is** this pull
request's head branch (for a fork, the namespaced `vincent/pr-{n}`), because the task was created from it
([`github_pull` on `POST /v1/tasks`](#tasks)), and `fork: true` that the head
lives in another repository, so the branch carries no upstream and nothing can be
pushed back. Both are absent on a link a reconciler or a human made.

| Method | Path | Body / notes |
|---|---|---|
| `GET` | `/v1/tasks/{id}/github/pull` | This task's pull request, fetched live |
| `POST` | `/v1/tasks/{id}/github/pull` | `{ number }` — link by hand |
| `DELETE` | `/v1/tasks/{id}/github/pull` | Unlink, and remember the refusal |
| `GET` | `/v1/tasks/{id}/github/pull/checks` | The live check rollup for the linked pull request's head commit |
| `POST` | `/v1/tasks/{id}/github/pull/create` | `{ title, body, draft }` — push the branch and open the pull request |
| `POST` | `/v1/tasks/{id}/github/pull/merge` | `{ method, head_sha }` — merge the linked pull request, pinned to that head |
| `POST` | `/v1/tasks/{id}/github/pull/close` | Close the linked pull request without merging it |
| `POST` | `/v1/tasks/{id}/github/pull/reopen` | Reopen the linked pull request |
| `POST` | `/v1/tasks/{id}/github/pull/comment` | `{ body }` — comment on the linked pull request |
| `POST` | `/v1/tasks/{id}/github/pull/checks/rerun` | `{ run_id }` — re-run the failed jobs of one Actions run on its head |

```json
{
  "linked": true, "repo": "lezli01/vincent", "number": 412, "source": "auto",
  "pull": { "number": 412, "state": "closed", "merged": true, "…": "…" }
}
```

`GET /v1/tasks/{id}/github/pull/checks` answers with one normalized row per
check on the pull request's **head commit**:

```json
{
  "linked": true, "repo": "lezli01/vincent", "number": 412,
  "ref": "d3adb33f…", "state": "failure",
  "fetched_at": "2026-08-31T09:14:02Z",
  "runs": [
    { "name": "test", "state": "in_progress",
      "url": "https://github.com/lezli01/vincent/actions/runs/5150/job/72",
      "run_id": 5150 },
    { "name": "license/cla", "state": "success", "url": "https://cla.example/…" }
  ]
}
```

`state` is one word, on the rollup and on each row: `queued`, `in_progress`,
`success`, `failure`, `cancelled`, `skipped`, `neutral`, `timed_out`,
`action_required` or `stale`. Failure wins over running on the rollup — a pull
request with one failed job and five still going is failed, and calling it in
progress would hide the only fact worth acting on. GitHub's check runs and its
older commit statuses are folded onto the same shape, so the two credential
legs cannot be told apart. `run_id` is the GitHub Actions workflow run behind a
row and is **absent** for a third-party check run or a legacy commit status —
that is what distinguishes a row an operation like re-run could honestly be
offered on. A row also carries `started_at` and `completed_at` when GitHub
reported them. Nothing here is cached or stored: a check result a minute old
reads exactly like a current one while being wrong, so `fetched_at` is the only
honest answer to how old this one is.

Both `GET`s answer **200 whatever GitHub says**. A task workspace asks it on every
open, and refusing the whole row because the integration is off would take a
fact vincent owns away from a client that can still render it — so the stored
link is always served, and `reason` carries the named vocabulary above when the
live fetch could not be made. It fetches by number rather than looking in the
listing, which is what lets a task still name a pull request that has since
**merged** and dropped off an open-only listing.

For a task with no link, the response carries `compare_url` instead: GitHub's
own "open a pull request" page for the task's branch, prefilled with the task's
title and description plus `Closes #N` when the task was created from a GitHub
issue in the same repository — an [imported issue](#creating-a-task-from-an-issue)
or a legacy `github_issue` snapshot. A local issue adds nothing. It is **built, never fetched** — producing it makes no
request to GitHub — and it is the fallback behind
`POST /v1/tasks/{id}/github/pull/create` below.

### Opening a pull request

`POST /v1/tasks/{id}/github/pull/create` **writes to GitHub**, as do the routes
that [act on a linked pull request](#acting-on-a-linked-pull-request). It pushes
the task's branch to `origin` and creates its pull request:

```sh
curl -sS -X POST -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"title":"Add rate limiting","body":"Closes #12","draft":true}' \
  http://127.0.0.1:8765/v1/tasks/61/github/pull/create
```

It is gated by [`github.enabled`](configuration.md#github) and the same
capability probe every read is, and there is no second switch: the consent is a
person asking for it. It is deliberately **not** an
[MCP tool](#mcp) — an agent that wants a pull request has a shell in its own
worktree and can run `git push` and `gh pr create` there.

The push uses `--set-upstream` and **never** `--force`. Only committed work
reaches it: anything uncommitted in the task's worktree is not in the pull
request.

There are three answers, and only one of them is an error.

**Created** — 200, with the pull request and the task whose link was written
immediately as `human`, so nothing has to wait for the reconciler's next tick:

```json
{ "created": true, "pushed": true, "branch": "vincent/61-add-rate-limiting",
  "remote": "origin", "pull": { "number": 412, "draft": true, "…": "…" },
  "task": { "id": 61, "…": "…" } }
```

**Pushed, not created** — also 200, and also not a failure. There was no
credential with write scope, or GitHub refused the create — `reason` is one of
the [reasons above](#github-issues), including `pull_exists` when a pull request
for the branch already exists and `bad_request` when GitHub rejects the values;
the branch is on the remote, so GitHub's own page works and a client opens it
exactly as it would have before:

```json
{ "created": false, "pushed": true, "branch": "vincent/61-add-rate-limiting",
  "remote": "origin", "reason": "no_write_scope",
  "message": "the credential may read this repository but not write to it",
  "compare_url": "https://github.com/octo/repo/compare/main...vincent%2F61-add-rate-limiting?expand=1&title=…" }
```

**Push refused** — 409, and nothing was attempted at GitHub, because a pull
request for a head the remote does not have would be a dead page. The reason is
`push_rejected` (a non-fast-forward, a protected branch, a declined hook),
`push_no_credential` or `push_failed`. A task that already has a live link is
also 409, with `pull_already_linked`: unlink it first.

`POST` is the human link, for a pull request the head-branch rule misses (one
opened from a branch vincent did not create) or gets wrong. It writes vincent's
own column and makes no GitHub call, not even to check the number exists —
validating it would put a network failure in the way of a person correcting
vincent, and a wrong number shows as `not_found` the moment it is displayed. A
human link is never overwritten by the daemon.

`DELETE` does not clear the column: it marks the link **suppressed**, keeping
the repo and number. That is what makes a human unlink stick — the daemon has to
be able to read the refusal, and an empty column would only say "never matched".

`POST` and `DELETE` both return the updated task, as does a create that
succeeded.

Linking otherwise happens in the background. Every
[`github.poll_interval`](configuration.md#github) the daemon lists each
GitHub-based project's open pull requests and links the ones whose head branch
equals a task's branch, marking them `auto`. It never overwrites a `human` link
and never un-suppresses one. Set the interval to `0` to switch it off.

The two listings, `POST /v1/tasks` naming a `github_pull`, `POST
/v1/tasks/{id}/github/pull` and `POST /v1/tasks/{id}/github/pull/create` answer
**409** when the integration is not usable, carrying the reason a client can
branch on:

```json
{ "error": { "code": "invalid_state",
             "message": "GitHub is not available for this project: …",
             "details": { "reason": "no_credential" } } }
```

### Acting on a linked pull request

Five routes write to a task's **linked** pull request, and to nothing else: the
number comes from the stored link and the repository from the project's
`origin`, so a caller cannot aim one at a pull request the task does not name.

| Route | Body | 200 answer |
|---|---|---|
| `POST /v1/tasks/{id}/github/pull/merge` | `{ method, head_sha }` | The pull request, re-read after the merge |
| `POST /v1/tasks/{id}/github/pull/close` | none | The pull request as the close left it |
| `POST /v1/tasks/{id}/github/pull/reopen` | none | The pull request as the reopen left it |
| `POST /v1/tasks/{id}/github/pull/comment` | `{ body }` | `{ url }`, the new comment's page |
| `POST /v1/tasks/{id}/github/pull/checks/rerun` | `{ run_id }` | `{ run_id }` |

```sh
curl -sS -X POST -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"method":"squash","head_sha":"3f9c2e1d…"}' \
  http://127.0.0.1:8765/v1/tasks/61/github/pull/merge
```

**Agents need a grant.** Every pull-request write — these five and
`…/github/pull/create` — first asks who is calling. A request that reads as
an agent's (an [MCP](#mcp) tool call, or one carrying `X-Vincent-Task-Id` or
`X-Vincent-Chat-Id`, which a `vincent github pr` command run by a workflow step
or a chat agent sends) is refused **409** `forge_write_needs_human` before
anything reaches `gh`, unless it comes from the task of a live handoff whose
grant names the route's capability (`pull.create`, `pull.merge`, `pull.close`
for close and reopen, `pull.comment`, `checks.rerun`) and the task in the path
is the handoff's own or one of its items' delivering tasks. A person's call is
unchanged. Like the issue marker, this is best-effort, not a security boundary.

Each is gated like creation — `github.enabled` and the capability probe, with
the 409 above when the integration is not usable — and then refuses a task with
no live link, a suppressed one included, with **409** `pull_not_linked`. A body
that does not validate is `400 validation_failed`: `method` must be `merge`,
`squash` or `rebase` and has no default, `head_sha` is required, a comment
cannot be empty, and `run_id` must be a positive run id.

A **merge** reads the pull request before it sends anything, and refuses —
merging nothing — with `head_changed` when the live head is not `head_sha`,
`branch_behind` when the repository requires an up-to-date branch and this one
is behind, `checks_running` when the merge is blocked on a check that has not
finished, or `not_mergeable` when the pull request is closed, already merged, a
draft, conflicted or blocked for another reason. The merge itself is pinned to
`head_sha`, so a push landing after that read is refused too. It never deletes
the branch, never queues an auto-merge and never uses an admin override.

A **re-run** re-reads the [check rollup](#github-pull-requests) for the current
head and re-runs the failed jobs of `run_id` only when a **failed** row —
`failure`, `timed_out`, `cancelled` or `action_required` — carries that
`run_id`. A third-party check, a legacy commit status, a run that did
not fail or a run id from anywhere else is refused `bad_request`, and nothing is
sent.

A refusal from GitHub is **409** with `details.reason` from the
[vocabulary above](#github-issues) — a 403 is `no_write_scope` — and never
GitHub's own text:

```json
{ "error": { "code": "invalid_state",
             "message": "could not merge octo/repo#412: the merge is blocked until the running checks finish",
             "details": { "reason": "checks_running" } } }
```

There is no task-state guard, no idempotency key and no event: a running task's
pull request may be merged, a second merge is refused `not_mergeable`, and a
comment sent twice posts twice. None of the five is an [MCP tool](#mcp).

## Workflows

| Method | Path | Notes |
|---|---|---|
| `GET` | `/v1/workflows?project_id=` | The merged registry: built-in + global + that project's, with shadowing applied |
| `GET` | `/v1/workflows/definition?name=&project_id=` | One workflow's whole recursive structure, with the same shadowing applied |
| `GET` | `/v1/workflows/schema` | The workflow schema as data: which fields are legal on which step type, and where each type may be nested |
| `POST` | `/v1/workflows` | `{ scope, project_id?, name, from?, from_project_id? }` → the written file and its version. Creates a workflow; `from` forks an existing entry, keeping its `name:` so the copy shadows it |
| `PATCH` | `/v1/workflows?name=&project_id=` | `{ version, ops[] }` → the same shape. Applies edit operations to a workflow file, preserving every byte outside the region they touch |
| `POST` | `/v1/workflows/validate` | `{ yaml }` → `{ valid, errors[], warnings[] }` |
| `POST` | `/v1/resolve` | `{ workflow, project_id?, agent?, model?, effort?, title?, fields?, base_branch?, branch_name? }` → resolution per step, plus the previewed branch name |

Registry entries carry
`{ name, scope, project_id, file, description, fields[], steps[], platforms[]?, platform_supported, requires_input, role?, includes[]?, version?, errors[]?, warnings[]?, error? }`.

`fields[]` is the selected workflow's ordered
[`fields:` declaration](workflow-schema.md#fields). Each entry is
`{ name, label?, description?, type, required, pattern?, values[]?, multiple?, default? }`;
`type` is always explicit (`string` when the YAML omitted it). An empty list
means the workflow publishes no task-input contract, not that task fields are
forbidden.

`values[]` is an `enum` field's members in declared order, `multiple` says it
accepts more than one of them (joined with `,` in that order), and `default` is
the value that applies when the caller omits the key. All three are absent when
the declaration does not carry them. A client older than `enum` sees an unknown
`type`, falls back to a free-text row, and relies on `POST /v1/tasks` to reject
a non-member.

`platforms[]` is the entry's [platform restriction](workflow-schema.md#platforms)
as the file declares it, and `platform_supported` is **the daemon's own verdict**
on it — the daemon is the process that would run the steps, so clients report
that flag rather than comparing the list to their own OS. An entry with
`platform_supported: false` is listed like any other, but `POST /v1/tasks`
rejects a task naming it with a `400`.

`role` is present, and `handoff`, on a workflow declaring
[`role: handoff`](workflow-schema.md#role). `POST /v1/tasks` rejects a task
naming one with a `400` pointing at `vincent handoff start` — only
[`POST /v1/handoffs`](#handoffs) runs it — so a picker offering workflows for
a new task leaves those entries out. The definition (`GET
/v1/workflows/{name}`) carries `role` too.

`requires_input` marks an entry with a step declaring
[`on_input: require`](workflow-schema.md#type-agent) that leaves its agent to
the task — the agent chosen for a task on it must be one that can stop and ask
mid-run, or `POST /v1/tasks` rejects it with a `400` naming the step. Each
adapter's `input_verdict` in `GET /v1/agents` (`supported`, `unsupported`,
`unknown`) is the verdict that gate uses; only `unsupported` refuses anything,
so an agent that is not installed never blocks a task.

`includes[]` names the workflows this one splices in with
[`type: include`](workflow-schema.md#type-include). Whether those names resolve
is **not** answered here: which file a name reaches depends on the project's
registry, so an unresolvable or cyclic include is a `400` from `POST /v1/tasks`
rather than an error on the entry.

`version` is the token a write of this entry must carry, described under
[Writing a workflow](#writing-a-workflow). It is absent for a built-in, which
has no file to be stale against.

### One workflow's full definition

`GET /v1/workflows/definition?name=&project_id=` returns the registry entry
above — the same derived fields — plus `definition`, the workflow's whole
recursive structure. The list endpoint's `steps[]` carries only
`{ id, name, type, agent }`, which is right for a registry listing and not
enough to draw a graph: nested `steps`, fan-out `lanes`, `merge`, guards and
loop drivers are gone before a client sees them.

```
GET /v1/workflows/definition?name=feature-pr&project_id=3
```

```json
{
  "name": "feature-pr",
  "scope": "project",
  "project_id": 3,
  "file": "/src/app/.vincent/workflows/feature-pr.yaml",
  "platform_supported": true,
  "requires_input": false,
  "definition": {
    "name": "feature-pr",
    "fields": [
      { "name": "ticket", "label": "Ticket", "type": "string",
        "required": true, "pattern": "^OPS-[0-9]+$" },
      { "name": "environment", "type": "enum", "required": true,
        "values": ["dev", "staging", "prod"], "default": "staging" }
    ],
    "defaults": { "agent": "claude", "model": "sonnet" },
    "steps": [
      { "id": "plan", "type": "agent", "prompt": "…", "check": "go build ./..." },
      { "id": "spread", "type": "fan_out", "schedule": "eager",
        "lanes": [ { "id": "api", "steps": [ … ] },
                   { "id": "web", "workflow": "web-feature", "needs": ["api"], "if": "…" } ],
        "merge": { "on_conflict": "agent", "agent": { "id": "fixup", … } } }
    ]
  }
}
```

`schedule` is a `fan_out` step's lane scheduling mode — `barrier` or `eager` —
and is absent for a step that names none, which reads as `barrier`. Under
`eager` a lane is merged and its dependents spawned as soon as its own `needs`
are done and merged, which makes that lane's starting tree timing-dependent;
`barrier` is the reproducible default. `GET /v1/workflows/schema` publishes the
two values as an enum, from the same constants the parser checks against.

A **derived** fan-out is the other shape this endpoint serves, and a client that
reads only `lanes` sees an empty step where one is: the registry entry carries a
single lane template in `lane`, the lists it will be rendered over in `for_each`,
and the ceiling on the result in `max_lanes` — with `lanes` absent, because the
list does not exist until the step runs (§7.6).

```json
{ "id": "spread", "type": "fan_out",
  "lane": { "id": "{{ .Item.name }}", "workflow": "unit",
            "fields": { "target": "{{ .Item.name }}" } },
  "for_each": ["{{ (index .Steps \"plan\").Result }}"],
  "max_lanes": 8 }
```

Exactly one of `lanes` and `lane` is set in an authored file. Materialization
inverts them: a task's snapshot of the same step carries the rendered `lanes`,
no `lane` and no `for_each`, and a `derived_from` record saying where the list
came from (below).

Three things about this contract are deliberate.

**The name is a query parameter, not a path segment.** A registry name is
neither URL-safe nor unique. An entry whose file fails to parse is still listed,
under a name taken from an unvalidated `name:` field or the filename — it may
contain anything. And the loser of a duplicate name is listed beside the winner.
The endpoint serves the shadowing winner and reports the `scope` and `file` it
came from, so you can tell which entry you got.

**A workflow that does not parse is a `200`,** carrying its `errors[]` and
`definition: null` — the same rule the list follows in showing a broken file
rather than hiding it. A `404` means no entry of that name in that project's
view of the registry at all.

**Steps are reported as authored.** Workflow `defaults` stay in their own block
and are never folded into the steps that inherit them, so `"agent": "claude"`
written on a step and the same value inherited stay distinguishable — the
distinction the [resolution order](workflow-schema.md#resolution-order) rests on,
and the one anything that round-trips a workflow needs. For the *resolved*
answer, use `POST /v1/resolve`.

`POST /v1/resolve` applies the [resolution order](workflow-schema.md#resolution-order)
to every step under a candidate task-level override, returning `{ value, source }`
per field — `source` being the winning level (`step`, `task`, `workflow`,
`adapter`). Non-agent steps keep their index with null fields, so a client can zip
the two lists positionally.

When the request names a `project_id` it also returns `branch`, the name this draft
task would get:

```json
{ "value": "feat/OPS-123-retry-logic", "source": "project", "placeholder": false }
```

`source` is the winning level of the branch chain (`default`, `config`, `project`,
`task`). `placeholder: true` means `value` carries a literal `<id>` where the task id
will go, because the id does not exist until the task is created — the daemon does not
guess the next one. This is why a client should not render branch templates itself:
resolution stays server-side so there is only ever one implementation of the
precedence.

An empty value with source `adapter` means the adapter names no default of its
own and the CLI decides at run time — which the TUI renders as "CLI default"
rather than inventing a model name.

**Resolution has one implementation.** Clients report it; they never
re-implement the precedence. `vincent workflow render` resolves a **file** —
one this endpoint cannot serve, since it takes a workflow *name* the registry
has frequently not picked up yet — by calling that one implementation directly,
and reports the same `{value, source}`.

### Writing a workflow

`POST /v1/workflows` creates a file, `PATCH /v1/workflows` edits one, and
neither carries YAML in either direction.

A create names a scope and a `name` — lowercase letters, digits, `-`, `_` or
`.`, starting with a letter or digit — and the daemon resolves the path itself:
`{config_dir}/workflows/` for `global`, the project's `.vincent/workflows/` for
`project`, created when it does not exist yet, with `{name}.yaml` inside it. The
client never sends a path. Without `from`, the file is the starter template with
its `name:` set to `name`. With `from`, it is a copy of an existing entry's
bytes and `name` decides only the file name: **the copy keeps the source's own
`name:`**, because keeping it is what makes it shadow the original.
`from_project_id` says whose registry `from` is resolved against, when that is
not the project being written to. Built-ins have no file of their own, so
`scope: builtin` is a `400` — forking one into a scope that does have files is
the only way to change a built-in. New files are written `0644` — a project
workflow is meant to be committed and shared — and an existing file keeps the
mode it has.

A `PATCH` carries edit operations, which the daemon applies to the file's own
bytes line by line. Comments, key order, blank lines, block scalars and CRLF
endings outside the region an operation touches come back byte-identical. That
is why the wire carries operations rather than a document: a client that had to
send the whole file would have had to discard its comments to build it, and the
daemon would then have nothing left to preserve.

```json
{ "version": "…",
  "ops": [
    { "op": "set", "path": "steps[2].prompt", "value": "…", "block": true },
    { "op": "insert", "path": "steps[1]",
      "item": [ { "key": "id", "value": "review" },
                { "key": "type", "value": "agent" } ] },
    { "op": "remove", "path": "steps[0].model" },
    { "op": "move", "path": "steps[0]", "to": 2 } ] }
```

`path` is dotted with list indices — `steps[2].prompt`,
`steps[3].lanes[0].merge.on_conflict`, `fields[1].values`. `block` writes the
value as a `|` block scalar, which is what a prompt, a multi-line `run:` or an
`instructions` body needs. `insert`'s path carries the index the entry lands at,
and `item` is its keys in the order they should be written; the daemon renders
the YAML. `remove` takes either a key path or an indexed one — `steps[0].model`
drops the key, `steps[3].lanes[0]` drops the lane — and dropping a key is not
the same as writing an empty one, since an absent `model:` inherits the
workflow's `defaults` and `model: ""` does not. `move` reorders within one
sequence.

A create answers `201` and a patch `200`, both with
`{ name, scope, file, version, errors[], warnings[] }` — the parse verdict on
the bytes now on disk. The two differ in what they will let you produce. A
`PATCH` the daemon cannot apply, or whose result does not parse, is a `400`
naming the findings and **nothing is written**: the file is byte-identical to
what it was before the request, the same rule
[`PATCH /v1/config`](#daemon) follows. A result over the 1 MiB a workflow source
is bounded to is a `413`, and equally writes nothing. A create can still answer
with a populated `errors[]`, because a fork copies bytes verbatim and the entry
you forked may already be broken — which is the same reason the registry lists a
broken file instead of hiding it.

**`version` is a precondition.** It is an opaque token for a file's current
contents, served on `GET /v1/workflows` and `GET /v1/workflows/definition` and
returned by every write. A `PATCH` carrying a stale one is a `409` with the
current token in `details.version`, and nothing is written. This is scoped to
workflows deliberately: [`PATCH /v1/config`](#daemon) carries no precondition
because there the race is a human against themselves, while a workflow file has
writers who are not the person at the keyboard — the `create-workflow` built-in
writes the live registry directory from an agent run, and `$EDITOR` is one key
away in the same view. A create is refused the same way when the destination
file already exists, or when another file in the target scope already declares
that `name:` — the duplicate the registry would otherwise have to pick between.

`GET /v1/workflows/schema` is the [workflow schema](workflow-schema.md) served
as data: the top-level, `defaults`, `fields[]`, lane and merge rows, and per
step type the fields it accepts, which of the common fields it accepts, and
which contexts (`body`, `parallel`, `loop`, `merge`) it may appear in. It is
generated from the same table the parser validates against, so a client renders
forms from it instead of carrying a second copy of the rules — which is how the
two used to drift. Each row names a `control` telling a client what to draw
(`string`, `text`, `enum`, `bool`, `int`, `duration`, `list`, `map`, `agent`,
`model`, `effort`, `steps`, `lanes`, `lane`, `merge`, `workflow`, `fields`,
`template`); an unrecognized one is drawn as a text row, which is what keeps an
older client usable against a newer daemon. Agent, model and effort value sets
are **not** here — those come from [`GET /v1/agents`](#daemon).

## Triggers

| Method | Path | Notes |
|---|---|---|
| `GET` | `/v1/triggers` | Every file under `{config_dir}/triggers/`, broken ones included → `{ enabled, dir, triggers[] }` |
| `POST` | `/v1/triggers` | `{ id, project_id, source_type?, poll_interval?, command[]?, workflow?, title? }` → `201` with the written file and its version. Writes a disabled starter of `source_type` — `command` (the default), `issues`, `schedule`, `github_prs` or `http` — each one that loads as written; `poll_interval` and `command` are a command source's only |
| `GET` | `/v1/triggers/schema` | The trigger schema as data: top-level fields, the source and action variants, and which values are dangerous |
| `POST` | `/v1/triggers/validate` | `{ source, id? }` → `{ valid, errors[] }`. Writes nothing |
| `GET` | `/v1/triggers/{id}` | The list row plus `source` and `definition` |
| `PATCH` | `/v1/triggers/{id}` | `{ version, ops[] }` → the create's response shape. Applies edit operations to the file |
| `DELETE` | `/v1/triggers/{id}?version=` | → `204`. Removes the file and keeps its ledger |
| `POST` | `/v1/triggers/{id}/test` | `{ event }` → a [judgement](#dry-runs). Writes nothing |
| `POST` | `/v1/triggers/{id}/poll` | → `{ seed, events[], truncated, refused, cursor?, error? }`. Runs the source once and records nothing |
| `GET` | `/v1/triggers/{id}/deliveries?limit=` | The [ledger](#the-delivery-ledger), newest first → `{ deliveries[] }` |
| `POST` | `/v1/triggers/{id}/events` | The `type: http` ingress: one signed event → its delivery. See [Pushing an event](#pushing-an-event) |

A trigger is a file, `{config_dir}/triggers/{id}.yaml`, that polls a command or
GitHub, accepts a signed push, or comes due on a schedule, and creates or acts
on a task for each new event that passes its filter. There is no project-scope
directory. The definition is the file; the trigger's cursor, poll health and
ledger live in the database. A trigger does anything only when it is
**armed**: its file validates, its own `enabled:` is `true`, and the global
[`triggers.enabled`](configuration.md#triggers) is on. That key is switched over
[`PATCH /v1/config`](#daemon). With it off, every route here still answers:
the list shows each trigger disarmed, and both dry runs work.

`GET /v1/triggers` answers `{ enabled, dir, triggers[] }`, where `enabled` is
`triggers.enabled` and `dir` is the directory the daemon watches. Each row is:

```json
{ "id": "ci-failures", "file": "/home/you/.config/vincent/triggers/ci-failures.yaml",
  "version": "…", "valid": true, "errors": [],
  "enabled": true, "armed": false,
  "disarmed_reason": "triggers.enabled is off in config.yaml",
  "source_type": "command", "action_type": "create_task", "project_id": 3,
  "on_fire": "propose", "permission": "restricted",
  "poll": { "seeded": false, "last_poll_at": null, "ok": false, "last_fire_at": null } }
```

- A file that does not validate is **listed with its `errors[]`**, never hidden
  — the same findings a workflow entry carries. `source_type`, `action_type`
  and `on_fire` are absent on such a row, because there is no parsed
  definition to read them from. `project_id` is still read from
  `source.project` when the file names one a lenient read can find, so a
  broken trigger stays listed under its project; it is absent only when no
  project can be read.
- `armed` is `valid`, `enabled` and `triggers.enabled` together.
  `disarmed_reason` names the first one missing, in that order, as a sentence
  for a person: `the trigger file does not validate`, `the trigger is
  disabled`, or `triggers.enabled is off in config.yaml`. It is absent on an
  armed trigger.
- `on_fire` and `permission` are the values in effect, not the values written:
  a file with no `on_fire:` reads `propose`, and one with no `permission:`
  reads `restricted`. `permission` is present only on a `create_task` or
  `start_handoff` action.
- `poll` is the trigger's poll health. `seeded` says it holds a cursor, so its
  next poll judges events instead of seeding. `ok` and `error` are the last
  poll's result. `last_poll_at` and `last_fire_at` are `null` until each has
  happened. A trigger that has never polled carries the zero values shown above.
  A `type: schedule` source has no poll: `seeded` says its clock is anchored,
  and `last_poll_at` is when that anchor was last written, by the arming tick
  or by a fire.

`GET /v1/triggers/{id}` is the row plus `source`, the file's bytes, and
`definition`, the parsed document as JSON. A file that does not validate is a
`200` with `definition: null`, the rule
[the workflow definition](#one-workflows-full-definition) follows. A `404`
means no file by that id.

### Writing a trigger

Trigger writes follow [Writing a workflow](#writing-a-workflow): YAML crosses
the wire in neither direction, an edit is a list of operations, and `version`
is a precondition.

**Create.** `id` is lowercase letters, digits, `-`, `_` or `.`, starting with a
letter or digit and never containing `..`; anything else is
`400 validation_failed`. `project_id` is
required, and a project that does not exist is a `404`. The daemon renders the
file itself: a `type: command` source running `command` every `poll_interval`,
a `create_task` action with `workflow` and `title`, `enabled: false`, and **no
`on_fire` line**, so it proposes until someone writes otherwise. Each absent
input gets a placeholder that validates — `5m`, `/path/to/poll-command`, and
`{{ .Event.id }}` for the title — so the starter is a working file for a form
to edit. An input that does not validate is a `400` carrying the findings. A
file already at that id is a `409`. The answer is `201` with
`{ id, file, version, errors[] }`.

**Patch.** The same `{ version, ops[] }` as
[`PATCH /v1/workflows`](#writing-a-workflow), with the same operations and the
same 512-operation bound, answered `200` in the create's shape. A stale
`version` is a `409` with the current token in `details.version`. An operation
the daemon cannot apply, or a result that does not validate, is a
`400 validation_failed` whose `details.errors` holds the findings as a
**JSON-encoded string**. Either way the file is byte-identical to what it was.
That is also how an edit changing `id` away from the file's name is refused.

**Delete.** `?version=` is required: without it the answer is a `400`, and with
a stale one a `409` carrying `details.version`. The file goes, and so does the
trigger's cursor. Its ledger is **kept**, so re-creating the id cannot fire
again an event the old trigger already delivered.

Every write leaves the file `0600`, whether it was new or not. A trigger's argv
may carry a secret, and no repository owns the file. That is `config.yaml`'s
rule, not a workflow's. An id that could not name a file is a `404` on `PATCH`
and `DELETE`.

`POST /v1/triggers/validate` parses `source` without writing anything. `id`,
when given, is the file stem the document's own `id` must match.

`GET /v1/triggers/schema` is the trigger schema served as data, the way
[`GET /v1/workflows/schema`](#writing-a-workflow) serves a workflow's:
`{ top_level[], sources[], actions[], limits[], signature[] }`. A field row is
`{ name, control, values[]?, required?, default?, help?, dangerous[]?,
dangerous_on_add? }`, and
a variant is `{ type, fields[], help?, events[]?, trusted[]? }`. The source
types are `command`, `github_issues` (deprecated), `github_prs`, `issues`, `http` and `schedule`. The action types
are `create_task`, `start_handoff` and the three reactions, `follow_up`,
`retry` and `cancel`; `create_task` takes `issue`, a template rendering the
`issue_id` it replays.
On a GitHub or `issues` source, `events[]` names the events it emits, and `trusted[]` the
ones a trigger may match without naming `allowed_actors` (on `issues`, the ones
trusted even when they arrive by `sync`). `control` adds
`source`, `action`, `limits`, `signature`, `match`, `project` and `number` to
the workflow schema's vocabulary. `dangerous[]` lists `{ value, warning }`
pairs a client confirms before committing — `enabled: true`,
`on_fire: create`, `permission: workflow` and `overrun: cancel_previous` — and
shows the warning when it asks. The first three take a keypress out of starting
agents; the fourth destroys work in flight. `dangerous_on_add` is the warning a
client shows before an edit that adds a member to a list — a `start_handoff`'s
`grant` — and removing one never asks.
[`vincent trigger apply`](cli.md#vincent-trigger-apply) refuses the first three
on a file it did not already hold them on, and a grant that gains a capability,
and only those: `cancel_previous` arms nothing that was not already armed.

### Dry runs

Both dry runs use the pipeline a real event goes through, and neither writes
anything. Both work while the trigger or `triggers.enabled` is off. A file that
does not validate is a `400` with its findings in `details.errors`.

`POST /v1/triggers/{id}/test` judges the `event` you supply, which must be a
JSON object. It runs `match:`, `allowed_actors`, `if:`, the dedupe lookup, the
rate limit, the action's templates and the `overrun:` check, and returns the
judgement:

```json
{ "event_id": "build-4812",
  "matched": true,
  "if": true, "if_rendered": "true",
  "dedupe_key": "build-4812", "would_dedupe": false,
  "action": { "type": "create_task", "method": "POST", "path": "/v1/tasks",
              "body": { "project_id": 3, "title": "CI failed: build-4812",
                        "paused": true, "restricted": true } },
  "outcome": "fired" }
```

- `matched` is the `match:` verdict. `match_miss` names the first key that
  failed, or `allowed_actors` for an author the list does not name.
- `if` is the guard's verdict and `if_rendered` what it rendered to. `if` is
  absent when the trigger has no guard or the guard was not reached.
- `dedupe_key` is the rendered key. `would_dedupe` says the ledger already
  holds a `fired` or `seeded` row for it.
- `overrun` is the mode the trigger declared, absent for the `parallel`
  default, which is not checked at all. `concurrency_key` is the rendered
  group, `in_flight` the unsettled tasks found in it, and `would_skip`,
  `would_cancel` and `would_queue` the decision — one of them at most, and none
  when the group is empty. The check runs **last**, after rendering and after a
  reaction's target resolution, because a reaction's group is the task it
  resolved to. Like the rest of the dry run it writes nothing: no ledger row
  and no held event.
- `action` is the request the trigger would replay, **unsent**: `type`,
  `method`, `path` and `body`. For `create_task` the body is a
  [`POST /v1/tasks`](#tasks) body, `paused: true` unless `on_fire: create` and
  `restricted: true` unless `permission: workflow`; for `start_handoff` it is a
  [`POST /v1/handoffs`](#handoffs) body, with the same two defaults and its
  `issue_ids` rendered. A reaction also carries the
  `branch` it rendered and the `task_id` it resolved, with that id in `path`.
  Its body is a `/follow_up` or `/retry` body, likewise `paused` unless
  `on_fire: create`, and a `cancel` has none. `action` is absent when the
  pipeline stopped before rendering, or rendering failed.
- `outcome` is the [ledger outcome](#the-delivery-ledger) the event would get.
  Here `fired` means "would be replayed": a dry run stops short of the replay,
  so it cannot know whether the route would refuse.
- `error` says why the pipeline stopped: a template or `if:` that failed to
  render, an event with no `id` on a trigger with no `dedupe_key`, or a
  reaction target that did not resolve.

`POST /v1/triggers/{id}/poll` runs the source once **for real** — the command,
or a GitHub listing — and judges each event it returns as `/test` does. It
fires nothing, advances no cursor, writes no ledger row and leaves poll health
alone, but the command itself runs with whatever effects it has.

- `seed` says a real poll right now would seed and fire nothing. A command's
  events are judged anyway, to show what the filter will do once the trigger is
  armed. A GitHub source has no events to judge until its snapshot exists, so
  its seeding poll answers an empty `events[]`.
- `truncated` counts events past the 20-event cap on one poll, which were not
  judged. `refused` counts command output lines that were not events.
- `cursor` is the watermark the command printed, which a real poll would store.
- A command that fails or times out, or a listing that fails, is still a
  `200`: `error` says why, `events[]` is empty and the other fields are zero.
- A `type: http` trigger is pushed and a `type: schedule` trigger is a clock:
  neither has a source to run once, so both are a `400`. Judge a supplied event
  with `/test` instead.

### The delivery ledger

`GET /v1/triggers/{id}/deliveries?limit=` reads one row per event the trigger
judged, newest first. `limit` is 1 to 1000 and defaults to 100; anything else is
a `400`.

```json
{ "deliveries": [ {
    "id": 57, "trigger_id": "ci-failures", "event_id": "build-4812",
    "dedupe_key": "build-4812", "concurrency_key": "build", "outcome": "fired",
    "task_id": 142, "superseded_task_id": 140,
    "created_at": "2026-09-13T09:30:00.000000000Z" } ] }
```

| `outcome` | Meaning |
|---|---|
| `fired` | The replayed route created or acted on a task, and `task_id` names it |
| `seeded` | The first poll after arming was shown the event. Nothing fired, but it dedupes like `fired`, so a source that keeps no cursor of its own does not fire its backlog on the next poll |
| `deduped` | A `fired` or `seeded` row already holds its dedupe key |
| `filtered` | `match:`, `allowed_actors` or `if:` rejected it |
| `rate_limited` | It was over `limits.max_per_hour`, which counts `fired` rows alone. Dropped, not queued |
| `refused` | The replayed route answered `4xx`. `detail` keeps that answer's error envelope, and a reaction's `task_id` names the task it targeted. A reaction whose branch matched no unarchived task is `refused` too, with nothing replayed: `detail` names the branch and `task_id` is `null` |
| `error` | A template or `if:` failed to render, the event had no `id` and the trigger no `dedupe_key`, or the replay answered `5xx` or never reached the route. `detail` says which |
| `superseded` | `overrun:` dropped it in favour of work already in flight or of a newer event: `skip`'s drop, a `queue_coalesce` drain's discards, an event its group already held, a held event a disarm threw away, or the oldest held event at the 100-per-trigger cap. `detail` says which |
| `queued` | A queue mode is holding it in the backlog until its group empties. It is deliberately *not* delivered, so a second identical event reaches the overrun step rather than being `deduped`; it gets a second row when it fires |

`concurrency_key` is the `overrun:` group the row was judged in, absent for a
trigger that declares none. `superseded_task_id` is the task an
`overrun: cancel_previous` fire replaced — the chain a rapid-fire source leaves
behind — and, like `task_id`, becomes `null` if that task is permanently
deleted.

`task_id` is `null` when no task was involved, and becomes `null` if that task
is later [permanently deleted](#permanent-delete). The ledger outlives the
file: an id with no file still lists its rows, and only an id that could not
name a file is a `404`.

A `create_task` or `start_handoff` replay carries an `Idempotency-Key` the
daemon derives from the dedupe key — `trigger:{id}:` followed by a hash. Two
triggers, or a trigger and a script sending its own key, therefore never replay
each other's tasks. A task a trigger creates is otherwise an ordinary task.

### Pushing an event

`POST /v1/triggers/{id}/events` is how a `type: http` trigger receives an event,
and it is **authenticated twice**. It needs the bearer token like every other
route, then the trigger's own signature. Under the one scheme,
`github_hmac_sha256`, that is `X-Hub-Signature-256: sha256={hex}`: an
HMAC-SHA256 of the raw body, keyed by the value of the environment variable the
trigger's `signature.secret_env` names. The daemon reads that variable when the
request arrives and compares in constant time.

The signature covers the bytes as sent, so this route reads its body **raw**,
under the 4 MiB tier, and parses it only after the signature verifies. The
event's id is the body's string `id`; failing that, it is the
`X-GitHub-Delivery` header. A body with neither is refused. A webhook sent
straight from GitHub.com cannot add the bearer header, so it cannot deliver:
only a caller on this machine that can read `{data_dir}/token` **and** holds
the secret can.

```sh
BODY='{"id":"build-4812","status":"failed"}'
SIG="sha256=$(printf '%s' "$BODY" | openssl dgst -sha256 -hmac "$CI_TRIGGER_SECRET" | awk '{print $NF}')"
curl -s -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -H "X-Hub-Signature-256: $SIG" --data-binary "$BODY" \
  "http://127.0.0.1:$PORT/v1/triggers/ci-failures/events" | jq
```

Refusals come in this order, and none of them writes a ledger row:

| Status | When |
|---|---|
| `404 not_found` | No trigger by that id |
| `413 payload_too_large` | The body is over 4 MiB |
| `400 validation_failed` | The trigger's source is not `type: http` |
| `409 invalid_state` | The trigger is not armed, including a file that does not validate. `details.reason` is its `disarmed_reason` |
| `401 unauthorized` | The signature is missing or wrong, or the daemon's environment does not set the secret variable. The three are indistinguishable on purpose |
| `400 validation_failed` | The body is not a JSON object, or has no string `id` and the request no `X-GitHub-Delivery` |

Past those, the answer is a `200` carrying the delivery: the judgement above
plus `{ delivery_id, task_id?, detail? }`. Its `outcome` is the one actually
recorded, so a push the replayed route refused is still a `200`, with
`outcome: refused`. A push has no per-poll cap, and pushes are judged one at a
time.

## Tasks

| Method | Path | Notes |
|---|---|---|
| `GET` | `/v1/tasks?project_id=&state=&archived=&archived_before=&archived_since=&limit=&offset=&parent_id=&include_children=&issue_id=` | List. Fan-out lanes are **excluded** by default — `parent_id` lists one parent's lanes in merge order, `include_children=true` the flat everything. `issue_id` lists the tasks created from one [issue](#creating-a-task-from-an-issue) |
| `POST` | `/v1/tasks` | `{ project_id, workflow, title, description?, fields?, base_branch?, branch_name?, existing_branch?, priority?, agent?, model?, effort?, github_pull?, issue_id?, merge_back?, paused?, restricted?, max_task_cost_usd? }` — `issue_id` creates the task [from an issue](#creating-a-task-from-an-issue), as its [main task](#the-issues-main-branch) unless `merge_back` asks for a side task. `branch_name` is used verbatim and wins over any template, **except** on a `github_pull` task, whose branch is the pull request's head (`vincent/pr-{n}` for a fork). `existing_branch` runs the task on a branch that already exists — see [Running on an existing branch](#running-on-an-existing-branch). `paused`, `restricted` and `max_task_cost_usd` are the [create-time limits](#paused-restricted-and-capped-tasks). Accepts an optional `Idempotency-Key` header |
| `GET` | `/v1/tasks/{id}` | Full task |
| `PATCH` | `/v1/tasks/{id}` | `{ priority }` — queued/paused only |
| `DELETE` | `/v1/tasks/{id}` | Permanent delete of an **archived** task. `?delete_branch=true` (or `{ "delete_branch": true }`) → `{ deleted: true, branch? }`. `?force=true` deletes it from any state without a live process → `{ deleted: true, forced: true, warnings? }`. See [Permanent delete](#permanent-delete) and [Force delete](#force-delete) |
| `POST` | `/v1/tasks/import` | `{ path, task_id, project_id? }` — one archived task back out of a backup archive. See [Importing a task](#importing-a-task) |
| `GET` | `/v1/tasks/{id}/steps` | Every step run, every attempt, in position order. `state` may be `stopped` (a `condition` step ended the run, or a `break` ended its loop), and a `skipped` row carries `skip_reason: "condition"` when a guard skipped it and `null` when you did. A row inside a `loop` (§7.8) carries `iteration` (1-based) and, for `for_each`, `loop_item` — a loop's body steps share the loop's `step_index`, so those are what tell two of them apart — plus `loop_total`, how many iterations the admission that wrote the row planned to run (the `count:`, or the resolved `for_each` list's length; `0` outside a loop and on a row written before the daemon recorded it). A `fan_out` step with `needs:` between its lanes puts its rounds on the same `iteration` column (0-based, so a flat lane list still reads `0`), which is the one other place a non-zero `iteration` appears — under `schedule: eager` that number is a monotonic merge counter rather than the lane's wave, and the step may write up to one merge row per lane; the two cannot be confused because a `fan_out` is not valid inside a loop body. A `fan_out` row appears when its round's lanes are **spawned**, not when they merge: the park opens the row `running` and that round's merge admission finalizes the same one (§7.6), so a parent whose lanes are working is on the timeline rather than missing from it. Each row also carries **what the attempt was given**: `rendered_prompt`, `rendered_run`, `rendered_check` and `rendered_if` are the substituted text the adapter, the shell and the guard actually saw — the full bytes, unlike `prompt_override`/`run_override`, which are booleans here — with `rendered_for_each` the resolved list an iteration drew its `loop_item` from, carried as a **string holding a JSON array** rather than as an array field, and `input_truncated` saying a field was cut at its 64 KiB ceiling. Beside them the resolution the attempt ran under: `agent_source`, `model_source` and `effort_source` name which level supplied each part (`step`, `task`, `workflow`, `adapter`), and `permission_mode`, `timeout_ms`, `check_timeout_ms`, `shell` and `work_dir` are the values that were in force, recorded rather than re-resolved, so they still describe the attempt after a config reload or a task patch. A `timeout_ms` or `check_timeout_ms` of `-1` is an attempt that ran with no limit. `null` (or `0`, or `""`) means nothing was recorded — an attempt from before the daemon recorded any of this, and every field the step type has no input for — while an empty string on a rendered field is a render that produced nothing. `rendered_if` is evidence, not a decision: a guard is re-evaluated every time it is reached. `head_start` and `head_end` are the worktree's `HEAD` sha when the attempt started and when it ended — the commit range [`diff?step_run=`](#transcripts-and-diffs) diffs. They are `null` on an attempt from before the daemon recorded them, on a step that runs nothing in the worktree, and `head_end` while the attempt is running and on one the daemon finalized as `interrupted` after a restart |
| `POST` | `/v1/tasks/{id}/steps/{step_id}/status` | `{ message }` → `{ message }` as stored. What the **running** step is doing, in its own words. Called by that step's own process — see [Step status](#step-status) |
| `GET` | `/v1/tasks/{id}/delivery` | `{ task_id, delivery }` — what the task's last finished run delivered, in full, or `delivery: null`. See [Deliveries](#deliveries) |
| `POST` | `/v1/tasks/{id}/delivery` | `{ kind?, title?, body?, summary?, head_sha?, close_reason?, proof?, ready? }` → `{ task_id, delivery }` as stored. Records what the run delivered, replacing any earlier one; **running** or **done** tasks only. See [Deliveries](#deliveries) |
| `GET` | `/v1/tasks/{id}/workflow` | This task's own workflow **snapshot** as a full definition — what ran, not what the registry says now. See [The task's workflow](#the-tasks-workflow) |

### Running on an existing branch

`existing_branch: true` on `POST /v1/tasks` (and on `POST /v1/chats`, which
takes `branch_name` with it) runs the task on the branch `branch_name` resolves
to **instead of cutting it**. Without the field nothing changes: a branch that
already exists is still the creation-time `400` and the admission-time
`branch_exists` block. Adoption is asked for, never inferred from a branch
happening to exist.

The branch is refreshed from its **own** upstream, never an assumed `origin`:
behind is fast-forwarded, ahead is left exactly where it is, diverged blocks
[`adopt_branch_diverged`](task-lifecycle.md#failure-reasons) with no
ref moved, and a branch with no upstream is neither fetched nor given one. If
the branch is already checked out **in the project itself**, the task runs
there — `worktree_path` is the project path, no worktree is created, archiving
removes nothing, and `GET /v1/tasks/{id}/diff` is that directory's diff, so
uncommitted work the human already had reads as part of it. A branch held by
one of vincent's own worktrees is refused at admission
(`adopt_branch_checked_out`) instead.

Every task and chat representation carries `adopted_branch`, because two things
a client shows follow from it and cannot be derived: archive will never delete
this branch (both legs report `not_ours`), and a task whose `worktree_path` is
the project path is running in the human's own checkout.

| Status | When |
|---|---|
| `400` | `existing_branch` with no such local branch — a courtesy check, with admission still the authority |
| `400` | `existing_branch` together with `github_pull`: a pull-request task already runs on the pull request's head branch |
| `400` | On `POST /v1/chats`: `branch_name` without `existing_branch`, or `existing_branch` without `branch_name` |
| `409` | On `POST /v1/chats`: that branch is already being worked on. `details` carries `branch` and `claimed_by` |

At most one unarchived owner works in one directory. A **task** whose directory
is taken is created and **waits queued** — the scheduler skips it and
reconsiders on the next walk, the way it skips a project at its cap, so nobody
has to retry it. A chat is created synchronously and has nowhere to wait, which
is what the `409` is.

### Permanent delete

`DELETE /v1/tasks/{id}` and `DELETE /v1/chats/{id}` remove an **archived** row
for good: the row, its step attempts (or its turns) and its transcript
directory under `{data_dir}/transcripts/`. A task's staged trigger proposal
under `{data_dir}/trigger-proposals/` goes with it, and so does its staged
global workflow proposal under `{data_dir}/workflow-proposals/`. They are the
only routes that delete
a task or chat row — [retention](files.md#transcripts) removes transcript
*files* and never a row.

Delete is **not** a §6 action. It never appears in `available_actions`, the
state check is the handler's own rather than the FSM's, and neither route is an
[MCP tool](#the-mcp-endpoint). The precedent is `DELETE /v1/projects/{id}`,
which is likewise no action.

`?archived_before=` and `?archived_since=` on `GET /v1/tasks` and
`GET /v1/chats` are RFC3339 instants that bound the listing to what was
archived in a window; anything unparseable is `400 validation_failed`. An
archived-only listing comes back **newest-archived first** rather than by id —
recency is the only order an archive has, which is why there is no `sort=`
parameter. Tasks measure the bound over `archived_at`; chats measure it over
`updated_at`, which for a terminal chat is when it ended.

There is no bulk delete and there is not going to be one. A sweep is one
`DELETE` per row.

```sh
curl -sS -X DELETE "http://127.0.0.1:PORT/v1/tasks/7?delete_branch=true" \
  -H "Authorization: Bearer $TOKEN"
```

```json
{ "deleted": true,
  "branch": { "name": "vincent/7-add-login", "result": "has_commits" } }
```

`branch` carries archive's vocabulary unchanged — `deleted`, `has_commits`,
`not_ours`, `unknown`, `error` — and is omitted entirely when the branch step
did not run. `delete_branch=true` does **not** weaken §10's standing rule: a
branch carrying any commit past its base is kept and reported `has_commits`
whatever was asked for. The remote branch is never touched; that leg belongs to
`delete_remote_branch_on_archive` and to archive alone.

Every refusal is a `409` in the standard envelope, with `details.reason` naming
what is holding on:

| `details.reason` | Meaning |
|---|---|
| `not_archived` | The row is still live. Delete applies to archived rows only |
| `has_lanes` | An archived fan-out parent whose lane rows still exist. Delete the lanes first |
| `handoff_target` | A `handed_off` chat points at this task and would be left pointing at nothing |
| `handed_off` | The chat was handed off to a task, which owns its worktree and branch. Delete that task |
| `issue_chat_holds_worktree` | A [chat on an issue](#a-chat-on-an-issue) still names the issue's main worktree, left for its next main task. Let that task receive it, or archive the chat with no main task waiting so the directory is removed |
| `issue_chat_holds_branch` | A chat on an issue is the only record of the issue's main branch: no unarchived main task carries it. Start a main task on the issue, then delete the chat |
| `live_process` | A [force delete](#force-delete) only: the task, one of its lanes, or a chat tied to it has a live agent process. Cancel it first |

Every refusal but `live_process` is one a [force delete](#force-delete) gets
past.

A [chat opened on a task](#a-chat-on-a-stopped-task) counts as archived once it
is `closed`, so it can be deleted too. `delete_branch=true` on such a chat, in
any state, is refused with the code `chat_linked_to_task` and `details.task_id`:
the branch is the task's. Deleting the task instead deletes its closed chats and
their transcripts along with it.

An unknown id is `404`.

Two things a delete deliberately does **not** do. It does not purge the row's
`events`: their `id` is the `Last-Event-ID` cursor every subscriber is holding,
and one archived row going is not a project's whole history going. And it does
not clear `created_by_task_id` on a task this one created by refusing — that
column nulls itself, and `mcp.max_depth`'s walk simply stops one link early.

A client resuming `/v1/events` from a cursor older than a delete will see events
for an id that now `404`s. That is the same thing a project delete does to a
stale cursor, and it is survivable: re-fetch, and drop what is gone.

### Force delete

`?force=true` on `DELETE /v1/tasks/{id}`, `DELETE /v1/chats/{id}` and
`DELETE /v1/issues/{id}` is the way out for a row whose archive or delete keeps
failing on something vincent cannot resolve: a git error, a repository that
moved, a worktree git no longer recognises. `{ "force": true }` in the body
works too for the task and chat routes.

A force delete removes the row from **any state except one holding a live
agent process**. A task that is `running` or `awaiting_input`, a lane of it
that is, or a chat mid-turn on it, is a `409` with `details.reason:
"live_process"`. Cancel it first. Nothing else refuses:

- a **task** goes with its fan-out lanes, its linked chats and any chat that
  was handed off to it;
- a **chat** goes from `idle`, `closed`, `archived` or `handed_off`, including
  a chat on an issue that the ordinary delete would keep;
- an **issue** first force-deletes what holds it (its unsettled main and side
  tasks, and its open chats), then itself. A holder with a live process
  refuses the whole call before anything is removed.

The rows are removed first, in one transaction. The cleanup that was failing
runs afterwards and can only warn, never fail: the task's container, its
worktree (`git worktree remove --force`, then the directory itself, but only
inside vincent's worktrees directory and never the project's own checkout),
its transcripts and staged proposals. A linked or handed-off chat's worktree
belongs to its task and is left alone, as is an issue chat's directory while a
main task waits to receive it. Whatever could not be cleaned comes back in
`warnings`, each naming the row it belonged to:

```json
{ "deleted": true, "forced": true,
  "warnings": ["task 7: worktree /…/worktrees/7-add-login was deleted without git; git worktree prune in /src/app clears its registration: …"] }
```

The issue route answers `{ deleted, forced, task_ids, chat_ids, warnings }`.

A force delete **never deletes a branch**. `force=true` with
`delete_branch=true` is a `400`. The work on the branch survives under its own
name.

### Importing a task

`POST /v1/tasks/import` is the undo for a permanent delete: it copies one task
out of an archive [`POST /v1/daemon/backup`](#backup) wrote — the row, its step
attempts and its transcript directory — into this installation, in one
transaction that appends a `task.restored` event. What
[`vincent task import`](cli.md#vincent-task-import) calls.

```sh
curl -sS -X POST http://127.0.0.1:PORT/v1/tasks/import \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"path": "/home/me/vincent-2026-09-01.tar.gz", "task_id": 12}'
```

```json
{ "task_id": 12, "project_id": 3, "title": "Add login",
  "step_runs": 4, "step_runs_renumbered": false,
  "transcript_files": 4, "transcript_bytes": 1234,
  "archived_at": "2026-09-17T12:00:00.000000000Z",
  "backup_schema_version": 31, "backup_created_at": "2026-09-01T08:00:00.000000000Z" }
```

`path` must be absolute. The task keeps its id and comes back `archived`, with
`archived_at` set to the import time so [retention](files.md#transcripts)
starts over. `worktree_path` is cleared, `created_by_task_id` is cleared
unless that task exists here, and `issue_id` is cleared unless that issue
exists in the project the task lands in (the task keeps its issue snapshot),
taking `issue_worktree` and `merge_back` with it; every other column is
copied as it is. Step
attempt ids are all kept when all are free, and all renumbered in their original
order when any is taken — `step_runs_renumbered` says which. `project_id`
imports into another project; without it the backed-up project must exist here
under the same id **and** the same name. The task's historical `events` are not
copied. An archive from an older schema imports: the daemon migrates a staged
copy of its database, never the live one.

| Status | `details.reason` | Meaning |
|---|---|---|
| `400` | — | `path` is missing, relative or not a regular file; `task_id` is not a positive id; the file is not a vincent backup, or has no database or one that cannot be opened; an entry is unsafe |
| `400` | `schema_too_new` | The archive was written by a newer schema than this daemon's |
| `404` | `task_not_in_backup` | The archive has no task with that id |
| `404` | `project_not_found` | `project_id` names no project |
| `409` | `task_exists` | A task here already holds the id |
| `409` | `not_archived` | The task was not archived in the backup; `details.state` is the state it was in |
| `409` | `project_mismatch` | No project here matches the backed-up one by id and name |
| `409` | `parent_missing` | A fan-out lane whose parent is not here. Import the parent first |
| `409` | `transcripts_present` | `{data_dir}/transcripts/{task_id}/` already exists. Nothing is merged or deleted |

The `409`s carry `details.action: "import"`. There is no bulk import; the route
is not an [MCP tool](#mcp).

### The task's workflow

`GET /v1/tasks/{id}/workflow` serves the task's own workflow snapshot with the
same structure `GET /v1/workflows/definition` serves for a registry entry — one
DTO describes both. It is what the TUI's **Workflow** tab draws.

It is deliberately not the registry entry of the same name. The snapshot is what
the task actually ran: [`include`](workflow-schema.md#type-include) steps are
already spliced flat, and an `edit + retry` rewrite is reflected. The registry's
copy is whatever the file says right now, which for a running task may be a
different workflow entirely.

```sh
curl -sS "http://127.0.0.1:$PORT/v1/tasks/12/workflow" \
  -H "Authorization: Bearer $TOKEN"
```

```json
{
  "task_id": 12,
  "name": "ship-it",
  "error": null,
  "definition": {
    "name": "ship-it",
    "fields": [],
    "defaults": { "agent": "claude" },
    "steps": [
      { "id": "plan", "type": "agent", "prompt": "plan it" },
      { "id": "lint", "type": "command", "run": "go vet ./...",
        "resolved_from": ["go-checks"] }
    ]
  }
}
```

`resolved_from` names the chain of workflows a step was spliced through,
outermost first — after a splice there is no `include` step left to attribute
it to, so the step carries it.

`derived_from` is the other field only a snapshot has. A `fan_out` step whose
lanes were **derived** at run time from `for_each:` carries the lane list it
produced in `lanes` and a record of what produced it beside them:

```json
{ "id": "spread", "type": "fan_out",
  "lanes": [ { "id": "auth", … }, { "id": "billing", … } ],
  "derived_from": { "lane": "{{ .Item.name }}",
                    "for_each": ["{{ (index .Steps \"plan\").Result }}"] } }
```

Only the `lane:` id template and the `for_each:` templates are kept — the rest
of the lane template is already visible on every lane it produced. It is what
lets a client tell a derived lane list from a hand-written one after
materialization, which is otherwise lossy; the TUI's Workflow tab marks the
frame with it. A registry entry never carries it, `GET /v1/workflows/schema`
does not publish it, and a workflow document that declares it is rejected the
way an unknown key is (§7.6).

The envelope carries no `scope`, `file`, `platforms` or `platform_supported`:
those are registry facts a snapshot has none of. Where the task's definition
came from is `workflow_origin` on `GET /v1/tasks/{id}`.

A snapshot that does not parse is a **200** with `errors[]` and
`"definition": null`, never a `4xx` — the same rule
[`/v1/workflows/definition`](#workflows) follows.

### Replaying a create

`POST /v1/tasks` is a route where re-sending a request does something twice: it
inserts a task, claims a branch and wakes the scheduler. Send an
`Idempotency-Key` header to make the retry safe. [`POST /v1/issues`](#issues)
and [`POST /v1/handoffs`](#handoffs) honour the same header under the same
rules; a key is scoped to its route, so the same key on two routes is two keys.

```sh
KEY=$(uuidgen)
curl -sS -X POST "http://127.0.0.1:$PORT/v1/tasks" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -H "Idempotency-Key: $KEY" \
  -d '{"project_id":1,"title":"Add login page"}'
# lost the response? send exactly that again — same key, same body.
```

- **Same key, same body** → `201` with the task the first request created. The
  body is the task **as it is now**, not a recording of the original response,
  so a task the scheduler has already admitted replays as `"state": "running"`
  under a `201`. The task exists, and this is it.
- **Same key, a different body** → `409 invalid_state` with
  `details.reason: "idempotency_key_reused"`, and no task is created. Use a new
  key for a new operation.
- **No key** → exactly the behaviour vincent has always had. Two identical
  sends make two tasks, which is what a person pressing enter twice means.

The body is compared by a digest of the decoded request, so reformatting your
JSON or reordering its keys between the two sends is not a difference. It is
taken before the `issue_id` or `github_pull` prefill runs, so an issue edited in
between does not turn a genuine retry into a conflict. `paused`, `restricted` and
`max_task_cost_usd` are part of it — the same key with a different value for any
of them is `idempotency_key_reused` — and a body that names none of them
digests exactly as it did before they existed.

Keys live for 24 hours and are then pruned; they are also deleted along with the
task they name, so a key whose task was destroyed by a forced project delete
creates a fresh task on the next send. `vincent doctor` counts them under
`database.table_rows.idempotency_keys`.

The CLI and the TUI do not send the header: neither retries a create, so a
failed create is reported to you and what to do next is your call.

On `POST /v1/tasks`, the daemon validates the selected root workflow's
declared fields before inserting the task. Missing required values, invalid
types or patterns, and values outside an `enum`'s `values[]` return
`400 validation_failed`. The `fields` object remains open: additional names that
the workflow did not declare are accepted, stored, and returned with the task.

Two things happen before that validation. A `multiple: true` enum value is
normalized — split on `,`, trimmed, emptied entries dropped, deduplicated,
reordered to the declared order and rejoined — so `"reviewers": "cy, ana"` is
stored as `"ana,cy"` and every client produces the same task row for the same
selection; a rejection names the element that failed. And a **required** field's
`default:` is substituted for an omitted key, so a caller that omits it gets a
task rather than a 400, with the applied value recorded on the row. An
**optional** field's default is never substituted: it is published in
`GET /v1/workflows` for clients to seed, and an optional key you omit stays
absent from the task's `fields`. A key sent with an empty value is never
defaulted.

A **declared** key whose value is blank — `""`, or only whitespace — is dropped
in the same pass, after that substitution. The task is stored as if the key had
never been sent: an optional field is neither type-checked nor recorded, a
required one still returns `400 validation_failed` with "is required", and the
New task form reads the same value as absent and says the same thing. The open
half of the map is unaffected — an undeclared key with a blank value is stored
as you sent it.

There is no `github_issue` create field. It was removed in task 130.11, and
because request bodies are decoded strictly, a body that still carries it is
`400 validation_failed` (`unknown field "github_issue"`). A GitHub issue reaches a task by being
[imported](#issue-sync) and then named by `issue_id`; a script that holds only
the GitHub number finds the issue's id with
`GET /v1/issues?project_id=P&remote_number=N` (or `remote_key=N`, which also
takes a Jira key). A task created from a GitHub
issue before then still serves `github_issue` on every task representation:
the issue as it was at creation, a **snapshot** that is never re-read, and that
the upgrade [backfilled](#issue-sync) into the project's issues and linked the
task to. A task created from an imported issue serves a `github_issue` derived
from the issue, so a consumer reading `.github_issue.number` keeps working.

`github_pull` is a pull-request **number**. The daemon fetches the pull
request, prefills `title` (`#N ` and the pull request title), `description` (its
body plus a trailing `GitHub pull request #N: <url>` line) and a declared field
named exactly `pull` carrying the bare number, and fills in only what this
request left unset — **anything you send explicitly wins.** For `fields` and
`description` that is decided by *presence*: a key sent with an empty value is a
row somebody cleared on purpose and stays cleared, so `"description": ""`
creates a task with no description rather than the pull request body. Only
`title` keys on emptiness as well as absence, so `title` becomes optional when
`github_pull` is given. An unusable integration is the same 409 with
`details.reason` the GitHub endpoints return.

What is different is the branch. **The task's `branch_name` is the pull request's
head branch** — the top of the [branch chain](configuration.md#branch_template),
above even a literal `branch_name`, which is ignored — and its worktree is that
branch checked out with an upstream, so a workflow that pushes lands its commits
on the pull request. Four consequences follow:

- The creation-time branch-collision check is **skipped**: the branch is expected
  to exist. The in-transaction claim check still runs, so two live tasks on one
  head branch remain a `400`.
- The `github_pull` link is written **at creation** with `source: "human"`, so the
  pull request reads as claimed immediately rather than on the next reconciler
  tick, and the reconciler will not overwrite it. The link carries `branch: true`
  — this task's branch came from this pull request — and `fork: true` when the head
  lives in another repository, in which case the branch has no upstream and nothing
  can be pushed back. A fork's task never runs on the head branch's *name* — a
  fork opened from its `master` would otherwise move your own `master` — but on
  `vincent/pr-{n}`, fetched from `refs/pull/{n}/head`.
- Archiving deletes **neither** branch leg; the outcome is `not_ours` (below).
- `POST /v1/tasks/{id}/retry` refuses `branch_override` with a `409`.

Fetching the head is admission's job, not creation's: `POST /v1/tasks` runs no
git at all. A fetch that fails, a diverged local branch of that name, or one
already checked out elsewhere block the task with
[`pull_fetch_failed`, `pull_branch_diverged` or `pull_branch_checked_out`](task-lifecycle.md#failure-reasons).

Every task representation also carries `workflow_origin`: which definition the
`workflow` name resolved to at creation.

```json
"workflow": "adhoc",
"workflow_origin": {
  "scope": "project",
  "file": ".vincent/workflows/adhoc.yaml",
  "digest": "sha256:0f4a1c1e…"
}
```

A project or global workflow **shadows** a built-in of the same name, including
the `adhoc` a task created without a `workflow` falls back to. That is by
design, and this field is how you see it happened: `scope` is `builtin`,
`global`, `project` or `derived`, `file` is the source path relative to that
scope's root (absent for a built-in), and `digest` is a SHA-256 of the source
bytes as the registry loaded them — for a built-in, the copy compiled into the
binary.

It is frozen at creation and never recomputed, so editing the workflow file
afterwards does not rewrite an existing task's origin — and the digest names the
file the task came from, not the (expanded, possibly `edit + retry`-rewritten)
`workflow_snapshot` the engine executes. A `fan_out` lane reports
`{"scope": "derived", "parent_task_id": 41}`: its steps came from its parent's
snapshot, not from a registry file. A task created before vincent recorded this
has `"workflow_origin": null`, which means *not recorded* — vincent will not
look the name up again to invent one.

The `task.created` event carries the same object under `workflow_origin`.

Every task representation also carries where the task started, and how its base
was refreshed first:

```json
"base_branch": "master",
"base_sha": "1a2b3c4d5e6f…",
"base_refresh": {
  "fetch": {"result": "fetched", "remote": "origin", "ref": "refs/heads/master"},
  "fast_forward": {"result": "skipped", "reason": "checkout_dirty"}
}
```

`base_sha` is the commit the task branch was cut from, and is absent when the
branch was cut from the local `base_branch` itself — except on an issue's side
task, which always records the main branch's tip it was cut from. `base_refresh` is recorded
once, when the scheduler first admits the task and creates its worktree. It is
`null` before that, for a task whose worktree predates the record, and for a task
created from a pull request, which refreshes no base.

`fetch.result` is `fetched`, `no_upstream`, `disabled`
([`fetch_base_branch: false`](configuration.md#fetch_base_branch), or a side
task, which never fetches) or `error` —
the task started from the local branch, which may be stale, and `error` carries
git's message. `fast_forward.result` is what then happened to your local base
branch: `advanced` (it moved to the fetched commit, with its checkout at
`worktree` when it has one), `up_to_date`, `not_attempted` (nothing was fetched),
or `skipped` with a `reason` of `local_ahead`, `diverged`, `checkout_dirty`,
`checkout_busy` or `error`. None of these is a failure; the task runs either way.

A chat carries the same two fields, its worktree is created under the same
`fetch_base_branch` key, and `POST /v1/chats/{id}/handoff` copies both to the
task.

Human actions, all `POST /v1/tasks/{id}/…`:

| Path | Valid from | Body |
|---|---|---|
| `/cancel` | most states | |
| `/pause` | queued, running | |
| `/resume` | paused | |
| `/retry` | blocked, awaiting_children | `{ prompt_override?, run_override?, branch_override?, paused? }` — `paused` [holds](#holding-a-retry-or-a-follow-up) the task instead of re-queuing it. `branch_override` renames the branch before re-admission, which is how a `branch_exists` block is recovered. **`409`** on a task created from a pull request: renaming its branch would detach it from that pull request. **`409`** on an issue's [main task](#the-issues-main-branch) while another unarchived main task of the issue carries the same branch — an issue has one main branch; a sole main task may be renamed, and the main branch moves with it. From `awaiting_children` it means the cascade below, and all three overrides and `paused` are a **`400`** |
| `/repair` | blocked | `{ prompt, agent?, model?, effort? }` — runs one ad-hoc agent in the task's existing worktree, then returns the task to `blocked` at the same step with the same reason |
| `/skip` | blocked, awaiting_gate | |
| `/approve` | awaiting_gate | |
| `/reject` | awaiting_gate | |
| `/answer` | awaiting_input | `{ answers?, allow? }` |
| `/archive` | done, aborted | `{ force? }` or `?force` |
| `/follow_up` | done, aborted | `{ prompt? \| run? \| workflow?, agent?, model?, effort?, fields?, paused? }` — exactly one of the three; `fields` apply to this run only, over the task's own; `paused` [holds](#holding-a-retry-or-a-follow-up) the task instead of queuing the run; runs it in the task's existing worktree, then returns the task to the state it came from |
| `/chat` | blocked, awaiting_gate, done, aborted | `{ title?, agent?, model?, effort?, message? }`, or no body — opens a [chat linked to the task](#a-chat-on-a-stopped-task) in its worktree, and locks the task until the chat is closed. `201` with the chat and `first_turn` (the turn `message` started, else `null`); the task does not move |

Anything else returns `409` with `details.state`. See
[Task lifecycle](task-lifecycle.md).

While a linked chat is open the task is **locked**: every action above except
`/cancel` is `409` with the code `task_locked_by_chat` and `details.chat_id`
naming the chat to close — a second `/chat` included. `/retry` with
`branch_override` is refused before the branch is renamed. `/cancel` on a locked
task stops the chat's turn, closes the chat and aborts the task in one step.

### Holding a retry or a follow-up

`"paused": true` on `/retry` or `/follow_up` holds the task: it lands in
`paused` instead of `queued`, and `/resume` is what admits it. Everything else
the action writes is written now. A retry still resets the step's retry budget
and applies its override. A follow-up still records its request and the state
it will return to. It is the hold `POST /v1/tasks` offers at creation, applied to
a task that already exists, so no agent can start between the action and a human
looking at it.

A held retry on a `blocked` parent holds the blocked lanes its cascade reaches
too, and `retried_descendants` counts them. A held call starts nothing. From
`awaiting_children` a held retry is `400 validation_failed`: that retry
re-admits the lanes and never queues the parent, so there is nothing to hold.
Where the action itself is not valid, a held request gets the same `409` a plain
one does. Omitting `paused`, or sending `false`, is the plain action.

A held follow-up runs and ends like any other once resumed: `done` back to
`done`, `aborted` back to `aborted`. Cancelling it while it waits drops the
follow-up and leaves the task `aborted`, as `/cancel` does to any follow-up
that has not finished.

`/retry` on a `fan_out` parent parked in `awaiting_children` is a **cascade**:
the parent has no step of its own to re-run, so the one call re-admits every
`blocked` descendant beneath it, at any depth, and the parent's own row is not
written — it comes back still `awaiting_children`, and the join closes on its
own once the lanes finish. The response is the ordinary task object with one
extra field:

```json
{ "id": 42, "state": "awaiting_children", "retried_descendants": 2 }
```

`retried_descendants` is always present — `0` for an ordinary blocked retry
with nothing blocked under it — so a client never has to tell "no cascade" from
"an old daemon". It is a count and not a list of ids: re-fetch
`GET /v1/tasks?parent_id={id}` if you need them. A `blocked` parent does both,
its own retry and then the cascade. A descendant that is `awaiting_gate`,
`paused` or itself parked is left alone; an `aborted` lane is not re-admitted
by anything, and is still fixed and retried by hand. A `blocked` lane an open
[linked chat](#a-chat-on-a-stopped-task) has locked is skipped too: it stays
`blocked`, is not counted, and is retried by hand once its chat is closed.

`/repair` runs one throwaway agent against a blocked task's worktree — the
escape hatch for a block that `retry` cannot clear because the worktree itself
is wrong. `prompt` is required and is **literal text**, not a template: it is
prose, and the daemon assembles the failure context around it (the task, the
blocked step's rendered prompt or command, the reason and exit codes, the last
200 lines of the failed attempt's transcript and the path to the rest). An empty
or whitespace-only prompt is `400 validation_failed`.

The optional `agent` / `model` / `effort` apply to that one run and take
precedence over the task's overrides and the workflow's `defaults:`; they are
validated exactly as `POST /v1/tasks` validates a task's, so an unregistered
agent or a known-invalid model is a `400` and a value no catalog recognizes
comes back in `warnings`:

```json
{ "id": 7, "state": "queued", "…": "…", "warnings": [] }
```

The repair decides nothing about the blocked step. Whatever the agent exits
with, the task goes back to `blocked` at the same step with the same
`block_reason`, and you retry, repair again, skip or cancel. Its attempt is
recorded as an ordinary step run under the reserved step id `__repair` at the
blocked step's index, so `GET /v1/tasks/{id}/steps` returns it with its own
transcript, tokens and cost — and the blocked step's retry budget is untouched
by it.

`/follow_up` runs one more piece of work in a **finished** task's worktree and
branch, before you archive it. Exactly one of three fields says what to run:

| Field | Runs |
|---|---|
| `prompt` | an agent, with this as its instructions |
| `run` | a shell command, under the daemon's shell (`/bin/sh`, or `pwsh` on Windows) |
| `workflow` | a workflow from the registry, against this task's worktree instead of a new one |

Naming none of them, or more than one, is `400 validation_failed`. `prompt` and
`run` are **literal text**, not templates — the daemon escapes them when it
compiles the one-step workflow it runs, so a `{{` you type is two characters. If
you want templating, put it in a workflow and name that.

A `workflow` name is resolved through the registry now, not at admission: an
unknown name, a workflow that cannot run on this host, one that fails validation
once its `include`s are expanded, a [`role: handoff`](workflow-schema.md#role)
workflow on any task but a handoff's own, or a fan-out tree past
`fan_out.max_depth` from this task's own depth are all `400`s. What validates is stored on the task
and is what runs, so editing the file afterwards does not change the run in
flight.

The optional `agent` / `model` / `effort` behave exactly as `/repair`'s do,
except that an explicit agent field on a step of a named workflow still wins —
that is what a step field means. The response is the task, now `queued` (or
`paused`, when the request said `paused: true`), plus `warnings`.

A named workflow's [declared fields](../guides/workflows.md#54-task-fields) apply to a
follow-up exactly as they apply to a new task. The task's fields, with the
optional `fields` object laid over them key by key, are checked against that
workflow: a missing required field takes its `default:`, and one with no
default, a mistyped value, or a value outside an enum is
`400 validation_failed`. A value the task was created with is checked too, since
the workflow it was legal under is not the one about to run — send `fields` to
supply or correct it. A declared key you send **blank** is dropped rather than
laid over as an empty string, so it *unsets* the field for this run instead of
clearing it to blank: the task's own value does not come back, and a required
one is then `400 validation_failed`. With `prompt` or `run` there is nothing to
check, and `fields` is only what the run renders.

Those values belong to **this run**. `.Task.Fields` in its templates, and in any
fan-out lane it spawns, carries them; the task keeps the fields it was created
with, and the next follow-up starts from those again.

The run returns the task to the state it came from: `done` to `done`, `aborted`
to `aborted`, whatever it exits with. A follow-up never changes a task's
verdict. It is repeatable, and each run is a **round**: round *n* of a task
whose workflow has *k* steps records its rows at `step_index = k + n - 1`, so
`GET /v1/tasks/{id}/steps` returns them past the workflow's last index and
`step_total` does not change. A row with `step_index >= step_total` is a
follow-up row; render it as its own round rather than as a step of the workflow.

A follow-up step that fails blocks the task at that index. `/retry` there
re-runs the follow-up where it stopped, `/repair` runs an ad-hoc agent against
that failure, `/skip` abandons the follow-up and restores the task's original
state, and `/cancel` aborts — which means `done → aborted` is reachable while a
follow-up is running. `/retry` with `prompt_override` or `run_override` is
`400`: an override rewrites a step in the task's snapshot, and a follow-up is
not in it.

`/archive` is the one action whose response is not just the task. When it looks
at the branch, it adds a `branch` object beside the task fields:

```json
{
  "id": 7, "state": "archived", "…": "…",
  "branch": {
    "name": "vincent/7-file-an-issue",
    "result": "deleted",
    "remote": { "remote": "origin", "ref": "refs/heads/vincent/7-file-an-issue", "result": "deleted" }
  }
}
```

`result` is `deleted` (no commits past its base), `has_commits` (kept),
`not_ours` (kept — vincent did not cut the branch, because the task came from a
pull request or was created on an existing branch, so it never deletes it and the
remote leg does not run either), `unknown` (git
could not judge it — base branch renamed away, repository gone) or `error` (the
delete itself failed), with git's message in `error` for the last two. The
`remote` object appears only when
[`delete_remote_branch_on_archive`](configuration.md#delete_remote_branch_on_archive)
is on and the local delete succeeded; its `result` is `deleted`, `no_upstream` or
`error`. The whole `branch` object is **absent** when nothing was checked — the
cleanup is off, or the task never had a branch of its own.

None of it affects the status code: a branch problem never fails an archive.

Five details worth knowing:

- **A `queued` task may be waiting on a clock, not a slot.** Every task
  representation carries `queued_reason` and `admit_not_before` (RFC3339, or
  `null`). Both are `null` for an ordinarily queued task. Two reasons set them,
  and vincent tries again at that timestamp unattended in both cases:
  `usage_limit`, the agent's usage window being spent, and `retry_backoff`, a
  step's failed attempt being paced by its
  [`retry_backoff`](workflow-schema.md#step-fields). They are separate from
  `block_reason`, which still means only "stopped, needs a human" — the task is
  not blocked. Treat the set as open: a client should render whatever string it
  is given rather than switching on the two it knows.

- **A `blocked` task says why in a sentence.** Every task representation carries
  `block_detail` beside `block_reason`: the daemon's own explanation of the
  block — for instance the worktree path that was already occupied — or `null`
  when there is none. It matters most for a task that blocked before any step
  ran, which has no step row to read. It is cleared with `block_reason`, and never
  carries URL credentials or the text of a GitHub error.

- **List rows carry the board fields** — `project_name`, `step_total`,
  `step_name`, `status_message`, and `cost_usd` / `input_tokens` /
  `output_tokens` rolled up across every attempt — so a board renders without an
  N+1. Those are list-only; `GET /v1/tasks/{id}` serves the same numbers per
  attempt in `steps[]`.
  List rows also carry `github_pull`, the same pull request link the detail
  has (null for a task no pull request matched), which is what the board's
  `⇡#123` marker reads.
  List rows also carry `agents`, every distinct agent the task's attempts ran
  on in the order each first ran (`["claude","codex"]`), and omit it when no
  agent attempt has run; it is what the board's `/` filter matches an agent
  against, together with `agent_override`, which every task shape carries.

Every task shape carries `parent_task_id`, `parent_step_index`, `lane_round`,
`lane_id` and `lane_order`, all null for a root task. `parent_step_index` is the
index of the parent's `fan_out` step that spawned the lane, and `lane_round` the
round it was spawned in — the `iteration` of that step's rows in `steps[]`. A
lane spawned by a daemon older than `lane_round` carries null there. `GET /v1/tasks/{id}` and every row of `GET /v1/tasks`
additionally carry `children` whenever the task has lanes, and omit it
otherwise:

```json
"children": {
  "total": 4, "settled": 2,
  "by_state": {"done": 2, "blocked": 1, "running": 1},
  "blocked": [17], "awaiting_gate": [],
  "cost_usd": 12.84
}
```

It covers the **whole subtree**, not just direct lanes, and is computed per
request from one recursive CTE rather than stored — a counter would be a second
truth that drifts from the rows it counts. `blocked` and `awaiting_gate` are
ids: fetch the ones you decide to show. This is what pays for hiding lanes from
the list, since a blocked lane would otherwise be invisible. The list computes
the rollups of a whole page in one batched walk, so a row with lanes costs no
extra request; a daemon older than task 129.18 serves `children` on the detail
endpoint only.

`cost_usd` is what the subtree has spent: every attempt of every step of every
descendant, archived ones included. It does **not** include the task's own
spend, which is in its `steps[]`, so a root's tree total is the two added
together. That total is what
[`max_tree_cost_usd`](configuration.md#max_tree_cost_usd) is compared against,
and it is how you see why a lane in `blocked` carries `tree_cost_limit`.
`cost_usd` is `null`, never `0`, when no descendant reported a cost, which is
every lane that ran on codex, cursor or copilot.

Both the list and the detail endpoint carry `loop` while a task's **current**
step is a `loop` (§7.8), and omit it otherwise:

```json
"loop": {
  "driver": "for_each", "iteration": 4, "total": 7, "max_iterations": 10,
  "item": "internal/store",
  "body_step": "repair", "body_index": 2, "body_total": 3
}
```

`iteration` is the pass in progress (0 before the first one starts) and
`max_iterations` is the largest it could reach — the `count:` itself, or the
ceiling a `for_each` is bounded by. `total` is what the loop is **actually**
running: the `count:`, or the length of the `for_each` list the running
admission derived, which the workflow does not carry because the list is
rendered at run time. Render `total` when it is there and fall back to
`max_iterations` when it is not, so a 3-item `for_each` under a ceiling of 10
reads `loop 2/3` rather than `loop 2/10`. `total` is absent until the loop has
a body row at all — before the first iteration there is nothing to report and a
denominator would be a guess that reads like an answer. A row written before the
daemon recorded extents carries none, and `total` is then the same bound
`max_iterations` reports, which is the number that row's rollup gave for its
whole life; the fallback happens on the daemon, so a client that renders `total`
whenever it is present is right either way.

`body_step` names the body step that iteration is on, with `body_index` its
1-based place among `body_total` body steps; the outer `step k/n` counts a
whole loop as one step, so this is the only thing on the response that says
where inside the loop the task is. The three are absent **together**, and only
together, for a row whose `step_id` is not one of the body ids the task's
workflow snapshot declares: a repair row, or a row whose step an edit-and-retry
rewrite of the snapshot (§6) has taken out of the body. A position counted
against a body the row did not run in is worse than no position. (A snapshot
that no longer parses at all does not narrow the rollup, it removes it: `loop`
is absent from the response entirely, because nothing is left to say the current
step is a loop.) The rollup is on
the list endpoint too, so a board can render
`loop 4/7 · internal/store · repair 2/3` without a request per row. Like
`children`, it is derived per request from the step rows rather than stored: a
persisted loop cursor would be a second truth that recovery would have to
reconcile. There is deliberately **no** step-lifecycle
event for iterations — ten passes of a four-step body would put forty durable
events on the stream to say what forty rows already say.
- **`?archived=` defaults to false.** `true` selects only archived tasks, `all`
  returns both.
- **Every task representation carries `available_actions`** (the actions valid
  right now) and `pause_requested`, so clients never restate the state machine,
  and `global_pause` — true while that pause is the [global pause](#global-pause)'s.
  While a [linked chat](#a-chat-on-a-stopped-task) is open it also carries
  `open_chat_id`, and `available_actions` is `["cancel"]` where cancel is legal
  (`blocked`, `awaiting_gate`) and `[]` otherwise. `open_chat_id` is omitted
  when no chat is open.
  The detail response adds `workflow_steps[]` — this task's snapshot, which is
  what edit-and-retry prefills an editor with, reflecting any earlier edit. A
  step spliced in by [`type: include`](workflow-schema.md#type-include) carries
  `resolved_from[]`, the chain of workflows it came through, outermost first.

Task creation validates the agent/model/effort override: a known-invalid value is
`400`, a catalog-unknown one is reported in `warnings[]` on the `201` body. It is
also where a workflow's [includes](workflow-schema.md#type-include) are
resolved into the snapshot, so an include that cycles, names a workflow this
project cannot see, nests past `include.max_depth`, brings a step id already in
use, or is restricted to another platform is a `400` here.

### Paused, restricted and capped tasks

Three optional `POST /v1/tasks` fields limit how a new task runs. Each is its
own choice, and they combine.

| Field | Type | Does |
|---|---|---|
| `paused` | bool | Creates the task in `paused` instead of `queued`. The scheduler never sees it until `POST /v1/tasks/{id}/resume`, so no agent can start between creating and holding it |
| `restricted` | bool | Runs **every** agent step `permission_mode: restricted`, including a step whose own field says `full-auto`. It only tightens: nothing makes a step looser than its workflow wrote it |
| `max_task_cost_usd` | number ≥ 0 | This task's own spend cap. The task blocks `cost_limit` at the lower of it and `config.yaml`'s [`max_task_cost_usd`](configuration.md#max_task_cost_usd); `0` or absent on either side means no cap from that side, so a task cap can tighten the global one but never lift it |

```sh
curl -sS -X POST "http://127.0.0.1:$PORT/v1/tasks" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"project_id":1,"title":"Triage the flaky test","paused":true,
       "restricted":true,"max_task_cost_usd":2.5}'
```

- A negative `max_task_cost_usd` is `400 validation_failed`. The cap is inert on
  codex, cursor and copilot, which report no cost.
- `restricted` goes through the same creation check a workflow's own
  `restricted` step does: if an agent step would run on an adapter that cannot
  restrict on this host — cursor on Windows — the create is
  `400 validation_failed` naming the step and the agent, rather than a task that
  fails later.
- Both limits are recorded on the task and fixed at creation. Every task
  representation carries `"restricted"` (bool) and `"max_task_cost_usd"` (the
  number, or `null` when the task set none).

## Issues

A project's backlog, owned by vincent: issues you file here and issues
imported from GitHub or Jira. An issue has no process and no worktree — work on it is a
task created from it.

| Method | Path | What |
|---|---|---|
| `GET` | `/v1/issues` | List, most recently updated first |
| `POST` | `/v1/issues` | File one |
| `GET` | `/v1/issues/{id}` | One, in full |
| `PATCH` | `/v1/issues/{id}` | Edit fields and labels at the version you read |
| `POST` | `/v1/issues/{id}/close` | Close, with a reason |
| `POST` | `/v1/issues/{id}/reopen` | Reopen |
| `POST` | `/v1/issues/{id}/refresh` | Re-pull an imported issue from its tracker. See [Imported issues](#imported-issues) |
| `POST` | `/v1/issues/{id}/upstream/dismiss` | Clear an imported issue's upstream note |
| `POST` | `/v1/issues/{id}/ready` | Mark its finished work ready to hand off. See [Ready to hand off](#ready-to-hand-off) |
| `POST` | `/v1/issues/{id}/unready` | Withdraw it from the `hand_off` lane. See [Ready to hand off](#ready-to-hand-off) |
| `GET` | `/v1/issues/{id}/comments` | The discussion thread, oldest first |
| `POST` | `/v1/issues/{id}/comments` | Add a local comment |
| `DELETE` | `/v1/issues/{id}` | Delete permanently, from any state. `?force=true` also force-deletes the tasks and chats holding it — see [Force delete](#force-delete) |
| `GET` | `/v1/projects/{id}/issue-labels` | The project's label catalogue |

```sh
curl -sS -X POST "http://127.0.0.1:$PORT/v1/issues" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{"project_id":1,"title":"Crash on cold start","labels":["bug"],"kind":"bug","priority":2}'
```

```json
{ "id": 7, "project_id": 1, "title": "Crash on cold start", "state": "open",
  "kind": "bug", "priority": 2, "author": "ada", "labels": ["bug"],
  "source": null, "active": false, "task_count": 0,
  "lane": "open", "attention": false, "version": 1,
  "created_at": "…", "updated_at": "…",
  "body": "", "available_actions": ["close"],
  "tasks": { "count": 0, "active_ids": [] },
  "editable": ["title", "body", "labels", "kind", "priority"] }
```

- **Create** takes `{ project_id, title, body?, labels?, kind?, priority? }` and
  answers `201`. `title` is at most 1 KiB, `body` (Markdown) at most 64 KiB,
  a label name at most 64 bytes, `kind` a lowercase token, `priority` 0 none,
  1 urgent … 4 low. An unknown project is `404`. There is no `author` field:
  the daemon records the OS user it runs as, or `task N` when an agent step
  files the issue over [MCP](#mcp), with `created_by_task_id` set. The
  `Idempotency-Key` header works exactly as on
  [`POST /v1/tasks`](#replaying-a-create): same key and body replays the issue
  under a `201`, same key and a different body is
  `409 idempotency_key_reused`. `vincent doctor` counts these keys under
  `database.table_rows.issue_idempotency_keys`.
- **List** returns a bare array whose rows omit `body`. Filters: `project_id`,
  `state` (`open`, `closed`; repeatable), `label` (repeatable — every one must
  match, case-insensitively), `kind`, `q` (a substring of the title or body;
  `%` and `_` are literal), `source` (`local`, `github` or `jira`; any
  other value is `400 validation_failed`), `remote_number`, `remote_key`,
  `sort` (`updated`, the default, or `created`), `limit` and `offset`.
  `remote_number=N` keeps the issues whose GitHub remote has number `N` — the
  way a script that holds a GitHub issue number finds the vincent issue to
  create a task from. It requires `project_id`, because a number means nothing
  across projects: without it the request is `400 validation_failed`. An empty
  array means the project has not imported that issue (yet); a
  [sync now](#issue-sync) and a second look is the way to tell.
  `remote_key=K` is the same lookup for any tracker's reference, and the
  provider is chosen by the reference's shape, not by the project's issue
  source: all digits (`142`) is a GitHub issue number, answered exactly as
  `remote_number=142` is, in any repository; `KEY-N` (`PROJ-12` — a letter,
  then letters, digits or underscores, a `-`, and a positive number) is a
  Jira issue key, matched case-insensitively, so `proj-12` finds `PROJ-12`.
  Anything else is `400 validation_failed` naming both forms. It requires
  `project_id`, and giving both `remote_key` and `remote_number` is
  `400 validation_failed`. It combines with `source` like any filter, so
  `source=github&remote_key=PROJ-12` is empty. A Jira issue moved to another
  project answers only its new key.
  `lane` (repeatable; any of them matches) keeps the issues in that lane —
  `open`, `in_progress`, `hand_off` or `done` — and is applied before
  `limit` and `offset`, so a page is a page of that lane. It combines with
  `state` like every other filter, so `state=open&lane=done` is empty. Any
  other value is `400 validation_failed`.
  `handoff` (repeatable; any of them matches) keeps the issues whose
  [handoff marker](#handoff-marker) is `pending`, `claimed`, `waiting`,
  `delivered` or `idle`. It is applied before `limit` and `offset` like
  `lane`, and combines with `lane` and `state` by AND. Any other value is
  `400 validation_failed`.
- **Lanes.** Every row carries `lane` and `attention`, derived from the issue
  and its **root** tasks (fan-out lanes never count) and never stored:

  | `lane` | When |
  |---|---|
  | `open` | The issue is open and no root task is unfinished or done: no task yet, or only cancelled ones |
  | `in_progress` | The issue is open and some root task is not `done`, `aborted` or `archived` — `paused` included |
  | `hand_off` | The issue is open, every root task is finished, and at least one is `done` (or was archived from `done`): the work is back with you to close |
  | `done` | The issue is closed — whatever its tasks are doing. Reopening returns it to the lane its tasks give it |

  `attention` is `true` while some root task is `awaiting_input`,
  `awaiting_gate` or `blocked`, or while an imported issue's
  [upstream note](#imported-issues) is raised; it is reported on a closed issue too, whose
  lane is `done` regardless. For an open issue, `active` is exactly
  `lane == "in_progress"`.
- <a id="handoff-marker"></a>**Handoff marker.** Every row, and the issue
  from **Get**, carries `handoff`: `{ "state", "handoff_id", "task_id",
  "paused" }`, or
  `null` when the issue has none. It is derived in the list's own query and
  never stored, from the same rule a handoff's `select:` uses, so a
  `pending` issue is exactly one a handoff may claim. The first that applies
  wins:

  | `handoff.state` | When | `handoff_id`, `task_id` |
  |---|---|---|
  | — (`null`) | The issue is closed | — |
  | `claimed` | A handoff claims it and has not decided it — in any lane: the handoff's own task may restart work on it, which makes it `in_progress` | The claiming handoff and its task |
  | `waiting` | A handoff claims it and parked it as `waiting` — in any lane | The claiming handoff and its task |
  | `pending` | `hand_off`, unclaimed, and its current delivery not yet delivered: a handoff may claim it now | `null` |
  | `delivered` | `open`: a handoff delivered its current delivery without closing it. A follow-up that moves the delivery's head makes it `hand_off` and `pending` again | The delivering handoff and its task |
  | `idle` | `in_progress` with nothing running: finished work that is not ready, a returned issue included | `null` |
  | — (`null`) | Anything else — `open`, or `in_progress` with work running | — |

  `paused` is `true` while the claiming handoff's task is `paused`, so a
  board can say so without reading the task; it is `false` for every state
  but `claimed` and `waiting`.
- **Get** also carries `handoffs`: every handoff that ever claimed the
  issue, newest first, as `{ "handoff_id", "task_id", "state", "outcome",
  "outcome_at", "outcome_by" }` — `outcome` is this issue's item outcome,
  `""` while it is unresolved — and `[]` when no handoff took it.
- **Get** adds `body`; `available_actions`, what a person may do from this
  state; `tasks.count` and `tasks.active_ids` over the root tasks created from
  the issue (fan-out lanes never count); `editable`, the fields a `PATCH` may
  touch — all five, on an imported issue too; and `source` — `{ provider,
  repo, number, url, remote_state, remote_status, last_synced_at, status,
  note }` for an imported issue, `null` for a local one. `remote_state` is
  what the tracker last showed (`open` or `closed`), which need not be the
  issue's own `state`, and `remote_status` the tracker's own words for it
  when it gave any (`not_planned`, `Done · Won't Do`). `last_synced_at` is
  when the sync last looked at the issue upstream. `status` is absent while
  the remote is watched and `unbound` once a [rebind](#issue-source) left it
  outside the project's binding. `note` is the
  [upstream note](#imported-issues), `null` while none is raised. Empty
  fields are omitted, and list rows carry the same `source`.
  `source` also carries what the daemon renders, so a client prints it
  rather than building one: `key` (the provider's display key — the number
  for GitHub), `ref` (the full reference, `owner/repo#142`), `short_ref`
  (the compact one, `gh#142`, for a list whose imported rows all share one
  provider and repository) and `provider_name` (`GitHub`).
  `?workflow=NAME` adds `prefill: { title, description, fields }`, what
  [creating a task from the issue](#creating-a-task-from-an-issue) with that
  workflow would fill in; an unknown workflow is `400`.
- **Patch** takes `{ version, title?, body?, labels?, add_labels?,
  remove_labels?, kind?, priority? }`. `version` is required — send the one you
  read. `labels` replaces the set and cannot be combined with `add_labels` or
  `remove_labels`. An empty patch, a missing `version` and a `state` field are
  `400`: close and reopen are their own routes. Fields and labels land as one
  write that bumps `version` once. A patch that changes nothing is a `200` that
  writes nothing.
- **Close** takes `{ reason?, duplicate_of? }`: `completed` (the default),
  `not_planned` or `duplicate`. `duplicate_of` names the issue this one
  duplicates; it is allowed only with `duplicate`, must be another issue in the
  same project, and is cleared by reopening. **Reopen** takes `{}`. Either
  is local on an imported issue — nothing is written to its tracker — and
  clears its upstream note.
- **Refresh** (`POST /v1/issues/{id}/refresh`, body `{}` or none) re-pulls
  an imported issue: it reads the issue from its tracker now, replaces the
  title, body and labels with the tracker's (labels taking the provider as
  their source), appends the comments added there since and updates ones
  copied before, keeps local comments, never touches the state, clears the
  note, and answers the issue. It writes nothing upstream and may be called
  by an agent (MCP `issue_refresh`). Refused **409**, writing nothing, with
  `details.reason`:

  | `reason` | When | `details` |
  |---|---|---|
  | `issue_not_imported` | A local issue, or one a rebind left `unbound` | — |
  | `source_unavailable` | The provider cannot be asked: its `enabled` is false or its `poll_interval` is `0`, or no client is wired | `why`: `disabled` or `no_client` |
  | `upstream_unreadable` | The tracker no longer lets vincent read the issue: deleted, hidden, or moved out of reach | `why`: `not_found`, `gone` or `moved` |
  | `upstream_failed` | The read failed for another reason | `why`: a [GitHub](#github-issues) or [Jira](#jira-probe) reason, such as `rate_limited` or `unreachable` |

- **Dismiss** (`POST /v1/issues/{id}/upstream/dismiss`, body `{}` or none)
  clears the upstream note and answers the issue; nothing else changes. MCP
  `issue_upstream_dismiss`.
- **Comments** — `GET /v1/issues/{id}/comments` lists `{ comments: [{ id,
  issue_id, author, body, remote, remote_key?, created_at, updated_at }] }`,
  oldest first; `remote` marks a comment copied from the issue's tracker
  (GitHub or Jira) at import or by a re-pull, read-only, and `remote_key` is
  its id there. `POST` takes `{ body }` and answers `201`
  with the comment; the daemon records its author as it does an issue's. An
  empty body, or one over 64 KiB, is `400`. There is no `Idempotency-Key`.
  Any issue takes a comment, and none is ever posted to a tracker. A copied
  comment edited there is updated in place by the next re-pull, and one
  deleted there stays.
- **Delete** answers `204` from any state, unless one of the issue's
  [main or side tasks](#the-issues-main-branch) has not finished: then it is
  `409 issue_has_live_main_task` naming it — a main task first, a side task
  once no main task is live. An imported issue leaves a tombstone
  so it is never imported again, nothing is written upstream, and tasks created
  from it keep running with `issue_id` cleared. It is not an MCP tool.
- **Labels** — `GET /v1/projects/{id}/issue-labels` lists
  `[{ name, color?, description?, source, issue_count }]`, sorted
  case-insensitively. `source` is `local` or the provider a label was imported
  from.

| `409` | When | `details` |
|---|---|---|
| `issue_changed` | `PATCH` with a stale `version` | `reason`, and `issue`: the issue as it is now — re-apply your edit to it and send its `version` |
| `issue_not_imported`, `source_unavailable`, `upstream_unreadable`, `upstream_failed` | A refused **Refresh**, above | `reason`, and `why` on the last three |
| — | `close` on a closed issue, `reopen` on an open one | `state` |

### Creating a task from an issue

`issue_id` on [`POST /v1/tasks`](#tasks) creates a task from an issue and links
the two:

```sh
curl -sS -X POST "http://127.0.0.1:$PORT/v1/tasks" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"project_id":1,"workflow":"fix-issue","issue_id":7}'
```

The daemon freezes the issue onto the task as a snapshot — what
[`.Issue`](workflow-schema.md#template-context) renders — and prefills `title`,
`description` and declared fields from it, on the same rules as `github_pull`:
anything you send explicitly wins, by presence for `fields` and `description`,
and a blank or absent `title` takes the issue's. `GET /v1/issues/{id}?workflow=`
previews exactly that prefill. No GitHub call is made, even for an imported
issue.

- An unknown `issue_id`, an issue in another project, and `issue_id` beside
  `github_pull` are `400 validation_failed` and create nothing.
- A **closed** issue still creates the task — follow-up work on a closed issue
  is legitimate — and `warnings` says the issue is closed.
- Every task representation carries `issue: { id, title, state, source? }`:
  the issue as it is now, or the snapshot once the issue has been deleted.
  `source` is the issue's, rendered fields included — `ref`, `short_ref`,
  `key` and `provider_name` come out the same from the snapshot, even one
  taken before the daemon stored keys.
  `null` for a task created without one.
- For an issue imported from GitHub, `github_issue` is filled in from the
  snapshot, so a consumer reading `.github_issue.number` keeps working, and
  the task's [`compare_url`](#github-pull-requests) carries `Closes #N` for an
  issue in the same repository.
- `GET /v1/tasks?issue_id=N` lists the issue's tasks — the root tasks its
  `tasks.count` counts; fan-out lanes inherit the link but are not listed.

### The issue's main branch

A task created with `issue_id` is the issue's **main** task by default:
`issue_worktree` on the task reads `"main"`. The first main task's branch —
the one you named, or the one the usual [branch naming](#tasks) produced —
becomes the issue's **main branch**, and every later main task of the issue
runs on it, in the same directory: when a later main task is admitted, the
main task before it that has finished hands it its worktree, uncommitted
changes included. The later task's `base_sha` is the branch's tip at that
moment, and the earlier task records the same commit as where its own work
ends, so its [`/commits` and `/diff`](#transcripts-and-diffs) stop there rather
than growing with later work. A later main task does not read back as `adopted_branch` — the branch
is vincent's, cut by the first main task. If the earlier task is
mid-merge, rebase, cherry-pick, revert or bisect, the later one blocks
`repo_operation_in_progress` and the earlier one keeps the directory; if the
main branch is checked out in the project's own checkout, it blocks
`issue_branch_checked_out` and never runs there. A `follow_up` or chat on the
earlier task is then refused `409 issue_worktree_moved`, naming the holder.
While another unarchived main task of the issue carries the branch, archive
does not delete it even when it has no commits past the issue's base branch. The issue serves it as `main_worktree`:

```json
"main_worktree": { "branch": "vincent/12-lock-file-leaks", "occupant_task_id": 12, "occupant_state": "running" },
"side_active": 1,
"merge_backs_pending": 0
```

`occupant_task_id` is the main task that has started and not yet finished —
it holds the main worktree even while `blocked`, `paused` or
`awaiting_gate` — or a `done` or `aborted` main task whose worktree a
[linked chat](#a-chat-on-a-stopped-task) still has open. It is `null` when nothing holds it, and `main_worktree` is
absent while the issue has no main branch. When every main task has been
archived the issue has none, and the next main task starts a fresh branch —
unless a [chat on the issue](#a-chat-on-an-issue) carries it, which keeps it
the main branch. `occupant_chat_id` is the open chat on the issue holding the
worktree instead, `null` otherwise; at most one of the two occupants is set.
`occupant_state` is the occupant task's state, `null` with it. `side_active`
counts the issue's side tasks that are neither finished nor archived, and
`merge_backs_pending` its merge-back tasks likewise; every row of `GET
/v1/issues` carries all three, read in the list's own query.

An issue also carries `delivery`: the [delivery](#deliveries) of its latest
finished main-line root task — the newest `done` one, or one archived from
`done`, by when it finished — or `null`. Side tasks never supply it, because
their work reaches the main branch through a merge-back, which delivers what
its side task delivered. A row carries the summary and `GET /v1/issues/{id}`
carries it in full.

Creating a main task while the main worktree is occupied names the occupant
in the `201` as `main_worktree_occupant_task_id`, or as
`main_worktree_occupant_chat_id` when the holder is a
[chat on the issue](#a-chat-on-an-issue). The new task stays `queued`
while the occupant holds the worktree — no error, no reason — and is admitted
once it is free; at most one main task of an issue is in progress at a time.

`merge_back` asks for a **side** task instead — its own worktree, to be merged
back into the main branch when it is done:

```sh
curl -sS -X POST "http://127.0.0.1:$PORT/v1/tasks" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"project_id":1,"issue_id":7,"merge_back":{"on_conflict":"block"}}'
```

`on_conflict` is `block` (stop for a human on a conflict; the default) or
`agent` (try a resolver first). A side task is cut from the issue's main
branch, never the project's base: leave `base_branch` out, or name the main
branch. It is cut from the main branch as it is on your machine, without
fetching it and without moving it, so the main task's worktree is never
touched, and its `base_sha` is the main branch's tip at the cut. The task reads back with
`issue_worktree: "side"` and `merge_back: { "on_conflict": … }`. A main task
carries `merge_back: null`, and a task with no issue, a fan-out lane, or one
created before roles existed carries `null` in both. A merge-back task names
the side task it merges in `merge_source_task_id`, which is `null` on every
other task and once that side task is deleted.

| Status | When |
|---|---|
| `400` | `merge_back` without `issue_id` |
| `400` | `merge_back` on an issue that has no main branch yet — create a main task first |
| `400` | `merge_back` while the main branch is not in git yet — the first main task is still queued or paused, so the ordinary "`base_branch` does not resolve to a local branch" |
| `400` | `merge_back` with a `base_branch` other than the issue's main branch |
| `400` | `merge_back` together with `branch_name` or `existing_branch` |
| `400` | `merge_back.on_conflict` other than `block` or `agent` |
| `400` | A main task whose `branch_name` or `existing_branch` names a branch other than the issue's main branch |

A chat [handed off](#chats) with `issue_id` becomes the
main task when the issue has no main branch yet, and its branch becomes the
main branch; otherwise it becomes a side task, merged back on the body's
`merge_back.on_conflict` — `block` when the body has no `merge_back`. On an
issue with no main branch yet a handoff's `merge_back` is accepted and inert:
the task is the main task, the chat's branch the main branch, and the task
reads back `merge_back: null`. Only that refusal and the `branch_name` /
`existing_branch` one are lifted, since a handoff always adopts the chat's
branch; every other `400` in the table holds, with the same message.

#### Merge-back tasks

When a side task finishes `done` with commits of its own, vincent creates a
**merge-back** task for it in the same moment: a queued main task of the
issue, titled `Merge task {side} into issue #{issue}`, with
`workflow: "__merge_back"` and the side task's priority, `on_conflict` and
agent, model and effort. It waits for the main worktree like any main task
and is admitted in the usual order — priority, then creation, which is when
the side task finished — so at one priority merge-backs run in the order
their side tasks completed. Then it merges the side task's branch into the main branch with `--no-ff` and
its title as the commit message. A clean merge ends `done`. On a conflict,
`block` leaves the main worktree mid-merge and blocks `merge_conflict`:
resolve and stage the files there, then retry, or cancel — which runs
`git merge --abort` so the next main task gets a clean worktree. `agent`
first runs a built-in resolver with the side task's agent and falls back to
the block when it fails or leaves conflict markers. `skip` ends it without
merging, aborting a conflicted merge it left behind; so does `cancel`, from
any state, the resolver's run included.

- A side task with no commits past its `base_sha` creates no merge-back, and
  neither does one whose branch is already on the main branch — a follow-up
  that added nothing after an earlier merge-back.
- While a side task's merge-back is still pending, finishing the side task
  again — a follow-up — creates no second one; the pending one merges the
  branch as it is when it runs. Once it has finished, the next `done` creates
  a new one.
- If every main task of the issue was archived, the merge-back checks the old
  main branch out again and merges into it. If that branch was deleted too it
  blocks `merge_target_missing`.
- A deleted side task, or a side branch gone from git, blocks
  `merge_source_missing`.

## Chats

A **chat** is a titled conversation with an agent, scoped to a project, running
in its own git worktree and `vincent/{id}-{slug}` branch — or, when it was
[opened on a task](#a-chat-on-a-stopped-task), in that task's, or, with
`existing_branch`, on a branch that already exists. Each turn resumes
the agent CLI's own session, so turn N has turns 1..N-1 in context. Chats are a
separate family from tasks: they never appear in `GET /v1/tasks` or on the
board, and tasks never appear here. A chat carries its `permission_mode`, and
the two reads, `GET /v1/chats` and `GET /v1/chats/{id}`, add its `turn_count`.

```
GET    /v1/chats?project_id=&task_id=&issue_id=&state=&archived=
                &archived_before=&archived_since=&limit=&offset=
                                      newest first; state may repeat
GET    /v1/chats/search?q=&project_id=&archived=&limit=&turns=
                                      full-text search — see Searching chats
GET    /v1/chats/prompts?project_id=&q=&limit=
                                      the project's sent prompts — see Drafts and prompt history
GET    /v1/chats/{id}/draft           the chat's unsent draft and stash
PUT    /v1/chats/{id}/draft           { draft?, stash? } — last writer wins
POST   /v1/chats                      create, with a worktree and a branch — or, with
                                      existing_branch, on a branch that is already there
POST   /v1/tasks/{id}/chat            open a chat on a stopped task, in its worktree
GET    /v1/chats/{id}                 { chat, turns[] } — the whole conversation
PATCH  /v1/chats/{id}                 change title, model, effort or permission_mode;
                                      a rename alone is legal in any state and the
                                      branch keeps its name — see Changing a chat's settings
POST   /v1/chats/{id}/send            start a turn on an idle chat, or queue the
                                      message behind a live one (202 either way)
GET    /v1/chats/{id}/queue           { messages[], paused, pause_reason }
PATCH  /v1/chats/{id}/queue/{qid}     edit a queued message — 409 once it started
DELETE /v1/chats/{id}/queue/{qid}     remove a queued message — 409 once it started
POST   /v1/chats/{id}/queue/resume    lift a paused queue; an idle chat starts the next now
POST   /v1/chats/{id}/queue/clear     delete every queued message and lift the pause
POST   /v1/chats/{id}/answer          answer a mid-run request
POST   /v1/chats/{id}/cancel          stop the live turn
POST   /v1/chats/{id}/archive         remove the worktree; terminal
POST   /v1/chats/{id}/handoff         give the worktree and branch to a new task; terminal
POST   /v1/chats/{id}/close           end a chat opened on a task; terminal
POST   /v1/chats/{id}/rewind          { turn, mode? } or { rewound } — put the code, the
                                      conversation or both back to before a turn — see
                                      Rewind and fork
POST   /v1/chats/{id}/fork            { turn, title? } — a new idle chat from before a turn
POST   /v1/chats/{id}/compare         { turn, prompt?, agents: [a, b] } — one prompt to two
                                      agents, each in its own fork — see Compare
GET    /v1/chats/{id}/compare         the compare this chat is a side of
POST   /v1/chats/{id}/compare/keep    keep this side; archive the other with its branch
POST   /v1/chats/{id}/viewed          a person looked at it: clears its unread mark
DELETE /v1/chats/{id}                 permanent delete of an archived or closed chat
                                      — see Permanent delete
GET    /v1/chats/{id}/events          SSE: this chat's events plus its live output
GET    /v1/chats/{id}/turns/{seq}/transcript
                                      one turn's transcript, with ?offset= / ?tail=
GET    /v1/chats/{id}/search?q=       which turns mention q, with a count each — see Search
GET    /v1/chats/{id}/skills?refresh= the skills the chat's agent would load — see Skills
GET    /v1/chats/{id}/files?limit=    the files of the chat's workspace — see Files
POST   /v1/chats/{id}/expand          what a draft's #issue-N / #task-N / #pr-N / @path#Lx-y
                                      mentions would expand into — see Mentions
GET    /v1/chats/{id}/export?format=&diff=
                                      the chat as Markdown, HTML or JSON — see Exporting
GET    /v1/chats/{id}/diff?scope=     the chat's diff, file by file and hunk by hunk — see
                                      Diff and hunk review
GET    /v1/chats/{id}/diff/stat       the base scope's file and line totals
POST   /v1/chats/{id}/diff/reject     { scope?, path, hunk } — revert one hunk in the working tree
POST   /v1/chats/{id}/diff/accept     { scope?, path, hunk } — mark one hunk accepted
POST   /v1/chats/{id}/diff/unaccept   { path, hunk } — remove the mark
POST   /v1/chats/{id}/shell           { command } — run a shell command in the chat's directory — see
                                      Shell commands and images
GET    /v1/chats/{id}/shell           the chat's shell runs; /{run_id} one, /{run_id}/output its output
POST   /v1/chats/{id}/shell/{run_id}/attach
                                      { attach } — mark a finished run for the next prompt
GET    /v1/chats/{id}/work            what the live turn is running — see Running work
POST   /v1/chats/{id}/work/stop       { call_id } — stop one background task, not the turn
GET    /v1/chats/{id}/turns/{seq}/call?call_id=
                                      one subagent or command whole
POST   /v1/chats/{id}/images          upload an image; [image N] in a message names it
GET    /v1/chats/{id}/images          the chat's images
```

**Search** (task 160). `GET /v1/chats/{id}/search?q=needle` scans every turn
of the chat — its prompt and what its normalized transcript says, tool
output and text a verbosity level hides included — for `q` as a
case-insensitive plain substring. What a record says is its text, message,
summary, output, patch, error, description, tool names, summaries and
arguments, and plan items; metadata such as a run header's `work_dir` and
tool list, model usage, statuses and phases is not searched, so the count a
turn gets here is the count the TUI arrives at once it loads that turn. A turn whose transcript has gone to
`transcript_retention_days` is searched through its `result_text`. The answer
carries counts, never text:

```json
{"query": "needle", "total": 3,
 "turns": [{"seq": 1, "matches": 2, "source": "transcript"},
           {"seq": 4, "matches": 1, "source": "result_text"}]}
```

`turns` is in seq order and lists only turns that match; a turn whose
transcript is longer than 32 MiB is searched up to there and says
`"truncated": true`. An empty `q`, or one over 256 bytes, is `400
validation_failed`; an unknown chat is `404`. A client fetches a matching
turn's text through `GET /v1/chats/{id}/turns/{seq}/transcript`.

**The queue** (task 156). A `send` to a chat whose turn is `running` or
`awaiting_input` does not start a turn: it answers `202` with
`{"queued": true, "queued_message": {id, chat_id, position, prompt, created_at,
updated_at}}`, and the message runs as the next turn once the live one ends
`done` — on the same `max_parallel_chats` slot, so the cap is never contested
mid-queue. A queued message never answers a pending question. A turn that ends
`failed`, `interrupted` or cancelled pauses the queue instead; the chat is idle
and usable, and a fresh `send` still starts a turn. A send to an idle chat over
the cap is still `409 chat_cap_reached` — it is never queued. Archive, close
and hand-off discard the queue. A chat carries `queued_count`, `queue_paused`,
`queue_pause_reason`, and `can_steer` with `steer_reason`: no adapter can
steer a running turn yet, so `can_steer` is always `false`.

**Waiting** (task 175). A chat carries `waiting_on`, the number of background
tasks its live turn is waiting for after the agent has answered, omitted when
it waits for none. The state stays `running`. [Running work](#running-work)
lists them.

**Unread** (task 165). A chat carries `last_viewed_at` — `null` when nobody
has looked at it — and `unread`, which is `true` when its latest finished turn
(`done`, `failed` or `interrupted`) ended after `last_viewed_at`. There is one
value per chat, shared by every client, because the installation has no
per-user identity. A chat that existed before the upgrade that added the
field starts read: its `last_viewed_at` is its latest finished turn's end.
`POST /v1/chats/{id}/viewed` takes no body and sets it to
the daemon's clock, never the client's; it never moves backwards, is legal in
every state, and answers `200` with the chat (`404 not_found` for an unknown
id). When it moved, it emits a durable `chat.viewed`, so every client clears
the mark. The TUI calls it when you open a chat and when a turn ends while the
chat is open in a focused terminal; no CLI subcommand calls it.

None of these is an [MCP tool](#the-mcp-endpoint) — the whole family is
excluded, the stream, the transcript, the search, the skill list, the file
list and the export included, and so is `POST /v1/tasks/{id}/chat`, which lives under `/v1/tasks`
but starts a chat.
The rename and settings route, `PATCH /v1/chats/{id}`, is excluded with them,
and so is `POST /v1/chats/{id}/viewed`: it records that a person looked, which
an agent would only be forging.
`handoff` is on that list for a reason worth stating: it creates a task, and
`task_create`'s bounds (`mcp.max_depth`, `mcp.max_tasks`) are walked over
`created_by_task_id`, which a chat is not in.

`archived=false|true|all` is `GET /v1/tasks`' parameter, spelled and defaulted
the same way: terminal chats are hidden unless you ask for them. It covers
**all three** terminal states — `archived`, `handed_off` and `closed` alike —
which its name does not say; an explicit `state=` wins over it, and anything but
`false|true|all` is a `400 validation_failed`. `task_id=` narrows the list to
the chats opened on one task; add `archived=all` to include the closed ones.
`issue_id=` narrows it to the chats of the issue and of its tasks: opened on
the issue, linked to any of its tasks or lanes, or handed off into one. Unlike
`GET /v1/tasks?issue_id=`, fan-out lanes count — a chat on a lane is still a
conversation about the issue. It must be a positive integer (anything else is a
`400 validation_failed`), an issue that does not exist lists nothing, and it
combines with every other parameter; `archived` keeps its default, so the
handed-off and closed ones need `archived=all`.
Every chat carries `linked_task_id` when it was opened on a task, and omits it
otherwise.

`POST /v1/chats/{id}/archive` is legal from `idle` alone, so its `409` names
the state that blocked it: an already-archived or already-closed chat is told
so, and a handed-off one that the task owns its worktree now. A live chat
opened on a task is refused with `chat_linked_to_task` and `details.task_id`.

`POST /v1/chats/{id}/handoff` takes `POST /v1/tasks`' body and is validated by
the same code, so it accepts exactly the task the create route accepts, save
the two `merge_back` refusals [a handoff lifts](#the-issues-main-branch).
`project_id`, `base_branch` and `branch_name` are the chat's and are ignored.
It answers `201 { "task": {...}, "chat": {...} }`: the task carries
`source_chat_id`, and the chat comes back `handed_off` with `handoff_task_id`
set and its `worktree_path` cleared — the claim moved, in one transaction with
the task row, the link, both durable events (`task.created` and
`chat.handed_off`) and the transition. That includes `issue_id`: the handed-off
task is [linked to the issue](#creating-a-task-from-an-issue) exactly as a
direct create is, and a closed issue's warning lands in the task's `warnings`.

Everything is validated before anything is written, so a refusal leaves the
chat exactly as it was: `400` when the task does not validate, `409` when the
chat is not idle, has no worktree to give, or its worktree is partway through a
git operation (code `repo_operation_in_progress`, with `details.operation`
naming it). Ordinary uncommitted work is preserved, never refused and never
committed. A live chat opened on a task has nothing of its own to hand over and
is refused `chat_linked_to_task`, naming the task.

### Creating one

```bash
curl -sS -X POST http://127.0.0.1:PORT/v1/chats   -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   -d '{"project_id": 1, "title": "poke at the parser"}'
```

`branch_name` is accepted only with `existing_branch: true`, which runs the chat
on a branch that already exists under the rules
[above](#running-on-an-existing-branch) — a chat that cuts its own branch is
named from its id, so there is nothing to name. Either field without the other
is a `400`, and a branch another task or chat is already working in is a `409`
carrying `branch` and `claimed_by`: a chat runs as soon as it is created and has
nowhere to wait.

`agent` is optional and defaults to the first registered adapter that **can
resume** — there is no `defaults.agent` key, and a chat's whole premise is
continuity. An adapter that cannot resume is refused:

```json
{"error": {"code": "agent_cannot_resume",
           "message": "agent \"someagent\" cannot resume its own session, so it cannot hold a conversation; vincent refuses this rather than replaying the log as prompt context"}}
```

All four shipped adapters can resume, so today nothing hits this. It is kept
because it is the contract for the next adapter: faking continuity by replaying
the log into the prompt is exactly what the refusal exists to prevent. Ask
[`GET /v1/agents`](#get-v1agents) for `supports_resume` rather than assuming a
list.

### Starting from the first message

A create may carry the first message, and then needs no title:

```bash
curl -sS -X POST http://127.0.0.1:PORT/v1/chats   -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   -d '{"project_id": 1, "message": "Why does the parser reject trailing commas?\nSee tests/parse_test.go."}'
```

The chat is created exactly as above, then `message` is sent as its first turn
in the same request. An empty `title` (after trimming) is taken from the
message: its first non-empty line, whitespace collapsed, cut at a word boundary
to 72 characters with `…` when cut — here, "Why does the parser reject trailing
commas?". The branch is named from that title, as from a typed one. With
neither a title nor a message the answer is `400` ("a title or a message is
required").

The `201` carries `first_turn`, the turn exactly as `GET /v1/chats/{id}` lists
it, and the chat is `running`. Without a message `first_turn` is `null`. If the
send is refused — the [chat cap](#chats) is full (`chat_cap_reached`), or the
daemon fails to start the turn — **the chat is kept**: the answer is still
`201`, `first_turn` is `null`, and `warnings` says the first message was not
sent and why. Send it again with `POST /v1/chats/{id}/send`; the daemon does not
keep the message.

The same `message` is accepted with `issue_id` and on
[`POST /v1/tasks/{id}/chat`](#a-chat-on-a-stopped-task).

### Renaming one

```bash
curl -sS -X PATCH http://127.0.0.1:PORT/v1/chats/12   -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   -d '{"title": "trailing commas in the parser"}'
```

`title` is trimmed and must be non-empty and at most 72 characters; anything
else is a `400`, as is a field the route does not know; `model`, `effort`
and `permission_mode` are [settings](#changing-a-chats-settings). The bound is a rename's and a derived
title's: a `title` given to `POST /v1/chats`, or a task's title a linked chat
defaults to, is kept as it is, so a chat may carry a longer title than a rename
would accept. A rename is legal in **every** state,
archived, handed-off and closed included — the title is display only — and it
**never renames the branch**: `vincent/{id}-{slug}` keeps the slug it was cut
with. The answer is `200` with the chat, and a durable `chat.updated` event
carries the new title.

### States

`idle` → `running` → `idle`, with `awaiting_input` in the middle when the agent
asks something, and three terminal states: `archived`; `handed_off` for a chat
whose worktree and branch now belong to a task; and `closed` for a chat opened
on a task that has ended. Anything outside that table is a `409` — sending to an
archived chat, answering one that asked nothing, handing off one that has
already been handed off. There is no pause: a paused chat is an idle one nobody
has sent to.

A chat opened on a task follows a second table. From `idle` it offers `send`
and `close`, and nothing else: `archive` and `hand_off` would reach a worktree
and a branch that belong to the task.

### Drafts and prompt history

A chat keeps the composer's unsent **draft** and one **stash** slot in the
daemon, so they survive a TUI restart and follow the chat to another client.

- `GET /v1/chats/{id}/draft` answers `{ "draft": "…", "stash": "…",
  "updated_at": "…" }`; `updated_at` is `null` before the first write.
  `GET /v1/chats/{id}` embeds `draft`, `stash` and `draft_updated_at` in the
  chat too, and every chat body — the list included — carries `has_draft`.
  A client that writes drafts compares `draft_updated_at` with the
  `updated_at` its own last `PUT` returned: a read stamped earlier was taken
  before that write committed, however late it arrives.
- `PUT /v1/chats/{id}/draft` takes `{ "draft"?, "stash"? }`, at least one of
  them; a field left out is left as it is. The write is last-writer-wins, each
  field is at most 64 KiB, and it publishes `chat.draft_changed` — unless it
  changes nothing, in which case nothing is written or published and
  `updated_at` stays the last real write's. A chat that
  has ended (`archived`, `handed_off`, `closed`) is a `409`: its draft and
  stash were cleared when it ended.
- `GET /v1/chats/prompts?project_id=&q=&limit=` lists every prompt the
  project's chats sent, archived ones included, newest first, with identical
  texts collapsed to their newest occurrence:
  `{ "prompts": [{ "prompt", "chat_id", "chat_title", "chat_state", "seq",
  "sent_at" }] }`. `project_id` is required. Every term of `q` must appear, by
  substring and ignoring case, as [chat search](#searching-chats) matches; a
  term shorter than three characters narrows only beside one that long, so
  `fix a` lists less than `fix`. A `q` with no term of three characters, or
  none at all, lists by recency instead of answering `query_too_short`. `limit` defaults to 50, at most 500.

None of these is an MCP tool.

### Searching chats

`GET /v1/chats/search` searches every chat's title, each turn's prompt and each
turn's final answer (`result_text`). Tool output in transcripts is not indexed.
A turn's answer stays searchable after transcript retention deletes its files,
because the answer is kept on the turn row.

- `q` is required. It is split on whitespace. Every term must appear somewhere
  in the chat — its title or any turn's prompt or answer, not necessarily the
  same one — matching by substring and ignoring case, so `429` finds
  `status429Body`. Each term is searched for literally: quotes, `*`, `-`, parentheses and `NEAR`/`AND`/`OR`
  are text, not query syntax. A missing or blank `q` is a `400`
  `validation_failed`. A term shorter than three characters is a `400`
  `query_too_short`, because the trigram index cannot answer it without a full
  scan.
- `archived` takes `GET /v1/chats`' values with their meaning: `false` for
  live chats, `true` for the three terminal states (`archived`, `handed_off`,
  `closed`), `all` for both. **The default is `all`**, unlike the list route,
  because finding a chat you are done with is the point of searching. Other
  values are a `400`.
- `project_id` narrows to one project. Without it every project is searched.
- `limit` caps the chats returned (default 20, at most 100). `turns` caps the
  matches listed per chat (default 5, at most 50).

```json
{
  "results": [
    {
      "chat": { "id": 12, "title": "rate limits", "state": "archived", "...": "..." },
      "match_count": 2,
      "matches": [
        { "seq": 1, "field": "prompt", "snippet": "why the 429?",
          "segments": [{ "text": "why the " }, { "text": "429", "match": true }, { "text": "?" }] },
        { "seq": 1, "field": "result", "snippet": "it returns status429Body", "segments": ["..."] }
      ]
    }
  ]
}
```

Chats are ordered best match first (FTS5 `bm25`). Within a chat, matches come
in conversation order: the title (`seq` 0, `field` `title`), then each turn's
`prompt` before its `result`. `match_count` counts every match before the cap.
`snippet` is plain text with whitespace folded to single spaces, and
`segments` is the same text split into runs, with `match: true` on the runs
that matched. A client highlights from those runs and never parses markup. The
route is not an MCP tool, like every chat route but rewind and fork.

### A chat on a stopped task

When a task stops for a human — `blocked`, `awaiting_gate`, `done` or
`aborted` — you can open a chat **on the task**. It works in the task's own
worktree and on its branch, so the agent sees the files exactly as the task left
them, and the conversation is recorded like any chat's, with a transcript per
turn and its own cost.

```bash
curl -sS -X POST http://127.0.0.1:PORT/v1/tasks/7/chat \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"title": "why does the check fail?"}'
```

Every field is optional, and the body may be left off. `title` defaults to the
task's. `message`, when given, is sent as the first turn in the same request,
after the task's context below, exactly as on
[`POST /v1/chats`](#starting-from-the-first-message): the `201` carries
`first_turn`, and a refused send keeps the chat with a `warnings` entry. `agent`, `model` and `effort` resolve the way
[`/repair`](#tasks)'s do — what you send, then the task's overrides, then the
workflow's `defaults:`, then the adapter's default — and an unset agent falls to
the first adapter that can resume. The chat is `restricted` when the task's
workflow `defaults:` or the task's own `restricted` say so. The answer is `201`
with the chat, `idle`, carrying `linked_task_id` and an empty `worktree_path`:
the worktree is still the task's, and every turn reads the task's path when it
starts.

The task does not move, and no `task.*` event is sent. Its first turn's prompt
opens with the task's context, assembled by the daemon when the chat is opened:
the title, description and fields; for `blocked`, the same failure block
[`/repair`](#tasks) gets, including the last 200 lines of the failed attempt's
transcript and its path; for `awaiting_gate`, the gate's text; for `done` and
`aborted`, the last step's summary and the abort reason. Your message follows
it, as literal text. Later turns carry no context — the session has it.

**While the chat is open, the task is locked.** Every task action except
`/cancel` is `409 task_locked_by_chat` with `details.chat_id`, whoever sends it —
a client, a trigger reaction, or an agent through the MCP `task_*` tools. The
task's `available_actions` says so (`["cancel"]` or `[]`) and it carries
`open_chat_id`. `PATCH /v1/tasks/{id}` and the pull-request routes are not
actions and still work.

Refusals when opening:

| Status | Code | When |
|---|---|---|
| `409` | `invalid_state` | The task is not in one of the four states; `details.state` says where it is |
| `409` | `task_locked_by_chat` | A chat is already open on it; `details.chat_id` names it |
| `409` | `task_has_no_worktree` | The task never got one — blocked on `branch_exists` or `base_branch_missing`, or aborted before it started. Vincent does not create one for a chat |
| `400` | `validation_failed` | An unregistered agent; or, on a task that runs `restricted`, an agent that cannot keep a resumed turn restricted — codex, whose `exec resume` has no `--sandbox` |
| `400` | `agent_cannot_resume` | The agent cannot hold a conversation |

A git operation in progress in the worktree is not a refusal: a half-finished
rebase is a good thing to talk about.

**Closing** ends it:

```bash
curl -sS -X POST http://127.0.0.1:PORT/v1/chats/12/close -H "Authorization: Bearer $TOKEN"
```

A live turn is stopped first. The chat becomes `closed`, the task's lock lifts,
and a `chat.closed` event names the task in `linked_task_id`. Nothing in the
worktree or on the branch changes. The answer is `200` with the chat; a free
chat, or one already terminal, is `409 invalid_state`. After closing, the task
takes actions again and a new chat can be opened at its next stop; the closed
ones stay listed under `GET /v1/chats?task_id=7&archived=all`.

`/cancel` on the locked task is the other way out: it stops the turn, closes the
chat and aborts the task together.

### A chat on an issue

`POST /v1/chats` with `issue_id` opens the chat on that issue (task 140). It
holds the issue's [main worktree](#the-issues-main-branch) the way a main task
does, and the chat carries `issue_id`:

- An issue with no main branch gets one: the chat's own `vincent/{id}-{slug}`
  becomes the issue's main branch. Otherwise the chat takes the main branch,
  and receives the directory from the finished main task or closed chat that
  still names it — uncommitted work included, the predecessor's tip stamped
  as its `end_sha` — or has it re-created from the branch when no directory
  is left. `branch_name` may only restate the main branch (`400` otherwise).
  A placement a person has to unblock is a `409` with `details.reason`:
  `issue_branch_checked_out` when the main branch is checked out in the
  project's main checkout, `repo_operation_in_progress` when the
  predecessor's directory is partway through a rebase or merge. The refused
  chat is not kept.
- One holder at a time. A main task that has started and not finished, or a
  finished one a linked chat keeps open, refuses the chat with
  `409 issue_worktree_occupied`; another open chat on the issue with
  `409 issue_has_live_chat`. A main task created while the chat holds the
  worktree, a merge-back included, stays `queued` until the chat lets go.
- The issue moves to `in_progress`, and stays there while the chat is the
  latest main-line work — through `idle`, `awaiting_input` (which also sets
  `attention`), `closed` and `archived` — until a main task finishes after it.
  A chat opened on a closed issue is allowed with a `warnings` entry; the lane
  stays `done`.
- The first turn carries the issue's title, body and comments, bounded.

`POST /v1/chats/{id}/close` is legal on an issue chat from `idle`: it releases
the worktree, which stays on disk for the next holder, and stamps the branch
tip as the chat's `end_sha`. `archive` releases it too, and removes the
directory unless a main task is already waiting for it; the branch is never
deleted, and `DELETE /v1/chats/{id}?delete_branch=true` is
`409 issue_chat_branch`. `handoff` defaults `issue_id` to the chat's and
creates a **main** task in the chat's worktree; another `issue_id`, or a
`merge_back`, is a `400`. `DELETE /v1/issues/{id}` is
`409 issue_has_live_chat` while a chat on the issue is open, unless it is a
[force delete](#force-delete).

Three more things to know:

- **Archive, hand-off and `delete_branch`** are refused on a chat opened on a
  task with `409 chat_linked_to_task` and `details.task_id`. A closed one can be
  [deleted](#permanent-delete) without `delete_branch`, and permanently deleting
  the task deletes its closed chats and their transcripts with it.
- **Turns do not count toward the task's cost cap.** Their tokens and cost stay
  on the chat, so neither `max_task_cost_usd` nor the task's own cost rollup
  sees them. `max_parallel_chats` and the [`chat`](configuration.md#chat) limits
  apply as to any chat.
- **A task that runs in a [container](configuration.md#container)** has its
  chat's turns run in that container too. If the container is gone, the turn
  fails rather than running on your host. A turn interrupted by a daemon restart
  is not re-run; the chat stays open, and the task stays locked.

### Skills

```bash
curl -sS http://127.0.0.1:PORT/v1/chats/3/skills -H "Authorization: Bearer $TOKEN"
```

The skills the chat's agent CLI would load for its **next** turn, in the
directory that turn runs in — the chat's own worktree, or its task's for a
[chat on a task](#a-chat-on-a-stopped-task) — and the exact text a message uses
to invoke each one. It answers from the moment the chat exists, before any
message, and while a turn is running.

The list comes from wherever that turn would run. A chat on a task that runs
in a [container](configuration.md#container) is listed **inside that
container**, by the image's own CLI reading the container's home, so what you
see is what that turn will load and not what your host would. Note that
`~/.agents` is not mounted into a task container, so a containerized codex or
cursor chat lists no skills from it.

```json
{ "chat_id": 3, "agent": "codex", "work_dir": "/home/me/.local/share/vincent/worktrees/3",
  "list_verdict": "supported", "unavailable_reason": "",
  "probe_error": null, "probed_at": "2026-09-19T10:04:00Z",
  "invoke_verdict": "supported", "invoke_sigil": "$", "invoke_position": "anywhere",
  "builtin_skills": "",
  "skills": [ { "name": "release-notes", "invocation": "$release-notes",
                "description": "Draft release notes from the changelog",
                "argument_hint": "", "aliases": [], "scope": "repo", "plugin": "",
                "path": "/home/me/.local/share/vincent/worktrees/3/.agents/skills/release-notes/SKILL.md",
                "builtin": false } ],
  "problems": [] }
```

`list_verdict` says what `skills` means:

- **`supported`** — `skills` is the list, in the CLI's own order; a name can
  appear twice, because the CLIs do not merge same-name skills. An empty list
  means there are none. A `probe_error` beside it means the latest probe failed
  and this is the last list that succeeded, obtained at `probed_at`.
- **`unsupported`** — the agent cannot list its skills, with the reason in
  `unavailable_reason`. Today cursor and copilot answer this.
- **`unknown`** — nobody can say: the probe failed with no earlier list
  (`probe_error`), the chat's `agent` names no adapter this daemon has
  (`probe_error`), or the chat's task is configured to run in a
  [container](configuration.md#container) and that container is gone
  (`unavailable_reason`, and `work_dir` is then `""`). Treat it as unknown,
  never as "none". vincent will not list a missing container's skills from
  your host: the answer would name skills the agent never loads.

Type the `invocation` as it is; never build one from the name and the sigil,
because codex writes `[$name](path)` for a name two skills share.
`invoke_verdict` is `unsupported` for an agent that cannot invoke skills —
copilot, whose CLI leaves a `/name` in the message to the model — and
`unknown` for an `agent` with no adapter, with
`invocation`, `invoke_sigil` and `invoke_position` then `""`. `invoke_position`
is `leading` when the invocation only works at the start of the message
(claude) and `anywhere` otherwise. `scope`, `plugin`, `description` and
`argument_hint` are the CLI's own words, `""` when it said nothing. `problems`
lists `SKILL.md` files the CLI found and could not load, as `{path, message}`.

`builtin` on a row marks a skill the agent CLI ships itself — claude's
`simplify`, `loop` and `run`. `builtin_skills` says whether you are seeing
them:

- **`listed`** — you are. A turn has run on this agent's installed binary and
  reported the skills it loaded, so the bundled ones are in `skills`, flagged.
- **`after_first_turn`** — not yet. claude marks its bundled skills and its
  built-in commands (`/clear`, `/compact`) the same way, and only a turn's own
  report tells them apart, so until then all of them are left out. The first
  turn on that CLI brings them back in every chat and every directory it runs
  in, not just the one that ran it — a turn inside a task's container answers
  for the container's CLI and a turn on your host for your host's, never for
  each other. vincent never lists a built-in command, before or after.
- **`""`** — the question does not arise: there is no list, or this CLI marks
  nothing as its own, which is every codex, cursor and copilot chat.

The answer is cached for five minutes, and a failed probe for one.
`?refresh=true` asks the CLI again. Every finished turn clears the cache for
its directory, so refetch on `chat.turn_changed` and a skill the agent just
wrote shows up. Listing starts the agent CLI in that directory without a
prompt — on your machine, or inside the task's container for a chat on a
containerized task. A chat that is archived, handed off or closed is
refused with `409 invalid_state` (`details.state`, `details.action:
"skills"`), and a chat on a task that has lost its worktree with
`409 task_has_no_worktree` (`details.task_id`).

### Files

```bash
curl -sS http://127.0.0.1:PORT/v1/chats/3/files -H "Authorization: Bearer $TOKEN"
```

The files of the directory the chat's **next** turn would start in — the chat's
own worktree, or its task's for a [chat on a task](#a-chat-on-a-stopped-task) —
each with the exact text a message uses to mention it. It is what a composer
offers behind `@`, and it answers from the moment the chat exists.

```json
{ "chat_id": 3, "agent": "claude",
  "work_dir": "/home/me/.local/share/vincent/worktrees/3",
  "mention_sigil": "@", "mention_position": "anywhere", "mention_expands": true,
  "files": [ { "path": "internal/api/server.go", "mention": "@internal/api/server.go" },
             { "path": "dir with space/q.txt", "mention": "@\"dir with space/q.txt\"" } ],
  "truncated": false }
```

Type each row's `mention` as it is; never build one from the path and the
sigil, because claude needs the path double-quoted after the sigil when it
contains a space and the rule is the adapter's, not yours. `mention_sigil` and
`mention_position` are the agent's mention syntax — `anywhere` when the CLI
recognizes a mention as a token anywhere in the message, `leading` when only at
the start — and `mention_expands` says whether the CLI itself puts the file in
front of the model (claude) rather than leaving the model to read it with a
tool (codex, cursor, copilot). An agent that cannot mention files at all, or an `agent`
with no adapter on this daemon, answers `""` for both strings, `false` for
`mention_expands`, and `""` for every row's `mention`: the paths are still
listed, and the empty sigil is the signal not to offer a picker.

What the listing contains is `git ls-files --cached --others
--exclude-standard` in that directory:

- **Untracked files are in it.** A file created a minute ago and never
  `git add`ed is usually exactly the file you want to point an agent at.
- **`.gitignore` is honoured**, so `node_modules/` and a local `.env` stay out
  — and a **committed** secret is listed, because it is in the repository and
  the agent can already read it. See the
  [security model](../security-model.md).
- **Directories are not rows**, and neither are submodule contents.
- Paths are git's own: workspace-relative, forward-slash on every platform
  (Windows included), in git's order, not sorted and not case-folded. A path
  that cannot travel as JSON — invalid UTF-8, or a control character — is left
  out.

A chat on a task that runs in a [container](configuration.md#container) is
listed **on your host**, unlike its [skills](#skills). The task's worktree is
bind-mounted into the container at its own path, so the host reads the same
directory the agent reads at the same path the agent would type. One
consequence: `work_dir` here is a host path, where the skills route's is a
container path for that same chat.

The daemon serves at most 50,000 rows and sets `truncated` when it cut any.
`?limit=N` takes a positive integer and may only **lower** that ceiling, never
raise it; `files` is always an array, never `null`. There is no cache and no
`?refresh=`: the listing is one short-lived `git ls-files`, so fetch it again
whenever you need it fresh — when the picker opens, for instance, since a task
step writing in a linked chat's worktree emits no chat event.

A chat that is archived, handed off or closed is refused with
`409 invalid_state` (`details.state`, `details.action: "files"`), before any
git runs, and a chat on a task that has lost its worktree with
`409 task_has_no_worktree` (`details.task_id`). A workspace that has been
deleted under the daemon, and a `limit` that is not a positive integer, are
each `400 validation_failed`; any other git failure is a `500`.


### Changing a chat's settings

`PATCH /v1/chats/{id}` takes `title`, `model`, `effort` and
`permission_mode` (`full-auto` or `restricted`), each optional, and answers the
chat. A rename alone — just `title`, at most 72 characters — is legal in every
state, ended chats included, and the branch keeps the name it was cut with.
A change to `model`, `effort` or `permission_mode` is legal while the chat is
`idle`, `running` or `awaiting_input`; a change made during a live turn applies
from the next turn, and an ended chat answers `409`. A body with none of the
four fields is a `400`. The agent cannot change — open a new chat for that. An
empty `model` or `effort` returns it to the agent's default. The same route
also takes `pending_preamble`, sent on its own, to edit a seeded chat's turn-0
context — see [Rewind and fork](#rewind-and-fork).

The same three fields are **per-turn overrides** on
`POST /v1/chats/{id}/send` and on `PATCH /v1/chats/{id}/queue/{qid}`: that turn,
or that queued message when it runs, uses them and the chat keeps its own
settings. `POST /v1/chats` takes `permission_mode` too, defaulting to
`full-auto`. Each turn in `GET /v1/chats/{id}` carries the `model`, `effort`
and `permission_mode` it ran with; a turn from before vincent recorded them has
none.

Refusals, the same on every route:

| Status | Code | When |
|---|---|---|
| `400` | `agent_cannot_restrict_resume` | `restricted` on an agent that cannot keep a resumed turn restricted (codex), or cannot restrict on this OS (cursor on Windows) |
| `400` | `agent_cannot_change_on_resume` | a different model or effort after the chat's first turn, on an agent with no recorded proof that a resumed session honours the change — every agent but claude today. `GET /v1/agents` publishes this as `supports_resume_settings_change` |
| `400` | `validation_failed` | a model or effort from another agent's catalog, or a `permission_mode` that is not one of the two |
| `409` | `invalid_state` | the chat has ended; or `full-auto` on a chat opened on a task that runs restricted — `details.linked_task_id` names it |

A change publishes `chat.updated`. The route is not an MCP tool.

### Mentions

```
POST /v1/chats/{id}/expand
```

```json
{ "message": "why does #issue-12 fail at @internal/api/server.go#L20-45?" }
```

A chat message may mention vincent's own objects and a range of a file's
lines, and the daemon expands each one into a short block that rides ahead of
the message when the turn starts — the same way on all four agents:

| Token | What the agent is given |
|---|---|
| `#issue-N` | vincent issue `N` of the chat's project: title, state, kind, body (16 KiB at most), remote URL, branch |
| `#task-N` | vincent task `N` of the chat's project: title, state, workflow, branch, base, description |
| `#pr-N` | GitHub pull request `N` of the chat's project: title, state, head, base, URL, description |
| `@path#L20-45`, `@path#L20` | those lines of the workspace file, fenced (16 KiB at most) |

A token that does not resolve — an unknown id, another project's object, a
project without GitHub, a path outside the workspace, a missing file — stays
in the message as prose, and the send is never refused for it. The stored
`prompt` is always what you typed; the expanded block is kept on the turn as
`mention_context`, so the transcript and an export show what the agent saw
even after the issue changes.

This route previews that block for a draft without sending it, from the same
function a turn runs:

```json
{
  "chat_id": 7,
  "context": "The human's message below mentions …",
  "prompt": "… <message>\nwhy does #issue-12 fail …\n</message>\n",
  "resolved": [{ "kind": "issue", "token": "#issue-12", "id": 12 },
               { "kind": "lines", "token": "@internal/api/server.go#L20-45",
                 "path": "internal/api/server.go", "from": 20, "to": 45 }],
  "unresolved": [],
  "bytes": 1432,
  "tokens_estimate": 358
}
```

`tokens_estimate` is `bytes ÷ 4`, an estimate. It is not a turn: it holds no
slot and writes nothing.

| Status | Code | When |
|---|---|---|
| `409` | `invalid_state` | the chat has ended (`details.action` is `expand`) |

The route is not an MCP tool.

### Exporting

```
GET /v1/chats/{id}/export?format=md|html|json&diff=true|false&include_rewound=true|false
```

The whole chat as one document, rendered by the daemon so every client writes
the same bytes. `format` defaults to `md`; `diff` defaults to `false`.

| `format` | `Content-Type` | What it is |
|---|---|---|
| `md` | `text/markdown; charset=utf-8` | a title and metadata list, then per turn: prompt, mentions (when any expanded), tool calls, answer, usage |
| `html` | `text/html; charset=utf-8` | one self-contained page: inline CSS, no scripts, nothing loaded from elsewhere |
| `json` | `application/json` | the document model, with a top-level `"version": 1` |

Every answer carries `Content-Disposition: attachment; filename=chat-<id>-<slug>.<ext>`.

The metadata is the chat's id, title, project, agent, model, effort,
permission mode, state, branch, base branch and base SHA, the linked task,
handoff task and issue where set, and the creation and export times. Each turn
lists one line per tool call — the tool, its key argument (file, command,
pattern or URL) and `(failed)` when the call errored — and never the tool's
output. Its answer is the turn's `result_text`; its usage is tokens — the
input, then `(+N cache)` for the cache read and written when the agent counts
it apart from the input (claude, copilot), then the output — cost when
the agent reports one (copilot never does, and the cost is then absent rather
than `$0`), duration, and a failed turn's reason. The JSON turn also carries
`cache_read_tokens`, `cache_creation_tokens`, `context_tokens` and
`context_window` when the agent reported them, and omits each otherwise. A
turn whose [mentions](#mentions) expanded carries the block it expanded into,
its `mention_context`, after the prompt — a `Mentions` section in Markdown and
HTML, the field in JSON — and a turn with none has neither. In HTML, prompts and answers
are rendered from Markdown with raw HTML disabled, so a `<script>` in an
agent's answer never reaches the page.

A fork's metadata adds `forked from` (`#4 (claude), before turn 3`; in JSON,
`chat.forked_from`). A seeded turn shows the context its fresh session was
given — its **turn 0**, read from the turn's transcript — ahead of its prompt,
under `Turn 0 · seeded context (summary)` (JSON: the turn's `seeded_context`).
A turn 0 still pending — the context the next turn will receive, editable until
it runs — closes the conversation under the same heading (JSON:
`chat.pending_preamble`).

A turn whose transcript has been pruned (`transcript_retention_days`) still
exports from its row, with a note in place of its tool calls; a turn that never
wrote a transcript (`agent_unavailable`, `transcript_io_error`) says so instead.

`diff=true` appends the base-to-tip diff — commits plus uncommitted changes to
tracked files — of the directory the chat works in today: its own worktree, or,
for a chat opened on a task, the task's worktree against the task's base. When
there is no such directory (a handed-off chat, an archived one whose worktree
is gone) the export still answers `200`: JSON carries `"diff": null` and a
`"diff_unavailable"` reason, Markdown and HTML a one-line `diff unavailable:`
note.

Turns a [rewind](#rewind-and-fork) took out of the conversation are left out
unless `include_rewound=true`, which includes them marked as rewound. A seeded
turn is marked "seeded, not resumed" either way.

Every state exports, archived, handed off and closed included. The route
touches no row and holds no `max_parallel_chats` slot. A bad `format`, `diff` or
`include_rewound` is `400 validation_failed`, checked before the chat is looked up; an unknown
chat is `404`.

### Rewind and fork

Every turn checkpoints the chat's worktree before its agent starts, as
`refs/vincent/<install id>/chats/<chat id>/turn-<seq>` in the project repository. A rewind
or a fork goes back to the state **before** a turn ran. Neither starts an agent
process.

```bash
curl -sS -X POST http://127.0.0.1:PORT/v1/chats/3/rewind \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"turn": 4, "mode": "both"}'
```

`mode` is one of:

| `mode` | What moves |
|---|---|
| `code` | The worktree goes back to the turn's checkpoint: the branch is reset to the commit the turn started from and the checkpoint's uncommitted changes, untracked files included, are laid back unstaged. Ignored files are left alone |
| `conversation` | The turn and every later one are taken out of the conversation — kept, marked `rewound_at`, and still counted in costs — and the turn's prompt goes back into the chat's draft. The chat's next turn resumes the agent's session from before them, or, when the agent cannot, starts seeded with a bounded summary of the kept turns |
| `both` | The default: both of the above |

A code rewind first saves the state it replaces as
`refs/vincent/<install id>/chats/<chat id>/rewound-<k>`, and `{"rewound": k}` (code only)
goes forward to it again. A file the save could not read is never deleted: an
untracked one is left in place and listed in `skipped`, and one the branch
tracks — which the rewind would otherwise overwrite — refuses the rewind with
`chat_rewind_unsaved_files` before anything moves.

The answer is `200` with `{chat, rewind_id, ref, skipped, seeded,
rewound_turns}` and publishes `chat.updated`.

`POST /v1/chats/{id}/fork` with `{turn, title?}` creates a new idle chat — a
free chat on its own branch, cut from the commit the turn started from with the
checkpoint's uncommitted changes applied unstaged. It copies the agent, model,
effort, permission mode and base, and never a task link, an issue or a
worktree hold. Its first turn resumes the source's session at that point when
the agent can, and is otherwise seeded. The answer is `201` with `{chat,
skipped, seeded}`.

Resuming at a point is claude's alone, and only when the installed claude has
`--resume-session-at`; codex, cursor and copilot are always seeded.

The fork body also takes `agent`, `model`, `effort` and `permission_mode`.
With an `agent` other than the source's, the fork runs on that agent: it is
always seeded, because no session crosses agents; its model and effort are the
request's or that agent's defaults, never the source's; and the source's
permission mode is checked against it, so a `restricted` claude chat forked to
codex is `400 agent_cannot_restrict_resume` unless the body passes
`permission_mode`. An unknown agent is `400 validation_failed`, one that cannot
resume `400 agent_cannot_resume`, and a `model` or `effort` without another
agent `400 validation_failed`. The fork's `forked_from` carries the source's
`agent`.

A seeded context gives each kept turn's prompt, a `<tools>` block with one line
per tool call (name and key argument — never its output), and its final reply.
It keeps the most recent 200 lines within 512 KiB; to fit, whole tool blocks
are dropped, oldest first, before any prompt or reply is cut.

While `resume_pending` is `seeded`, the chat carries that context as
`pending_preamble` — turn 0, what the next turn will receive; once a turn has
consumed it, that turn's transcript keeps it as the `context` of its
`vincent.seeded` record — and
`PATCH /v1/chats/{id}` with `{"pending_preamble": "…"}`, sent alone, replaces
it (at most 1 MiB). An empty string clears it, so the next turn starts a fresh
session with no earlier context. Clearing is final: the chat stops being
seeded (`resume_pending` becomes absent), so to replace the context with
something short, send that text rather than clearing first. The edit is
`409 chat_preamble_not_pending` when nothing seeded is pending — a natively
resumed fork, a chat never rewound or forked, one whose context was cleared,
or one whose next turn already started — `409 chat_terminal` on a
chat that has ended, and `409 chat_turn_live` while a turn is accepted.

| Status | `error` | When |
|---|---|---|
| `409` | `chat_turn_live` | A turn is `running`, `awaiting_input`, or the queue is draining |
| `409` | `chat_terminal` | The chat has ended |
| `409` | `chat_turn_rewound` | An earlier rewind already took that turn out |
| `409` | `chat_checkpoint_unavailable` | The turn has no usable checkpoint: from before checkpoints existed, its checkpoint failed, or its ref is gone |
| `409` | `chat_rewind_foreign_commits` | A code rewind over a branch something other than this chat's turns moved. There is no force. A fork never gets this |
| `409` | `chat_rewind_unsaved_files` | A code rewind would overwrite a file the branch tracks that vincent cannot read, so could not save first. The message names the paths; make them readable and rewind again |

Both routes are MCP tools, `chat_rewind` and `chat_fork` — the only chat routes
that are. A chat's checkpoint refs are deleted with the chat.

### Compare

```text
POST /v1/chats/{id}/compare
GET  /v1/chats/{id}/compare
```

`POST` with `{turn, prompt?, agents: [a, b], permission_mode?}` asks two
agents the same thing: it forks the chat twice from the state before `turn`
— once onto each agent, exactly as [a fork](#rewind-and-fork) does, each on
its own branch — and starts one turn on each with `prompt`. An empty `prompt`
sends turn `turn`'s own prompt, which compares how each agent would have
answered it. The agents must be two different ones that can hold a chat.

It starts both sides or neither: the agents, each side's mode and the turn are
checked, and `max_parallel_chats` must have room for two more running chats,
before anything is created. A side runs `restricted` where its agent can keep a
chat restricted, and `full-auto` where it cannot — codex always, cursor on
Windows — and its `mode_note` says why. `permission_mode: "full-auto"` runs
both sides full-auto.

`201` answers `{compare, left, right}`: `left` and `right` are each `{chat,
turn, seeded, skipped}`, the fork and its running first turn; `compare` is
`{id, source_chat_id, seq, prompt, left, right, kept_chat_id, created_at}`,
each side `{chat_id, agent, permission_mode, mode_note?}`. `GET` on either
side's chat returns `{compare}`, and `404` on a chat that is no side of one.

| Status | `error` | When |
|---|---|---|
| `400` | `validation_failed` | No `turn`, not exactly two agents, the same agent twice, an unknown agent, or a bad `permission_mode` |
| `400` | `agent_cannot_resume` | An agent that cannot hold a chat |
| `404` | `not_found` | No such turn |
| `409` | `chat_cap_reached` | `max_parallel_chats` has no room for both sides; nothing was created |
| `409` | as [fork](#rewind-and-fork) | The turn cannot be forked from |

`POST /v1/chats/{id}/compare/keep` keeps side `{id}` and archives the other:
its worktree is removed even when dirty, and its branch and checkpoint refs are
deleted — that answer is discarded, though its conversation stays in the
archive. It answers `{compare, kept, archived, branch_deleted}`, `archived`
`null` when the other side's chat was already deleted. Refused `409
chat_turn_live` while either side has a live turn, `409 compare_kept` once a
side was kept, and `404` on a chat that is no side of a compare.

None of the three routes is an MCP tool: a compare starts two agent
processes, and keeping a side is a human's choice between two answers.

### Diff and hunk review

```
GET  /v1/chats/{id}/diff?scope=base|turn
GET  /v1/chats/{id}/diff/stat
POST /v1/chats/{id}/diff/reject     { "scope": "base", "path": "a/b.go", "hunk": "<hash>" }
POST /v1/chats/{id}/diff/accept     { "scope": "base", "path": "a/b.go", "hunk": "<hash>" }
POST /v1/chats/{id}/diff/unaccept   { "path": "a/b.go", "hunk": "<hash>" }
```

A chat's diff is what the directory it works in holds — its own worktree, the
linked task's, or the issue's — against where a scope starts. It is computed
tree to tree from a snapshot of the working tree, so, unlike
`GET /v1/tasks/{id}/diff` and the export's `diff=true`, it **includes
untracked files**; ignored files stay out. The snapshot touches neither the
index nor HEAD and keeps no commit.

| `scope` | Diffs from |
|---|---|
| `base` (the default) | the merge-base of the directory's HEAD with the chat's recorded base — a linked chat uses its task's |
| `turn` | the checkpoint taken before the chat's latest turn's agent started |

```json
{ "scope": "base", "from": "<sha diffed from>", "added": 7, "removed": 2,
  "files": [
    { "path": "internal/api/server.go", "old_path": "", "status": "modified",
      "binary": false, "rejectable": true, "not_rejectable": "",
      "added": 5, "removed": 2,
      "hunks": [
        { "hash": "<64 hex>", "header": "@@ -12,6 +12,9 @@ func route()",
          "body": " ctx\n-old\n+new", "added": 5, "removed": 2, "accepted": false } ] } ] }
```

`status` is `added`, `deleted`, `modified` or `renamed`; `old_path` is set only
for a rename, and paths are `/`-separated on every OS. A hunk's `body` is its
lines after the header, each with its ` `, `+`, `-` or `\` prefix, joined by
`\n` with no trailing newline and any `\r` kept. Its `hash` identifies it by
**content** — the path and the lines, not the line numbers — so it is stable
across a restart and across a reject of another hunk above it, and changes
when the hunk's content does. `rejectable` is `false` for a binary file, a
rename, a mode-only change, a nested git repository (a directory with its
own `.git`, which git records as one commit) and an empty file (zero bytes,
added or deleted, so it has no hunk), which are listed with no per-hunk
reject; `not_rejectable` then says which — `binary`, `renamed`, `mode_only`,
`gitlink` or `empty` — and is `""` for a rejectable file.
`accepted` is the review mark below.

`GET …/diff/stat` answers `{ "files": N, "added": N, "removed": N }` for the
base scope without building the hunks.

**Reject** generates the scope's diff again, finds the hunk by `path` and
`hunk` (the full hash), and reverse-applies it with `git apply -R` to the
working tree only — never the index, HEAD or history. It then prepends a note
to the chat's stored [draft](#drafts-and-prompt-history), in the same
transaction that drops the hunk's accepted mark, and publishes
`chat.draft_changed`:

```text
The user reverted these hunks; do not reapply them:
- internal/api/server.go @@ -12,6 +12,9 @@ func route()
```

A draft that still starts with that block gets the new line appended to it;
any other draft gets a new block prepended. The answer is
`200 { "draft": "…", "note_added": true, "note": "- path @@ … @@", "warning": "" }`. A note that would
push the draft past its 64 KiB cap is not written: the hunk is still reverted,
`note_added` is `false`, `note` is `""` and `warning` says so. `note` is the
line that was added: a client holding draft text the daemon has not stored
adds the same line to its own text rather than overwrite the daemon's draft
without it.

**Accept** records a mark keyed by chat, path and hunk hash and answers `204`;
nothing in git changes. The hunk must be in the named scope's current diff.
**Unaccept** removes the mark, reads no diff, and answers `204` whether or not
the mark existed. Marks are deleted with the chat.

| Status | Code | When |
|---|---|---|
| `400` | `validation_failed` | An unknown `scope`, or a missing `path` or `hunk` |
| `404` | `not_found` | No such chat |
| `409` | `chat_diff_unavailable` | No diff to give: the chat has no directory left (handed off, worktree removed), records no base, or `scope=turn` with no turn, no checkpoint on the latest turn, or a checkpoint that no longer exists. The message is the reason |
| `409` | `chat_turn_live` | Reject or accept while the chat is `running`, `awaiting_input`, or draining its queue. Reads are never refused for this |
| `409` | `chat_hunk_stale` | The hash is not in the scope's current diff — read the diff again |
| `409` | `chat_hunk_conflict` | git would not reverse-apply the hunk; the working tree is unchanged |
| `409` | `chat_hunk_not_rejectable` | Reject on a file whose `not_rejectable` is set: a binary file, a rename, a mode-only change, a nested git repository or an empty file |
| `409` | `invalid_state` | Reject on a chat that has ended (`details.action: "reject"`) |

None of the five routes is an MCP tool.

### Running work

What a chat's live turn is executing: the subagents and shell commands its
agent started (task 175). None of the three routes is an MCP tool.

```
GET  /v1/chats/{id}/work                           what is running now
POST /v1/chats/{id}/work/stop                      { "call_id": "toolu_…" } → 204
GET  /v1/chats/{id}/turns/{seq}/call?call_id=      one subagent or command, running or ended
```

```json
{"turn_id": 41, "waiting": true,
 "items": [{"call_id": "toolu_01", "kind": "command", "title": "go test ./...",
            "background": true, "started_at": "2026-12-12T09:14:02Z", "can_stop": true}]}
```

`kind` is `subagent` or `command`. `background` is work the agent is not
waiting for. A subagent also has `subagent_type`, `last_tool`, `tool_uses` and
`total_tokens`, each omitted when its agent does not report it. `waiting` is
`true` once the agent has answered and only the background items hold the turn
open. A command a subagent started is not an item while a subagent runs. A chat
with no live turn answers an empty list. The list is kept in the daemon's
memory for the life of the turn.

**Stopping.** `can_stop` says whether this item can be stopped alone: it is
background work, on an agent that can do it, which is Claude Code. A stop of
anything else, or of a call that is not running, is `409 invalid_state`, and a
missing `call_id` is `422 validation_failed`. `204` means the agent accepted
the stop; the item leaves the list when the agent reports the ending.

**Details.** `GET …/call` reads the turn's transcript for one call. The id is a
query parameter because some agents' ids contain characters a path cannot
carry. The answer has `call_id`, `turn_seq`, `kind` (`subagent`, `command` or
`tool`), `name`, `title`, `background`, `state` (`running`, `completed`,
`failed`, `blocked` or `stopped`), `started_at`, `duration_ms`, `exit_code`,
`summary` and `can_stop`. A command adds `command` and `output`: at most its
last 64 KiB, with `output_truncated` set when there was more. A background
command that is still running has its output read from the agent as you ask. A
subagent adds `subagent_type`, `prompt`, `report`, `last_tool`, `tool_uses`,
`total_tokens` and `records`, its own [transcript
records](#transcripts-and-diffs) — the newest 2000, with
`records_truncated` when there were more. What the agent did not report is
omitted. An unknown call, or a turn whose transcript has been pruned, is `404`.

### Shell commands and images

A human can run a command in a chat's directory and attach images to its
messages (task 170). Both are a person's tools, so none of these routes is an
MCP tool.

```
POST /v1/chats/{id}/shell                     { "command": "git status --short" } → 202, the run
GET  /v1/chats/{id}/shell                     { "runs": [...] }, oldest first
GET  /v1/chats/{id}/shell/{run_id}            one run
GET  /v1/chats/{id}/shell/{run_id}/output     text/plain: the stored output
POST /v1/chats/{id}/shell/{run_id}/attach     { "attach": true | false } — mark it for the next prompt
POST /v1/chats/{id}/images?name=              the image's bytes as the body → 201, the image
GET  /v1/chats/{id}/images                    { "images": [...] }, in number order
```

**Shell runs.** The daemon runs the command in the directory the chat's turns
run in. For a chat on a containerized task that is inside the task's
container. It uses the daemon's shell (§8.3): `/bin/sh -c` on POSIX, `pwsh`
on Windows. A run is not a turn and holds no `max_parallel_chats` slot. It
is allowed while the chat is `idle`, `running` or `awaiting_input`, and
refused `409 invalid_state` on a terminal chat or while another of the chat's
commands is still running. It runs until it ends, the chat is cancelled, or it passes
[`chat.shell_timeout`](configuration.md#chat) (`timed_out`), which is unlimited by
default. Its combined stdout and stderr are capped at 256 KiB, with `truncated` set
and a closing marker line. A run object has `id`, `chat_id`, `command`,
`state` (`running`, `exited`, `timed_out`, `interrupted`, `canceled` or
`failed`), `exit_code`, `started_at`, `ended_at`, `output_bytes`,
`truncated`, `attach`, `attached_turn` and `after_turn`, which is the seq of
the newest turn when the run started. Every change publishes
`chat.shell_changed` on the event stream. `attach` marks a finished run so
the next turn to start gets its command and output in the run's preamble,
never in the message. That turn's seq is recorded in `attached_turn` and the
mark is cleared. A run that is still running or was already taken is `409`.

**Images.** The body is the raw image, PNG, JPEG, GIF or WebP judged by
content, at most 10 MiB. It is stored under the chat's data directory with
the next number for that chat, and `[image N]` in a message names it. When a
turn is sent, each chip resolves to the stored file's path for the adapter,
and the turn keeps the message as typed. An image is accepted only for an
adapter whose `supports_images` (`GET /v1/agents`) is true, and never for a
chat on a containerized task. Anything else is `422 validation_failed` with
the reason, and so is a send naming an image the chat holds once its task
runs in a container. Only `[image N]` naming an image the chat holds is a
chip: any other `[image N]` in a message is text, sent as typed. A terminal chat is `409 invalid_state`. A permanent delete
removes a chat's shell runs and images with it.

### Sending a turn

```bash
curl -sS -X POST http://127.0.0.1:PORT/v1/chats/3/send   -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json'   -d '{"message": "what does buildArgs do with an empty model?"}'
```

`202` with the new turn. Poll `GET /v1/chats/3` or follow `GET /v1/events` for
`chat.turn_changed`. A chat has no live-output stream over HTTP: the turn's
normalized output goes to the turn's transcript file, and `result_text` on the
finished turn is the answer.

Over `max_parallel_chats` it is **`409 chat_cap_reached`, immediately** — never
queued. A chat is a foreground reply, and waiting behind batch work is the thing
chats exist to avoid, so you get an error you can act on instead of a spinner.
The chat is left exactly as it was: still `idle`, with no turn row behind it.

### Turns

Each turn carries the accounting a step run does — `input_tokens`,
`output_tokens`, `cost_usd`, `exit_code`, `duration_ms` — plus `session_id`, the
session it actually ran in, and its own transcript at
`{data_dir}/transcripts/chat-{chat_id}/{seq}.jsonl`. A turn is `running`, then
`done`, `failed` or `interrupted`, forever.

On `copilot`, whose CLI reports only the session's running totals, a turn's
`input_tokens` and `output_tokens` are its own share — the totals minus the
same session's previous turn's (spec §9.9). The turn's transcript is not
split: its `agent.result` record (tokens, cache tokens and `model_usage`)
carries the session's totals so far, so on a resumed copilot turn it is
larger than the turn row.

A turn also carries four figures, each **omitted when the agent did not report
it** — absent is "unknown", never zero:

- `cache_read_tokens` and `cache_creation_tokens` — the turn's cache spend,
  which `input_tokens` leaves out. The TUI's turn heading adds them to the
  input. On copilot they are the turn's share of the session totals, as the
  input and output are. Codex's `input_tokens` already include its cached
  input, so a codex turn reports neither.
- `context_tokens` — the prompt size of the run's last model call: its input
  plus cache-read plus cache-write tokens. This is how full the conversation's
  context was when the turn ended, not what the turn spent.
- `context_window` — the size of that model's context window, as the run
  itself reported it.

Only claude reports `context_tokens` and `context_window` today; codex, cursor
and copilot report no per-call prompt size, and vincent does not estimate one.

On `GET /v1/chats/{id}` a turn also carries its [checkpoint](#rewind-and-fork)
and rewind state, each omitted when empty except `seeded`:

- `checkpoint_sha`, `head_before`, `head_after` — the snapshot taken before
  the turn's agent started, the HEAD it is parented on, and the HEAD when the
  turn ended.
- `rewound_at`, `rewind_id` — set on the turns a rewind took out of the
  conversation; one `rewind_id` per rewind.
- `seeded` — the turn started a fresh session seeded with the earlier
  conversation rather than resuming the agent's own ("seeded, not resumed").
- `resume_anchor` — claude's last assistant-message uuid, the point a later
  rewind resumes at.
- `rewind` — `{code, conversation, fork, conversation_seeded}`: each of the
  first three is `""` when that action is allowed for this turn and otherwise
  the `409` reason it would get; `conversation_seeded` says the conversation
  would be seeded rather than resumed.

The chat itself gains `rewound_states` (`[{k, ref, sha, blocked}]`, the saved
states a code rewind can go forward to), `forked_from` (`{chat_id, seq,
agent}`, `agent` absent on a fork made before it was recorded),
`resume_pending` (`resumed` or `seeded` while a rewind's or fork's plan waits
for the next turn) and `pending_preamble` (the seeded context, while
`resume_pending` is `seeded`). `pending_preamble` is on `GET /v1/chats/{id}`
and on the rewind, fork and `PATCH` responses only: it can run to 1 MiB, so
`GET /v1/chats` and chat search rows carry `resume_pending` and leave it out.

```bash
curl -sS "http://127.0.0.1:PORT/v1/chats/3/turns/2/transcript?offset=0" \
  -H "Authorization: Bearer $TOKEN" -D -
```

The turn is named by its **`seq`**, not by a run id: a chat turn is its own run.
`?offset=` and `?tail=` are mutually exclusive, the body always covers whole
records, and `X-Next-Offset` names where the next fetch resumes — the same
contract [a step's transcript](#transcripts-and-diffs) has. Add
`?format=normalized` for vincent's own vocabulary instead of the agent's
dialect.

### Following one

```bash
curl -N http://127.0.0.1:PORT/v1/chats/3/events -H "Authorization: Bearer $TOKEN"
```

This chat's durable `chat.*` events interleaved with its live output — the
[per-task stream](#events-sse)'s shape for a chat. Another chat's events do not
arrive on it and neither do a task's. `Last-Event-ID` resumes the durable
events; live output is ephemeral and is never replayed, so a reconnect catches
up by re-fetching the running turn's transcript and discarding every chunk whose
`offset` is at or before the `X-Next-Offset` it reported. Chunks carry
`chat_id`, `turn_id`, `offset`, the same normalized fields a task's chunks carry
under the same type names (`agent.output`, `agent.tool_use`, `agent.tool_result`,
`agent.run_header`, `agent.thinking`, `agent.plan`, `agent.command_output`,
`agent.patch`, `agent.subagent_started`, `agent.subagent_progress`,
`agent.subagent_finished`, `agent.task`, `agent.skill`,
`agent.conversation_reset`, `agent.usage`), **and** the agent's
own `raw` line beside them.

A **`chat.work`** chunk says that what the turn is [running](#running-work)
changed. It carries `chat_id` and `turn_id` only: read `GET
/v1/chats/{id}/work` again.

It also carries one agent type a task's does not: **`agent.raw`**, for a line
vincent's parsers do not model. A task leaves those to its transcript, but a
chat has no timeline of steps beside its output, so a turn whose stream is all
unmodeled lines would show nothing at all while it runs. `agent.result` and
`agent.error` are not published live on either: they reach you as the turn's
own state and in its transcript. Nor is `agent.input_echo`: a turn's echo of
your message is already on screen as the message, so it publishes no chunk,
neither as itself nor as `agent.raw`.

These failure reasons are worth knowing:

- **`session_lost`** — the CLI no longer knows the stored session. The turn
  fails, the chat stays usable and keeps its id, and nothing starts a fresh
  session behind your back: an agent answering with none of the conversation in
  context reads exactly like one that has it, so starting over is a decision you
  make explicitly. claude, codex and copilot all report this; **cursor cannot** — it
  adopts an unknown session id and answers — so a cursor chat is the one place
  that reading is unavoidable, and it is a property of the CLI rather than a
  choice vincent makes.
- **`interrupted`** — the daemon restarted under a live turn. It is **not**
  re-run, unlike a task's step: re-running would re-send your message into a
  session that died with the process. The chat returns to `idle`.
- **`timeout` / `input_timeout`** — the turn ran past
  [`chat.agent_timeout`](configuration.md#chat), or the chat sat in
  `awaiting_input` past `chat.input_timeout`. Both are unlimited by default. The process tree is killed,
  the chat returns to `idle` and its `max_parallel_chats` slot is released. There
  is no per-turn override.
- **`checkpoint_failed`** — vincent could not snapshot the chat's worktree
  before the turn (the worktree is not a git repository any more, the disk is
  full, git failed). The agent was never started, so nothing ran without a
  checkpoint behind it. A file git cannot read is not a failure: it is left
  out of the checkpoint and named in the turn's transcript
  (`vincent.checkpoint_skipped`), and the turn runs. Each turn's snapshot is the git ref
  `refs/vincent/<install id>/chats/<chat id>/turn-<seq>` in the project's repository.

## Step status

A running step can say what it is doing, in its own words:

```
POST /v1/tasks/{id}/steps/{step_id}/status
{ "message": "3 tests red in internal/store" }
```

The answer is `{ "message": … }` — the value **as stored**, so you can see what
a reader will see.

The caller is the step's own process. It addresses itself with two of the
[`VINCENT_*` variables](../guides/workflows.md#the-vincent-environment) the
daemon sets on every agent and command step, `VINCENT_TASK_ID` and
`VINCENT_STEP_ID`, and the usual way to call it is not curl but
[`vincent status`](cli.md#vincent-status), which reads both and needs no
arguments beyond the message.

The path names a **step id**, not a `step_runs` row id, because a step knows
which step it is and cannot know its row. It names a step rather than only the
task because a `parallel` group's sub-steps share one task and run at the same
time; within one task a step id has at most one running row.

What the daemon does with the message:

- **Bounds it rather than validating it.** It is flattened to a single line,
  stripped of control characters and truncated to 256 bytes. Over-long text is
  never a `400` — a step reporting progress should not fail because it was
  wordy. An empty message clears the status.
- **Refuses a step that is not running**, with `409 invalid_state`. An unknown
  task is `404`. A write is never silently dropped, so a script still narrating
  after its step was killed finds out.
- **Paces writes without rejecting them.** Two writes for one step run inside
  one second coalesce to the later value, which lands when the second is up.
  The first write after a quiet period is always immediate.
- **Announces the change** as the durable
  [`task.status_changed`](#state-events--durable) event — but only when the
  stored value actually changed.

Where it shows up: `status_message` on every step-run object from
`GET /v1/tasks/{id}` and `GET /v1/tasks/{id}/steps`, and on each row of
`GET /v1/tasks`, denormalized from the task's **newest** step run so a board
never fetches step rows for it. It is `null` when the step said nothing, which
is the ordinary case — only `agent` and `command` steps run a process, and one
only speaks if its prompt or script was written to.

**It is not a failure reason.** `failure_reason` is a closed set of
daemon-authored constants and is vincent's own verdict; `status_message` is free
text the step chose, possibly long before it died. Render it as the step's last
status, not as the cause of anything.

## Deliveries

A task's **delivery** is what its run produced: the workshop's result, which a
handoff reads. A step records one while the task runs, the way it sets its
[status](#step-status):

```
POST /v1/tasks/{id}/delivery
{ "title": "Retry the upload on a 503", "body": "## What\n…", "summary": "…" }
```

| Field | Meaning |
|---|---|
| `kind` | `change` (the default: commits on the task's branch to integrate), `reply` (an answer, a refusal or questions to post where the work came from) or `none` |
| `title`, `body` | A plain-language title and a Markdown body — what a pull request or a comment would say. Body ≤ 64 KiB |
| `summary` | What the change is for. ≤ 64 KiB |
| `head_sha` | The commit the run verified. It must be a commit on the task's branch; absent, it is the branch tip. The answer always carries the full SHA |
| `branch`, `base` | Filled by the daemon from the task; not request fields |
| `close_reason` | An optional suggestion for the issue's close: `completed`, `not_planned` or `duplicate` — or `none` when the run delivered only part of the issue, which a handoff's `deliver` then leaves open |
| `proof` | What proved the change. ≤ 16 KiB |
| `implicit` | `true` on a delivery the daemon wrote because the run recorded none |
| `ready`, `ready_by` | Whether the delivery is ready to hand off, and who said so: `workflow`, `task`, `human` or `agent`. A request sends `ready: true`; absent on a delivery recorded before readiness existed, which reads ready. See [Ready to hand off](#ready-to-hand-off) |
| `recorded_at` | When it was recorded |

- **Running or done only.** Any other state is `409 invalid_state` with
  `details.state`: there is no run to describe before one starts, and an aborted
  run delivered nothing. On a `done` task the route is a correction.
- **A later call replaces it**, and a follow-up that re-admits a finished task
  clears it, so the delivery always describes the run that last finished.
- **Every finished run has one.** A task that reaches `done` without recording a
  delivery gets an **implicit** one in the same transition: `change` when its
  branch holds commits its base does not, `none` otherwise, titled and described
  by the task. A merge-back task (§5.6) delivers its side task's delivery, on the
  issue's main branch at the merge commit. Issue tasks that finished before
  deliveries existed are given theirs once, when the daemon starts.
- **Where it shows.** `GET /v1/tasks/{id}` carries it in full. `GET /v1/tasks`
  carries a summary: everything but `body`, `summary` and `proof`. An issue
  carries the delivery of its latest finished main-line root task in the same
  two forms, on the [issue](#issues) detail and on each list row.
- **Not from a container.** A step [in a container](configuration.md#container)
  has no route to the daemon's API, and records its delivery with the
  `task_deliver` [MCP tool](#mcp) instead.

### Ready to hand off

An issue reaches the `hand_off` lane when nothing of it is running and its
latest finished main-line delivery is **ready**. The task's workflow sets that
at `→ done` from its [`hand_off`](workflow-schema.md#hand_off) key: `auto`, the
default, marks it ready (`ready_by: workflow`); `explicit` marks it not ready.
Three things change it:

- **`ready: true` on `POST /v1/tasks/{id}/delivery`.** On a running task it is
  stored as `ready_by: task`, and the last call wins: a later call without it
  clears it. On a `done` task it is the caller's mark (`human`, or `agent` over
  MCP), and a correction without it keeps the readiness already stored.
- **`POST /v1/issues/{id}/ready`**, body `{}` or none, answers the issue. It
  marks the latest delivery ready, attributed to the caller; an issue already
  ready is a `200` that writes nothing.
- **`POST /v1/issues/{id}/unready`** marks it not ready, so the issue waits in
  `in_progress` until it is marked again or new work finishes.

Both issue routes are local writes, never forge writes, and are refused with
`409 invalid_state` and a `details.reason`: `issue_work_running` while a root
task of the issue is unsettled, `issue_in_handoff` (with `details.handoff_id`)
while a handoff claims it, `issue_no_finished_work` when no main-line task has
finished, and, for `unready` only, `issue_not_hand_off` (with `details.lane`).
A closed issue is refused as every issue action on one is. A mark that moves
the lane emits `issue.lane_changed` with `by`.

## Handoffs

A **handoff** claims finished issues — those in the `hand_off` lane — for one
integration task, which runs the workflow you name over them. One request
creates the handoff, its task and every claim, or nothing. The
handoff's task carries `handoff_id` on `GET /v1/tasks/{id}` and on its
`GET /v1/tasks` row, so a client finds the handoff from the task:

```
POST /v1/handoffs
{ "project_id": 1, "workflow": "ship-train",
  "select": { "delivery": "change", "labels": ["ready-to-ship"], "max": 8 } }
```

| Field | Meaning |
|---|---|
| `project_id`, `workflow` | Both required. There is no default handoff workflow, and the workflow must declare [`role: handoff`](workflow-schema.md#role): any other is a `400 validation_failed` naming the role |
| `issue_ids` | Exactly these issues. Each must be eligible, or nothing is created |
| `select` | Or choose them. `lane` may only be `hand_off`, and `order` only `priority`; `delivery` (`change`, `reply` or `none`) and `kind` take one value or a list, any of which matches; every one of `labels` must be carried, in any case; `max` (at least 1) caps the count, otherwise every eligible issue is taken |
| `grant` | Capabilities for GitHub writes: `pull.create`, `pull.comment`, `pull.merge`, `pull.close`, `checks.rerun`. Only a human may give one. It lets the handoff's task make those writes on its own items' pull requests (see [GitHub pull requests](#github-pull-requests)). The retired `issue.comment` and `issue.close` are accepted, dropped from the stored grant and logged as a warning, until a later release refuses them: issue writes never reach a tracker and need no grant |
| `title` | The task's title. Default: one naming how many issues it claims |
| `paused`, `description`, `fields`, `priority`, `agent`, `model`, `effort`, `restricted`, `max_task_cost_usd` | The task options, as on [`POST /v1/tasks`](#tasks) |

Exactly one of `issue_ids` and `select` is required. The task is always a root
task with no issue, cut from the project's base branch, so `issue_id`,
`github_pull`, `base_branch`, `branch_name`, `existing_branch` and `merge_back`
are refused as unknown fields. It is validated exactly as `POST /v1/tasks`
validates a task.

**What is eligible.** An open issue in the `hand_off` lane that no live handoff
claims and whose current delivery has not already been delivered. A selection
takes the most urgent first — priority 1 through 4, then issues with no
priority — then the oldest delivery, then the lowest id.

**The answer** is `201` with the handoff:

```json
{ "id": 3, "project_id": 1, "task_id": 41, "state": "live", "grant": [],
  "created_by": "human", "created_at": "…",
  "items": [ { "issue_id": 12, "delivery_task_id": 37,
               "delivery": { "kind": "change", "title": "…", "head_sha": "…" },
               "outcome": "", "outcome_at": null, "outcome_by": "", "note": "" } ],
  "task": { "id": 41, "title": "Hand off 1 issue", … } }
```

`state` is `live` while the task runs, `waiting` once it has settled with an
item still waiting, and `settled` otherwise. `created_by` is `agent` for an MCP
call or a request carrying a workflow step's or chat agent's marker, `trigger`
(with `trigger_id`) for a handoff a trigger's
[`start_handoff`](../guides/triggers.md#start_handoff-start-a-handoff) action
started, and `human` otherwise. Only the daemon's in-process trigger replay can
be `trigger`: nothing in the request says so, and a trigger's grant is not
refused `grant_needs_human`, because the file you armed is the consent. Refusals are `409 invalid_state` with `issue_not_eligible`,
`nothing_to_hand_off` or `grant_needs_human` (see [Errors](#errors)). Send
`Idempotency-Key` to make a retry safe ([Replaying a create](#replaying-a-create)).

```
GET /v1/handoffs                ?project_id=  ?state=live|waiting|settled (repeatable)  ?issue_id=
GET /v1/handoffs/{id}           one handoff with its items; 404 if unknown
```

The list is newest first and carries no `items`; `issue_id` finds every handoff
that claimed that issue. `GET /v1/handoffs/{id}` alone adds `file`: the
[`$VINCENT_HANDOFF_FILE`](workflow-schema.md#vincent-handoff-file) object the
handoff task's steps read, which is what `vincent workflow render --task`
binds.

### Item outcomes

```
POST /v1/handoffs/{id}/items/{issue_id}/deliver   {note?, comment?, close?}
POST /v1/handoffs/{id}/items/{issue_id}/return    {note?, comment?, follow_up?, paused?, side?, workflow?}
POST /v1/handoffs/{id}/items/{issue_id}/wait      {note?, comment?}
POST /v1/handoffs/{id}/items/{issue_id}/release   {note?, comment?}
```

Each records what became of a claimed issue and answers `200` with the
handoff and its items. `{issue_id}` is one issue id, a comma-separated list,
or `all` — every unresolved item; `waiting` items are left alone. `comment`
is posted on each issue before anything else is written to it, and `note` is
kept on the item.

- **deliver** — `outcome: delivered`. The issue is closed with `close`
  (`completed`, `not_planned` or `duplicate`); left out, the delivery's
  suggested `close_reason`, else `completed`. `close: none` leaves it open,
  and so does a suggested `close_reason` of `none`; the issue moves to the
  `open` lane and stays out of later handoffs until new work replaces the
  delivery.
- **return** — `outcome: returned`. The claim is released and the delivery's
  readiness withdrawn, so the issue waits in `in_progress`. `follow_up`
  queues that prompt as a [follow-up](#task-actions) on the issue's latest
  main task, a merge-back included (`paused` holds it); with `side` it is a
  new side task with `merge_back`, running that task's workflow unless
  `workflow` names another. `side` and `paused` need `follow_up`; `workflow`
  needs `side`, and naming a `role: handoff` workflow there is a `400`, as on
  `POST /v1/tasks`.
- **wait** — `outcome: waiting`. The item keeps its claim after the
  handoff's task settles. Closing the issue — by anyone, an import from
  GitHub included — records it `delivered`, by the closing actor.
- **release** — `outcome: released`. The claim is dropped and the issue stays
  eligible.

When the handoff's task settles, every item still unresolved is released,
`outcome_by: settle`. `outcome_by` is otherwise `handoff` for the handoff's
own task, `agent` for another workflow step or MCP call, and `human`.

A call is **all or nothing**: one refusal records nothing for any item.
`409 invalid_state` with `handoff_item_resolved` for an item already
delivered, returned or released with another outcome (or one that is not
waiting, once the handoff has settled); a verb repeating an item's own
outcome succeeds and changes nothing for it, its `comment` and `close`
included; and a follow-up's own refusals. A verb's `close` and `comment`
change vincent's issue only, imported or not; nothing is written to a
tracker, and no grant is needed. `404` for an unknown handoff
or an issue that is not one of its items.

## Transcripts and diffs

```
GET /v1/tasks/{id}/steps/{run_id}/transcript?offset=&tail=&format=
GET /v1/tasks/{id}/diff?by=&step_run=
GET /v1/tasks/{id}/commits
```

The transcript is the attempt's JSONL file, ranged:

- `offset=` (bytes) and `tail=` (last N bytes) are mutually exclusive.
- `tail` opens at the **start of the record its byte count lands in**, so a
  window narrower than the last record still returns that record rather than
  nothing. `offset` is taken as given.
- The body always ends on a complete line, and `X-Next-Offset` reports that
  boundary — never mid-record, so a follow-up fetch on a file still being
  appended to resumes cleanly.
- `format=normalized` maps every line through the owning adapter's parser into
  the live-output shapes plus `agent.result`, `agent.error`, `agent.input_echo`,
  `agent.conversation_reset`, the `vincent.*` kinds, and `agent.raw` for
  anything unrecognized. That is one
  render path for live tail and scrollback alike. Absent, you get the raw file
  byte for byte.
- `agent.run_header` carries `work_dir` and `available_tools` — what the CLI
  announced about the run before starting it. `agent.result` additionally
  carries `duration_ms`, `api_duration_ms`, `num_turns`, `stop_reason`,
  `terminal_reason`, `cache_read_tokens`, `cache_write_tokens`, `model_usage`
  and `permission_denials` where the adapter reports them; `agent.tool_result`
  entries carry `verb` and `blocked`; and any record may carry `parent_call_id`,
  the tool call a subagent's line belongs to. **Every one of those keys is
  omitted when unreported**, so absent and zero are distinguishable — only
  [Claude Code](../guides/agents.md#claude-code) fills all of them today.
  [Cursor](../guides/agents.md#cursor) fills `work_dir` (never
  `available_tools`), `duration_ms`, `api_duration_ms`, `cache_read_tokens`
  and `cache_write_tokens`, and [Codex](../guides/agents.md#codex) the two
  cache counts.
- A subagent's lifecycle, as the main loop reported it, is three records, each
  keyed by `call_id`, the spawning tool call every one of the subagent's own
  records names as its `parent_call_id`:

  | Type | Fields |
  |---|---|
  | `agent.subagent_started` | `call_id`, `description`, `subagent_type`, `background` |
  | `agent.subagent_progress` | `call_id`, `description`, `subagent_type`, `tool_uses`, `total_tokens`, `duration_ms`, `last_tool` |
  | `agent.subagent_finished` | `call_id`, `status`, `summary`, `tool_uses`, `total_tokens`, `duration_ms` |

  `status` is the CLI's own word, passed through (`completed` and `failed` are
  the ones seen so far). `summary` is the subagent's report cut to one line; the
  report itself is only in the raw transcript. These three records carry no
  `parent_call_id` themselves: they are the main agent's lines about a
  subagent. The call that spawned a background subagent reports an
  `agent.tool_result` entry with `verb: "started in background"` and no
  `summary`. Every key is omitted when unreported. Claude Code produces all of
  it; GitHub Copilot CLI produces the start and finish records and
  `parent_call_id`, but no progress record; codex and cursor produce none.
  The [output pane](../guides/tui.md#when-the-agent-runs-subagents) draws a
  record carrying `parent_call_id` nested, behind a rail. A claude transcript
  range fetched with `tail=` or `offset=` that starts after every
  earlier line of a failed subagent can return that subagent's finish as
  `agent.raw`: a failed finish line does not say it is a subagent's, so it is
  recognized from the lines before it.
- `agent.task` is a command the CLI runs as a task of its own — a background
  shell or a monitor — starting or ending, keyed by the `call_id` of the call
  that started it. A start has `description` and `background`; an end has
  `status` (the CLI's word: `completed`, `failed`, `stopped`), `summary` and
  `duration_ms`. `nested` is `true` for a command a subagent started. Only
  Claude Code produces it.
- `agent.tool_use` entries carry `command: true` for a call that runs a shell
  command. The whole command, its output and a subagent's report are never on a
  record; [one call's details](#running-work) have them.
- `vincent.work_finished` is vincent's own note in a chat turn's transcript: a
  subagent or command, named by `call_id`, ran for `duration_ms`. For a
  background command it also keeps `output`, its last 64 KiB, with `truncated`
  when there was more.
- `agent.plan` carries `items` (`[{text, completed}]`) and `plan_call_id` — the
  agent's running to-do list, **whole on every record** rather than as a delta,
  so a client that joins mid-run learns where the agent is. `agent.command_output`
  carries `output`, `truncated`, `call_id` and `name` — what a command printed,
  which `agent.tool_result` deliberately never carries, capped with the cut
  reported rather than silent. `agent.result` additionally carries
  `reasoning_tokens`. Only [Codex](../guides/agents.md#codex) fills
  `agent.plan`; codex and GitHub Copilot CLI fill `agent.command_output` and
  `reasoning_tokens`. The same omitted-when-unreported rule applies.
- `agent.patch` carries `patch`, `truncated`, `call_id` and `name` (and
  `parent_call_id` when set) — what a file edit changed, as unified hunks each
  under its `@@ -a,b +c,d @@` header, capped with the cut reported. It is the
  edit's body; the edit's outcome is its `agent.tool_result` entry, whose
  `summary` is the line delta `+N −M` (and whose `verb` is `updated` for a
  `Write` that overwrote a file). [Claude Code](../guides/agents.md#claude-code)
  fills it, but not for a subagent's edits, whose results carry no patch;
  GitHub Copilot CLI fills it for its `edit` and `apply_patch` calls; codex and
  cursor never do.
- `agent.skill` reports that a skill's content entered the conversation:

  | Field | Meaning |
  |---|---|
  | `name` | the skill as the CLI resolved it, namespace included |
  | `args` | the arguments it was invoked with, on one line |
  | `by` | `agent` for one the model loaded, `human` for one your message invoked |
  | `call_id` | the `Skill` tool call an agent's load came from — the same `call_id` as its `agent.tool_use` and `agent.tool_result` |
  | `forked` | `true` for a skill that ran as its own sub-run (Claude Code's `context: fork`); absent otherwise |
  | `error` | the CLI's own refusal, when it reported one on a line of its own — to load the skill, or of a command the skill ran |

  Every key is omitted when unreported, and the skill's rendered `SKILL.md` is
  never on the record — it is in the raw transcript. Only
  [Claude Code](../guides/agents.md#claude-code) produces it: a skill the model
  loads (`by: "agent"`, with `call_id` and `args`), and a skill your own message
  invoked (`by: "human"`, with the arguments you typed — or `forked: true` and
  no `args` for one that ran as its own sub-run). Only a **chat** turn reports
  the first of those two: asking claude to report what it expanded from your
  message is a chat turn's argv alone, never a task step's. A claude
  range fetched with `tail=` or `offset=` that starts after the `Skill` call
  returns that load without `args`. A `Skill` call Claude Code refused yields
  no `agent.skill`; its `agent.tool_result` reports the refusal. Codex,
  Cursor and GitHub Copilot CLI report no skill loads, even when a skill ran.
- `agent.input_echo` is a line on which the agent CLI echoed back the prompt
  vincent wrote to it — Cursor and GitHub Copilot CLI do, once per run, and Claude Code on every
  chat turn, where the echo also covers your answers to its own questions and a
  `/name` it could not resolve. It carries only `type` (and `parent_call_id`
  when set) and has no live chunk; the echoed text is in the raw transcript. It is not `agent.raw`, so it is not counted as unrecognized.
- `agent.conversation_reset` marks the point at which the agent CLI threw away
  its own conversation and started a new one — what `/clear` does when your
  chat message passes it through. The turns before it stay in the chat and
  stay on screen, but the agent no longer sees them, and this record is what
  says where that happened. It carries only `type` (and `parent_call_id` when
  set): the ids the CLI's own line holds are in the raw transcript, and the
  session vincent resumes next turn is still the last one the stream stamped.
  Unlike `agent.input_echo` it **does** stream as a live chunk, with an empty
  payload. Only [Claude Code](../guides/agents.md#claude-code) produces it;
  Codex, Cursor and GitHub Copilot CLI have no comparable line and vincent never infers one from a
  session id that changed.
- One stream line can produce **two** records: codex reports a command's outcome
  and the body it printed on a single event, and claude an edit's outcome and
  its hunks, and they are separate records
  because clients show them at different verbosity levels. Read the NDJSON as a
  record stream, not one record per source line.

Because normalization runs **on read**, enriching a parser improves transcripts
already on disk.

`GET …/diff` is a unified diff of the worktree against the merge-base with the
commit the task was cut from — its recorded `base_sha`, and the base branch by
name for a task that has none — including uncommitted changes. Untracked files
are excluded — a documented limitation. An issue's
[main task](#the-issues-main-branch) that handed its worktree on, or was
archived, is diffed in the project repository instead, ending at the commit
its branch stood at when it let go.

`?by=lane` asks for the same change **split by the fan-out lane that produced
it**, as JSON rather than as `text/plain`:

```json
{
  "sections": [
    {"lane_id": "api",  "child_task_id": 42, "merge_commit": "a1b2c3d", "remainder": false, "diff": "diff --git …"},
    {"lane_id": "docs", "child_task_id": 43, "merge_commit": "e4f5a6b", "remainder": false, "diff": "diff --git …"},
    {"lane_id": "",     "child_task_id": 0,  "merge_commit": "",        "remainder": true,  "diff": "diff --git …"}
  ]
}
```

One section per lane, in the order the parent merged them, cut from the
`Merge lane '{id}' of task {n}` commits on the parent's own first-parent chain —
which is why that message is a contract and not a convenience. The trailing
`remainder` section is everything that belongs to no lane: the parent's own
commits and its uncommitted work. Every key is always present — `lane_id`,
`child_task_id` and `merge_commit` are zero on the remainder — and a lane that
merged cleanly without changing anything is a section with an empty `diff`
rather than a missing one.

A task that never fanned anything out comes back as a **single remainder**
holding the whole diff, so a client can read the grouped shape unconditionally.
Without the parameter the response is byte-for-byte the `text/plain` body it has
always been, and any other value is a `400 validation_failed` rather than a
silent fall-through.

`?step_run=<run_id>` narrows the diff to **what one step run changed**: the
commit range the attempt recorded in its `head_start` and `head_end` (see
[`GET /v1/tasks/{id}/steps`](#tasks)). A finished run diffs
`head_start..head_end` — the commits it made, not anything it left uncommitted
— in the task's worktree, or in the project repository once the worktree is
gone. A run that is still running diffs `head_start` against the live worktree,
uncommitted changes included, the way the whole-task diff does from its
merge-base. The body has the whole-task diff's shape — `text/plain`, and with
`by=lane` a single `remainder` section holding the same bytes, since lanes are
attributed over the whole task's history and not inside one step.

| Status | Code | When |
|---|---|---|
| `400` | `validation_failed` | `step_run` is not a positive integer |
| `404` | `not_found` | The run does not exist, or belongs to another task |
| `409` | `step_range_unrecorded` | The run has no recorded range: an attempt from before the daemon recorded one, a step that runs nothing in the worktree (`parallel`, `condition`, `loop`, `break`, `manual`), or an attempt the daemon finalized as `interrupted` after a restart, which it never saw end |

`GET …/commits` lists the commits the task made on its branch, oldest first:

```json
[
  {"sha": "9c1e…", "subject": "Add the handler", "author_time": "2026-09-29T10:12:03Z"},
  {"sha": "4ab2…", "subject": "Merge lane 'api' of task 42", "author_time": "2026-09-29T10:40:17Z",
   "lane_id": "api", "child_task_id": 42}
]
```

It reads the task's branch in the project repository rather than its worktree,
so it **still answers after the task is archived**. For a live task that means
committed work only. The range starts at the same base `…/diff` uses — the
recorded `base_sha`, else the base branch — and follows the task's own
first-parent chain, so the commits made inside a fan-out lane are not listed but
the merge that joined the lane is, carrying the same `lane_id` and
`child_task_id` a `?by=lane` section does. Both keys are omitted on every other
commit. `author_time` is RFC3339 UTC. For an issue's
[main task](#the-issues-main-branch) that handed its worktree on, or was
archived, the range ends at the commit the shared branch stood at when it let
go, not at the branch's tip.

A branch with nothing past its base is `200 []`. It is a `409 invalid_state`
when the task has no branch yet (it was never admitted), when the branch no
longer exists — whether archive removed it because it had no commits or someone
deleted it — and when the merge-base cannot be computed. A daemon that predates
this route answers its router's `404 not_found` with the message
`no such endpoint`, which is how a client tells an older daemon from an unknown
task.

## Events (SSE)

```
GET /v1/events?types=&project_id=
GET /v1/tasks/{id}/events
GET /v1/chats/{id}/events
```

Two kinds of stream, with deliberately different guarantees. The per-chat one is
the per-task one's twin, over a [chat](#chats) instead of a task, and is
documented there.

### State events — durable

Persisted to the events table with a monotonic id and emitted with `id:` set, so
a client reconnecting with `Last-Event-ID` misses nothing.

```
task.created            task.state_changed      task.priority_changed
task.step_advanced      task.status_changed     task.children_changed
task.github_pull_changed task.delivery_changed
chat.created            chat.state_changed      chat.turn_changed
chat.archived           chat.handed_off         chat.closed
chat.queue_changed      chat.updated            chat.draft_changed
chat.viewed             chat.work_changed
task.deleted            chat.deleted
task.restored
issue.created           issue.updated           issue.state_changed
issue.labels_changed    issue.comment_added     issue.comment_updated
issue.deleted           issue.sync_changed      issue.lane_changed
issue.upstream_changed
handoff.created         handoff.item_changed    handoff.settled
project.*               workflow.registry_changed
trigger.fired           trigger.poll_changed
agent.quota_changed     daemon.shutting_down
daemon.pause_changed
```

Payloads carry ids and the new state, not full objects — clients re-fetch what
they need.

- **A connection without `Last-Event-ID` starts live at the next committed
  event.** The stream never replays history unasked: catch-up is a REST snapshot
  first, then the stream. A `Last-Event-ID` ahead of every event the daemon
  holds — one kept across `vincent daemon restore` onto an older database — is
  treated the same way, as no cursor at all.
- **Every durable stream names its event history.** The response carries an
  `X-Event-Generation` header: an opaque integer that changes only when the
  daemon starts on a database `vincent daemon restore` put in place, because an
  event id names one event only within one history. Compare it for equality
  only: each restore picks a new random value, so restoring the same backup
  twice still yields two different generations. Send the generation your
  `Last-Event-ID` came from back in the same request header; a cursor sent with
  a different generation is treated as no cursor at all, so the stream starts
  live instead of skipping the restored events below it. A client that sees the
  generation change between two connections should re-read its state over REST:
  no event will say what the restore changed.
- `task.deleted` and `chat.deleted` carry `{ id, title }` and announce a
  [permanent delete](#permanent-delete). They exist even though there is no
  `task.archived` type, and for the reason there is not one: an archive *is*
  `task.state_changed` with `to: archived`, but a delete has no state to change
  to, so without a type no other client would ever learn the row is gone. The
  event outlives the row it records.
- `task.restored` carries `{ id, title }` and announces a task
  [imported from a backup](#importing-a-task). Unlike `task.deleted` it carries
  the task id, so it also reaches the per-task stream. It is not a state change
  and triggers no notification.
- The `issue.*` events carry the issue's `id` and `by` (`human`, `agent` or
  `sync`) beside what moved: `changed` field names on `issue.updated`,
  `{ from, to, reason }` on `issue.state_changed`, `labels` (the whole set)
  with `labels_added` and `labels_removed` on `issue.labels_changed`,
  `comment_id` on `issue.comment_added` and `issue.comment_updated` — the
  latter a copied comment a re-pull updated in place. The sync never changes
  an imported issue, so `by: sync` appears only on an import's
  `issue.created` and `issue.comment_added`, on `issue.updated` with
  `changed: ["remote"]` when a moved issue is followed, and on
  `issue.upstream_changed`: `{ id, upstream_state, state_changed,
  content_changed, status?, by }`, sent when the tracker closed, reopened or
  edited the issue and its [upstream note](#imported-issues) was raised —
  the issue itself did not change. A dismiss sends `issue.updated` with
  `changed: ["upstream"]`; a re-pull sends `issue.updated` naming what moved,
  `issue.labels_changed` when the labels did, and one comment event per
  comment written. These are what an
  [`issues` trigger](../guides/triggers.md#issues-watch-the-projects-issues)
  reads. None carries a
  title, body or comment text, and none reaches a per-task stream.
  `issue.state_changed` adds `duplicate_of` when a duplicate close names one.
  Follow one project's issues with
  `?types=issue.created,issue.updated,issue.state_changed,issue.labels_changed,issue.deleted&project_id=N`;
  `Last-Event-ID` resumes them like any durable event. A `PATCH` that edits
  fields and labels emits `issue.updated` and `issue.labels_changed`, and one
  that changes nothing emits nothing.
- `task.created`, `task.state_changed`, `task.deleted` and `task.restored`
  carry `issue_id` when the task belongs to an issue — a fan-out lane included
  — and omit it otherwise, so a client can tell which issue a task event
  concerns without fetching the task.
- `issue.lane_changed` carries `{ id, from, to, task_id?, by? }` and announces
  that an issue moved between [lanes](#issues) (`open`, `in_progress`,
  `hand_off`, `done`). `task_id` names the root task whose create, state
  change, delete or restore moved it; `by` is the actor of a close or reopen,
  or of a [chat on the issue](#a-chat-on-an-issue) being created or deleted;
  exactly one of the two is set. It is written in the same commit as the
  event that caused it — the task event, `issue.state_changed`, a chat's
  `chat.created` or `chat.deleted`, or a sync refresh's `issue.updated` — and
  immediately after it, and only when the
  lane actually moved: a fan-out lane never moves its issue's lane, creating
  or deleting an issue writes none, and a task finishing on a closed issue
  writes none. Like the other `issue.*` events it never reaches a per-task
  stream. A board can re-list on it instead of on every task event. A
  `type: issues` [trigger](../guides/triggers.md#issues-watch-the-projects-issues)
  that names `match.action: lane_changed` fires on it.
- `issue.sync_changed` carries `{ project_id, ok, reason? }` and fires only when
  a project's [issue sync](#issue-sync) flips between ok and failing, so a sync
  failing on every tick is one event, not one per tick. A project's first
  failure announces; its first success does not. There is no bulk import
  event: an import emits one `issue.created` per new issue, so debounce.
- There is no separate `task.archived` or `task.awaiting_input` type. Both are
  `task.state_changed` with the appropriate `to`; the `awaiting_input` payload
  additionally carries the request kind and a one-line summary, which is the
  alert clients key off. The full request comes from `GET /v1/tasks/{id}`.
  An archive the daemon made because the task's issue closed
  ([`archive_tasks_on_issue_close`](configuration.md#archive_tasks_on_issue_close))
  additionally carries `archived_by: "issue_closed"`, and one it made because
  the task had sat finished for
  [`archive_finished_tasks_after`](configuration.md#archive_finished_tasks_after)
  carries `archived_by: "finished_after"`. An archive you make carries no
  `archived_by`. Both carry `issue_id`, as every state change of
  an issue's task does.
- `task.step_advanced` carries `{ current_step }` when the engine moves the
  cursor without a state change, so a board's `k/n` tracks a run instead of
  freezing.
- `task.children_changed` carries `{ task_id, child_id, to_state }` and is
  emitted on **every** fan-out ancestor when a descendant is created or
  transitions — re-fetch the `children` rollup when you see one. It exists
  because the per-task stream filters on `task_id` alone, so a root's stream
  would otherwise never see a depth-2 transition.
- `task.status_changed` carries `{ task_id, step_id, message }` when a running
  step changes what it says about itself — see [Step status](#step-status). It
  is on the durable side deliberately, so a client that blinks recovers the
  message through `Last-Event-ID`. It is emitted only when the stored value
  actually changed, so a step re-asserting the same line does not wake you.
- `daemon.pause_changed` carries `{ paused, paused_at, reason }` and no
  `task_id`, whenever the [global pause](#global-pause) is taken or lifted —
  never on a repeat. The move from `pausing` to `paused` is the last running
  task's `task.state_changed`; refetch `GET /v1/daemon/pause` on those while a
  pause is in effect.
- `agent.quota_changed` carries `{ agent, spent, resets_at, source }` and no
  `task_id`: the fact is about an adapter, not about any one task. It is
  emitted when a `usage_limit` stop is observed, when a successful run retires
  an observation, and when a **reported** reading changes — a probe or a push
  saying something new. Never on a re-observation or a re-reading identical to
  what is already held, and never merely because a window lapsed: a status line
  re-renders on every prompt and pushes the same numbers many times a minute,
  and wakes nobody. On a reading, `spent` and `resets_at` come from the tightest
  window, and `resets_at` is `null` when that window named none. Re-fetch
  [`quota`](#usage-quota) from `/v1/agents` or `/v1/info` when you see one.
- The `chat.*` events belong to the [chat](#chats) family and carry the chat's
  `project_id`, so `?project_id=` filters them the way it filters a task's.
  Each payload is `{ id, title, state }`; `chat.turn_changed` adds `turn_id`,
  `turn_seq`, `turn_state` and — when the turn failed — `fail_reason`, and
  `chat.handed_off` adds `handoff_task_id`, so a follower can link the chat to
  its task without a fetch. `chat.updated` is a [rename](#renaming-one): its
  `title` is the new one, and the state did not change. `chat.viewed` says
  someone [looked at it](#chats): its `last_viewed_at` advanced and its
  `unread` may have cleared. Every event of a chat
  [opened on a task](#a-chat-on-a-stopped-task) adds `linked_task_id`, and
  `chat.closed` announces that such a chat ended — re-fetch that task too,
  because its lock just lifted. Every event of a chat
  [opened on an issue](#a-chat-on-an-issue) adds `issue_id`: re-fetch that
  issue, whose `main_worktree` occupant and `attention` move with the chat's
  state and emit no `issue.*` event of their own. Opening or closing one emits no `task.*` event:
  the task's state did not change.
  Re-fetch `GET /v1/chats/{id}` when you see one. There is **no per-chat event
  stream and no live-output route**: a chat's normalized output is written to
  the turn's transcript file, and over HTTP a finished turn's `result_text` is
  what you read.
- `task.github_pull_changed` carries `{ repo, number, source, suppressed }` —
  empty when the link was cleared — and says a task's pull-request link changed:
  the daemon's reconciler matched one, or a human linked or unlinked one. It is
  **not** a transition: the task's state is unchanged and its `updated_at` is
  untouched, because the link is a fact about GitHub rather than about the
  task's own progress. Re-fetch
  [`/v1/tasks/{id}/github/pull`](#github-pull-requests) when you see one.
- `task.delivery_changed` carries `{ kind, implicit, ready? }` and says a step or a
  human recorded a task's [delivery](#deliveries). Like
  `task.github_pull_changed` it is not a transition. The implicit delivery a
  task's `→ done` writes rides that transition's own `task.state_changed`
  instead. Re-fetch [`/v1/tasks/{id}/delivery`](#deliveries) for the text.
- `handoff.created` carries `{ id, task_id, issue_ids, created_by, trigger_id? }`,
  `handoff.item_changed` carries `{ handoff_id, issue_id, from, to, by }` (an
  empty `from` or `to` is an item not yet resolved), and `handoff.settled`
  carries `{ id, task_id }`. Each event's `task_id` is the handoff's own task,
  so that task's stream receives them. A `type: issues`
  [trigger](../guides/triggers.md#issues-watch-the-projects-issues) that names
  `match.action: handoff_changed` fires on `handoff.item_changed`. An `issue.*` event a handoff caused
  carries `handoff_id` and `by: handoff`. [`POST /v1/handoffs`](#handoffs)
  creates one.
- `chat.work_changed` carries the chat's fields plus `turn_id` and `waiting`:
  the agent answered and the turn now waits on background work alone, or that
  wait ended. It is not sent for each command; the per-chat stream's
  `chat.work` chunk is.
- `trigger.fired` carries `{ trigger_id, delivery_id, action }`, where `action`
  is the action type. The event's `project_id` is the trigger's project and its
  `task_id` is the task created or acted on, so `?project_id=` filters it and
  that task's own stream receives it. It is published after the
  [ledger](#the-delivery-ledger) row is recorded, and `fired` is the **only**
  outcome that publishes. The others are ledger rows you read from
  `/v1/triggers/{id}/deliveries`: an event per filtered poll would fill the
  table with nothing anyone reacts to. A task a trigger created still announces
  itself with its own `task.created`.
- `trigger.poll_changed` carries `{ trigger_id, ok, error }` and no `task_id`
  or `project_id`, so a `?project_id=` subscription never sees it. It is
  emitted on a trigger's first poll after arming and on every change from ok to
  failing or back — never once per poll. To keep last-poll times current,
  re-read [`GET /v1/triggers`](#triggers) on your own timer.

### Live output — ephemeral

`agent.output`, `agent.tool_use`, `agent.tool_result`, `agent.thinking`,
`agent.run_header`, `agent.plan`, `agent.command_output`, `agent.patch`,
`agent.subagent_started`, `agent.subagent_progress`, `agent.subagent_finished`,
`agent.task`, `agent.skill`, `agent.conversation_reset`, `agent.usage` and `command.output`
chunks stream on the
**per-task** stream only and are **not** written to the events table. Their
durable copy is the transcript file. `agent.input_echo`, like `agent.result`
and `agent.error`, is a transcript record that never streams: its text is
already on screen.

Each chunk is one SSE event, flushed on a ~100 ms coalescing timer, and carries:

- `run_id` — the step-run row that produced it, and
- `offset` — the byte position in that attempt's transcript file *after* its line
  was written.

Together those make the catch-up seam exact: fetch the transcript, then discard
buffered chunks whose `run_id` matches the attempt you fetched and whose `offset`
is at or before the fetch's `X-Next-Offset`. `run_id` is load-bearing on its own,
because offsets restart at zero in every attempt's file.

`Last-Event-ID` on the per-task stream resumes its **durable** events only; live
output is not replayable.

### Back-pressure

The two kinds fail differently on purpose. A slow subscriber has **live output
chunks dropped** — the transcript is the durable copy. A slow subscriber to
**durable state events is disconnected** instead, so it reconnects and resumes
from the events table via `Last-Event-ID`. Fan-out is post-commit only: the
store publishes after the database has recorded the event.

---

## MCP

The daemon also speaks the **Model Context Protocol** at `POST /mcp`, on this
same listener behind this same bearer token. It exists so an AI coding agent can
drive vincent with tool discovery, argument schemas and typed errors instead of
hand-rolled curl. Full guide: **[Driving vincent from an agent](../guides/mcp.md)**.

Every route on this page is a tool, with these exceptions:

| Not a tool | Why |
|---|---|
| `POST /v1/daemon/stop` | An agent must not stop the daemon supervising it |
| `POST /v1/daemon/backup` | Destructive admin |
| `POST /v1/daemon/pause` | An agent must not halt every piece of work the daemon supervising it runs, its own step included. `GET /v1/daemon/pause` is the tool `daemon_pause_status` |
| `POST /v1/daemon/continue` | Same |
| `DELETE /v1/projects/{id}` | Destructive admin |
| `DELETE /v1/tasks/{id}` | Destructive admin, on the same line: a row a human archived is history nobody else may discard. Archive stays a tool — the row and its transcripts survive it |
| `DELETE /v1/chats/{id}` | Same |
| `DELETE /v1/issues/{id}` | Same: the delete is permanent, and an imported issue's tombstone outlives it. Every other issue route is a tool |
| `POST /v1/projects/{id}/issues/sync` | It asks the importer to poll early and flushes vincent's pending state writes to GitHub, so it stays a human act. Its `GET` is the tool `project_issue_sync_status` |
| `POST /v1/tasks/import` | Destructive admin, beside the deletes it undoes: it reads a file the caller names and writes rows no agent should be able to create |
| `POST /v1/maintenance/gc` | Destructive admin |
| `POST /v1/doctor/fix` | Destructive admin |
| `PATCH /v1/config` | An agent must not reconfigure the daemon supervising it — a patch changes the argv it spawns, what its children inherit, and whether steps get MCP at all |
| `POST /v1/config/branch-preview` | It previews a value for that same patch, and has no use outside a form that edits the configuration |
| `POST /v1/workflows` | Same line: a workflow file is what that daemon runs. `GET /v1/workflows/schema` is an ordinary tool |
| `PATCH /v1/workflows` | Same |
| `POST /v1/triggers` | An agent must not author or arm a trigger that starts agents, and enabling one is a `PATCH`. The reads, `POST /v1/triggers/validate` and both dry runs are ordinary tools: a dry run fires nothing, and `/poll` runs only a command the user configured |
| `PATCH /v1/triggers/{id}` | Same |
| `DELETE /v1/triggers/{id}` | Same |
| `POST /v1/triggers/{id}/events` | An agent that can inject events can start agents. The signature it would have to forge is no reason to offer the route |
| `POST /v1/tasks/{id}/github/pull/create` | A write to a forge. Nothing gates it behind the human asking for it — no config key, no confirmation the daemon can check — so an agent-callable version would be consent nobody gave. An agent that wants a pull request runs `git push` and `gh pr create` in its own worktree |
| `POST /v1/tasks/{id}/github/pull/merge` | Same, and because `mcp.wire_steps` is on by default, a tool would put the write on the step path, which nothing reaches. An agent runs `gh pr merge` in its own worktree |
| `POST /v1/tasks/{id}/github/pull/close` | Same |
| `POST /v1/tasks/{id}/github/pull/reopen` | Same |
| `POST /v1/tasks/{id}/github/pull/comment` | Same |
| `POST /v1/tasks/{id}/github/pull/checks/rerun` | Same |
| `POST /v1/agents/{name}/quota` | An agent must not forge a daemon-level fact about the host it runs on: a step reporting its own adapter at 99% would paint every board with a wall that does not exist, and a reading carries a source, not a caller |
| `GET /v1/events` | A tool call is request/response; use `task_wait` |
| `GET /v1/tasks/{id}/events` | Same |
| every `/v1/chats` route except `rewind` and `fork` | Two reasons, either sufficient: a chat turn starts an agent CLI *without* going through admission, so a tool that could send one would let an agent start unqueued agent processes — the exact thing `mcp.max_tasks` bounds; and the recursion bounds walk `created_by_task_id`, a chain a chat is not in, so exposing chats would mean inventing depth semantics for a non-task. An agent that needs a conversation already has its own session. `POST /v1/chats/{id}/rewind` and `/fork` are tools (`chat_rewind`, `chat_fork`) because neither starts an agent process |
| `POST /v1/tasks/{id}/chat` | It opens a chat, so the `/v1/chats` reasons apply although the path is under `/v1/tasks`. The lock it places does reach the tools: a `task_*` action on a locked task gets `409 task_locked_by_chat` like any other client |

`task_create`, `issue_create` and `handoff_start` additionally take an optional
`idempotency_key` string, which becomes the `Idempotency-Key` header — a tool
call has no header surface, and replay protection exists for exactly the client
an agent is.

A tool call is dispatched by replaying its arguments against the very handler
this page documents, so the request bounds, the validation and the error
envelopes above are the same ones a tool sees — a `409` reaches an MCP client
still carrying `details.state`. One tool result is capped at 256 KiB; use a
route's own `offset`/`limit` query parameters to page.

`config_get` is the one tool whose **body** differs from its route's: it masks
`environment.set`'s values and `notify.command`'s argv, keeping the names,
because a tool result lands in the model's context and in the step's transcript.
`GET /v1/config` itself serves them.

`task_wait` is the one tool with no route behind it: it blocks until a task
reaches `done`, `aborted`, `archived`, `awaiting_input`, `blocked` or
`awaiting_gate`, or until its timeout (default 5 minutes, hard ceiling 30).

```
POST /mcp                       shared endpoint; Authorization: Bearer {token}
POST /mcp/step/{run_id}         per-step endpoint; the daemon wires this to its own agent steps
```

The per-step endpoint carries a secret minted for one step run. It is **not** a
security boundary — see the [security model](../security-model.md).

---

## See also

- [Driving vincent from an agent](../guides/mcp.md) — the MCP surface.
- [Scripting vincent](../guides/scripting.md) — worked examples.
- [Task lifecycle](task-lifecycle.md) — what the action endpoints do.
- Spec [§13](https://github.com/lezli01/vincent/blob/master/docs/spec.md) — the normative definition.

{% endraw %}
