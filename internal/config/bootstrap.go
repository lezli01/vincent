package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// defaultConfigYAML is written on first daemon start when no config.yaml
// exists (phase 1 decision). It must always parse and equal Default();
// config_test.go enforces that.
const defaultConfigYAML = `# vincent daemon configuration (spec §12.3).
# Generated with defaults on first start. Edit freely: the daemon watches this
# file and hot-reloads valid changes. Invalid edits are logged and rejected,
# and the last good configuration stays active. Changes to "listen" take
# effect on the next daemon restart.

# Address the HTTP API binds to. Loopback only. Port 0 picks an ephemeral
# port, published for clients in {data_dir}/daemon.json.
listen: 127.0.0.1:0

# Global cap on concurrently running tasks. Per-project caps are configured
# on each project.
max_parallel_tasks: 3

# Naming convention for the branch each task's worktree is cut on. It is a
# Go text/template rendered with .ID, .Slug, .Project, .Workflow and .Date;
# the result is sanitised into a legal ref. A project may override it, and
# the built-in below is what applies when neither is set. A template that
# does not compile is refused and the previous one stays in force.
#
# branch_template: "vincent/{{.ID}}-{{.Slug}}"

# Fallback step timeouts, used when a workflow step declares none. Each is
# "unlimited" or a duration like 60m.
# input_timeout bounds each wait for an answer to an agent's input request
# (awaiting_input, §7.4); on expiry the attempt fails under the retry policy.
# background_wait is how long an agent run stays open after the agent ends a
# turn on work it left running in the background — a test suite, a CI watch —
# so the work can finish and wake it. It counts against agent_timeout; when
# it lapses the run ends on the agent's last answer and the work is stopped.
# 0 ends every run at the agent's first answer.
defaults:
  agent_timeout: unlimited
  command_timeout: unlimited
  input_timeout: unlimited
  background_wait: unlimited

# Time limits for chats, apart from the defaults above, which bound tasks only.
# Each is "unlimited" or a duration like 60m. agent_timeout bounds one turn,
# input_timeout each wait for your answer, and shell_timeout one command you
# run from a chat. background_wait is the same wait as above, for a chat turn;
# there 0 ends every turn at the agent's first answer.
chat:
  agent_timeout: unlimited
  input_timeout: unlimited
  background_wait: unlimited
  shell_timeout: unlimited

# Delete a task's branch when it is archived and carries no commits past the
# base it was cut from — the branch a workflow that never writes to the
# repository leaves behind. A branch holding any commit is always kept, and a
# check git cannot answer keeps the branch too.
delete_empty_branch_on_archive: true

# Also delete that branch's upstream counterpart, when it has one. Off by
# default and honoured only when a human archives the task: a forge is shared
# with other people and the deletion cannot be undone. Nothing happens here
# unless delete_empty_branch_on_archive is also on.
delete_remote_branch_on_archive: false

# Archive a closed issue's settled tasks automatically, once nothing on the
# issue is still working. Never forces a dirty worktree and never deletes a
# remote branch; a task it cannot archive is logged and left for you.
archive_tasks_on_issue_close: true

# Archive a task that has sat finished (done or aborted) this long, whether or
# not it came from an issue. A follow-up restarts the clock. Never forces a
# dirty worktree and never deletes a remote branch; an issue's main task waits
# while anything else on its issue is still working. 0 turns it off.
archive_finished_tasks_after: 12h

# Refresh a task's base branch from its remote before the task's worktree is
# created, and start the task branch at the fetched commit rather than at
# whatever your local base happened to be. Your own checkout is never touched:
# the local branch keeps its SHA and its working tree, so "git log <base>" in
# your checkout will no longer match what tasks build on.
#
# The remote comes from the base branch's own upstream configuration, never
# from a guess at the name "origin". A branch with no upstream, a repository with no
# remote, an unreachable host and a fan_out lane based on its parent's branch
# all fall back to the local base and create the task normally.
fetch_base_branch: true

# Transcripts of archived tasks older than this many days are pruned.
transcript_retention_days: 90

# Per-attempt transcript cap. A step whose transcript passes this fails with
# transcript_limit rather than filling the disk.
transcript_max_bytes: 512MB

# Ceiling on what one task may spend, in US dollars, summed over every attempt
# of every step it runs. Past it the task blocks with cost_limit at the next
# attempt boundary, so expect to overshoot by at most one attempt; raise this
# and retry to carry on. 0 disables it, which is the default.
#
# It counts one task. Each fan_out lane is its own task and gets its own
# budget, so a tree of twenty lanes may spend twenty times this; cap the whole
# tree with max_tree_cost_usd. Only agents that report cost are counted —
# codex, cursor and copilot report none, so the cap is inert on them.
max_task_cost_usd: 0

# Ceiling on what one fan_out tree may spend, in US dollars: a root task and
# every lane below it at any depth, summed over every attempt. Past it, the
# task whose attempt crossed the line blocks with tree_cost_limit. Every task
# still working in the tree may finish one more attempt before it blocks too.
# Raise this and retry the parent to carry on. 0 disables it, which is the
# default. Where both caps are passed at once the block is cost_limit.
max_tree_cost_usd: 0

# How long a task waits before trying again after its agent reported that the
# usage quota for the window is spent, when the CLI named no reset time. When
# it does name one, that wins and this is unused. The task keeps its place in
# the queue and holds no slot while it waits.
usage_limit_recheck_interval: 15m

# What a recognized usage-limit stop does: always | reported_only | never.
# always holds the task — it returns to the queue, waits out the reset and
# consumes no retry — and is today's behaviour, so leaving this alone changes
# nothing. reported_only holds only when the CLI actually named a reset time,
# and blocks when the wait would be the estimate above — the case where
# vincent is guessing. never always blocks.
#
# Only claude reports a spent quota at all; codex, cursor and copilot recognize
# no such wording, so this key is inert on them.
usage_limit_auto_continue: always

# Daemon log verbosity: debug | info | warn | error.
log_level: info

# Record how every step was actually invoked in its transcript: resolved
# agent/model/effort, permission mode, working directory, and the full argv.
# Turn this on when a run does something you cannot explain, then paste the
# transcript. Off by default because argv includes the rendered prompt.
debug: false

# What child processes — agent steps, command steps and their checks —
# inherit from the daemon (T4.23). Resolved in one order: inherit, then
# unset, then set. Command steps layer the VINCENT_* variables and their own
# "env:" on top, so those are never affected.
#
# The default inherits everything, which is what the daemon always did
# implicitly. Pin it when a run has to be reproducible, or drop a single
# variable that breaks a CLI — on Windows, a daemon started from Git Bash
# carries MSYSTEM, which blocks every cursor tool call.
#
# Values under "set" are literal: "$" is not special and nothing is expanded.
environment:
  inherit: all          # all | none | a list of names, e.g. [PATH, HOME]
  # unset:
  #   - MSYSTEM
  # set:
  #   LANG: C.UTF-8

# Agent CLI locations. An empty path resolves the binary from PATH.
agents:
  claude:
    path: ""
  codex:
    path: ""
  # cursor resolves the "cursor-agent" binary — not "cursor", which is the
  # editor launcher (§9.7).
  cursor:
    path: ""
  # copilot resolves the standalone "copilot" CLI — not the retired
  # "gh copilot" extension (§9.9).
  copilot:
    path: ""

# How many verifications inside one "parallel" step run at once (§7.5).
# The step is done when its last lane is, and a lane that fails fails the
# step; this only bounds how many are in flight.
#
# parallel:
#   max_parallel: 4

# Bounds on "fan_out" (§7.6), which creates a task per item. max_depth is how
# many generations deep a tree may go — a lane that fans out again counts —
# and max_tasks is the total number of descendants one root may create.
# Passing either blocks the step rather than truncating the list.
#
# fan_out:
#   max_depth: 3
#   max_tasks: 64

# Ceiling on iterations of one "loop" step (§7.8). A loop that reaches it
# blocks with loop_limit, so a condition that never goes false is visible
# rather than endless.
#
# loop:
#   max_iterations: 10

# How many levels of "include" a workflow may nest (§7.9). Includes are
# spliced away when the task is created, so this bounds the splice, not the
# run.
#
# include:
#   max_depth: 5

# The MCP server the daemon serves at /mcp (§13.4), and the per-step endpoint
# an agent step is wired to. wire_steps: false stops the daemon handing agent
# steps their endpoint at all, which is how you take vincent's own tools away
# from a workflow without touching the workflow. max_depth and max_tasks bound
# the tasks an agent may create through those tools, the way fan_out's pair
# bounds a tree: a chain discovered at run time is only visible once it has
# spawned.
#
# mcp:
#   wire_steps: true
#   max_depth: 3
#   max_tasks: 32

# The GitHub integration (task 035, task 052, task 069, task 130). It applies
# only to a project whose "origin" remote is a github.com repository. For such
# a project the daemon periodically imports and refreshes its issues into
# vincent's backlog, and links tasks to their pull requests; enabled and
# poll_interval below are the two switches that stop it.
#
# It reads GitHub, and writes only when you ask it to: pressing P on a task
# pushes that task's branch to origin and opens its pull request, and a task's
# linked pull request can be merged, closed, reopened, commented on and have
# its failed checks re-run. Nothing writes on its own, from a workflow step or
# from an agent — every write is something you asked for. The
# push never forces: a diverged or rejected push creates no pull request and
# changes nothing on the remote.
#
# vincent stores no credential: it drives the "gh" CLI when it is installed
# and authenticated, and otherwise reads GITHUB_TOKEN or GH_TOKEN out of the
# environment the daemon inherited. A credential that cannot write is fine —
# vincent then falls back to opening GitHub's own new-pull-request page in
# your browser, and refuses a merge, close, reopen, comment or re-run by
# saying the credential has no write scope. Set enabled to false to stop the
# daemon talking to GitHub at all, reads and writes together.
#
# poll_interval paces GitHub issue import and pull-request linking: on each
# interval the daemon imports and refreshes each GitHub-based project's
# issues, and links a task to its pull request by matching an open pull
# request's head branch against the task's branch (task 052). It is one of
# vincent's standing background calls — the release check below is another —
# and it fires only for projects hosted on github.com: set it to 0 to stop
# both, issue import included, and keep the rest of the integration, which
# then calls GitHub only when you ask it to. "vincent issue sync" asks for an
# import now. A negative value is refused.
github:
  enabled: true
  poll_interval: 5m

# The Jira Cloud issue provider (task 142). It does nothing until a project is
# bound to a Jira site; for a bound project the daemon periodically imports
# and refreshes its Jira issues into vincent's backlog.
#
# vincent stores no Jira credential. user_env and token_env are the NAMES of
# environment variables the daemon reads the account e-mail and API token
# from, never the values themselves; a name must be letters, digits and _.
# When the daemon runs as a service without your shell's environment, set
# them under environment.set above.
#
# jira:
#   # false stops every Jira call.
#   enabled: true
#   # How often bound projects sync; 0 stops it. A negative value is refused.
#   poll_interval: 5m
#   # Variable holding the Jira account's e-mail address (a name, not a value).
#   user_env: JIRA_USER
#   # Variable holding the Jira API token (a name, not a value).
#   token_env: JIRA_API_TOKEN

# Check whether a newer vincent has been released (task 055). The daemon asks
# GitHub for the project's latest stable release once a day, caches the answer
# in memory and serves it on GET /v1/update; "vincent doctor" and "vincent
# daemon status" show it. Prereleases are never reported.
#
# It is one unauthenticated GET. Nothing identifying is sent: no token, no
# telemetry, no machine or install identifier — vincent asks GitHub a public
# question and reads the answer.
#
# Unlike the GitHub reconciler above, this one fires for every install, which
# is why it has its own switch. With check: false the daemon makes no request
# for it at all; only running "vincent update" does, and that command makes
# its own call rather than going through the daemon. poll_interval: 0 has the
# same effect and keeps the key visible.
#
# Nothing is ever downloaded or installed by the check. "vincent update"
# applies one, and only when you run it.
update:
  check: true
  poll_interval: 24h

# Take the archive "vincent daemon backup" writes on a schedule (task 115).
# Off by default: interval is the one switch, and every archive carries all
# transcripts, which can run to gigabytes. Set it to at least 1h (24h is a
# sensible start); anything shorter is refused, because each run holds the
# database for the length of the copy.
#
# interval is counted from the newest scheduled archive already in dir, so a
# restart does not reset it and an overdue backup runs right after startup. A
# failed run is retried an hour later, and shows as a problem in
# "vincent doctor" until one succeeds.
#
# keep is how many scheduled archives survive each successful run; 0 keeps
# everything. Only files named vincent-backup-<UTC timestamp>.tar.gz count or
# are ever deleted: an archive you took by hand in the same directory is left
# alone.
#
# dir "" means <data dir>/backups. That is on the same disk as the database:
# it protects against corruption and mistakes, not against losing the disk.
# Point dir at another disk for that. An archive holds this file (including
# environment.set values and notify.command) and every transcript, so do not
# point it at a folder other people can read.
#
# backup:
#   interval: 24h
#   keep: 7
#   dir: ""

# Tell someone when a task needs them, without a client attached (task 046).
# The daemon runs "command" whenever a task enters one of the states in "on",
# and writes a JSON envelope describing the transition to the command's stdin
# — task id and title, from/to, block_reason, project, workflow, step cursor,
# branch and worktree path — so a one-line script can write a message without
# calling back into the API.
#
# "command" is argv, not a shell line: nothing is expanded, quoted or split,
# and there is no shell on any platform. Both keys are needed; either alone
# loads and warns. Off by default.
#
# The states are the ones from §6, most usefully: blocked, awaiting_gate,
# awaiting_input, done. Only root tasks notify — a fan_out lane is a task row,
# and a twenty-lane tree would otherwise send twenty-one messages.
#
# "chat_on" does the same for chats, which "on" never covers (task 165): a
# chat entering awaiting_input, or a turn ending turn_done or turn_failed.
# The envelope's "kind" says "chat" rather than "task" and carries chat_id.
# turn_interrupted is not accepted: only a daemon restart causes one. The
# daemon cannot tell whether you are already looking at the chat, so it fires
# whenever the moment happens.
#
# It is fire-and-forget: at most 4 notifiers run at once, a child is killed
# after 10 seconds, failures are logged and never retried, and nothing is
# replayed for events that happened while the daemon was down.
#
# WARNING: this is arbitrary code the daemon runs as you, and its argv can
# carry a secret (a webhook URL), which is part of why this file is
# owner-only.
#
# notify:
#   on: [blocked, awaiting_gate, awaiting_input]
#   chat_on: [awaiting_input, turn_done]
#   command: ["/usr/local/bin/notify-me"]

# Event triggers start work from a system rather than from you: a trigger file
# under triggers/ beside this one polls a command or GitHub, or accepts a
# pushed event, and creates or acts on a task for each new event that passes
# its filter.
#
# Off twice by default. A trigger file does nothing until its own
# "enabled: true" AND this key are both on. Turning this on arms every enabled
# trigger with a fresh seed: events that existed before it was armed never
# fire.
#
# WARNING: with both on, a third party (someone labelling an issue, a CI job)
# causes agents to run as you. Triggered tasks are created paused and
# restricted unless a trigger file says otherwise.
#
# triggers:
#   enabled: true

# What clients render, not what the daemon does. The daemon validates these,
# hot-reloads them and serves them on GET /v1/config; the TUI reads them from
# there.
#
# group_by nests the task table under headers, outermost level first. The
# levels are issue (the vincent issue a task was started from) and workflow;
# list one, or both in either order ([issue, workflow] or [workflow, issue]),
# or use [] for one flat list of tasks. A grouped level drops its own column —
# the header already names it — and "g" cycles the grouping for the session
# without touching this file. The board shows one project at a time, so there
# is no project level.
#
# hyperlinks makes a Markdown link in the output pane clickable, as an OSC 8
# hyperlink, when its destination is a plain http or https URL. Off by default:
# nothing detects whether your terminal supports OSC 8, and one that does not
# may print the sequence. The destination stays printed under the message
# either way.
#
# keys rebinds the TUI's operations, one key each: an operation id such as
# refresh, approve, palette or quit, mapped to a key written the way the TUI
# names it (R, ctrl+e, f5). Unset, every operation keeps its shipped key. An
# override moves the operation on every screen that has it, and its old key
# stops working for it. A key that already means something else, an operation
# that is not rebindable, or a plain character on an operation that works
# while you type is refused, the way any invalid value in this file is.
#
# output.level is the verbosity the output pane opens at, in both the task
# and the chat workspace: quiet | compact | normal | verbose. "v" (ctrl+r in a
# chat) still cycles it for the session without touching this file; editing
# the value here applies it to a running TUI.
#
# default_project names the project the TUI opens on when neither
# "vincent --project" nor the directory you launch it from picks one. Read at
# startup only; a project that is not registered falls through to the one you
# used last, and the TUI says so. Unset, the TUI opens on the project you used
# last.
#
# option_shortcuts is about typing with Option on a Mac, in a terminal that
# tells vincent both the key and its character (Ghostty, kitty and others).
# true runs the shortcut an Option key is bound to even while you type, unless
# the key types a plain ASCII character such as @, [ or $. false always types
# the character in a text field, for a layout that writes letters with Option.
#
# chat.status_line draws one line of your own in a chat's header, in place of
# the context gauge and the turn count. It is a Go text/template over the
# chat: .Model .Effort .Agent .PermissionMode .Branch .State .Cost
# .ContextPercent .Turns — for example "{{.Model}} · {{.ContextPercent}}% ·
# {{.Cost}}". One line only; a field that does not exist is refused. Empty
# keeps the header as it ships.
#
# chat.vim puts vim's modes on the chat composer: esc leaves insert mode, and
# h j k l w b e 0 $ gg G, i a I A o O, x, d c y (with a motion, or doubled),
# p and u work in normal mode. enter still sends in both modes. Off by
# default.
tui:
  board:
    group_by: [issue]
  hyperlinks: false
  # keys:
  #   refresh: ctrl+e
  output:
    level: normal
  # default_project: web
  # tabs: [issues, tasks]
  # option_shortcuts: true
  # chat:
  #   status_line: "{{.Model}} · {{.ContextPercent}}%"
  #   vim: true
`

