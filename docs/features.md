# Features

Vincent turns locally installed coding agents into managed, repeatable
workloads. Your repositories, credentials, worktrees, transcripts, and task
state stay on your machine; vincent provides the control plane around them.

<p align="center">
  <iframe src="https://www.youtube-nocookie.com/embed/kr9bKo6Y-Oo" title="vincent showcase video" style="width: 100%; max-width: 720px; aspect-ratio: 16 / 9; border: 0;" loading="lazy" allow="accelerometer; autoplay; clipboard-write; encrypted-media; gyroscope; picture-in-picture; web-share" referrerpolicy="strict-origin-when-cross-origin" allowfullscreen></iframe>
</p>

<p align="center">
  <em>▶ <a href="https://www.youtube.com/watch?v=kr9bKo6Y-Oo">Watch the showcase on YouTube</a></em>
</p>

## At a glance

| Area | Highlights |
|---|---|
| Orchestration | Durable daemon, priority queue, global and per-project concurrency, per-user service installation |
| Git isolation | One worktree and branch per task, configurable branch names, safe archive cleanup |
| Chats | Conversations with an agent in their own worktree and branch — or in a stopped task's, holding the task still while you talk — continued through the agent CLI's own session, with transcripts and cost |
| Workflows | Validated YAML, templates, declared task fields, checks, retries, timeouts, platform restrictions |
| Control flow | Parallel groups, isolated fan-out and merge, conditions, loops, breaks, reusable workflow includes |
| Agents | Claude Code, Codex, Cursor, and GitHub Copilot; per-workflow, per-step, and per-task selection |
| Human oversight | Approval gates, mid-run answers where supported, blocked-step recovery, edit-and-retry, ad-hoc repair agents, a chat in a stopped task's worktree, follow-up runs on finished tasks, a notify hook that reaches you with no client open |
| Visibility | Grouped task board, live output, durable transcripts, metrics, file-grouped diffs, workflow graph |
| GitHub | Create a task from an issue or a **pull request**, prefilled and editable — a pull-request task runs on that pull request's head branch; issue details in templates; a project's pull requests, each linked to the task whose branch it came from, with that task's own tab carrying its live CI checks; and **open a pull request** for a task — push its branch and create the PR from inside vincent — then merge, close, reopen, comment on or re-run its failed checks from the task's Pull Request tab or the CLI, each written to GitHub only when you ask. No stored credential |
| Issues | A project's own issues — local, or imported from GitHub or [Jira Cloud](guides/jira.md) — with lanes, a main worktree per issue, side tasks and merge-back; an imported issue is a snapshot that lives its own lifecycle, never written back, with an upstream note when its tracker changes it and a re-pull to take the tracker's version. No stored credential |
| Event triggers | Start or act on tasks from a project's own issue changes, a polled command, GitHub issue and pull-request changes, a signed push, or a cron or interval schedule; off twice by default, proposed paused and restricted, deduplicated and rate-limited, with a delivery ledger and dry runs; built-in workflows that write triggers and never switch one on |
| Integration | Full CLI, JSON output, stable exit codes, localhost REST API, durable state SSE and live output streams |
| Operations | A global pause for maintenance — one command or key to pause all work and one to continue it, shown on every TUI screen — automatic usage-limit waits, one-command diagnostics, configuration editing from the TUI and CLI, orphan cleanup, database integrity checks, backup and restore, scheduled backups with retention |
| Platforms | Windows, macOS, and Linux; Homebrew, a universal macOS `.pkg`, Scoop, mise, deb/rpm, and archives; WinGet submitted, pending Microsoft review |

## Orchestrate work instead of terminals

The daemon owns task state, agent processes, workflow execution, scheduling,
and git worktrees. The TUI and CLI are clients, so closing either does not stop
the work behind it. `vincent service install` can start the daemon with your
login on launchd, systemd, or Windows Task Scheduler.

The scheduler admits work by priority and creation time while enforcing a
global concurrency cap and an optional cap for each project. A task waiting at
a human gate, blocked step, or fan-out join releases its slot instead of
starving other work.

