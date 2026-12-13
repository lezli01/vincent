# vincent workflow schema

Use this compact reference while authoring or reviewing. The repository's
`docs/reference/workflow-schema.md` remains authoritative if vincent has evolved
since this skill was installed.

## Compatibility and authority

This file is a schema snapshot, not a promise that every released vincent
binary supports every listed feature. Establish the target before writing:

1. Inside a vincent source checkout, prefer its current
   `docs/reference/workflow-schema.md`.
2. Run `vincent version` and record the exact output when a binary is available.
3. Run that binary's `vincent workflow validate`, then its
   `vincent workflow render`; together they are the final local compatibility
   verdict — the first parses the templates, the second executes them.

If the validator rejects a referenced feature, report the mismatch and ask
whether to upgrade vincent or author against the installed version. A generic
YAML parser cannot answer this question. When another host or version will run
the workflow, treat local validation as provisional until that target binary
also accepts the file.

## File and top-level fields

Project workflows normally live in `.vincent/workflows/*.yaml`.

```yaml
name: feature
description: Implement and verify a feature.
platforms: [posix]
fields:
  - name: ticket
    type: string
    required: true
defaults:
  max_retries: 0
steps:
  - id: test
    type: command
    run: go test ./...
```

| Key | Type | Required | Purpose |
|---|---|:---:|---|
| `name` | string | yes | Unique registry name |
| `description` | string | no | Picker and workflow description |
| `platforms` | list | no | Whole-workflow host restriction |
| `hand_off` | `auto` or `explicit` | no | When an issue task's finished work is ready to hand off; default `auto` |
| `role` | `handoff` | no | Marks a workflow only `vincent handoff start` runs; absent for every other |
| `fields` | list | no | Ordered task-input declarations |
| `defaults` | map | no | Values inherited by steps |
| `steps` | nonempty list | yes | Ordered workflow body |

`platforms` accepts `linux`, `darwin`, `windows`, and `posix`; `posix` means
non-Windows. It restricts the whole workflow. For a per-step platform guard,
use `.Host.OS` in `if:`. Vincent never translates shell syntax.