// EnsureDefaultFile writes the commented default config.yaml into dir when
// none exists, creating dir if needed, both owner-only (§12.2). It reports
// whether the file was created. An existing file's *contents* are never
// touched, but its mode is re-tightened on every call the way
// daemon.EnsureToken re-tightens {data_dir}/token: an installation created
// before the modes were tightened would otherwise keep a group- and
// world-readable config.yaml forever, and that file can hold literal
// environment.set values (§12.3). The daemon logs what it changed — see
// CheckPermissions — rather than reshaping a user's file in silence.
func EnsureDefaultFile(dir string) (created bool, err error) {
	path := filepath.Join(dir, FileName)
	if _, err := os.Stat(path); err == nil {
		return false, tightenPermissions(dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("stat %s: %w", path, err)
	}
	// MkdirAll leaves an existing directory's mode alone, so a config dir that
	// predates this and has lost only its config.yaml is tightened below.
	if err := os.MkdirAll(dir, DirPerm); err != nil {
		return false, fmt.Errorf("create config dir: %w", err)
	}
	//nolint:gosec // G304: path is ConfigPath() under the dir resolved above, never caller input
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, FilePerm)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil // lost a create race; the existing file wins
		}
		return false, fmt.Errorf("write default config: %w", err)
	}
	if _, err := f.WriteString(defaultConfigYAML); err != nil {
		_ = f.Close()
		return false, fmt.Errorf("write default config: %w", err)
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("write default config: %w", err)
	}
	return true, tightenPermissions(dir)
}