For maintenance, **one pause covers everything**: `vincent daemon pause` (or
`Z` in the TUI) stops admitting work and lets every running task finish its
current step before parking it, and `vincent daemon continue` resumes exactly
what the pause parked — a task you paused yourself stays paused. The pause
survives a daemon restart, and every TUI screen says whether work is pausing or
paused. See [Pausing all work](guides/tui.md#pausing-all-work).

A task can also be created **held**: it waits `paused` on the board, with no
worktree and no agent started, until you resume it. Two more
[create-time limits](reference/api.md#paused-restricted-and-capped-tasks)
tighten one task without editing its workflow — `restricted` runs every agent
step in restricted mode, even one written `full-auto`, and the task's own
`max_task_cost_usd` is a spend cap that can tighten the global one but never
lift it. `vincent task add` takes all three; the new-task form offers the held
create.

Each task runs in a dedicated git worktree on its own branch. Parallel tasks do
not collide with one another, and vincent leaves your own checkout alone unless
you point a task at the branch it holds. The branch convention is configurable
globally, per project, or for one task.

Work on a branch you already have, too. `vincent task add --branch NAME
--existing-branch` (and `vincent chat start --branch NAME --existing-branch`)
runs on an **existing** branch instead of cutting one: it is fast-forwarded from
its own upstream if it is behind, left where it is if it is ahead, and refuses
without moving anything if it has diverged. If that branch is the one **you have
checked out**, the task runs right there in your own working copy rather than
making you move off it — and archiving it removes nothing, because vincent
deletes only a branch it cut itself. One directory has at most one owner: a
second task waits queued until the first is archived. In the TUI the same
choice is a list: the new-task and new-chat forms' branch rows offer the
repository's own branches, marked with the ones your checkout or another
worktree already holds; on the new-task form, typing a name the list does not
carry still cuts a new branch under it. See
[running a task on a branch that already exists](reference/cli.md#running-a-task-on-a-branch-that-already-exists)
and [the new-task form](guides/tui.md#new-task--n).

## Talk to an agent without a workflow

Not every question is a task. A **chat** is a titled conversation with an agent,
scoped to a project, that gets its own worktree and `vincent/{id}-{slug}` branch
exactly as a task does — so you can ask about a repository, read the answer, and
ask the next question with the first still in context.

![A chat in the TUI: the prompt as a right-aligned bubble, the agent's answer
rendered below it, and the composer under them](assets/tui-chat.png)

Continuity is the agent CLI resuming **its own** session, not vincent replaying
the conversation into the next prompt. That means only an adapter that can
resume may hold a chat — all four of `claude`, `codex`, `cursor` and `copilot` can, each
pinned to a captured fixture from a named CLI build. One that could not would be
refused at creation rather than having continuity faked for it.

A chat is real work, not a scratchpad. The agent may commit to the chat's
branch, every turn records its tokens, cost and duration, and each turn keeps
its own transcript — the accounting a conversation held in a terminal never
leaves behind. Each turn's heading shows what it took and what it cost
(`42s · 18.2k↑ 1.1k↓ · $0.04`), and on claude a gauge on the conversation shows
how full the session's context is — and offers `/compact` when it nears the
limit. Archiving a chat cleans up its worktree, and an empty branch
with it, the way archiving a task does.

A chat's model, effort and permission mode can change between turns — from
the composer (`alt+p` picks the model and effort, `shift+tab` toggles the mode
and asks before raising it to full-auto), `vincent chat set`, or
`PATCH /v1/chats/{id}` — and a single turn can run with its own. Each turn
records what it ran with, and its heading names the model.

Old conversations stay findable. **Search every chat**, live or archived, by
its title, what you asked or what the agent answered: matching is by
substring, so `429` finds `status429Body`. In the TUI, "search all chats" in
the command palette or `S` on the chats screen opens the search, and `enter` on
a match opens the chat at that turn. From a shell,
[`vincent chat search`](reference/cli.md#vincent-chat-search) prints the same
results, and `GET /v1/chats/search` serves them.

A half-written message is never lost. The daemon keeps each chat's **draft**,
so it survives switching chats, restarting the TUI and opening the chat
elsewhere, and the chats board marks a chat holding one `✎ draft`. `alt+s`
stashes a draft and brings it back, `↑` on an empty composer recalls the
chat's earlier prompts, and `alt+h` picks any prompt sent in the project —
archived chats included — to insert into the composer.

Chats **get your attention** the way tasks do. A chat whose last turn finished
since anyone opened it carries a `●` on the chats board and rail, the same in
every TUI, because the daemon keeps one last-viewed time per chat. A chat
waiting on your answer counts in the attention count and `!` visits it with
the tasks; the terminal bell rings for a chat's question or finished turn while
the terminal is in the background; and `notify.chat_on` has the daemon run your
notify command for chats with nothing open. Move between a project's chats
without the list: `alt+.`/`alt+,` open the next or previous one and
`alt+1`…`alt+9` the Nth, from the composer, and the draft you leave is kept as above.

And when an exploration turns out to be the start of real work, **hand the chat
off to a task**. The task adopts the chat's worktree, branch, base branch and
base SHA exactly as they are — no copy, no rename, no hidden commit, so
committed *and* uncommitted changes are simply already there when the task's
first step runs. The chat ends, linked to the task; the task owns the worktree
and branch from then on. `ctrl+t` in the chat workspace,
[`vincent chat handoff`](reference/cli.md#vincent-chat-handoff), or
`POST /v1/chats/{id}/handoff`.

**Export a chat** to keep or share it: Markdown, a self-contained HTML page, or
JSON, with every turn's prompt, tool calls, answer and usage, and optionally
the diff of the chat's worktree. From the TUI, with
[`vincent chat export`](reference/cli.md#vincent-chat-export), or
`GET /v1/chats/{id}/export`.

**Review a chat's diff hunk by hunk.** `alt+d` in the chat workspace swaps the
conversation for the diff of the chat's directory — untracked files included —
since the chat's base or since its last turn. Reject a hunk and it is reverted
in the working tree, with a note at the top of your draft telling the agent
not to reapply it; accept one and it is marked reviewed. See
[Reviewing a chat's diff](guides/tui.md#reviewing-a-chats-diff),
[`vincent chat diff`](reference/cli.md#vincent-chat-diff), or
`GET /v1/chats/{id}/diff`.

**See what a chat is running.** The subagents and shell commands a turn has out
are listed above the composer, each with its elapsed time and whether the agent
is waiting for it. `alt+j` moves into the list: open one to read its prompt,
activity and report, or a command's output, and stop one background task on
Claude Code without stopping the turn. See
[Watching what a chat is running](guides/tui.md#watching-what-a-chat-is-running).

**Run a command without leaving the chat.** `alt+x` opens a one-line shell
prompt; the daemon runs the command in the chat's directory — the task's
worktree or container for a chat on a task — under a fixed 2-minute timeout
and a 256 KiB output cap, and draws it as a card. Its output reaches the agent
only if you attach it (`a` on the card), and then on the next turn alone.
**Paste an image** with `ctrl+v`, or paste a path to one, and the composer
gets an `[image N]` chip the agent receives as a file — on codex and copilot,
whose CLIs take image paths; on claude and cursor a clipboard image is
refused rather than pretended at, and a pasted path stays plain text. See [Shell commands, images and vim in a chat](guides/tui.md#shell-commands-images-and-vim-in-a-chat),
[`vincent chat shell`](reference/cli.md#vincent-chat-shell) and
[`vincent chat image add`](reference/cli.md#vincent-chat-image-add).

**Rewind a chat, or fork it, from any turn.** Every turn checkpoints the
chat's worktree before the agent starts, untracked files included. `alt+z`
opens a turn picker that puts the code, the conversation or both back to
before that turn, or forks a new chat from it on a branch of its own. The
state a rewind replaces is saved, so you can go forward to it again, and
rewound turns are kept — hidden until you show them, and still in the costs.
On claude the conversation resumes at that point in the agent's own session;
codex, cursor and copilot cannot resume part of a session, so their next
turn starts seeded with a summary of the kept turns — each prompt, its tool
calls one line each, and its reply — and says so. A fork can also go to
another agent: ask codex to carry on a conversation held with claude. A seeded
summary is shown as turn 0 and can be edited or cleared before the next turn
runs. A code
rewind refuses when something other than the chat's own turns moved the
branch. See [`vincent chat rewind`](reference/cli.md#vincent-chat-rewind),
[`vincent chat fork`](reference/cli.md#vincent-chat-fork), or
`POST /v1/chats/{id}/rewind` and `/fork`.

Or **ask two agents at once**: `vincent chat compare` forks a chat from a turn
onto two agents — claude and codex, say — and sends both the same prompt, so
their answers can be read side by side. Each side runs restricted where its
agent allows it, and says so where it cannot; both start or neither does. In
the TUI the two answers sit side by side, and you keep one — the other is
archived with its branch. See
[`vincent chat compare`](reference/cli.md#vincent-chat-compare) and the
[compare screen](guides/tui.md#compare).

It works the other way round too: **chat with a stopped task**. When a task
stops for you — blocked on a failing step, waiting at a gate, done, or aborted
— open a chat on the task and talk the fix through in the task's own worktree,
on its own branch. The agent starts with what the task already knows: its
title, description and fields, and then what the stop is about — a blocked
step's failure with the tail of its transcript, the gate's instructions, or the
last step's summary. Where a repair is one prompt and one run, this is a
conversation: look, try, check, adjust.

While that chat is open, the task is **locked**. Nothing moves it and nothing
races it — `retry`, `skip`, `approve` and every other action are refused until
the chat is closed, even between turns, and `cancel` is the one action that
still works. Closing the chat changes no file and no branch, so you read the
diff and then decide what the task does next. A later stop can have a new chat,
and the closed ones stay listed on the task as its history. On a task that runs
in a container, the chat's turns run in that container too. The conversation's
tokens and cost stay on the chat rather than counting toward the task's
`max_task_cost_usd`. Open one with
[`vincent task chat`](reference/cli.md#vincent-task-chat) or
`POST /v1/tasks/{id}/chat`, close it with
[`vincent chat close`](reference/cli.md#vincent-chat-close), or do both from the
TUI — see [Task lifecycle](reference/task-lifecycle.md#chatting-with-a-stopped-task).

Chats never appear on the task board and never enter the scheduler. A turn
starts the moment you send it, bounded only by its own
[`max_parallel_chats`](reference/configuration.md#max_parallel_chats) cap — over
that it is refused immediately rather than queued behind batch work, which is
the wait a chat exists to avoid.

A chat can also tell you **which skills its agent would load** in its own
worktree, and the exact text that invokes one —
[`vincent chat skills`](reference/cli.md#vincent-chat-skills) or
`GET /v1/chats/{id}/skills`. The list is the agent CLI's own, asked for rather
than guessed at: an agent that cannot report one says so instead. In the chat
workspace it is a key away: **`tab` opens the list above the composer**, type
to filter it, and the row you take is written into your message as the exact
invocation the agent named — with whatever you had already typed becoming its
arguments. Browsing never touches the draft, so `esc` leaves your message
exactly as you wrote it. **The same list opens by itself** when your message
starts typing the agent's own invocation syntax, so writing `/name` and
picking from a list are one gesture rather than two. Typing `@` and a
character lists the **files** that chat's next turn could be pointed at
instead, and the row you take is written into the message as the exact text
that mentions that file — the agent's own quoting included
([guide](guides/tui.md#chat-workspace)).

A message can also **mention vincent's own objects** — `#issue-12`,
`#task-40`, `#pr-7` — and a **range of a file's lines**, `@path#L20-45`. The
daemon puts a short, bounded block for each in front of your message when the
turn starts, on every agent alike, and keeps that block on the turn so the
transcript and an export show what the agent actually saw. A mention that does
not resolve stays prose; the message is never refused for one
([API](reference/api.md#mentions)).

Drive one from the TUI's own **chats board and chat workspace**
([guide](guides/tui.md#chats)), from
[`vincent chat`](reference/cli.md#vincent-chat), or over the
[`/v1/chats` routes](reference/api.md#chats). A chat turn is bounded by the same
`agent_timeout` and `input_timeout` a workflow step is, so a conversation
nobody comes back to gives its slot up rather than holding it forever. No chat
route is exposed as an MCP tool.

## Express the workflow the work needs

Workflows are reusable YAML files that reload when saved and can travel with a
repository under `.vincent/workflows/`. Strict validation catches unknown
fields and invalid combinations before a task starts.

Three step types perform work or wait for a person:

- `agent` runs Claude Code, Codex, Cursor, or GitHub Copilot with a rendered prompt.
- `command` runs a deterministic shell command in the task worktree.
- `manual` creates an explicit approval gate.

Six structural types compose those steps:

- `parallel` runs independent sub-steps concurrently in one worktree.
- `fan_out` creates child tasks with isolated branches and merges their results.
- `condition` ends a sequence early when a rendered condition is true.
- `loop` repeats a body by count or over a discovered list.
- `break` exits a loop cleanly.
- `include` reuses another workflow inside the current one.

Prompts, commands, checks, and instructions use Go templates. A step can read
task and project data, declared task fields, loop context, and earlier step
results. Workflows can declare ordered inputs with labels, descriptions,
required flags, types, defaults, and validation patterns — including `enum`
fields whose values are published as a list, so the TUI offers a picker rather
than a text box. The TUI renders them before the task is submitted, while
additional ad hoc fields remain available.

![New task on a workflow that declares five fields, with a multiple-choice
enum's list open](assets/tui-new-task-fields.png)

The [workflow guide](guides/workflows.md) explains the patterns, and the
[workflow schema](reference/workflow-schema.md) lists every field.

## Verify outcomes and recover cleanly

An agent saying “done” is not the success condition. Agent and command steps
can carry a `check` command, and the step advances only when both its body and
its check succeed. A retry receives the actual failure, so the next attempt can
correct the work rather than guess what happened.

Timeouts are enforced, retry counts are bounded, and exhausted steps become
`blocked` instead of being silently skipped. From there a person can retry,
edit the step for this task and retry, skip it, or cancel the task.

Spend can be bounded as well. `max_task_cost_usd` blocks a task with
`cost_limit` once its cost across every attempt passes a ceiling you set. It is
off by default, it counts one task at a time, and it only sees the agents that
report cost at all. `max_tree_cost_usd` is the same kind of ceiling for a whole
fan-out tree: the parent and every lane below it share one budget, and the task
whose attempt crosses it blocks with `tree_cost_limit`. A parent's detail shows
what its lanes have spent.

When the problem is in the worktree rather than in the step, a blocked task can
also be **repaired**: one throwaway agent, prompted by you and handed the
blocked step's failure context, runs in that task's existing worktree and
branch. It changes files and nothing else — the task returns to `blocked` at the
same step with the same reason, so you read the diff and then decide. The repair
is recorded as its own step run with its own transcript and cost, and does not
consume the blocked step's retries. When the fix needs more than one prompt,
[chat with the stopped task](#talk-to-an-agent-without-a-workflow) instead: a
whole conversation in the same worktree, with the task held still until you
close it.

A finished task keeps its worktree, its branch and its commits until it is
archived — by you, by the daemon once it has sat finished for
[12 hours](reference/task-lifecycle.md#finished-tasks-archive-after-a-while),
or, for a task of an issue, when the issue closes and the daemon
[archives it](reference/task-lifecycle.md#closed-issues-archive-their-tasks).
That window is where the last mile of real work lives — a branch that
needs rebasing onto a `main` that moved, one more commit a review asked for, a
stray file to drop. A **follow-up run** does that work inside vincent: give a
`done` or `aborted` task an agent prompt, a shell command, or the name of a
workflow, and it runs on that task's own branch in that task's own worktree,
recorded in its own ledger with a transcript and cost accounting. It is
repeatable, and it never changes the task's verdict — a done task comes back
`done` and an aborted one comes back `aborted`. It was the first human action to
get a command line, because "rebase these six finished branches" is a batch;
every other one — approve, reject, retry, repair, skip, pause, resume, answer,
archive — is a subcommand now too, so a board full of blocked tasks can be
cleared from a shell loop.

Archiving keeps the history. **Archived boards** — one for tasks, one for chats,
both reached from the command palette — are where it is read back: the live
boards you already know, listing what is archived instead of what is running —
the archived tasks board for the selected project —
newest-archived first, in pages and inside a date window. Opening a row from
there opens its full workspace, read-only because an archived task offers no
actions rather than because a flag says so. It is also the one place anything is
**permanently deleted**: `D` (or `vincent task delete` / `vincent chat delete`)
removes the row, its attempts and its transcripts for good, optionally with its
branch — never a branch carrying commits past its base, which stays vincent's
standing rule wherever it is asked. A delete refuses rather than cascading:
a fan-out parent whose lanes still exist, or a task a handed-off chat points
at, is named as what is holding on. When something vincent cannot resolve keeps a
row from being archived or deleted, such as a git error, a **force delete**
removes it anyway, from any state but a live process, with its worktree
cleaned as far as possible and its branch kept. The TUI offers it when the
archive fails; `--force` does it from the command line.

Every state transition is persisted before execution. If the daemon dies
mid-step, restart recovery finalizes the interrupted attempt, verifies and
stops orphan processes, and reruns the step without charging it as a failed
retry. Every attempt also keeps a durable JSONL transcript.

When Claude Code reports a usage limit, vincent treats it as a temporary wait
instead of a failure: the task returns to the queue without consuming a retry or
slot, shows its next admission time, and starts again when the window reopens.
The other tasks on that agent wait for the same window too, without starting a
process just to hit the limit again.
`usage_limit_auto_continue` decides whether that happens unattended — wait
always, wait only when the CLI actually named a reset time, or stop and tell
you. Stopping costs nothing: the attempt still consumes no retry, so a retry
once the window reopens starts with a full budget.

A step that fails on something transient can borrow the same wait. Give it
`retry_backoff: 30s` and its retry is paced rather than immediate: the task
returns to the queue, gives up its slot so other work carries on, shows when it
will resume, and re-runs the step by itself. Unlike a usage limit the attempt
still counts against `max_retries` — the wait decides when a retry happens, not
whether there is one.

## Keep people in the loop

Human oversight is part of the workflow instead of an informal terminal habit:

- Add `manual` steps before publishing, merging, deployment, or any other
  irreversible boundary.
- Review the task's file-grouped git diff before approving it.
- Answer a supported agent's structured question while its session remains
  alive, or require that capability when the workflow depends on it.
- Pause active work at a step boundary, change task priority, and recover a
  blocked step without discarding its branch or transcript.
- Send a one-off repair agent into a blocked task's worktree when the fix is a
  file change, and still decide yourself whether the step then re-runs.
- Follow a finished task up with one more agent run, shell command or workflow
  in its existing worktree, as many times as it takes, before archiving it.
- Use bulk selection to act on several eligible tasks while refusals remain
  selected for follow-up.
- Let a long-running step say what it is doing: `vincent status "<message>"`
  from inside an agent or command step reports a line that shows live on the
  board and stays on the finished attempt as the step's own account of how it
  went. It is opt-in per workflow — vincent never asks an agent for it.

- **Be told when you are needed, with nothing open.** Point `notify.command` at
  a script and the daemon runs it whenever a task enters a state you listed —
  `blocked`, `awaiting_gate`, `awaiting_input`, `done` — writing a JSON envelope
  with the task, the transition, the reason and the agent's question to its
  standard input. `notify.chat_on` does the same for chats: a chat asking you
  something, or a turn ending done or failed. It composes with whatever you already use:
  `terminal-notifier`, `notify-send`, `msg`, a Slack `curl`, a file drop. That
  is the point of walking away: the daemon is designed to run with no client
  attached, and this is how it says it needs you. See
  [`notify`](reference/configuration.md#notify).

The daemon computes the actions valid in each state and sends that list to
every client, so the TUI, CLI, and API agree on what can happen next. See the
[task lifecycle](reference/task-lifecycle.md) for the complete model.

## Operate from a purpose-built TUI

Running `vincent` opens a Bubble Tea interface for active agent workloads,
built around the three questions you ask of work you are not watching
([Monitoring in three questions](guides/tui.md#monitoring-in-three-questions)
walks each one):

- **What is happening now?** The board says it per row, and a task's Overview
  names the step and attempt it is on while a line under the header follows
  what it is doing; the Output tab says whether it is following the live tail.
- **Where and why did it fail?** One key jumps to the task that needs you and
  another narrows the board to them; its Overview is a failure card with the
  reason, the failing attempt's evidence and the actions that answer it.
- **What did it deliver?** A finished task's Overview is an outcome card — the
  result, changes, commits and pull request — one key from the diff, the pull
  request and the output the result came from.

In detail:

- A filterable task board for the selected project, grouped by the vincent
  issue each task was started from (tasks from no issue share one `no issue`
  group; `g` switches to grouping by workflow, or to a flat list), shows
  state, current step, elapsed time,
  reported cost, the step's own status message, and a `⇡#123` marker on a task
  with a pull request. The status is kept at 120 columns, and a column no task
  has anything to say in (a cost no agent reported, a status nobody set) is
  left out.
  Switching project swaps its rows in place. Tasks waiting on you in other
  projects are counted in the app header's `(! N elsewhere)` badge on every
  screen — chats waiting on you count too — the bell rings for every project
  while the terminal is in the background, and `!` crosses into the next
  project that has one once the selected project has none left. The header's
  slot count is the project's own beside the daemon's,
  `2 running · cap 3 · daemon 5/8`. Groups fold away, per project, and a folded one still carries its
  task count and its needs-attention badge. The board is calm when nothing needs you: no
  zero-attention clause, one `agents ✓` for every healthy agent, no header for
  a grouping level every task shares, and the action keys in the footer only.
  One key narrows it to what needs you, including a fan-out whose lane does.
- Task detail is a full-screen workspace that opens on an Overview: what the
  task is doing, what it needs from you — the reason, the question or gate, and
  every action on offer with what it does, and for a blocked task a failure
  card with the evidence from the failing attempt — or how it ended, as an
  outcome card with the result, the changes, commits, pull request and cost,
  with one-key jumps
  to the output, inputs, diff or pull request that answer the next question.
  Another key walks the task's failures in the order they ran, opening each
  one's output where it failed and a blocked lane's workspace at its own.
  Output, Diff, Steps, Task Details, Step Details and Workflow tabs follow, plus
  a Pull Request tab on a task that has one linked; each tab uses the whole
  view. A breadcrumb in the header names the tasks you drilled through and the
  tab you are on, and while the task runs a line under it says what the
  running attempt is doing right now.
- Step Details answers what an attempt was actually *given*: the rendered prompt
  or shell script it was handed rather than the workflow's template, what an
  `if:` guard rendered to, which level supplied its agent, model and effort, and
  the permission mode, timeouts, shell and working directory it ran under — all
  recorded when it ran, so they still say what happened after you edit the config
  or patch the task.
- A fan-out is something you can watch. The parent's card counts its lanes and
  its Overview names the ones that need you, one key opens the lane you are pointing at and
  another opens a lane's parent, the Output pane cycles the lanes' live output,
  the Diff tab groups `lane › file` so you can see which lane wrote what, and a
  failed join names the lane, its child task and that lane's own block reason.
  The parent's own step timeline carries the fan-out for as long as its lanes
  run, annotated with what the subtree is doing — `×1 !1 ●1 ✓2` — in the same
  glyphs the board's parent row uses. An expanded lane reads `lane <id>`.
- A loop shows its newest passes as a strip of outcomes (`✓✓×✓●`) in the
  workspace header and on the Steps tab, and the header and a roomy board add
  one pip per workflow step (`✓✓●○○`).
- The Output tab and the chat workspace share one renderer, and one verbosity
  level. Assistant prose is rendered as Markdown — headings, lists, blockquotes,
  inline and fenced code, rules, tables, links and images become terminal
  structure instead of literal syntax — while reasoning, tool calls, command
  output and errors stay literal behind their own gutter marks. A table is laid
  out to the pane and degrades to stacked `column: value` records rather than
  being clipped; a link's destination is printed in a numbered reference list,
  becomes a terminal hyperlink only for sanitized http(s) links when you opt in
  with `tui.hyperlinks`, and is opened by vincent only when you pick it from a
  link picker that shows the whole destination first and opens nothing but
  `http` and `https`; a fenced block shows its
  language and is tinted with styling only. Every marker is a glyph rather than
  a colour, so a monochrome terminal keeps every distinction, and the
  transcript on disk keeps the agent's exact bytes. One key swaps the rendered
  view for the stored Markdown when a render surprises you, and another opens a
  picker that puts a message, its plain text, or a single fenced code block on
  the clipboard — built from the source, so the pane's width is never baked
  into what you paste. Consecutive assistant records are read as one message,
  so structure that an agent split across records renders whole, and a pane you have
  scrolled away from keeps its place across a resize, a level change, the raw
  toggle and output dropping off the front of the window.
- A long chat is searched, not only scrolled. `ctrl+f` hands the keyboard to
  the conversation and searches every turn — the ones not loaded yet, and the
  tool output a level hides — with a `3/17` count, `n`/`N` between matches,
  `{`/`}` between the prompts you sent, and `enter` to expand just the tool
  call under the cursor without changing the level. Scrolled away from the
  live end, `↓ N new` counts what arrived below. `vincent chat find` asks
  the daemon the same question.
- Nothing waits in silence. While a chat turn or a step attempt is running, a
  turning glyph and an elapsed clock — `⠋ working… 14s` — say so above the chat
  composer, beside a running row on the chats board, and on the task
  workspace's attempt strip, for the whole time it runs rather than only until its first chunk
  arrives — which is what makes it useful at the `quiet` level, where a
  tool-heavy turn renders nothing new for minutes. `vincent chat send` draws the
  same indicator while it blocks, on stderr and never under `--json` or into a
  redirect. A screen with nothing running repaints no more often than it did
  before.
- Guided task creation opens on the selected project, shown read-only, and
  exposes workflow, declared fields, git and priority settings, agent
  overrides, and a final review stage.
- A project overview is the one screen that compares every registered
  project: per-project figures — attention, running against the cap, queued,
  blocked, done, open issues, live chats, issue-sync and GitHub health, last
  activity — with a totals row, and every task that needs you across all of
  them. `enter` selects a project and goes back to where you were; the same
  screen adds, edits and removes projects.
- The workflow workspace keeps navigation visible beside contextual details on
  wider terminals and falls back to a compact layout when needed.
- Workflows are authored where they are listed: structured forms create, edit
  and fork them without leaving the TUI. The forms are rendered from a schema
  the daemon serves, so a field the step you are editing cannot carry is one you
  are never offered, and saving preserves the comments and key order of the file
  you did not touch. `$EDITOR` is still one key away for anything the forms
  cannot load.
- A pull-requests screen lists what is open in the selected project on GitHub,
  with the task claiming each one, and is where a link is made or removed
  by hand. It is offered only when the selected project qualifies.
- An issues screen lays the selected project's issues — filed in vincent or
  imported from GitHub or Jira — out as a board of four lanes vincent derives from
  each issue and its tasks: open, in progress, hand-off and done, drawn as
  columns of cards with a count and a `!` badge for what waits on you, and
  `done` hidden until `s` shows it. Each row carries the issue's state,
  labels, source and the tasks it started; the screen opens one to its Markdown-rendered description, its discussion thread
  and its active tasks, and a Work tab lists every task and chat it has,
  archived and closed ones included. A form files and edits issues there, `W` writes a
  comment in `$EDITOR`, and the same screens close, reopen and delete them,
  mark finished work ready, and hand ready issues off in a form that asks for
  the workflow and the grant;
  an imported issue (GitHub or Jira) is edited like any other, and `P`
  re-pulls it from its tracker while `u` dismisses its upstream note. It is
  offered whether or not any project uses GitHub. From
  a shell, `vincent issue` lists, shows, files, edits, comments on, closes,
  reopens, re-pulls and deletes them, and marks an issue's finished work ready (or not)
  to hand off.

  ![The issues board on platform-infra with all four lanes shown: open,
  in progress with a `!` for a blocked task, hand-off for finished work with
  each card's delivery and its handoff marker (`claimed (H1)`, `waiting`),
  and done for issues closed as completed](assets/tui-issues.png)
- The workflow graph visualizes parallel groups, fan-out lanes and merges,
  the `needs:` edges between lanes and the waves they run in, conditions,
  loops, guards, checks, and nested includes — and, on a task's own Workflow
  tab, what each step of that task did on it, live. `enter` opens any node in
  full: its prompt or `run:` body, and the values it inherits from the file's
  `defaults` block.
- Keys are yours to move. `tui.keys` in `config.yaml` rebinds an operation —
  refresh, approve, the palette, quit and the rest of the shared vocabulary —
  on every screen that has it, and the footer, the palette and `?` show the key
  in force. The daemon checks a keymap against the same rules the shipped keys
  obey and refuses one that would give a key two meanings or take a key a text
  field types, so a rebinding never breaks a screen you did not look at.

The screenshots in the main [README](../README.md#tui-tour) are real renders
using representative workloads. [Using the TUI](guides/tui.md) documents every
view and key.

## Bring the agent you already use

Vincent invokes locally installed and authenticated CLIs; it stores no agent
API keys or login credentials.

| Agent | What vincent integrates |
|---|---|
| Claude Code | Model and effort discovery, usage and cost reporting, restricted mode, mid-run questions, and the fullest account of its own run — the working directory and tool set it was given, its duration, turns, cache split and refused tool calls, the lines each edit changed with its hunks at `verbose`, and its subagents' work nested in the output pane rather than read as its own. Its remaining usage quota reaches vincent when you let it draw your status line |
| Codex | Headless execution, restricted mode, session resume so it can hold a chat, its remaining usage quota answered on request over its app-server, and its running to-do list, command output and full token usage in the output pane; no mid-run input or cost reported by the CLI |
| Cursor | Headless execution and model discovery, and the working directory, duration and cache split of its run in the output pane; reasoning effort is part of the model id, restricted mode is unavailable on Windows, and it has no usage-quota surface to report from |
| GitHub Copilot | Headless execution, restricted mode on every OS (with no shell), session resume so it can hold a chat, reasoning effort probed from its help, and its subagents, thinking, command output and edit patches in the output pane; no mid-run questions, skill listing or invocation, `@` expansion, cost (it spends premium requests, which are not dollars), login probe, or usage-quota report |

Agent, model, effort, and permission settings resolve from step to task override
to workflow default to adapter default. The TUI shows which level won, and free
text remains available when a newly released model is not in a catalog yet.
Read [Agent CLIs](guides/agents.md) for installation and capability details.

## Run steps in a container

Point `container.image` at an image you already have and a task's step processes
run inside one container, created with the task's worktree and removed with it.
What that confines is the filesystem outside the worktree and the project
repository, the shell, and the tooling the image carries. Leave the key empty,
which is the default, and nothing changes: every step runs on the host exactly
as before.

That covers **agent steps, command steps and every `check:`**. The agent CLI
runs inside the container, and its transcript, token and cost records and exit
code are the same as on the host. Its `~/.claude`, `~/.codex`, `~/.cursor` and
`~/.copilot` are mounted in by default so it can log in, and vincent's own tools still reach
it. Chats keep running on the host, except a chat opened on a containerized
task, whose turns run in that task's container.

The image is yours and must already carry your agent CLI and `git` — vincent
builds, publishes and bundles nothing. The CLI is found on the image's `PATH`,
so the host does not need it installed. The repository and the worktree are
mounted at their own absolute paths, so a path means the same thing inside and
out and workflow templates need no translation. A workflow can pin its own image
in `defaults.container:`.

macOS and Linux hosts only, and the container is a filesystem boundary rather
than a network or credential one — outbound traffic is open by default, and
`mount_agent_config`, on by default, puts your agent's credentials inside it.
On macOS, claude keeps its login in the Keychain, so a containerized claude
step needs `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_API_KEY` in
`environment`. Read
[the security model](security-model.md) for what that means and
[`container`](reference/configuration.md#container) for the knobs.

## Script and integrate it

The TUI, command-line subcommands, and external integrations all use the same
localhost API.

- Every subcommand supports `--json` for machine-readable output.
- Stable exit codes distinguish a rejected request from an unavailable daemon.
- REST endpoints cover projects, workflows, tasks, actions, output, diffs, and
  commits.
- Creating a task takes an optional idempotency key, so a create that loses its
  response can be re-sent without making a second task.
- Server-sent events provide durable state replay and live per-task output.
- `vincent workflow validate` works without a daemon or installed agent CLI, so
  it fits pre-commit hooks and CI. `vincent workflow render` belongs there too:
  it executes a workflow's templates against a preview context, so a reference
  no task would satisfy is caught before a task is created.
- `vincent task diff` prints a task's change as a patch that pipes straight
  into `git apply`, split into one section per fan-out lane with `--by lane`,
  or as a per-file table of added and removed lines with `--stat`.
- `vincent task commits` lists the commits a task made on its branch, lane
  merges marked, and keeps working after the task is archived.
- `vincent agents` shows each agent CLI's version, whether vincent has tested
  that build, whether you are logged in, and its usage quota, and exits 0
  whatever the adapters' health so a script can read it.

Start with [Scripting vincent](guides/scripting.md), then use the complete
[HTTP API reference](reference/api.md) when you need direct integration.

## Let an AI agent drive it

The daemon serves the Model Context Protocol on the same loopback listener,
behind the same bearer token, so any MCP client gets the whole API as tools —
with discovery, argument schemas and typed errors rather than hand-rolled curl.

- The tool surface is the route table, minus the routes an agent has no
  business calling: stopping, backing up, garbage-collecting, repairing or
  reconfiguring the daemon, editing its workflows or triggers, opening a pull
  request, reporting a quota reading, deleting anything permanently, and
  driving a chat. The configuration route is also the only tool whose body
  differs from its route's:
  `config_get` masks `environment.set`'s values and `notify.command`'s argv,
  because a tool result lands in the model's context and in the transcript.
- One bounded `task_wait` call blocks until a task is done, aborted, archived,
  or waiting on a human — with a hard ceiling, so a call cannot hang. Step
  transitions stream as progress notifications, and the result is complete
  without them.
- **Your own agent steps get the same tools by default.** A step can file
  follow-up work, read a sibling lane's transcript, or answer a gate, with
  nothing to configure. `mcp.wire_steps: false` turns it off.
- A chain of tasks created this way is bounded by `mcp.max_depth` and
  `mcp.max_tasks`, because a step's agent can create a task whose step runs an
  agent that creates a task.

See [Driving vincent from an agent](guides/mcp.md).

## Start from an issue

A task starts from an issue where the issue is on screen: `a` on the issues
list or on one issue's screen opens the new-task form seeded with it. A
read-only source row names the issue — its state, its source reference
(`owner/repo#N` or `PROJ-12`) when it was imported, and how many tasks it has already started — and the
form fills in the title, the body, and any declared `fields:` named exactly
`issue`, `github_issue`, `labels`, `assignee`, `milestone`, or `kind`. Every
value lands in an ordinary editable row, so a guess can be corrected or cleared
before the task exists. Switching the workflow re-applies the prefill to the
rows you have not typed in. The new-task form itself has no issue picker, and a
plain `n` makes no GitHub call. The issue's screen then lists every task it
started, and the task names its issue on its Overview.

The tasks of one issue share one main line of work: the first one's branch
becomes the issue's main branch, and each later task continues in that
worktree, queued behind the one holding it rather than refused. Work that
should not wait runs as a side task, in its own worktree cut from the main
branch, and merges back when it is done — a conflict either blocks for you or
goes to an agent first. A chat can work that line too: `vincent chat start
--issue` opens one in the issue's main worktree, and hands off into the next
main task. When the issue closes, the daemon archives its finished tasks once
nothing on the issue is still working. It never forces a dirty worktree, and
[`archive_tasks_on_issue_close: false`](reference/configuration.md#archive_tasks_on_issue_close)
turns it off. [Working an issue](guides/issues.md) tells the whole
story, and [Handing work off](guides/handoff.md) what happens once the work
is done.

![An issue imported from acme/web#142: its lane, its labels, its Markdown
description, the two comments copied from GitHub, the Main worktree section
naming the task that holds it, waiting at its gate, and the Source section
naming the GitHub issue and its URL](assets/tui-issue.png)

On a project whose `origin` remote points at github.com, vincent imports the
repository's issues into the project's own [issues](#operate-from-a-purpose-built-tui) on every
reconciler tick, and `vincent issue sync` asks for one now. A project's
[issue source](reference/cli.md#issue-source-flags) is a setting of its own:
bound to `none` or `jira`, it imports nothing from GitHub, and its pull
requests are still linked. Bound to `jira`, it imports the open issues of one
or more Jira Cloud projects on a site instead, each narrowed by its own
optional JQL, on [`jira.poll_interval`](reference/configuration.md#jira),
and [`vincent jira status`](reference/cli.md#vincent-jira-status) checks the binding —
[Jira issue sync](guides/jira.md) tells the whole story. A GitHub issue
reaches a task the way any issue does: create the task from the imported issue
with `vincent task add --issue ID`, `issue_id` over the API, or `issue:` in a
[trigger](guides/triggers.md). A script that holds only the GitHub number finds
the id with `vincent issue ls --project P --github N`.

An imported issue is vincent's own from the moment it arrives: a snapshot of
its title, description, labels, state and thread that you and your agents
edit, close, reopen and comment on freely, and that is **never written back**
to GitHub or Jira. The sync keeps watching it, and when the tracker closes,
reopens or edits it, the issue gets an
[upstream note](guides/issues.md#imported-issues) — the `!` badge, an
`upstream` line on its page, an `upstream_changed` trigger event — rather
than a change. Dismiss the note, close the issue yourself, or re-pull to take
the tracker's title, description, labels and new comments
(`vincent issue refresh`, `P` in the TUI).

Creating from an imported issue fills in the title — prefixed `#N`, so the
board row says which issue it is — the body plus a `GitHub issue #N: <url>`
link line, and any declared `fields:` named exactly `issue`, `github_issue`,
`labels`, `assignee`, `milestone` or `kind`. A declared `issue` field gets the
vincent issue id and `github_issue` the GitHub **number**, validated at
creation, so a workflow that hands the number to `gh` reads
`{% raw %}{{ index .Task.Fields "github_issue" }}{% endraw %}`. A Jira issue
prefills the title `PROJ-12 <title>` and a `Jira issue PROJ-12: <url>` link
line instead, and has no number, so `github_issue`, `assignee` and
`milestone` stay GitHub-only. Every explicit value wins over what the issue
would have filled in.

Templates receive the issue as `.Issue` — the vincent id, title, body, state,
labels, author, assignee, milestone, and the provider reference in
`.Issue.Source`, whose `Key` is a Jira issue's `PROJ-12` (also exported as
`VINCENT_ISSUE_KEY`) — zero-valued when nothing is linked, so
`{% raw %}{{ if .Issue.Number }}{% endraw %}` lets one workflow serve both. The
issue is stored on the task at creation, so runs stay reproducible and no step
render touches the network. Fan-out lanes inherit their parent's issue. Command,
check and agent steps also get that snapshot as a file named by
`VINCENT_ISSUE_FILE`, shaped like `gh issue view --json` output, so a step
reads the issue with `jq` instead of fetching it.

Tasks created from GitHub issues before vincent had its own issues were linked
to backfilled issues on upgrade, and the first sync adopts those from GitHub.
`vincent github issues` still lists a repository's issues as a remote browse,
without creating anything.

Vincent stores no credential: it prefers your existing `gh` CLI and falls back to
`GITHUB_TOKEN`/`GH_TOKEN` from the daemon's environment. For Jira it reads an
account e-mail and API token from the environment variables named by
[`jira.user_env` and `jira.token_env`](reference/configuration.md#jira)
(`JIRA_USER` and `JIRA_API_TOKEN` by default), and stores neither. Issue
sync only reads: nothing about an issue is ever written to GitHub or Jira,
so a read-only Jira account is enough. vincent writes to GitHub only when you
ask it to open a task's pull request or act on one,
[below](#open-a-pull-request), or a [handoff](guides/handoff.md) you
[granted](guides/handoff.md#grants-letting-a-handoff-write-to-github-or-jira)
does. When GitHub is unavailable, `vincent doctor`
reports why and everything else is unaffected. Set `github.enabled: false` in
`config.yaml` to switch it off entirely, and `jira.enabled: false` for Jira.

See the [CLI reference](reference/cli.md#vincent-issue-ls), the
[configuration reference](reference/configuration.md), and the
[workflow schema](reference/workflow-schema.md) for `.Issue`.

## Start work from an event

A trigger is a file under `{config_dir}/triggers/` that turns an outside event
into vincent work, so a labelled issue, a review request, a red CI build or a
weekday morning can start a task without you opening the TUI. It reads events
from one of six sources: a project's own issues, local or imported, a command
the daemon polls, a project's GitHub issues (deprecated in favour of the
first), its pull requests, a signed push to `POST /v1/triggers/{id}/events`,
or a schedule — a cron expression or a fixed interval, in the zone you name.
`match:`, `if:` and `allowed_actors` filter them, a `dedupe_key` makes each
event fire once, and `limits.max_per_hour` caps the rate. `overrun:` decides
what happens when the group a `concurrency_key:` names still has unfinished
work: fire anyway, skip the event, cancel what is running, or hold it until
the group empties.

A trigger that fires can create a task, start a [handoff](guides/handoff.md)
over the issues ready to hand off, follow up a finished one, retry a blocked one, or cancel one,
finding the task by its branch. By default it only
**proposes**: the task lands `paused` with its agent steps restricted, and you
start it with `resume`.

Triggers are off twice: a file needs its own `enabled: true` and
`triggers.enabled` in `config.yaml`. Turning one on seeds it, so events that
already existed never fire — and a schedule anchors its clock then, so the
first occurrence it fires is one that falls after your keypress. Every event
judged is recorded in a delivery ledger. `vincent trigger test` and the live
poll show what a trigger would do without writing anything. The TUI's triggers
view, opened from the command palette, creates, edits and enables them and
shows each one's ledger.

An agent can write triggers for you, and cannot switch one on. The
`create-trigger` built-in writes a new trigger for a project, and
`update-triggers` proposes improvements to a project's existing triggers for you
to approve. Both install through `vincent trigger apply`, which refuses
`enabled: true`, `on_fire: create`, `permission: workflow` and a wider handoff
`grant` on any file it did not already hold them on. The published `vincent-triggers` skill teaches the
same to an agent you talk to directly, and `vincent trigger validate` checks a
file with no daemon running.

See [Event triggers](guides/triggers.md) and the
[security model](security-model.md#event-triggers-let-someone-else-start-an-agent).

## Link a task to its pull request

Once a workflow has pushed a task's branch and a pull request has been opened
from it, vincent finds it. Every
[`github.poll_interval`](reference/configuration.md#github) — 5 minutes by
default — the daemon lists each GitHub-based project's **open** pull requests
and links the ones whose head branch is a task's own branch. It never overwrites
a link you made by hand, and a link you removed is never re-applied.

The TUI's pull-requests screen shows the selected project's listing and
carries the two linking actions — link a pull request the head-branch
rule missed, unlink one it got wrong — and a task's own workspace shows its
pull request beside its branch, on a **Pull Request** tab that adds one row per
CI check on its head commit and carries a second copy of unlink.

![A task's Pull Request tab: the linked pull request's facts, and one row per
check on its head commit, the failed build selected](assets/tui-task-pull.png)

`vincent github prs --project ID` prints one project's open pull requests with
the task each one belongs to, and `vincent github pr link`, `pr unlink`,
`pr show` and `pr checks` link, unlink, read and list the checks of one task's
pull request without the TUI. Only the *link* is stored: a pull request's title,
state, draft and merged status — and every check on it — are re-read every time
they are shown, which is what lets a task still name a pull request that has
since merged and dropped off the open listing.

## Open a pull request

A task with a branch and no pull request can get one without leaving vincent.
Press `P` in the task workspace — or `P` on the pull-requests screen, which
offers a picker of every task that has a branch and no pull request — and a form
opens with the title, the body and a **draft / ready** toggle, all editable
first. The body is prefilled from the task's description, plus `Closes #N` when
the task came from an issue. `ctrl+s` pushes the branch to `origin` and opens
the pull request; the link appears immediately.
`vincent github pr create --task ID --title TITLE [--draft]` does the same
thing without the TUI.

Opening one is a write to GitHub, and so are the five things you can then do to
a task's linked pull request from its Pull Request tab or the CLI — merge,
close, reopen, comment, and re-run failed Actions jobs (see the
[task workspace](guides/tui.md#task-detail) and
[`vincent github pr merge`](reference/cli.md#vincent-github-pr-merge)). Each
happens only when you ask for it — on the tab, each asks first — and
[`github.enabled`](reference/configuration.md#github) turns every one of them
off along with every read. Agents cannot reach them — none is an MCP tool, and a
workflow step's `vincent github pr` is refused — unless you started a handoff
with a [grant](reference/api.md#handoffs) naming the write; an agent that wants
a pull request runs `git push` and `gh pr create` in its own worktree, as it
always could.

Two things it will not do. It **never force-pushes** — a diverged, protected or
rejected push creates no pull request and changes nothing on the remote, because
your branch may hold commits nobody has pushed and throwing them away quietly is
not vincent's call. And it pushes **committed work only**: anything uncommitted
in the task's worktree is not in the pull request, which the form says before
you confirm.

If there is no credential with write scope, or GitHub refuses the create, the
branch is still pushed and vincent falls back to opening GitHub's own "open a
pull request" page in your browser — the same hand-off it always did, except
that the branch behind it now exists.

## Run a pull request

The other direction: turn a pull request into a task. Press `a` on the
pull-requests screen, or run
`vincent task add --project ID --github-pull N`. The new-task form opens
prefilled with the pull request's title and body, editable like any other draft,
and the task that comes out runs **on that pull request's head branch** — its
worktree is that branch checked out with an upstream, so when a workflow pushes,
the work lands on the pull request. Addressing review, fixing CI and extending
somebody's branch stop being out-of-band git.

`s` cycles the listing between open, closed and all, so a merged pull request you
want to redo is reachable. A workflow field declared `pull` receives the number,
which is how a `run:` step acts on the pull request. A fork works too: its head
is fetched and checked out on `vincent/pr-N`, never on the fork's branch name, so
a fork opened from its `master` cannot move yours, and vincent says up front that
nothing can be pushed back to it.

Two branch rules follow from the task not owning its branch. If you already have
that branch locally, vincent fast-forwards it, and refuses rather than discarding
anything when it has diverged or is checked out somewhere else. And archiving
such a task never deletes the branch — local or remote — because vincent did not
cut it.

This is one of two things vincent does on the network without being asked — the
other is the release check under [Run it on your platform](#run-it-on-your-platform)
— and it has its own switch: `github.poll_interval: 0` stops the background
listing and leaves everything else working on demand. It fires only for projects
whose `origin` is a github.com repository, so a daemon with no such project never
makes it. It writes nothing to GitHub either: the reconciler only reads, and the
writes vincent makes there happen when you ask for them, never on a tick.

See the [pull-requests screen](guides/tui.md#pull-requests), the
[CLI reference](reference/cli.md#vincent-github-prs) and the
[API reference](reference/api.md#github-pull-requests).

## Diagnose and maintain it

`vincent doctor` produces one report covering paths, configuration, daemon
health, the recent log tail, the database's footprint, row counts and integrity,
agent availability, login state and whether the installed CLI build is one
vincent has been tested against, the GitHub and Jira integrations, whether the
[workflow- and trigger-authoring skills](reference/cli.md#vincent-skills) are
installed and current for your agents, whether a newer vincent
has been released and whether the running daemon is older than the binary you
just ran, disk use, worktrees, task counts, and the finished tasks of closed
issues the auto-archive left on the board, with every reason holding each. It supports JSON output for bug
reports and automation, while `--fix` can reclaim orphans and compact the
database when it is safe to do so.

`vincent daemon logs` and `vincent task transcript` put the two artifacts a
failure is diagnosed from on the command line, so neither needs the TUI. The log
command reads `{data_dir}/logs/daemon.log` **from disk and never contacts the
daemon**, so it still answers when the daemon is the thing that is broken; `-f`
follows it. The transcript command prints one attempt's complete record — the
file `vincent task show` only names — rendered as text for a person, as NDJSON
for `jq`, or as the agent's own dialect byte for byte, with `-f` following an
attempt while it is still running; `vincent chat transcript` does the same for
a chat's turn. `vincent task show <id> --step RUN` prints
what that attempt was *given* — the Step Details tab as text — and `task show`
names a queued task's hold and when it lifts.

`config.yaml` is editable without leaving vincent. `vincent config get` prints
every key in effect and `vincent config set` changes one; the TUI's daemon view
edits the same keys in a typed form. Both go through the daemon, which owns the
file: it validates the whole candidate before writing anything, edits your key
in place so comments and key order survive, and applies the result before it
answers — so a change is in force with nothing to restart, `listen` excepted.
An invalid value leaves the file untouched.

`vincent gc` focuses on orphaned worktrees and transcripts. It supports a dry
run, refuses to remove dirty or unknown work without an explicit force, and
never deletes a branch or anything outside vincent's data roots. The daemon
also reports orphaned paths at startup.

`vincent daemon backup` writes one `.tar.gz` holding a consistent copy of the
database, every transcript, your `config.yaml` and your global workflows. The
daemon takes the copy with SQLite's own `VACUUM INTO`, so it can be taken
**while tasks are running** — unlike copying `vincent.db` by hand, which under
WAL is missing whatever has not been checkpointed. `vincent daemon restore` is
the reverse, runs against a stopped daemon, and deletes nothing: a destination
that already holds state needs `--force`, which moves the old state aside as
`<name>.bak-<timestamp>`.
`vincent task import` brings **one** archived task back out of a backup into
the running daemon — its record, its attempts and its transcripts, under its
original id — which is how a permanent delete is undone without rolling back
everything else.

The daemon can take the same archive **on a schedule**. Set `backup.interval`
(at least `1h`) and it writes one into `backup.dir` — `{data_dir}/backups` by
default — keeping the newest `backup.keep` of its own archives and never
touching one you took by hand. The schedule counts from the newest archive on
disk, so a restart does not reset it and an overdue backup runs as soon as the
daemon starts. A failed backup is a problem in `vincent doctor`, which exits
`1` until the next one succeeds. The default directory is on the database's
disk, so it guards against corruption and mistakes rather than a lost disk;
point `backup.dir` at another disk for that.

See [Troubleshooting](guides/troubleshooting.md) for the diagnostic workflow,
[Files](reference/files.md#backup-and-restore) for what an archive holds and
what it leaves out, and the [CLI reference](reference/cli.md) for exact flags
and exit codes.

## Run it on your platform

Vincent is one self-contained Go binary with no runtime, CGO dependency, or
external database. Releases cover Windows, macOS, and Linux, and are published
as archives plus platform-friendly packages:

- Homebrew or a universal installer package on macOS
- Scoop on Windows (WinGet submitted, pending Microsoft review)
- deb and rpm packages on Linux
- mise or release archives on all platforms

The daemon asks GitHub once a day whether a newer **stable** release exists and
`vincent doctor` shows the answer; `vincent update --check` asks on demand, and
`vincent update` applies one — verifying the download, and never touching a
binary a package manager owns. `vincent update --master` installs the newest
build of the `master` branch instead, which CI builds, signs and publishes on
every push and which is verified the same way. The check is an opt-out
([`update.check: false`](reference/configuration.md#update)); applying is always
something you run.

Release archives are checksummed, the checksum manifest is signed with cosign,
and builds carry GitHub attestations. There is no OS code signing on either
macOS or Windows — both are recurring certificate purchases this project has not
made — so a downloaded release meets Gatekeeper or SmartScreen once, and
[Installation](getting-started/installation.md) documents the one command that
clears it. Platform-specific
installation, service, shell, and restricted-mode differences are documented in
[Installation](getting-started/installation.md) and the
[platform guides](README.md#platforms).

## Common ways to use vincent

- **Verified feature delivery:** implement with an agent, build and test with a
  command, stop for review, then publish only after approval.
- **Converging repair loops:** run a probe, let an agent repair the result, and
  repeat until the check is green or the iteration bound is reached.
- **Parallel implementation:** fan out independent changes into child tasks and
  merge the finished branches back in a declared order.
- **Cross-agent review:** implement with one adapter and review with another.
- **Repository-specific intake:** declare ticket numbers, environment choices,
  flags, and other validated task fields directly in the workflow.
- **Repeatable maintenance:** replace prompt-heavy steps with commands where the
  operation is deterministic, reserving agent calls for reasoning and edits.

Ready to try it? Follow the [Quickstart](getting-started/quickstart.md), write
your first workflow with `vincent workflow init` (`--from` starts it from one of
the [example workflows](../examples)) or from the TUI's workflows screen, or
install the
[workflow-authoring skill](../skills/vincent-workflows/SKILL.md).