`hand_off: auto` marks a root task's delivery ready when it ends `done`, so its
issue reaches the `hand_off` lane once nothing else of it runs. `hand_off:
explicit` marks it not ready unless a step ran `vincent task deliver --ready`;
the issue then waits in `in_progress` until that, or a person's `vincent issue
ready`. The value is fixed at task creation, and an included workflow's is
ignored.

`role: handoff` is the only value `role` takes. A handoff runs only a
workflow declaring it, and nothing else may: `vincent task create`, a fan-out
lane, a trigger and the new-task form all refuse or hide one. An included
workflow's `role` is ignored.

Each field declaration supports:

| Key | Values | Notes |
|---|---|---|
| `name` | slug | Required and unique; key in `.Task.Fields` |
| `label` | string | Presentation only; defaults to `name` |
| `description` | string | Help shown by clients |
| `type` | `string`, `integer`, `number`, `boolean`, `enum` | Defaults to `string`; stored value remains a string |
| `required` | boolean | Whitespace-only counts as absent |
| `pattern` | Go RE2 string | Only for strings; use `^...$` for whole values |
| `values` | list of scalars | Required for `enum`, rejected on every other type. Unique, non-empty, no `,` in a member |
| `multiple` | boolean | `enum` only: more than one member may be picked |
| `default` | scalar | Any type. Written as its own YAML scalar (`default: true`, `default: 3`) |

A closed set of values is `type: enum` with `values:`, never a `string` with a
pattern spelling the same alternation: only a list can be published, and only a
published list becomes a picker in New task. A `multiple: true` field stores its
members joined with `,` in declared order (`dev,prod`), which the daemon
normalizes to on create.

`default:` applies when the caller omits the key. The daemon substitutes a
**required** field's default and records it on the task; an **optional** field's
default is seeded by clients only, so an optional key the caller omitted is
still absent from `.Task.Fields`.

Undeclared fields remain allowed. A blank value on a **declared** field —
absent, empty, or only whitespace — is not a value: the daemon drops the key
before validating, so an optional one skips type and pattern validation and
stays absent from `.Task.Fields`, and a required one is rejected exactly as an
omitted one is. An undeclared name whose value is blank is kept as sent. Read
an optional value defensively:

```gotemplate
{{with index .Task.Fields "ticket"}}Ticket: {{.}}{{end}}
```

## Defaults and common fields

Workflow `defaults` may set `agent`, `model`, `effort`, `permission_mode`,
`on_input`, `input_timeout`, `max_retries`, `retry_backoff`, `timeout`, and
`container`. Step values win. `max_retries` counts attempts after the first: `0` means one
attempt and `1` means at most two. `retry_backoff` is how long to wait before
each retry, default `0s` — an immediate retry. Use it for steps that fail on
something transient (a network call, a lock held elsewhere); leave it at zero
where a second attempt would fail the same way immediately. It never grants an
extra attempt, only delays one `max_retries` already allows, and the waiting
task holds no concurrency slot. Durations use Go syntax such as `90s`, `45m`,
or `1h30m`.

`container` is a mapping, not a scalar, and it merges per field over the
daemon's `container:` block: `image`, `runtime`, `mount_agent_config`,
`network`, `extra_mounts`. `image` is the switch — the daemon's default is `""`,
meaning steps run on the daemon's host; `image: ""` written here is a real value
meaning "run this workflow on the host" and is distinct from omitting the key.
There is no per-step and no per-task override. A workflow that pins an image
must keep its `run:` bodies to the image's `/bin/sh`: a step pinning
`shell: pwsh` or `shell: cmd` fails validation at load, and `platforms:` still
gates on the daemon's host, not on the image. Do not add a `container:` block to
a workflow that does not already ask for one — which image a project runs in is
a deployment decision, not a workflow-authoring one.

Every runtime step has a unique `id` and a `type`; `name`, `max_retries`,
`retry_backoff`, `timeout`, and `if` are common optional fields where the step
type permits them. `allow_failure` is limited to `agent` and `command`. Some structural
types deliberately reject timeout or retry fields; see the table below.
`max_retries` and `retry_backoff` bind to an attempt, so `manual`, `parallel`,
`condition`, `break`, `loop`, and `include` reject both — put retries on a
group's sub-steps, never on the group.

## Step selection and fields

| Type | Required body | Important fields | Role |
|---|---|---|---|
| `command` | `run` | `shell`, `env`, `check`, `check_timeout`, `allow_failure` | Deterministic shell work |
| `agent` | `prompt` | agent selection, input policy, `check`, `allow_failure` | Reasoning or synthesis |
| `manual` | `instructions` | none | Binary human approval or judgment |
| `condition` | `if` | nothing else | False finishes the run successfully |
| `parallel` | `steps` | `max_parallel`, group `timeout` | Same-worktree concurrent commands/agents |
| `fan_out` | `lanes`, or `lane` + `for_each` | `merge`, `max_lanes`, `schedule` | Child tasks, branches, worktrees, then merge |
| `loop` | `steps` and one driver | `count` or `for_each`, `max_iterations`, group `timeout` | Bounded sequential repetition |
| `break` | `if` | nothing else | End the enclosing loop successfully |
| `include` | `workflow` | nothing else | Splice another registry workflow at task creation |

### Command

`run`, `check`, and `env` execute in the worktree. Default shells are
`/bin/sh -c` on POSIX and PowerShell on Windows. `shell` accepts exactly `sh`,
`pwsh`, or `cmd`; `bash` is not a valid value, though `run` may invoke it
explicitly. Pinning an unavailable shell fails instead of falling back.

Quote a `run` scalar containing a colon:

```yaml
- id: commit
  type: command
  run: 'git commit -m "fix: validate input"'
  max_retries: 0
