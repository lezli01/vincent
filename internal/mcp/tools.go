package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/lezli01/vincent/internal/store"
)

// Route is one HTTP route, as this package needs to know it: a method, a
// pattern in net/http's ServeMux syntax, and the tool it becomes.
//
// It is deliberately a copy of the route table rather than a reference to it.
// internal/api may not be imported here (doc.go), so parity is asserted by a
// test in internal/api — which imports both — rather than obtained by
// construction. That is the point: a route added later cannot be silently
// unexposed *or* silently exposed, because the test fails either way.
type Route struct {
	Method string
	Path   string
	// Tool is the MCP tool name. Empty for a route that is not a tool.
	Tool string
	// Description is what the model reads when it decides to call this.
	Description string
}

// Excluded is the destructive-admin surface that is deliberately not a tool
// (task 057 decision 4, spec §13.4). An agent must not be able to stop,
// garbage-collect or reconfigure the daemon supervising it — least of all one
// running as a vincent step. These stay CLI-and-curl only.
//
// The two SSE routes are absent for a different reason and are listed
// separately: they are not excluded on principle, they are replaced. See
// Streaming.
var Excluded = []Route{
	{Method: http.MethodPost, Path: "/v1/daemon/stop"},
	// The global pause's two writes (task 149), on daemon/stop's line: an
	// agent must not halt — or restart — every piece of work the daemon
	// supervising it runs, its own step included. The read stays a tool.
	{Method: http.MethodPost, Path: "/v1/daemon/pause"},
	{Method: http.MethodPost, Path: "/v1/daemon/continue"},
	// Task 057 decision 4 named this one before it existed: an agent must not
	// be able to *reconfigure* the daemon supervising it. PATCH /v1/config can
	// change the argv the daemon spawns (notify.command, agents.*.path), what
	// its children inherit (environment) and whether steps get MCP at all
	// (mcp.wire_steps) — a step editing any of those is a step rewriting the
	// rules it runs under (task 060 decision 4).
	{Method: http.MethodPatch, Path: "/v1/config"},
	// A preview for that patch's branch_template, with no use outside a form
	// that edits the configuration (task 152).
	{Method: http.MethodPost, Path: "/v1/config/branch-preview"},
	// The workflow write routes, under the same wording (task 065
	// decision 5): a workflow file is what the daemon runs, so an agent
	// editing one is an agent rewriting the rules it runs under. Nothing
	// regresses — the create-workflow built-in writes its deliverable through
	// the filesystem, not through this API.
	{Method: http.MethodPost, Path: "/v1/workflows"},
	{Method: http.MethodPatch, Path: "/v1/workflows"},
	// The trigger writes (task 096 decision 22), under the same wording: an
	// agent must not author or arm a trigger that starts agents, and enabling
	// one is a PATCH. The reads, validate and both dry runs stay tools — a
	// dry run fires nothing.
	{Method: http.MethodPost, Path: "/v1/triggers"},
	{Method: http.MethodPatch, Path: "/v1/triggers/{id}"},
	{Method: http.MethodDelete, Path: "/v1/triggers/{id}"},
	// The trigger ingress (decision 31G), on decision 22's reasoning: an agent
	// that can inject events can start agents.
	{Method: http.MethodPost, Path: "/v1/triggers/{id}/events"},
	// The routes that write to a forge (task 069 decision 3, task 068.4).
	// Rows 11 and 27 let a *human* push a task's branch, open its pull
	// request, and merge, close, reopen, comment on and re-run its checks;
	// "the keypress is the consent" (069 decision 2) is only true while a
	// human is the one pressing it, and there is no second gate behind it —
	// no config key, no confirmation the daemon can check — so an
	// agent-callable version would be consent nobody gave. And
	// `mcp.wire_steps` defaults to true, so a tool here would put these writes
	// on the step path, which task 068 decision 1 says nothing reaches.
	//
	// Nothing is lost. A step's agent already has a full-auto shell in its own
	// worktree and can run `git push`, `gh pr create` and `gh pr merge` there,
	// which is decision record row 11's original path and stays open.
	//
	// *Narrowed 2026-10-28 (task 137 decision 6, 137.7):* excluded except on
	// a granted handoff's step endpoint. A human's grant on a handoff is the
	// second gate the paragraph above found missing, so the step endpoint of
	// a live handoff task lists the ones its grant names (Granted). The
	// shared `/mcp` endpoint and every other step's keep excluding them, and
	// every call is still judged by the API's forge-write guard.
	{Method: http.MethodPost, Path: "/v1/tasks/{id}/github/pull/create"},
	{Method: http.MethodPost, Path: "/v1/tasks/{id}/github/pull/merge"},
	{Method: http.MethodPost, Path: "/v1/tasks/{id}/github/pull/close"},
	{Method: http.MethodPost, Path: "/v1/tasks/{id}/github/pull/reopen"},
	{Method: http.MethodPost, Path: "/v1/tasks/{id}/github/pull/comment"},
	{Method: http.MethodPost, Path: "/v1/tasks/{id}/github/pull/checks/rerun"},
	// The reported-quota push route (task 082), under row 28's rule rather
	// than as a new design line: an agent must not be able to forge a
	// daemon-level fact about the host it runs on. A step that could report
	// its own adapter at 99% could paint every board and status line in the
	// installation with a wall that does not exist, and nothing downstream
	// could tell that from the real thing — the reading carries a source, not
	// a caller.
	//
	// Nothing is lost. The two sources that push are a status line and an
	// app-server probe, neither of which is an agent step reaching for a tool.
	{Method: http.MethodPost, Path: "/v1/agents/{name}/quota"},
	{Method: http.MethodPost, Path: "/v1/daemon/backup"},
	{Method: http.MethodDelete, Path: "/v1/projects/{id}"},
	// The two permanent deletes (task 092), on the same line as the project
	// delete above and for the same reason: §13.4's surface is the route
	// table minus destructive admin, and a row a human archived is history
	// nobody else may discard. Archive stays a tool — it is reversible in the
	// sense that matters, the row and its transcripts survive it.
	{Method: http.MethodDelete, Path: "/v1/tasks/{id}"},
	{Method: http.MethodDelete, Path: "/v1/chats/{id}"},
	// The issue delete (task 130.3) joins them on the same line: it is
	// permanent, and an imported issue's tombstone outlives it. Every other
	// issue route is a tool — task 130 decision 10 lets an agent file, edit,
	// close and reopen local issues.
	{Method: http.MethodDelete, Path: "/v1/issues/{id}"},
	// Sync now (task 130.8) is not a tool either, though it mostly asks the
	// importer to poll early: the same request wakes the write-back drain,
	// which flushes vincent's pending edits to the remote, so it stays a
	// human act. Its GET, project_issue_sync_status, is a tool.
	{Method: http.MethodPost, Path: "/v1/projects/{id}/issues/sync"},
	// The import that undoes a task delete (task 117), on the same line. It
	// reads an arbitrary file the caller names and writes rows — ids, step
	// runs, provenance — that no agent should be able to create.
	{Method: http.MethodPost, Path: "/v1/tasks/import"},
	{Method: http.MethodPost, Path: "/v1/maintenance/gc"},
	{Method: http.MethodPost, Path: "/v1/doctor/fix"},
	// The chat family (task 063 decision 2). An agent must not be able to
	// start agent processes that no §11 cap admitted and no scheduler
	// ordered — a chat turn is deliberately unqueued, and that property is
	// safe only while a *human* is the one starting it.
	//
	// The depth bound cannot help here either: mcp.max_depth and
	// mcp.max_tasks bound a tree by walking `created_by_task_id`, and a chat
	// is not in that chain. Giving chats a depth would mean inventing depth
	// semantics for a non-task, and getting it wrong means an agent that can
	// fork conversations without limit.
	//
	// Nothing is lost: an agent calling these tools already *has* a session.
	{Method: http.MethodGet, Path: "/v1/chats"},
	{Method: http.MethodPost, Path: "/v1/chats"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/send"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/answer"},
	// The chat queue (task 156) stays off the surface with the rest of the
	// chat routes (task 063 decision 2).
	{Method: http.MethodGet, Path: "/v1/chats/{id}/queue"},
	{Method: http.MethodPatch, Path: "/v1/chats/{id}/queue/{qid}"},
	{Method: http.MethodDelete, Path: "/v1/chats/{id}/queue/{qid}"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/queue/resume"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/queue/clear"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/cancel"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/archive"},
	// The rename (task 161) and a chat's settings (task 162 decision 5) share
	// this route, and it stays off with the rest of the family under 063
	// decision 2: an agent that could raise a chat to full-auto over MCP
	// would be the confirmation §16 asks for, skipped.
	{Method: http.MethodPatch, Path: "/v1/chats/{id}"},
	// Handoff joins the list under the same rule rather than as an exception
	// to it (task 074 decision 1). It creates a task, which is exactly what
	// makes it dangerous here: `task_create` is bounded by mcp.max_depth and
	// mcp.max_tasks walking `created_by_task_id`, and a chat is not in that
	// chain — so an agent that could hand a chat off would be creating tasks
	// outside the bound.
	{Method: http.MethodPost, Path: "/v1/chats/{id}/handoff"},
	// A chat linked to a task (task 119) is still a chat: opening one starts
	// agent processes outside the `created_by_task_id` chain, and closing
	// one is its lifecycle. 063 decision 2 is extended, not excepted.
	{Method: http.MethodPost, Path: "/v1/tasks/{id}/chat"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/close"},
	// The chat read routes are excluded under the same rule, not merely
	// because they are streams. `GET /v1/chats/{id}/events` follows a live
	// conversation and the transcript route reads its durable record; both
	// are the surface a human drives a chat through, and neither is
	// something an agent needs, since an agent calling one already has a
	// session of its own (task 063 decision 2, task 067 decision 2).
	//
	// `GET /v1/chats/{id}/skills` is a chat read too, and joins them under
	// the same rule rather than becoming the family's first tool (task 124
	// decision 6, extending 063 decision 2): the list is what a human's
	// composer offers, and an agent calling it already has a session, and
	// skills, of its own.
	//
	// `GET /v1/chats/{id}/files` joins them under that same rule, only more
	// so (task 126 decision 3's neighbourhood, #550): the list is what a
	// human's composer offers behind `@`, and an agent already sitting in
	// that worktree can run `ls`.
	//
	// `GET /v1/chats/{id}/export` joins them too (task 159 decision 6): an
	// MCP tool was not asked for, and it can follow the same route later.
	{Method: http.MethodGet, Path: "/v1/chats/{id}/events"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/turns/{seq}/transcript"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/skills"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/files"},
	// `GET /v1/chats/search` (task 158) is a chat read under the same rule:
	// decision row 29 keeps the whole chat family off the MCP surface, and an
	// agent wanting an old conversation is not who the search is for.
	{Method: http.MethodGet, Path: "/v1/chats/search"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/export"},
	// `GET /v1/chats/{id}/search` (task 160 decision 2) is a chat read like
	// the transcript it scans, and the family stays off the tool surface
	// whole.
	{Method: http.MethodGet, Path: "/v1/chats/{id}/search"},
	// Compare (task 171 decision 6) starts two agent processes outside the
	// `created_by_task_id` chain — the reason send and handoff are off the
	// surface — and reading a pair is a chat read like the rest.
	{Method: http.MethodPost, Path: "/v1/chats/{id}/compare"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/compare"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/compare/keep"},
	// A chat's draft and stash, and the project's prompt history (task
	// 164), are a human composer's state and stay off the surface with the
	// rest of the family.
	{Method: http.MethodGet, Path: "/v1/chats/{id}/draft"},
	{Method: http.MethodPut, Path: "/v1/chats/{id}/draft"},
	{Method: http.MethodGet, Path: "/v1/chats/prompts"},
	// The last-viewed write (task 165) joins the family under the same rule:
	// it records that a *person* looked at the chat, so the unread mark every
	// client shows clears. An agent calling it would be forging that fact,
	// and it already has a session of its own to read.
	{Method: http.MethodPost, Path: "/v1/chats/{id}/viewed"},
	// `POST /v1/chats/{id}/expand` (task 166 decision 6) previews what a
	// human's draft would carry; an agent has no draft, and the chat family
	// stays off the tool surface whole.
	{Method: http.MethodPost, Path: "/v1/chats/{id}/expand"},
	// A chat's diff and its per-hunk reject, accept and unaccept (task 169
	// decision 11) are a human reviewing what the agent wrote, and task 063
	// decision 2 keeps chat writes off this surface: an agent that could
	// accept its own hunks, or revert files under a person's review, would
	// make the review mean nothing.
	{Method: http.MethodGet, Path: "/v1/chats/{id}/diff"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/diff/stat"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/diff/reject"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/diff/accept"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/diff/unaccept"},
	// What a chat's live turn is executing (task 175) is a person watching an
	// agent work; an agent that could stop another's subagent or command
	// would be interfering with a turn nobody asked it to touch.
	{Method: http.MethodGet, Path: "/v1/chats/{id}/work"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/work/stop"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/turns/{seq}/call"},
	// A chat's shell passthrough and image attachments (task 170) are a
	// human's: the shell is theirs to run beside the agent, and an agent
	// that could mark a run's output for the next prompt, or upload an
	// image into the conversation, would be writing its own context. The
	// agent has a shell and a filesystem of its own.
	{Method: http.MethodPost, Path: "/v1/chats/{id}/shell"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/shell"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/shell/{run_id}"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/shell/{run_id}/output"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/shell/{run_id}/attach"},
	{Method: http.MethodPost, Path: "/v1/chats/{id}/images"},
	{Method: http.MethodGet, Path: "/v1/chats/{id}/images"},
}

// GrantedRoute is an Excluded forge write that becomes a tool on a granted
// handoff's step endpoint (task 137.7): listed there only when the
// handoff's grant names Capability.
type GrantedRoute struct {
	Route
	Capability store.Capability
}

// Granted is the pull-request write surface a grant can open, one row per
// Excluded `…/github/pull/*` write. The listing is a convenience that shows
// what the guard will honour; it enforces nothing — the route's own
// forge-write guard does.
var Granted = []GrantedRoute{
	{Route{http.MethodPost, "/v1/tasks/{id}/github/pull/create", "task_github_pull_create", "Push this task's branch to origin and open its pull request. Body: {title, body?, draft?}. Allowed only because a human granted this handoff pull.create; the task must be the handoff's own or an item's delivering task. Answers {created, pushed, pull?, task?, compare_url?, reason?}."}, store.CapPullCreate},
	{Route{http.MethodPost, "/v1/tasks/{id}/github/pull/merge", "task_github_pull_merge", "Merge this task's linked pull request. Body: {method, head_sha}; method is merge, squash or rebase, and the merge is refused head_changed unless head_sha is the live head. Allowed only under this handoff's pull.merge grant, in its scope."}, store.CapPullMerge},
	{Route{http.MethodPost, "/v1/tasks/{id}/github/pull/close", "task_github_pull_close", "Close this task's linked pull request without merging. Body: {}. Allowed only under this handoff's pull.close grant, in its scope."}, store.CapPullClose},
	{Route{http.MethodPost, "/v1/tasks/{id}/github/pull/reopen", "task_github_pull_reopen", "Reopen this task's closed pull request. Body: {}. Allowed only under this handoff's pull.close grant, in its scope."}, store.CapPullClose},
	{Route{http.MethodPost, "/v1/tasks/{id}/github/pull/comment", "task_github_pull_comment", "Comment on this task's linked pull request. Body: {body}. Allowed only under this handoff's pull.comment grant, in its scope."}, store.CapPullComment},
	{Route{http.MethodPost, "/v1/tasks/{id}/github/pull/checks/rerun", "task_github_pull_checks_rerun", "Re-run the failed jobs of one GitHub Actions run on this task's pull request head. Body: {run_id}. Allowed only under this handoff's checks.rerun grant, in its scope."}, store.CapChecksRerun},
}

// Streaming lists the §13.3 SSE routes. They are not tools because a tool call
// is a request/response and an event stream is not; WaitTool is what replaces
// them for an MCP client.
var Streaming = []Route{
	{Method: http.MethodGet, Path: "/v1/events"},
	{Method: http.MethodGet, Path: "/v1/tasks/{id}/events"},
}

// WaitTool is the one tool with no route behind it (task 057 decision 5): a
// bounded blocking wait on a task, fed by the event broker server-side.
const WaitTool = "task_wait"

// routes is the tool surface: §13.2's route table minus Excluded and
// Streaming. Order is the route table's, so a reader can diff the two lists by
// eye.
var routes = []Route{
	{http.MethodGet, "/v1/health", "health", "Daemon liveness and version."},
	{http.MethodGet, "/v1/info", "info", "Daemon identity: version, pid, uptime, listen address, agent availability, orphan count, database size, and the §11 concurrency slots in use right now: slots.used against max_parallel_tasks, plus how many of those are fan-out lanes and how many are awaiting input."},
	{http.MethodGet, "/v1/config", "config_get", "The daemon's effective configuration (§12.3), as the daemon currently reads it. Read-only, and the values of environment.set and notify.command are masked on this path."},
	{http.MethodGet, "/v1/agents", "agent_list", "The agent adapters and their selectable models and effort levels (§9.6)."},
	{http.MethodGet, "/v1/doctor", "doctor", "The diagnostic report: directories, log, database figures and detected problems."},
	{http.MethodGet, "/v1/update", "update_status", "The daemon's cached release check (§12.3): the latest stable release, when it was last seen, and whether this build is behind it. Read-only — it never downloads or installs anything."},
	{http.MethodGet, "/v1/daemon/pause", "daemon_pause_status", "The global pause (task 149): state is active, pausing (paused, but tasks still finishing their step) or paused; paused_at and reason; the running, awaiting_input, queued and held (parked by the pause) task counts. Read-only."},
	{http.MethodGet, "/v1/maintenance/orphans", "orphan_list", "Data-root directories no task row claims (§10)."},
	{http.MethodGet, "/v1/projects", "project_list", "List registered projects. Query: stats=true adds each project's counts (task 132.1): tasks.by_state/active/attention over every non-archived task row, fan-out lanes included; issues.open/open_imported/active; chats.live/awaiting_input; issue_sync health; last_activity_at. stats is null when the daemon could not count."},
	{http.MethodPost, "/v1/projects", "project_create", "Register a git repository as a project. Body: {path, name?, default_branch?, default_workflow?, max_parallel_tasks?, branch_template?, issue_source?}. issue_source is as project_patch takes it; absent derives it from origin."},
	{http.MethodGet, "/v1/projects/{id}", "project_get", "One project by id. Query: stats=true adds its counts, as project_list."},
	{http.MethodPatch, "/v1/projects/{id}", "project_patch", "Update a project's mutable fields. Body is the subset to change: name, path, default_branch, default_workflow, max_parallel_tasks, branch_template, issue_source. issue_source replaces the whole issue-source binding (task 142.6): {provider: derive|none|github|jira, jira?: {site, projects: [{key, jql?}], mapping?}}, jira required with provider jira and refused otherwise; null resets it to derive. site is an https:// base URL (http:// on loopback only), never with a user, path, query or fragment. projects is 1-50 Jira projects on that site (task 146), each key once; a project's jql is an optional single-line clause without ORDER BY that narrows that project's issues only. The single-project {project_key, jql?} is still accepted, never beside projects. The Jira credential is never a field: the daemon reads the variables jira.user_env and jira.token_env name in its config (default JIRA_USER and JIRA_API_TOKEN). Changing the effective provider, the site or the set of project keys marks the old source's imported issues missing — except those of the projects still bound on the same site — and resets the sync row."},
	{http.MethodGet, "/v1/projects/{id}/github", "project_github", "Whether this project's origin is a reachable GitHub repository (§12.3)."},
	{http.MethodGet, "/v1/projects/{id}/github/issues", "project_github_issues", "Open GitHub issues for this project's origin repository."},
	{http.MethodGet, "/v1/projects/{id}/jira", "project_jira", "Whether this project's Jira binding is usable right now (task 142.12): enabled, available, reason (disabled, not_jira, no_credential, unreachable, unauthorized, forbidden, not_found, rate_limited, bad_request, bad_response), message, site, projects [{key, project_id}], server {version, deployment_type} and account {display_name}. Asks Jira serverInfo, myself and each bound project in that order, a failing project's key ending message; a read that never syncs and never returns the credential."},
	{http.MethodGet, "/v1/projects/{id}/issues/sync", "project_issue_sync_status", "How this project's issue sync is going, from whichever provider its issue source resolves to (task 130.8, 142.7): enabled, provider (github, jira or none), repo, last_synced_at, ok, reason (github_disabled for GitHub's switch, disabled for Jira's, poll_disabled, pending, rate_limited, not_github, source_not_github, no_credential, no_client, …), site (the bound Jira site, when jira), source (the bound source as a person reads it: owner/repo for GitHub, site/PROJECTKEY for Jira; absent for none), provider_name (GitHub or Jira; absent for none) and import_complete. A read; it never starts a sync."},
	{http.MethodGet, "/v1/projects/{id}/github/pulls", "project_github_pulls", "Open GitHub pull requests for this project's origin repository."},
	{http.MethodGet, "/v1/projects/{id}/issue-labels", "project_issue_labels", "This project's issue label catalogue: each label's name, color, description, source (local or the provider it was imported from) and issue_count."},
	{http.MethodGet, "/v1/projects/{id}/branches", "project_branches", "This project's local git branches, each with the working tree holding it. A branch here can be run on directly with task_create's existing_branch."},
	{http.MethodGet, "/v1/workflows", "workflow_list", "The workflow registry (§5.2): built-in, global and project workflows after shadowing."},
	{http.MethodGet, "/v1/workflows/schema", "workflow_schema", "The §8.2 workflow schema as data: which fields are legal on which step type, and where each type may be nested. Read-only."},
	{http.MethodPost, "/v1/workflows/validate", "workflow_validate", "Validate workflow YAML without running it (§8.2). Body: {yaml}."},
	{http.MethodGet, "/v1/workflows/definition", "workflow_definition", "One workflow's parsed definition, by name and scope."},
	{http.MethodGet, "/v1/triggers", "trigger_list", "The event triggers under {config_dir}/triggers (task 096): each file's validity, whether it is armed and why not, its source and action type, and its poll health. Read-only."},
	{http.MethodGet, "/v1/triggers/schema", "trigger_schema", "The trigger schema as data: top-level fields, the source and action variants, and which values are dangerous. Read-only."},
	{http.MethodPost, "/v1/triggers/validate", "trigger_validate", "Validate trigger YAML without writing it. Body: {source, id?}."},
	{http.MethodGet, "/v1/triggers/{id}", "trigger_get", "One trigger: its summary, file source and parsed definition."},
	{http.MethodPost, "/v1/triggers/{id}/test", "trigger_test", "Dry run: judge a supplied event through the trigger's real pipeline and write nothing. Body: {event}."},
	{http.MethodPost, "/v1/triggers/{id}/poll", "trigger_poll", "Dry run: run the trigger's source once and judge what it returns, with no fire, no cursor advance, no ledger row and no poll-health change."},
	{http.MethodGet, "/v1/triggers/{id}/deliveries", "trigger_deliveries", "A trigger's delivery ledger, newest first. Query: limit."},
	{http.MethodPost, "/v1/resolve", "resolve", "Resolve a path to the project that owns it."},
	{http.MethodGet, "/v1/tasks", "task_list", "List tasks, filtered by the query parameters the API documents — among them issue_id, the root tasks created from one vincent issue."},
	{http.MethodPost, "/v1/tasks", "task_create", "Create a task. Body: {project_id, workflow?, title, fields?, issue_id?, ...} as documented for POST /v1/tasks; issue_id links the task to a vincent issue and prefills it from the issue, and makes it a main task on the issue's main branch, waiting queued while an earlier main task still has that branch checked out; merge_back, whose on_conflict is block or agent, asks for a side task instead, once the issue has a main branch. An imported issue is created from through its vincent issue: find its id with issue_list's remote_number."},
	{http.MethodGet, "/v1/tasks/{id}", "task_get", "One task by id, with its current state and block reason; issue_worktree (main|side) is its role on its issue, merge_back a side task's setting, and merge_source_task_id the side task a merge-back task merges (null on every other task)."},
	{http.MethodPatch, "/v1/tasks/{id}", "task_patch", "Update a task's mutable fields (priority, agent override)."},
	{http.MethodPost, "/v1/tasks/{id}/cancel", "task_cancel", "Cancel a task (§6). Kills its live agent process if it has one."},
	{http.MethodPost, "/v1/tasks/{id}/pause", "task_pause", "Request a pause at the next step boundary (§6)."},
	{http.MethodPost, "/v1/tasks/{id}/resume", "task_resume", "Resume a paused task (§6)."},
	{http.MethodPost, "/v1/tasks/{id}/retry", "task_retry", "Retry a blocked task's failed step, or cascade a retry to every blocked descendant of a fan-out parent parked in awaiting_children (§6). Body: {prompt_override|run_override|branch_override, paused?}, none of which a parked parent accepts; paused holds the task (and a blocked parent's lanes) in paused until resumed."},
	{http.MethodPost, "/v1/tasks/{id}/repair", "task_repair", "Run one ad-hoc repair agent in a blocked task's existing worktree (§6, task 025). It does not re-run the step. Body: {prompt, agent?, model?, effort?}."},
	{http.MethodPost, "/v1/tasks/{id}/skip", "task_skip", "Skip a blocked task's failed step and continue (§6)."},
	{http.MethodPost, "/v1/tasks/{id}/approve", "task_approve", "Approve a task waiting at a human gate (§7.3)."},
	{http.MethodPost, "/v1/tasks/{id}/reject", "task_reject", "Reject a task waiting at a human gate (§7.3)."},
	{http.MethodPost, "/v1/tasks/{id}/answer", "task_answer", "Answer a task's pending mid-run input request (§7.4). Body: {answers, allow?}."},
	{http.MethodPost, "/v1/tasks/{id}/archive", "task_archive", "Archive a settled task: removes its worktree, and may delete an empty branch under delete_empty_branch_on_archive (§10). A closed issue's settled tasks are archived by the daemon under archive_tasks_on_issue_close (task 143)."},
	{http.MethodPost, "/v1/tasks/{id}/follow_up", "task_follow_up", "Queue one more piece of work on a finished task's branch before it is archived (§6, task 027). Body: exactly one of {prompt, run, workflow}, plus {agent?, model?, effort?, fields?, paused?}; fields are this run's values laid over the task's, validated against a named workflow's declared fields; paused holds the task in paused until resumed."},
	{http.MethodGet, "/v1/tasks/{id}/workflow", "task_workflow", "The workflow snapshot the task is running, as it was at creation."},
	{http.MethodGet, "/v1/tasks/{id}/steps", "task_steps", "The task's steps and their step runs."},
	{http.MethodPost, "/v1/tasks/{id}/steps/{step_id}/status", "step_status", "Set the step-authored status line a board renders (task 036). Body: {message} — an empty message clears the line."},
	{http.MethodGet, "/v1/tasks/{id}/delivery", "task_delivery", "What the task's last finished run delivered (§5.3, task 137.2), or null before it has one."},
	{http.MethodPost, "/v1/tasks/{id}/delivery", "task_deliver", "Record what this run delivered, replacing any earlier delivery (task 137.2): accepted while the task runs or once it is done. Body: {kind?, title?, body?, summary?, head_sha?, close_reason?, proof?, ready?}. kind is change (the default), reply or none; head_sha must be a commit on the task's branch and defaults to its tip; close_reason is completed, not_planned or duplicate, or none when this run delivered only part of the issue and a handoff should leave it open. ready: true marks the delivery ready to hand off (task 137 decision 13) — on a running task until a later call without it, on a done task as your mark on that task, which moves the issue's lane only when it holds the issue's latest finished main-line delivery. A run that finishes without one gets an implicit delivery."},
	{http.MethodGet, "/v1/tasks/{id}/steps/{run_id}/transcript", "task_transcript", "One step run's transcript. Query: format=raw|normalized, offset, limit."},
	{http.MethodGet, "/v1/tasks/{id}/diff", "task_diff", "The task branch's diff against its recorded base. Query: by=lane attributes each change to the fan-out lane that produced it (§7.6, task 084)."},
	{http.MethodGet, "/v1/tasks/{id}/commits", "task_commits", "The commits the task made on its branch past its recorded base, oldest first; lane merges carry lane_id and child_task_id (issue #601). Read from the branch, so it still answers after archive; 409 when the branch was never made or no longer exists."},
	{http.MethodGet, "/v1/tasks/{id}/github/pull", "task_github_pull", "The pull request this task is linked to, if any (task 052)."},
	{http.MethodPost, "/v1/tasks/{id}/github/pull", "task_github_pull_link", "Link this task to a pull request. Body: {number}."},
	{http.MethodGet, "/v1/tasks/{id}/github/pull/checks", "task_github_pull_checks", "What CI says about this task's pull request right now: one row per check on the head commit, with its state and its own GitHub URL (task 068). Live on every call — a check result is never stored, because a stored one reads exactly like a current one while being wrong."},
	{http.MethodDelete, "/v1/tasks/{id}/github/pull", "task_github_pull_unlink", "Unlink this task's pull request. A human unlink is sticky (decision record row 27): the reconciler never re-applies it, so this suppresses the link permanently."},
	{http.MethodGet, "/v1/issues", "issue_list", "List issues, most recently updated first; rows omit body and carry lane (the board lane), attention (a root task waits on a human), main_worktree (branch, occupant_task_id, occupant_state; omitted before the issue has a main branch), side_active (live side tasks), merge_backs_pending (unsettled merge-back tasks) and handoff (the handoff marker {state, handoff_id, task_id}, or null: pending is claimable now, claimed and waiting a live handoff item holds it, delivered its current delivery was delivered without a close, idle finished work not yet ready). Query: project_id, state (open|closed, repeatable), lane (open|in_progress|hand_off|done, repeatable; done is every closed issue), handoff (pending|claimed|waiting|delivered|idle, repeatable), label (repeatable, all must match), kind, q (substring of title or body), source (local|github|jira), sort (updated|created), limit, offset, remote_number (a GitHub issue number; requires project_id, and returns the vincent issue imported from it — pass that id as task_create's issue_id; empty until `vincent issue sync` has imported it), remote_key (a tracker reference — 142 for GitHub, PROJ-12 for Jira, case-insensitive; requires project_id, exclusive with remote_number, and answers like remote_number). A repeatable parameter takes an array of strings."},
	{http.MethodPost, "/v1/issues", "issue_create", "File an issue in a project's backlog. Body: {project_id, title, body?, labels?, kind?, priority?}; priority runs 0 none, 1 urgent to 4 low. The author is recorded as your task; pass idempotency_key so a retry cannot file it twice."},
	{http.MethodGet, "/v1/issues/{id}", "issue_get", "One issue in full: body, labels, state, lane (open|in_progress|hand_off|done), attention (a root task waits on a human), main_worktree with its occupant and occupant_state, side_active, merge_backs_pending, handoff (the marker, as on issue_list), available_actions, the root tasks working on it (tasks.active_ids), its source when imported, and which fields are editable. Read version from here before issue_patch. Query: workflow adds the prefill a task_create with this issue_id would apply."},
	{http.MethodPatch, "/v1/issues/{id}", "issue_patch", "Edit an issue. Body: {version, title?, body?, labels?, add_labels?, remove_labels?, kind?, priority?}. version is required and comes from issue_get; labels replaces the set and cannot be combined with add_labels or remove_labels. A stale version is a 409 issue_changed carrying the current issue — re-apply your edit to it. An imported issue is vincent's own: every field is editable and nothing reaches its tracker. State is not a field: use issue_close or issue_reopen."},
	{http.MethodPost, "/v1/issues/{id}/close", "issue_close", "Close an open issue. Body: {reason?, duplicate_of?}; reason is completed (the default), not_planned or duplicate, and duplicate_of — an issue id in the same project — is only allowed with duplicate. Closing an imported issue changes vincent's copy only; nothing is written to its tracker."},
	{http.MethodPost, "/v1/issues/{id}/reopen", "issue_reopen", "Reopen a closed issue. Body: {}. As with issue_close, nothing is written to an imported issue's tracker."},
	{http.MethodPost, "/v1/issues/{id}/refresh", "issue_refresh", "Re-pull an imported issue from its tracker: its title, body and labels are replaced with the tracker's, comments added there since are appended, and its upstream note (source.note) is cleared; local comments and the issue's state are never touched, and nothing is written to the tracker. Body: {}. It overwrites local edits, so use it when source.note says the issue changed upstream and you want the tracker's version. Refused with 409 issue_not_imported for a local or unbound issue, source_unavailable, upstream_unreadable (the tracker no longer lets vincent read it) or upstream_failed (details.why says why)."},
	{http.MethodPost, "/v1/issues/{id}/upstream/dismiss", "issue_upstream_dismiss", "Clear an imported issue's upstream note (source.note: closed, reopened or changed upstream) without changing anything else. Body: {}."},
	{http.MethodPost, "/v1/issues/{id}/ready", "issue_ready", "Mark the issue's finished work ready to hand off, moving it to the hand_off lane (task 137 decision 13). Body: {}. Already ready is a no-op. Refused with 409 issue_work_running while a root task of it runs, issue_no_finished_work when none has finished, and issue_in_handoff (details.handoff_id) while a handoff claims it."},
	{http.MethodPost, "/v1/issues/{id}/unready", "issue_unready", "Withdraw an issue from the hand_off lane: it waits in in_progress until marked ready again or new work finishes (task 137 decision 13). Body: {}. Refused as issue_ready is, and with 409 issue_not_hand_off (details.lane) when it is not in hand_off."},
	{http.MethodGet, "/v1/issues/{id}/comments", "issue_comments", "An issue's discussion thread, oldest first: {comments: [{id, author, body, remote, remote_key?, created_at, updated_at}]}. remote marks a comment copied from the issue's tracker at import or re-pull, read-only."},
	{http.MethodPost, "/v1/issues/{id}/comments", "issue_comment", "Add a comment to an issue. Body: {body}. The author is recorded as your task. On an imported issue the comment stays in vincent; nothing is posted to its tracker."},
	{http.MethodPost, "/v1/handoffs", "handoff_start", "Start a handoff: claim hand_off issues for one integration task, created with them. Body: {project_id, workflow, issue_ids|select, title?, paused?, description?, fields?, priority?, agent?, model?, effort?, restricted?, max_task_cost_usd?}. select takes lane (hand_off), delivery (change, reply or none, one or a list), kind (one or a list), labels (all must match), max and order (priority); it takes the eligible issues by priority, urgent first and none last, then oldest delivery. Grant-less only: a grant is refused 409 grant_needs_human — only a human gives one. An ineligible issue id is a 409 issue_not_eligible naming it; a selection that finds nothing, 409 nothing_to_hand_off. Pass idempotency_key so a retry cannot start it twice."},
	{http.MethodGet, "/v1/handoffs", "handoff_list", "List handoffs, newest first, without items: id, project_id, task_id, state (live|waiting|settled), grant, created_by, created_at. Query: project_id, state (repeatable), issue_id (handoffs with an item for that issue)."},
	{http.MethodGet, "/v1/handoffs/{id}", "handoff_show", "One handoff with its items: each item's issue_id, delivery_task_id and delivery as claimed, outcome, outcome_at, outcome_by and note. state is live while its task runs, waiting when a settled handoff still has a waiting item, else settled."},
	{http.MethodPost, "/v1/handoffs/{id}/items/{issue_id}/deliver", "handoff_deliver", "Record a handoff item delivered: its issue's delivery is integrated. Body: {note?, comment?, close?}; close is completed, not_planned, duplicate or none (leave the issue open) and defaults to the delivery's suggested close_reason (none leaves the issue open), else completed. comment is posted on the issue before the close. An imported issue is closed and commented on in vincent only; nothing reaches its tracker. issue_id is one issue id, a comma-separated list, or all (every unresolved item; waiting items are left alone). One refusal refuses the whole call and records nothing. An item already resolved with another outcome (delivered, returned or released) is a 409 handoff_item_resolved; repeating an item's own outcome succeeds and changes nothing, comment and close included; on a settled handoff only waiting items move."},
	{http.MethodPost, "/v1/handoffs/{id}/items/{issue_id}/return", "handoff_return", "Record a handoff item returned to its workshop: the claim is released and the issue's readiness withdrawn, so it waits in in_progress. Body: {note?, comment?, follow_up?, paused?, side?, workflow?}; follow_up queues that prompt as a follow-up on the issue's latest main task (paused holds it), or with side as a new merge_back side task running that task's workflow (workflow overrides). A follow-up the task cannot take refuses the return. issue_id is one issue id, a comma-separated list, or all (every unresolved item; waiting items are left alone). One refusal refuses the whole call and records nothing. An item already resolved with another outcome (delivered, returned or released) is a 409 handoff_item_resolved; repeating an item's own outcome succeeds and changes nothing, comment and close included; on a settled handoff only waiting items move."},
	{http.MethodPost, "/v1/handoffs/{id}/items/{issue_id}/wait", "handoff_wait", "Record a handoff item waiting on something outside the handoff: it keeps its claim after the handoff task settles, and closing the issue resolves it delivered. Body: {note?, comment?}. issue_id is one issue id, a comma-separated list, or all (every unresolved item; waiting items are left alone). One refusal refuses the whole call and records nothing. An item already resolved with another outcome (delivered, returned or released) is a 409 handoff_item_resolved; repeating an item's own outcome succeeds and changes nothing, comment and close included; on a settled handoff only waiting items move."},
	{http.MethodPost, "/v1/handoffs/{id}/items/{issue_id}/release", "handoff_release", "Release a handoff item with no verdict: the claim is dropped and the issue stays eligible for a later handoff. Body: {note?, comment?}. issue_id is one issue id, a comma-separated list, or all (every unresolved item; waiting items are left alone). One refusal refuses the whole call and records nothing. An item already resolved with another outcome (delivered, returned or released) is a 409 handoff_item_resolved; repeating an item's own outcome succeeds and changes nothing, comment and close included; on a settled handoff only waiting items move."},
	// The two chat routes that are tools (task 167, #1041; amends task 063
	// decision 2 — settled with the author 2026-11-21). 063 kept the chat
	// family off MCP because a chat turn starts an agent process no §11 cap
	// admitted; neither of these does. A rewind moves refs, the worktree and
	// turn rows, and leaves the conversation's plan for the chat's next turn,
	// which only a human's send starts; a fork creates an idle chat and starts
	// no turn. Every other chat route stays in Excluded, on 063's reasoning.
	{http.MethodPost, "/v1/chats/{id}/rewind", "chat_rewind", "Rewind a chat to the state before one of its turns ran. Starts no agent process. Body: {turn, mode?} where mode is code (restore the worktree to the turn's checkpoint), conversation (take turns turn..last out of the conversation; the chat's next turn resumes or is seeded from before them, and the turn's prompt returns to the draft) or both (the default); or {rewound} (a k from the chat's rewound_states) to go forward to the state an earlier code rewind saved (code only). A code rewind saves the state it replaces under refs/vincent/<install id>/chats/<chat id>/rewound-<k>. Returns the chat, rewind_id, ref, skipped (paths kept because they could not be read), seeded and rewound_turns. 409 chat_turn_live (a turn is running, waiting for input or draining its queue), chat_checkpoint_unavailable, chat_rewind_foreign_commits (the branch moved by something other than this chat's turns; there is no force), chat_turn_rewound, chat_terminal."},
	{http.MethodPost, "/v1/chats/{id}/fork", "chat_fork", "Fork a new idle chat from the state before one of a chat's turns ran. Starts no agent process and no turn. Body: {turn, title?, agent?, model?, effort?, permission_mode?}. The new chat is a free chat on its own branch cut from the turn's starting commit with the checkpoint's uncommitted changes applied unstaged; it copies the agent, model, effort and permission mode and the source's base, and never a task link, an issue or a worktree hold. Its first turn resumes the source's session at that point when the agent can, else starts seeded from a bounded summary (seeded). agent forks onto another adapter that can resume (400 otherwise): the fork is then always seeded, model and effort are the request's or that adapter's defaults, and the source's permission mode is checked against it (400 agent_cannot_restrict_resume) unless permission_mode overrides it. The seeded summary is the chat's pending_preamble, editable with PATCH until its first turn starts. Returns 201 with the chat, skipped and seeded. 409 as chat_rewind, except chat_rewind_foreign_commits."},
}

// Routes returns the tool surface: one entry per `/v1` route that is a tool,
// in route-table order. WaitTool is not among them — it has no route.
func Routes() []Route {
	out := make([]Route, len(routes))
	copy(out, routes)
	return out
}

// Names returns every tool name this package serves, sorted, including
// WaitTool. It is what a test asserts the five exclusions absent from.
func Names() []string {
	out := make([]string, 0, len(routes)+1)
	for _, r := range routes {
		out = append(out, r.Tool)
	}
	out = append(out, WaitTool)
	sort.Strings(out)
	return out
}

// pathParams returns the `{name}` segments of a ServeMux pattern, in order.
func pathParams(path string) []string {
	var out []string
	for _, seg := range strings.Split(path, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			out = append(out, seg[1:len(seg)-1])
		}
	}
	return out
}

// inputSchema builds one route's JSON Schema mechanically: its path segments
// become required properties, and the request carries either a `body` object
// (methods with one) or a `query` object of string parameters — or arrays of
// strings, for the parameters a route repeats.
//
// The bodies are deliberately unconstrained beyond "object". The route's own
// handler validates them — that is the whole reason a tool replays rather than
// reimplements (decision 3) — and mirroring 40 request shapes here would be a
// second definition of the wire format to keep in step with the first. What
// the model needs to fill one in is in Description and on the API page.
func inputSchema(r Route) json.RawMessage {
	props := map[string]any{}
	required := []string{}
	for _, p := range pathParams(r.Path) {
		desc := fmt.Sprintf("the %s path parameter of %s %s", p, r.Method, r.Path)
		if p == "id" {
			props[p] = map[string]any{"type": "integer", "description": desc}
		} else {
			props[p] = map[string]any{"type": "string", "description": desc}
		}
		required = append(required, p)
	}
	if hasBody(r.Method) {
		props["body"] = map[string]any{
			"type":        "object",
			"description": "the JSON request body for " + r.Method + " " + r.Path,
		}
		if takesIdempotencyKey(r) {
			props["idempotency_key"] = map[string]any{
				"type": "string",
				"description": "optional replay-protection key: re-sending the same " +
					"arguments with the same key returns the original result instead of " +
					"creating a second one",
			}
		}
	} else {
		props["query"] = map[string]any{
			"type":        "object",
			"description": "query parameters for " + r.Method + " " + r.Path,
			"additionalProperties": map[string]any{"anyOf": []any{
				map[string]any{"type": "string"},
				map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}},
		}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	// Marshaling a map[string]any of plain values cannot fail.
	b, _ := json.Marshal(schema) //nolint:errchkjson // see above
	return b
}

// takesIdempotencyKey reports whether a route honours §13.1's
// `Idempotency-Key`. `POST /v1/tasks`, `POST /v1/issues` and `POST
// /v1/handoffs` do, and the schema says so on those tools alone rather than
// everywhere — an argument a route ignores is a worse lie than a missing one.
func takesIdempotencyKey(r Route) bool {
	return r.Method == http.MethodPost && (r.Path == "/v1/tasks" || r.Path == "/v1/issues" || r.Path == "/v1/handoffs")
}

// hasBody reports whether a method carries a request body on this API.
// DELETE never does here: the one DELETE that is a tool takes its target
// entirely from the path.
func hasBody(method string) bool {
	return method == http.MethodPost || method == http.MethodPatch || method == http.MethodPut
}