```

### Agent

An agent step supports `agent` (`claude`, `codex`, `cursor`, or `copilot`), `model`,
`effort`, `permission_mode` (`full-auto` or `restricted`), `on_input` (`wait`,
`deny`, or `require`), `input_timeout`, `check`, and `check_timeout`. Cursor
ignores `effort`. Copilot takes `effort` only with an explicit `model` — its
default `auto` model refuses any effort — and its model ids are free-form, never
enumerated. `permission_mode: restricted` needs an adapter that can
restrict on the host — Cursor cannot on Windows, and a task whose restricted
step resolves there is refused when it is created. Every attempt is a fresh
agent session.

Success requires a successful process and terminal event plus a successful
`check`, when present. A retry receives `.LastFailure` automatically, but does
not resume the previous conversation.

### Manual

`manual` takes only templated `instructions`. It enters `awaiting_gate` and
releases the task's concurrency slot. Approval continues; rejection blocks.
It is a binary gate: it cannot return free-form text, a selected option, or a
credential. Downstream steps can observe approval status but receive no new
human-supplied value.

Use the mechanisms according to when and how a value is needed:

| Need | Mechanism |
|---|---|
| Typed value or choice known at task creation | Declared task `field` |
| Binary review or authorization between steps | `manual` |
| Answer required by the same live agent session | `on_input: require` on a supported adapter |

Vincent has no generic between-step data-entry step. Do not model a runtime
choice as a manual gate and then assume `.Steps` contains the answer.

### Parallel

Parallel substeps may be only `agent` or `command`, including compatible steps
spliced by `include`. They share one worktree, so concurrent writes must be
disjoint. Siblings cannot read one another through `.Steps`. A group waits for
everything it starts; retries rerun only failed substeps. Size `max_parallel`
for the machine because it counts processes inside one task, not task slots.

### Fan-out

Each lane has an `id`, exactly one of `workflow` or inline `steps`, and may have
`if`, `fields`, `agent`, `model`, `effort`, or `priority`. Each spawned lane is
a real child task with an isolated worktree and branch. The parent parks in
`awaiting_children`, releases its slot, and merges successful lane branches in
declared order.

```yaml
- id: modules
  type: fan_out
  lanes:
    - id: api
      workflow: implement-module
      fields: { module: api }
    - id: docs
      steps:
        - id: write-docs
          type: agent
          prompt: Document the implemented API.
  merge:
    on_conflict: block
```

`merge.on_conflict` is `block` by default or `agent`. Agent resolution requires
`merge.agent`, a complete agent step with its own `id`; it may use
`.Conflicts`, must leave no markers, and cannot require mid-run input.

A lane may name sibling lanes in `needs`. The lane spawns only after every lane
it names is done and merged into the parent's branch, so its worktree starts
from a branch that already carries their commits. The step runs the resulting
graph in rounds and derives the waves itself; never encode waves as separate
steps. `needs` is happens-after, not isolation — a lane also sees whatever else
merged in the same round. Unknown ids and cycles are refused at load.

```yaml
- id: modules
  type: fan_out
  lanes:
    - { id: api,  workflow: implement-module }
    - { id: db,   workflow: implement-module }
    - { id: wire, workflow: implement-module, needs: [api, db] }
```

A round is a **barrier** by default: nothing moves until every lane of it has
settled, which is what makes a lane's starting tree reproducible.
`schedule: eager` takes the other trade — a lane merges and its dependents spawn
as soon as its own `needs` are done and merged, so what else is on the branch by
then is a stopwatch question. Use it only when the lanes are independent of each
other's files; a lane list with no `needs` is a barrier either way.

A step may derive its lanes instead of declaring them: give it `for_each` and a
single `lane` template in place of `lanes`, plus a `max_lanes` ceiling.

```yaml
- id: build
  type: fan_out
  max_lanes: 24
  for_each: '{{ (index .Steps "plan").Result }}'
  lane:
    id:       '{{ .Item.id }}'
    needs:    '{{ .Item.needs }}'
    workflow: implement-module
    fields:   { module: '{{ .Item.id }}' }
```

`for_each` splits into trimmed nonempty lines exactly as a loop's does, and each
line must be a **JSON object**; `.Item` is that object and is the only
structured value in the template context. Only `id`, `needs`, `fields` and `if`
may vary per item — `workflow` must be a literal, because it is resolved once
when the task is created. The producing step must therefore emit one JSON object
per line and nothing else. An empty list is a no-op success; a bad list blocks
with `fan_out_invalid`, and one past `max_lanes` or `fan_out.max_tasks` blocks
with `fan_out_limit` before anything spawns.

### Loop and break

A loop has a nonempty `steps` sequence and exactly one of:

- `count`: positive fixed iteration count; or
- `for_each`: a YAML list or templated scalar split into trimmed nonempty lines.

Set `max_iterations` explicitly when the chosen bound differs from the default
10. Bodies may contain `agent`, `command`, `condition`, `break`, and compatible
included steps. They may not contain `manual`, `parallel`, `fan_out`, another
`loop`, or a step resolving to `on_input: require`.

`break` requires `if` and is valid only in a loop. A false `condition` inside a
loop ends the current iteration (continue). Exhausting the loop driver succeeds;
exceeding the maximum blocks. Retry budgets belong to body steps, not the loop.

### Include

An include has only `id`, `type: include`, and `workflow`. At task creation it
is replaced by the referenced workflow's steps. Those steps share the caller's
id namespace and keep the included workflow's defaults. Vincent's local
validator cannot resolve registry-dependent include names; task creation does.

## Nesting rules

| Type | Top level | `parallel` | `loop` body | Inline lane |
|---|:---:|:---:|:---:|:---:|
| `agent` | yes | yes | yes | yes |
| `command` | yes | yes | yes | yes |
| `manual` | yes | no | no | yes |
| `parallel` | yes | no | no | yes |
| `fan_out` | yes | no | no | yes |
| `condition` | yes | no | yes | yes |
| `loop` | yes | no | no | yes |
| `break` | no | no | yes | no |
| `include` | yes | yes* | yes* | yes* |

`include` is accepted only when its expanded steps are valid at that location.
Step ids are unique across the whole file, including parallel and loop bodies;
inline fan-out lanes have their own child-task namespaces.

## Conditions, failures, and checks

`if` must render, after trimming, exactly `true` or `false`. False skips that
step and continues. A `condition` contains only `id`, optional `name`, `type`,
and required `if`; false stops the remaining run successfully. A `break`
similarly contains only identification, type, and `if`.

Use `allow_failure: true` when a failed command or agent is intentional data
for a later decision. Give probes `max_retries: 0`. It advances only after
failures the process itself produced; startup, template, CLI availability, and
authentication failures still block.

`check` is a post-step shell command, not a step type. Its nonzero exit fails
the attempt and participates in retries. `check_timeout` defaults to the daemon
command timeout, independently of the main step timeout. Every daemon timeout is
unlimited unless its operator set one.

## Template context

`prompt`, `run`, `check`, `instructions`, and `if` use Go `text/template` with
`missingkey=error`.

| Value | Useful fields |
|---|---|
| `.Task` | `ID`, `Title`, `Description`, `Fields`, `BaseBranch`, `BranchName` |
| `.Project` | `ID`, `Name`, `Path`, `DefaultBranch` |
| `.Workflow` | `Name`, `Description` |
| `.Step` | `ID`, `Name`, `Index`, `Attempt` |
| `.Loop` | `Index`, `Item`, `IsFirst`, `IsLast` |
| `.Handoff` | `ID` (`0` outside a handoff task), `Grant`, `Items` (`Issue` in `.Issue`'s shape, `Delivery`, `TaskID`, `Branch`, `HeadSHA`), and `ItemLines`, one JSON object per item |
| `.Issue` | `Number`, `Title`, `Body`, `State`, `Labels`, `Kind`, `Priority`, `Author`, `Assignee`, `Milestone`, `MilestoneNumber`, `Source` (`Provider`, `Repo`, `Number`, `Key`, `URL`, `State`; `Key` is GitHub's number as a string or Jira's `PROJ-12`, and `Number` is `0` for Jira), `Comments` (`Author`, `Body`, `CreatedAt`), and the deprecated `Repo`, `URL` |
| `.Steps` | completed step ids → `Status`, `Result`, `ExitCode` |
| `.Host` | `OS`, `Arch` |
| `.Worktree` | `Path` |
| `.LastFailure` | `Reason`, `Output` during retries |
| `.Conflicts` | conflicted paths during an agent merge resolution |

`.Issue` is the issue the task was created from. `.Issue.Number` is the
vincent issue id, and `0` when there is none — the same convention as
`.Loop.Index` — so `{{ if .Issue.Number }}` lets one workflow serve linked and
unlinked tasks. The tracker reference of an imported issue is `.Issue.Source`
(`Provider`, `Repo`, `Number`, `Key`, `URL`; zero for a local issue, and
`Number` is `0` for Jira, whose issue a template keys on `.Issue.Source.Key`):
a template that passes a number to `gh` uses
`.Issue.Source.Number`, or a declared `github_issue` field, never
`.Issue.Number` or the `issue` field, which hold the vincent id. `.Issue.Repo`
and `.Issue.URL` are deprecated aliases of `.Issue.Source.Repo`/`.URL`; an
older task created with the removed `--github-issue N` still renders the
GitHub number as `.Issue.Number`. New tasks link an issue by its vincent id
(`issue_id`, `--issue`), never by a GitHub number.
`Labels` is a list; the numbers are integers and everything else is a string.
`Comments` is the issue's discussion thread, oldest first and untruncated:
local comments and the ones copied from the issue's tracker alike. A comment body is
free text like the issue's own.
Numbers are safe to template into `run:`; titles and bodies are not. It is a
snapshot taken at task creation and never re-read, so rendering it needs no
network, and a fan-out lane inherits its parent's copy.

A step on a task with an issue also gets the snapshot as a **file**, and four
variables beside the other `VINCENT_*` ones — in `command`, `check` and `agent`
steps alike. An unlinked task gets none of them.

| Variable | Value |
|---|---|
| `VINCENT_ISSUE_FILE` | absolute path of the snapshot file, outside the working tree |
| `VINCENT_ISSUE_ID` | the vincent issue id; absent for a legacy `--github-issue` task |
| `VINCENT_ISSUE_NUMBER` | the GitHub number; imported GitHub issues and legacy tasks only, never Jira |
| `VINCENT_ISSUE_URL` | the provider's URL (the Jira browse URL for Jira); imported issues and legacy tasks only |
| `VINCENT_ISSUE_KEY` | the display key: the GitHub number as a string, or Jira's `PROJ-12`; imported issues and legacy tasks only |

The file is shaped like `gh issue view --json
number,title,body,url,createdAt,state,stateReason,labels,author,comments`, so
`jq` written for `gh` reads it unchanged: `number` is the GitHub number (`null`
for a local or a Jira issue), `state` is `OPEN`/`CLOSED`, `stateReason` is
`COMPLETED`/`NOT_PLANNED`/`DUPLICATE` or `null`, `labels` is `[{"name": …}]`,
`author` is `{"login": …}`, and `comments` is the thread at task creation
in gh's element shape (`author.login`, `body`, `createdAt`). It adds
`id`, `kind`, `priority`, and `source` (`provider`, `repo`, `number`, `url`,
`key`; `null` for a local issue; `number` is `null` for Jira). Read it instead of `gh issue view`: it needs no
network, a fan-out lane gets its parent's, and `git add -A` cannot stage it.

A `role: handoff` task, and no other, also gets `VINCENT_HANDOFF_FILE`: `{id,
grant, items: [{issue, delivery, task_id, branch, head_sha}]}`, each `issue`
in the issue file's shape and each item one line of `.Handoff.ItemLines`. It
is written the same way, from the rows the handoff claimed, before every
attempt. A lane of a handoff's own fan-out gets neither the file nor
`.Handoff`; pass it what it needs through `fields:` from `.Item`.

Only completed steps are visible in `.Steps`. Parallel siblings are not
visible to one another. Within a loop, later body steps see earlier steps from
the current iteration; repeated ids resolve to the latest iteration. Command
`Result` is the last 200 **stdout** lines or 256 KiB, whichever binds first —
never stderr — so filter producer output at its source, and size a `for_each:`
list against both bounds. A note meant for whoever is watching belongs on stderr,
where it still reaches the transcript and the step's summary; anything a later
prompt or a `for_each:` reads out of `Result` has to be printed on stdout.

Common guards:

```gotemplate
{{ eq (index .Task.Fields "ship") "yes" }}
{{ ne (index .Steps "probe").ExitCode 0 }}
{{ eq (index .Steps "review").Status "approved" }}
{{ ne .Host.OS "windows" }}
```

## Validate

Run locally without a daemon, network, or agent installation:

```sh
vincent version
vincent workflow validate .vincent/workflows/example.yaml
vincent workflow validate .vincent/workflows/example.yaml --json
vincent workflow render .vincent/workflows/example.yaml
```

Exit 0 means valid; exit 1 means invalid. Validation checks known keys and
types, templates, ids, durations, agent/model compatibility, nesting, bounds,
and platform tokens. Unknown model values can be warnings because the live CLI
is the final authority. Include resolution is deferred until task creation.

`validate` only checks that a template **parses**. `render` executes every
template — `prompt`, `run`, `check`, `instructions`, `if`, `for_each` — against
a preview context and prints what each step would send, with the resolved
agent/model/effort triple. Because templates render with `missingkey=error`, a
typo'd field or a `.Task.Fields` key nothing supplies fails there and nowhere
else short of a real task. It runs without a daemon too; `--field k=v`,
`--title` and `--description` supply a hypothetical task, and `--task ID` binds
a real one. Values a run discovers appear as placeholders (`<worktree>`,
`<steps.plan.result>`); a field the workflow declares `required` binds to
`<field.NAME>`, an optional one stays absent so a non-defensive read is
reported. Exit 0 clean, 1 a template that does not execute.

Treat a warning as a review item. The file being syntactically valid YAML is
not evidence that vincent accepts or safely executes it. Report the exact
vincent version with the verdict so a future reader can reproduce the result.
