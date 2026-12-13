package store

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/lezli01/vincent/internal/chatstate"
	"github.com/lezli01/vincent/internal/github"
	"github.com/lezli01/vincent/internal/issueprovider"
	"github.com/lezli01/vincent/internal/taskstate"
)

// TaskState is the task lifecycle state (spec §6). It is an alias, not a
// second type: this list and taskstate's had already drifted apart once —
// `awaiting_input` existed in the state machine and not here, which would
// have silently under-counted the §11 caps — and a third copy must not
// become possible.
type TaskState = taskstate.State

// Task lifecycle states (spec §6), re-exported so store callers need not
// import taskstate for a literal.
const (
	TaskQueued        = taskstate.Queued
	TaskRunning       = taskstate.Running
	TaskAwaitingGate  = taskstate.AwaitingGate
	TaskAwaitingInput = taskstate.AwaitingInput
	// TaskAwaitingChildren is a fan-out parent waiting on its lanes (§7.6,
	// task 014). It holds no slot.
	TaskAwaitingChildren = taskstate.AwaitingChildren
	TaskBlocked          = taskstate.Blocked
	TaskPaused           = taskstate.Paused
	TaskDone             = taskstate.Done
	TaskAborted          = taskstate.Aborted
	TaskArchived         = taskstate.Archived
)

// StepRunState enumerates step-run attempt states (spec §5.4).
type StepRunState string

// Step-run attempt states (spec §5.4).
const (
	StepRunning     StepRunState = "running"
	StepSucceeded   StepRunState = "succeeded"
	StepFailed      StepRunState = "failed"
	StepInterrupted StepRunState = "interrupted"
	StepApproved    StepRunState = "approved"
	StepRejected    StepRunState = "rejected"
	StepSkipped     StepRunState = "skipped"
	// StepStopped is a `condition` step whose guard was false (§7.7, task
	// 015): the sequence ends here and the task is `done`. It is the one
	// state that is neither a success nor a failure of the step — the step
	// evaluated perfectly, and its answer was "stop".
	StepStopped StepRunState = "stopped"
)

// SkipReasonCondition is written to StepRun.SkipReason when a false `if:`
// guard skipped the step (§7.7, task 015). A human `skip` (§6) leaves it
// empty, which is what tells the two apart.
const SkipReasonCondition = "condition"

// NoTimeoutMS is a step_run's timeout_ms or check_timeout_ms when the attempt
// ran with no limit (task 177). Zero already means "not recorded".
const NoTimeoutMS = -1

// Project is a registered local git repository (spec §5.1).
type Project struct {
	ID               int64
	Name             string
	Path             string
	DefaultBranch    string
	DefaultWorkflow  string // "" = none
	MaxParallelTasks *int   // nil = unlimited (global cap still applies)
	// BranchTemplate names this project's branch convention; "" inherits
	// config.yaml's, and an unset config falls back to the built-in
	// vincent/{id}-{slug} (task 001).
	BranchTemplate string
	// IssueSource is the project's issue-source binding (task 142.6,
	// spec §5.1). Its zero value derives the source from origin.
	IssueSource IssueSource
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Issue providers a project may be bound to (task 142.6, spec §5.6).
// IssueProviderDerive is the stored "" — the source follows origin: github
// when origin is a github.com remote, none otherwise. Derive and none are
// the binding's own values; the provider ids are the registry's
// (internal/issueprovider, task 142.5), never a second spelling of them.
const (
	IssueProviderDerive = ""
	IssueProviderNone   = "none"
	IssueProviderGitHub = issueprovider.GitHub
	IssueProviderJira   = issueprovider.Jira
)

// IssueSource is a project's stored issue-source binding (task 142.6). It is
// daemon state only, edited through the project routes and never read from
// the repository (task 142 decision 5.2). The Jira fields are empty unless
// Provider is jira; JiraMappingJSON is a jiramap.Config in its persisted
// spelling, or "". JiraProjects are the Jira projects on JiraSite the
// binding syncs, at least one beside jira, in the order the binding names
// them (task 146); the site, the credential and the mapping are shared.
type IssueSource struct {
	Provider        string
	JiraSite        string
	JiraProjects    []JiraProject
	JiraMappingJSON string
}

// JiraProject is one Jira project a binding syncs: its key, and the
// optional JQL that narrows its issues ("" for all of them).
type JiraProject struct {
	Key string `json:"key"`
	JQL string `json:"jql,omitempty"`
}

// Equal reports whether b and o are the same binding, the projects compared
// in order.
func (b IssueSource) Equal(o IssueSource) bool {
	return b.Provider == o.Provider && b.JiraSite == o.JiraSite &&
		b.JiraMappingJSON == o.JiraMappingJSON && slices.Equal(b.JiraProjects, o.JiraProjects)
}

// JiraKeys is the bound Jira project keys, in the binding's order.
func (b IssueSource) JiraKeys() []string {
	keys := make([]string, len(b.JiraProjects))
	for i, p := range b.JiraProjects {
		keys[i] = p.Key
	}
	return keys
}

// Effective resolves the binding against what origin says: an explicit
// provider wins, and IssueProviderDerive is github exactly when originGitHub.
func (b IssueSource) Effective(originGitHub bool) string {
	if b.Provider != IssueProviderDerive {
		return b.Provider
	}
	if originGitHub {
		return IssueProviderGitHub
	}
	return IssueProviderNone
}

// Task is one unit of work delivered by running a workflow against a project
// (spec §5.3).
type Task struct {
	ID               int64
	ProjectID        int64
	Title            string
	Description      string
	Fields           map[string]string
	WorkflowName     string
	WorkflowSnapshot string
	BaseBranch       string
	BranchName       string
	// AdoptedBranch marks a task running on a branch vincent did **not** cut
	// (§10, task 125): the user named an existing branch and the third
	// worktree-creation mode adopted it. It decides two things nothing else
	// on the row can answer — that archive may never delete the branch (task
	// 064 decision 3) and that admission takes the adopt path — and it is
	// written in the creating transaction, never inferred from the branch
	// existing (decision 1).
	AdoptedBranch bool
	WorktreePath  string // "" until the worktree is created
	// BaseSHA is the commit BranchName was actually cut from, recorded when
	// the worktree path fetched BaseBranch from its upstream (§5.3, §10 —
	// task 056). "" means BaseBranch itself still names the fork point, which
	// is every task created before the fetch existed or with
	// `fetch_base_branch: false`.
	BaseSHA string
	// BaseRefresh is what the base-branch fetch and the local fast-forward
	// did when this task's worktree was created (§10, task 099), written in
	// the same statement as WorktreePath and BaseSHA. nil means the worktree
	// was never created, or was created before migration 0031 — and it stays
	// nil on a task that adopted a worktree someone else created, except a
	// chat handoff, which carries the chat's record over.
	BaseRefresh    *BaseRefresh
	Priority       int
	AgentOverride  string // task-level selection (spec §8.6); "" = none
	ModelOverride  string
	EffortOverride string
	// Restricted clamps every agent step of this task to
	// `permission_mode: restricted`, whatever the workflow wrote (§9.4, task
	// 096 decision 17). One-way: false runs the workflow as written, and
	// nothing makes a step looser than its workflow.
	Restricted bool
	// MaxTaskCostUSD is this task's own spend cap; 0 is none. The engine
	// applies the lower of it and config.yaml's `max_task_cost_usd` (§12.3,
	// task 096 decision 18).
	MaxTaskCostUSD float64
	State          TaskState
	CurrentStep    int
	BlockReason    string // set while State == TaskBlocked
	// BlockDetail is the daemon-authored sentence explaining BlockReason
	// (§5.3, issue #594); empty means no detail. Cleared with BlockReason.
	BlockDetail string
	// PauseRequested is a pause accepted while running but not yet taken
	// effect (spec §6). Persisted so a crash, which re-queues the task,
	// cannot discard it.
	PauseRequested bool
	// GlobalPause marks a pause — pending or taken — that the daemon-wide
	// pause made rather than a human on this task (task 149). `continue`
	// resumes exactly the tasks carrying it.
	GlobalPause bool
	// RetryCursorAt is the last human retry. The retry budget counts only
	// failed attempts after it, which is how retry resets it (§6, §7.2).
	RetryCursorAt *time.Time
	// PendingOverride is edit+retry text waiting for the next attempt's
	// step run; the actor drains and clears it (§6).
	PendingOverride *Override
	// PendingRepair is an ad-hoc repair the human asked for while the task
	// was blocked (§6, task 025). The actor runs it on the admission it
	// produced and drains it with the transition that returns the task to
	// `blocked`; leaving `blocked` any other way drops it, so a request can
	// never outlive the block it was made about.
	PendingRepair *RepairRequest
	// PendingFollowUp is a follow-up run a human asked for from `done` or
	// `aborted` (§6, task 027). Unlike a repair request it carries a cursor
	// into its own workflow, because a follow-up may be a whole multi-step
	// workflow and `current_step` stays where the finished run left it
	// (decision 4). It survives the block a failed follow-up step produces
	// and the retry that re-runs it, and is dropped by whatever returns the
	// task to a settled state.
	PendingFollowUp *FollowUpRequest
	// PendingInputJSON is the normalized InputRequest while the task is
	// awaiting_input (§7.4); "" otherwise. TransitionTask clears it on any
	// transition out of awaiting_input.
	PendingInputJSON string
	// AdmitNotBefore holds admission until this instant (§11, task 003); nil
	// means admissible now. Generic on purpose: the scheduler reads one
	// timestamp whatever put it there.
	AdmitNotBefore *time.Time
	// QueuedReason says why a queued task is waiting for something other than
	// a slot — `usage_limit` today. "" is the ordinary queue. It is not
	// BlockReason: that one means "set while blocked" (§14), and a queued task
	// carrying one would lie to every client that keys off it.
	//
	// Both clear on any transition *out of* queued, in TransitionTask rather
	// than in each caller, so a hold cannot outlive the queued period it
	// belongs to.
	QueuedReason string
	// ParentTaskID links a lane to the task whose `fan_out` step spawned it
	// (task 014, §7.6); nil for a root task. ParentStepIndex, LaneID and
	// LaneOrder are set with it and nil/empty without it: the step it came
	// from, the lane's id in that step, and the lane's **declared** position,
	// which is the order the join merges in — completion order would make a
	// re-run conflict differently and break recovery's idempotence
	// (decisions 7, 9).
	//
	// A lane is otherwise an ordinary task in every respect. These four
	// columns are the whole difference (decision 1).
	ParentTaskID    *int64
	ParentStepIndex *int
	LaneID          string
	LaneOrder       int
	// LaneRound is the fan_out round the lane was spawned in: the
	// `iteration` of the parent step's row that was open at the spawn
	// (task 080). Nil for a root task and for a lane spawned before the
	// column existed.
	LaneRound *int
	// SettledChildrenWatermark is how many **direct** children had settled
	// when the admission that parked this task started (§7.6, task 081
	// decision 1). It is the wake position of a parent parked under a
	// `schedule: eager` fan_out step: the scheduler re-queues it once the
	// live count exceeds this one, which is a predicate that clears itself
	// and so cannot spin the way "a child has settled" does.
	//
	// nil is barrier — every parent parked by a `schedule: barrier` step,
	// and every task that is not parked at all. TransitionTask clears it on
	// any transition out of `awaiting_children`, so it can never describe a
	// parked period other than the one that wrote it.
	SettledChildrenWatermark *int
	// CreatedByTaskID names the task whose agent created this one over MCP
	// (§13.4, task 057 decision 7). NULL — nil — is every task a human, the
	// CLI, the TUI or a `fan_out` step created; provenance is a fact about
	// the MCP path only.
	//
	// It is deliberately not ParentTaskID. That column is what `subtree.go`
	// counts children by for the `awaiting_children` join and what
	// ListTasks's ChildrenExclude filters roots by, so a task placed there
	// out of band would make its creator's `fan_out` step wait on a lane it
	// never spawned. This one is walked by nothing but `mcp.max_depth` and
	// `mcp.max_tasks`.
	CreatedByTaskID *int64
	// GitHubIssue is the issue this task was created from (§5.3, task 035),
	// captured once at creation and nil for every task created without one.
	// It is never re-fetched: every step renders `.Issue` from this snapshot,
	// which is why a step render still cannot fail for an external reason
	// (§8.4). A fan-out lane inherits its parent's copy verbatim.
	GitHubIssue *github.Issue
	// IssueID is the issue this task was created from (§5.6, task 130
	// decision 5): the authoritative edge to issues.id, read backwards to
	// answer "which tasks came from this issue". nil when there is none, or
	// once the issue was deleted — the column is ON DELETE SET NULL, so a
	// task outlives its issue (decision 6). A fan-out lane inherits it.
	IssueID *int64
	// Issue is that issue frozen at creation, the snapshot templates render
	// (decision 5, keeping task 035 decision 3). It is never re-fetched and
	// survives the issue's deletion; a fan-out lane inherits a copy.
	Issue *IssueSnapshot
	// GitHubPull is the pull request this task is linked to (§5.3, task 052),
	// nil for a task no pull request has ever matched.
	//
	// It is a **pointer**, not a snapshot: repo, number, who linked it, and
	// whether a human unlinked it. Everything renderable about the pull
	// request — title, state, draft, merged — is re-fetched on every render,
	// which is the deliberate opposite of GitHubIssue above. A non-nil value
	// with Suppressed set is the record of a human's refusal, not a link; the
	// reconciler reads it so the next tick does not re-apply what a person
	// just removed.
	GitHubPull *github.PullLink
	// WorkflowOrigin is where this task's workflow definition came from
	// (§5.3, task 043), captured once at creation beside WorkflowSnapshot.
	// nil means the origin was not recorded — a task created before migration
	// 0017 — and is reported as `unknown`, never re-derived from today's
	// registry: a re-lookup would report the shadowing this field exists to
	// make visible as though it had always been so.
	WorkflowOrigin *WorkflowOrigin
	CreatedAt      time.Time
	UpdatedAt      time.Time
	StartedAt      *time.Time
	FinishedAt     *time.Time
	ArchivedAt     *time.Time
	// ArchivedFrom is the settled state the task left for archived — done
	// or aborted — and empty on every task that is not archived (task
	// 134.3, migration 0042). finished_at cannot carry it: both states
	// stamp it. Store-only: no wire DTO repeats it; #751's lane SQL is the
	// consumer.
	ArchivedFrom TaskState
	// IssueWorktree is the task's role in its issue's worktrees (§5.3, §5.6,
	// task 134 decisions 7, 9; migration 0043): IssueWorktreeMain for a root
	// task working on the issue's main branch, IssueWorktreeSide for one that
	// asked for its own worktree with `merge_back`, and "" for every task
	// with no issue, every fan-out lane, and every row older than 0043.
	IssueWorktree string
	// EndSHA is the commit a main task's work ended on (134.12); "" until
	// that item writes it.
	EndSHA string
	// MergeOnConflict is a side task's `merge_back.on_conflict` —
	// MergeOnConflictBlock or MergeOnConflictAgent — and "" on every other
	// task (task 134 decision 12).
	MergeOnConflict string
	// MergeSourceTaskID is the side task a merge-back task merges into its
	// issue's main worktree (§5.6, task 134.14; migration 0044), and nil on
	// every other task — and on a merge-back whose source was deleted. A
	// merge-back is a main task that also carries its source's
	// MergeOnConflict.
	MergeSourceTaskID *int64
	// Delivery is what the task's last finished run delivered (§5.3, task
	// 137 decision 3; migration 0045): recorded by a step, or written
	// implicitly with the `→ done` transition. nil before a run records one,
	// after a follow-up re-admits the task, and on most tasks that finished
	// before 0045.
	Delivery *Delivery
	// BranchExplicit is create-time input, never stored or read back: the
	// caller named BranchName itself (`branch_name`, `existing_branch`, or a
	// chat's verbatim branch on handoff) rather than letting §5.3's chain
	// produce it. insertTaskTx reads it to tell a main task that may be bound
	// to its issue's main branch from one that named a different branch
	// (task 134 decision 3).
	BranchExplicit bool
	// ActingTaskID is create-time input, never stored or read back: the task
	// making this create, read by the API off the MCP creator or the
	// `X-Vincent-Task-Id` marker (task 137.4). insertTaskTx lets the claiming
	// handoff's own task add work to an issue a handoff item claims, and
	// refuses everyone else with *IssueInHandoffError (task 137 decision 14).
	ActingTaskID *int64
}

// The issue-worktree roles (task 134 decision 7).
const (
	IssueWorktreeMain = "main"
	IssueWorktreeSide = "side"
)

// The `merge_back.on_conflict` values (task 134 decision 12): `block` is
// fan_out's `merge.on_conflict: block`, `agent` tries a resolver first.
const (
	MergeOnConflictBlock = "block"
	MergeOnConflictAgent = "agent"
)

// Workflow origin scopes (task 043). The first three mirror workflow.Scope —
// the shadowing walk's three registry scopes — and `derived` is the one a
// registry can never produce: a fan-out lane's steps come from its parent's
// snapshot, resolved at the *parent's* creation (§7.6), so the lane never reads
// a registry at all.
const (
	WorkflowScopeBuiltin = "builtin"
	WorkflowScopeGlobal  = "global"
	WorkflowScopeProject = "project"
	WorkflowScopeDerived = "derived"
)

// WorkflowOrigin is a task's recorded workflow provenance (§5.3, task 043),
// stored as the JSON of `workflow_origin_json`.
//
// It is deliberately its own type rather than workflow.Origin: that one
// describes a registry *entry*, and this one describes a *task*, whose origin
// may be `derived` — a scope no entry has. The registry-backed shapes are
// converted from workflow.Origin at task creation.
//
// Frozen at creation and never recomputed. The digest therefore identifies the
// file version the task was created from, not the bytes the engine executes:
// include expansion (§7.9), fan-out resolution (§7.6) and `edit + retry` all
// rewrite WorkflowSnapshot afterwards, and `edit + retry` is independently
// audited through step_runs.prompt_override / run_override.
type WorkflowOrigin struct {
	// Scope is one of the WorkflowScope* constants above.
	Scope string `json:"scope"`
	// File is the source path relative to its scope root, forward-slashed —
	// `.vincent/workflows/adhoc.yaml`, `workflows/release.yaml`. Empty for
	// `builtin` and `derived`.
	File string `json:"file,omitempty"`
	// Digest is `sha256:<hex>` over the registry entry's source bytes as
	// loaded. Empty for `derived`.
	Digest string `json:"digest,omitempty"`
	// ParentTaskID names the task whose fan_out step spawned this lane; set
	// only for `derived`. Inheriting the parent's file and digest instead
	// would claim the lane's steps came from a file they did not come from.
	ParentTaskID *int64 `json:"parent_task_id,omitempty"`
}

// StepRun is one attempt at executing one step of one task; history is
// append-only (spec §5.4).
type StepRun struct {
	ID        int64
	TaskID    int64
	StepIndex int
	StepID    string
	StepType  string // agent | command | manual | condition | break | fan_out
	Attempt   int    // 1-based
	// Iteration is which pass of an enclosing `loop` produced this row —
	// 1-based, and 0 for every row outside a loop (§7.8, task 016
	// decision 7). Body steps share the loop's StepIndex, so this and StepID
	// together are what tell two of them apart.
	Iteration int
	// LoopItem is the `for_each` item this iteration ran on, empty for a
	// `count:` loop and outside a loop. It is recorded rather than
	// re-derived: it is the loop's extent, not a question, and re-asking it
	// mid-loop would re-index a resumed iteration onto different work
	// (decision 8).
	LoopItem string
	// LoopTotal is how many iterations the admission that wrote this row
	// planned to run: the `count:`, or the resolved `for_each` list length.
	// 0 means no extent was recorded — every row outside a loop, and every
	// row written before the column existed.
	//
	// Like LoopItem it is written once, at insert, and never updated: it is
	// what *that* admission planned, not a running total (migration 0026).
	LoopTotal     int
	State         StepRunState
	Agent         string // adapter name; agent steps only
	Model         string // resolved model as passed to the adapter (spec §8.6); "" = CLI default
	Effort        string // resolved effort as passed to the adapter; "" = CLI default
	PID           *int   // while running
	ProcStartedAt *time.Time
	// ProcIdentity is the platform-native identity of that process, read
	// beside the PID at spawn and compared byte-for-byte by §12.4 recovery
	// (issue #149, migration 0013). It is opaque: nothing parses it. nil
	// means none was journaled — a pre-0013 row, or a spawn whose identity
	// read failed — and recovery then falls back to the ProcStartedAt
	// tolerance.
	ProcIdentity *string
	// ContainerID is the container the step's process ran inside (§16,
	// migration 0021). nil means the host, which is every row of an
	// installation that never sets `container.image`.
	//
	// It is the recovery identity for a containerized run: the host PID a row
	// journals names the `docker exec` client, not the process inside, so
	// §12.4 removes the container instead of killing a PID — after confirming
	// the container still carries the label naming this task.
	ContainerID   *string
	ExitCode      *int
	CheckExitCode *int
	FailureReason string
	// SkipReason says why a `skipped` row is skipped: SkipReasonCondition
	// for a false guard, empty for the human `skip` action (§6, §7.7).
	SkipReason    string
	ResultSummary string
	// StdoutTail is the stdout-only tail of a command step's attempt, and is
	// what §8.4 means by `.Steps.<id>.Result` for a command step (issue #311,
	// migration 0025). ResultSummary keeps *both* streams and stays the
	// human-facing summary; this is the machine-facing one, so a `for_each:`
	// (§7.6, §7.8) splitting `.Result` into items cannot pick up a progress
	// meter or a `Switched to branch …` as an item.
	//
	// nil means none was recorded — a pre-0025 row, and every step type that
	// runs no command — and readers fall back to ResultSummary, so a task
	// already in flight over an upgrade renders as it did. A non-nil empty
	// string is a command that wrote nothing to stdout, which is a different
	// fact and reads as an empty `.Result`.
	StdoutTail *string
	// StatusMessage is what the step said about *itself* (§5.4, task 036):
	// short free text its own process wrote through
	// `POST /v1/tasks/{id}/steps/{step_id}/status`. Empty is the ordinary
	// case — a step with nothing to say says nothing, and the step types that
	// run no process never say anything.
	//
	// It is never written by UpdateStepRun, only by SetStepRunStatus. That is
	// what makes the last live value survive onto the finished row: the
	// actor's own final write does not carry the column, so it cannot clobber
	// a status the step set from another goroutine seconds earlier.
	StatusMessage string
	// PromptOverride and RunOverride record the text a human supplied for
	// this attempt via edit+retry (spec §6). Empty on every other attempt,
	// including later automatic retries of the same step: the edit happened
	// at a point in time, even though the snapshot keeps it thereafter.
	PromptOverride string
	RunOverride    string
	// The rendered input this attempt was handed (migration 0027, §5.4): the
	// §8.4 render as the adapter or the shell received it, not the template
	// the snapshot keeps. `prompt_override` and friends stay what they are —
	// the human's edit — and are empty on the ordinary attempt these describe.
	//
	// nil means none was recorded: a pre-0027 row, and every field the step
	// type has no input for. A non-nil empty string is a genuinely empty
	// render, which is a different fact and is why these are pointers.
	//
	// RenderedIf is display only. A guard is re-evaluated every time it is
	// reached and is never sticky (task 015 decision 10); nothing reads this
	// back to decide anything. It records what the guard rendered *to*, beside
	// the raw template ResultSummary already carries.
	//
	// Each is bounded at StepInputLimit bytes on a rune boundary by the store's
	// own writers, and InputTruncated says a cut happened — false on a pre-0027
	// row, which recorded nothing to cut.
	RenderedPrompt  *string
	RenderedRun     *string
	RenderedCheck   *string
	RenderedIf      *string
	RenderedForEach *string // JSON array of the resolved `for_each` items
	InputTruncated  bool
	// The run-time resolution behind this attempt: which level supplied the
	// agent, model and effort, and the limits and shell the step actually ran
	// under. Empty string / 0 mean not recorded — a pre-0027 row, and every
	// field the step type has no resolution for — following LoopTotal's
	// precedent, so a reader falls back to what it did before.
	//
	// Persisted rather than re-resolved on read, on purpose: `config.yaml`
	// hot-reloads (§12.3) and a task's overrides are patchable, so asking the
	// resolver later can name a different level than the one that actually
	// supplied the value.
	AgentSource    string // agent.Source: step|task|workflow|adapter
	ModelSource    string
	EffortSource   string
	PermissionMode string // agent.PermissionMode: full-auto|restricted
	TimeoutMS      int64  // NoTimeoutMS = the attempt ran with no limit
	CheckTimeoutMS int64  // likewise
	Shell          string // resolved shell name for a command step
	WorkDir        string
	// HeadStart and HeadEnd are the worktree's HEAD sha when this attempt
	// started and when it ended (task 168.5, migration 0068): the commit range
	// the attempt covered, which is what `diff?step_run=` diffs (§13.2).
	//
	// HeadStart is written at insert, before the step's process runs
	// (crash-first), and HeadEnd by the UpdateStepRun that finalizes the row.
	// nil means not recorded: a pre-0068 row, a step type that runs nothing in
	// the worktree, a task with no worktree, a HEAD that could not be read,
	// and — for HeadEnd — an attempt still running or one §12.4 recovery
	// finalized, which did not see it end. A sha names commits only, so what
	// an attempt left uncommitted is never inside the range.
	HeadStart      *string
	HeadEnd        *string
	TranscriptPath string
	InputTokens    *int64
	OutputTokens   *int64
	CostUSD        *float64 // nil when the agent doesn't report cost
	// InputWaitMS is the time this attempt spent in awaiting_input (§7.4),
	// excluded from duration metrics (§17).
	InputWaitMS int64
	StartedAt   time.Time
	FinishedAt  *time.Time
}

// StepRef names one step's run history — the position a `step_runs` row
// belongs to.
//
// It is four values because an index alone stopped identifying a step twice.
// A `parallel` group's sub-steps share the group's StepIndex and are told
// apart by StepID (task 014 decision 16); a `loop` body's steps share the
// loop's StepIndex *and* repeat, and are told apart by Iteration as well
// (§7.8, task 016 decision 7). Outside both, StepID is the step's own id and
// Iteration is 0, so the extra fields cost an ordinary step nothing.
type StepRef struct {
	TaskID    int64
	StepIndex int
	StepID    string
	// Iteration is the 1-based pass of an enclosing loop; 0 outside one.
	Iteration int
}

// Override is the prompt or command a human supplied with `edit + retry`
// (spec §6). Exactly one field is set: a prompt for an agent step, a run for
// a command step.
type Override struct {
	Prompt string `json:"prompt,omitempty"`
	Run    string `json:"run,omitempty"`
}

// Empty reports whether the override carries nothing.
func (o Override) Empty() bool { return o.Prompt == "" && o.Run == "" }

// RepairRequest is one ad-hoc repair a human asked for from `blocked` (§6,
// task 025): what to tell the agent, and optionally which agent to tell.
//
// Prompt is literal text, never a `text/template` source. It is prose typed
// at a form, and §8.4 renders with `missingkey=error` — a stray `{{` in prose
// would fail the repair before the process started. The surrounding failure
// context is assembled by the daemon, not templated by the user.
//
// BlockReason is the reason the task carried when the repair was launched.
// It rides the request because `applyChange` clears `block_reason` on any
// move off `blocked`, and the repair has to put the *same* reason back when
// it returns the task there: a repair decides nothing about the blocked step.
type RepairRequest struct {
	Prompt      string `json:"prompt"`
	Agent       string `json:"agent,omitempty"`
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	BlockReason string `json:"block_reason,omitempty"`
}

// Empty reports whether the request carries no work to do.
func (r RepairRequest) Empty() bool { return r.Prompt == "" }

// Follow-up run forms (§6, task 027 decision 3). The form says what the
// operator asked for; the daemon compiles all three into one workflow, so
// the engine has exactly one shape to execute.
const (
	// FollowUpAgent is a free-form agent prompt.
	FollowUpAgent = "agent"
	// FollowUpCommand is a shell command, run under the daemon's shell
	// (§8.3).
	FollowUpCommand = "command"
	// FollowUpWorkflow is a named workflow from the registry, run against the
	// finished task's worktree instead of a new one.
	FollowUpWorkflow = "workflow"
)

// FollowUpRequest is one follow-up run a human asked for from `done` or
// `aborted` (§6, task 027): what to run, how to select an agent for it, where
// the task must be returned to, and how far through it the daemon has got.
//
// Prompt and Run are literal text, never `text/template` sources, for the
// reason RepairRequest.Prompt is: they are typed at a form, and §8.4 renders
// with `missingkey=error`. The daemon escapes them when it compiles Workflow.
//
// Workflow is the *spliced* follow-up workflow — includes expanded and
// fan-out lanes resolved, exactly as a task's snapshot is at creation (§7.9,
// §7.6). It is stored rather than re-derived so a registry edit mid-follow-up
// cannot mutate a run in flight, which is §5.3's rule applied to this second
// cursor.
type FollowUpRequest struct {
	// Form is one of FollowUpAgent, FollowUpCommand or FollowUpWorkflow. It
	// is what the operator asked for, kept for clients to render; execution
	// reads Workflow alone.
	Form string `json:"form"`
	// Prompt, Run and WorkflowName are what was typed, one per form.
	Prompt       string `json:"prompt,omitempty"`
	Run          string `json:"run,omitempty"`
	WorkflowName string `json:"workflow_name,omitempty"`
	// Workflow is the compiled, spliced follow-up workflow's YAML.
	Workflow string `json:"workflow"`
	// Agent, Model and Effort stand in for the step level of §8.6's chain,
	// exactly as a repair's do — except that an explicit field on a step of a
	// workflow-form follow-up still outranks them, because that is what §8.6
	// already says about a step field (decision 12).
	Agent  string `json:"agent,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// Fields is this round's `.Task.Fields` (issue #369, task 027 decisions 13
	// and 14): the task's fields with the request's laid over them and — for
	// the workflow form — the named workflow's declared defaults applied and
	// validated (§8.1.2). It is round-scoped: the engine lays it over the task
	// row's fields for this round only, and the task row keeps what creation
	// recorded. nil means the round renders the task's own fields.
	Fields map[string]string `json:"fields,omitempty"`
	// Origin is the state the follow-up was launched from, and the state the
	// task is returned to when it ends (decision 5). A follow-up decides
	// nothing about the task's verdict.
	Origin TaskState `json:"origin"`
	// Round is 1-based and is what places this run's rows in the cursor space
	// past the snapshot's last step: they sit at
	// `len(snapshot.Steps) + Round - 1` (decision 2).
	Round int `json:"round"`
	// Cursor is how many steps of Workflow have finished — the follow-up's
	// own step cursor (decision 4). `current_step` is left where the finished
	// run put it and is never walked by a follow-up.
	Cursor int `json:"cursor"`
	// ActingTaskID is the task asking for the follow-up, never persisted: the
	// claiming handoff's own task may re-admit a task of an issue it claims,
	// and anyone else is refused with *IssueInHandoffError (task 137.4).
	ActingTaskID *int64 `json:"-"`
	// Abandoned marks a follow-up a human ended with `skip` from the block a
	// failed step produced (decision 6). The record is kept rather than
	// dropped because Origin is still needed: the next admission restores
	// `done` or `aborted` without running anything.
	Abandoned bool `json:"abandoned,omitempty"`
}

// Empty reports whether the request carries no work to do. A request with no
// compiled workflow can neither run nor say where to return the task, which
// is the same thing.
func (r FollowUpRequest) Empty() bool { return r.Workflow == "" }

// Candidate is one queued task considered for admission, carrying the cap
// context the scheduler needs to decide (spec §11). The slot counts are as
// of the query; the scheduler adds its own in-flight admissions on top,
// which SQL cannot see.
type Candidate struct {
	Task Task
	// ProjectSlots is how many of the project's tasks already hold a slot.
	ProjectSlots int
	// ProjectCap is the project's max_parallel_tasks; nil = unlimited.
	ProjectCap *int
	// OpenStepRuns is how many of the task's step runs are still marked
	// `running`. A queued task must have none: §12.4 finalizes the previous
	// attempt before the task returns to the queue. Any other number means
	// the task was never reconciled, and admitting it would start a second
	// attempt against a first one the database still calls live (issue #142).
	OpenStepRuns int
	// DirClaimants is how many *other* unarchived owners — tasks and chats
	// both — already hold a working directory on this task's branch in this
	// project (task 125 decision 2). It is only ever non-zero for a task that
	// adopted its branch: every other branch name is unique among unarchived
	// tasks by claimBranchTx, and git cannot put one branch in two working
	// trees anyway.
	//
	// A main-role task of an issue is never held by it, legacy rows bound as
	// adopted included: its issue's main tasks share one directory by
	// transfer (task 134.12), and IssueOccupied is what serialises them.
	//
	// The scheduler skips such a candidate and reconsiders it on the next
	// walk, the way it skips a project at its cap: the condition clears on
	// its own when the claimant is archived, and burning a `blocked` state on
	// it would cost a human a retry for nothing.
	DirClaimants int
	// IssueOccupied is true only for a main-role candidate whose issue's main
	// worktree has an occupant other than the candidate itself (task 134
	// decisions 7, 8; issueMainOccupantSQL is the definition). The scheduler
	// skips such a candidate the way it skips one whose directory is
	// claimed: it stays queued and is reconsidered on the next walk. Always
	// false for side-role and role-less tasks.
	IssueOccupied bool
}

// Unreconciled is one task whose state and its step runs contradict each
// other — a step run still marked `running` under a task that cannot possibly
// be executing (§12.4). See UnreconciledTasks for what "cannot possibly" means
// here.
type Unreconciled struct {
	TaskID       int64
	State        TaskState
	OpenStepRuns int
}

// Event is a durable state event (spec §13.3). ID doubles as the SSE
// Last-Event-ID cursor.
type Event struct {
	ID        int64
	TS        time.Time
	Type      string
	TaskID    *int64
	ProjectID *int64
	Payload   json.RawMessage

	// follow is an event the same commit appended right after this one —
	// the `issue.lane_changed` a task write caused (task 134.6) — published
	// by notify straight after it. Riding the causing event keeps every
	// caller's single post-commit notify correct without each one learning
	// that a task write can announce two things.
	follow *Event
	// queued is set once the event has entered the publication queue, so
	// commitTx and a caller's notify cannot both deliver it (review F2).
	// Guarded by eventPublisher.mu.
	queued bool
}

// Chat is a titled conversation with an agent, scoped to a project and
// running in its own git worktree and `vincent/{id}-{slug}` branch (spec
// §5.5, task 063). It is a first-class entity beside Task, not a task with a
// different shape: it has no workflow snapshot, no step ledger and no §6
// lifecycle, and it never appears on the task board.
type Chat struct {
	ID        int64
	ProjectID int64
	Title     string
	State     chatstate.State
	// Agent is the adapter this chat talks to. It is fixed at creation and
	// must be one that can resume its own session (§9.1): a chat whose
	// adapter changed mid-conversation would resume an id another CLI never
	// issued.
	Agent          string
	Model          string
	Effort         string
	PermissionMode string
	Branch         string
	// AdoptedBranch marks a chat running on a branch vincent did not cut
	// (§10, task 125), exactly as a task's does.
	AdoptedBranch bool
	BaseBranch    string
	BaseSHA       string
	// BaseRefresh is the chat's worktree-creation record, exactly as a
	// task's is (§10, task 099). It stays on the row after a handoff, as
	// history, the way BaseSHA does.
	BaseRefresh *BaseRefresh
	// WorktreePath is the §10 claim. Empty once archived, which is what
	// takes the directory out of gc's claim set.
	WorktreePath string
	// SessionID is the agent CLI's own conversation id, resumed on the next
	// turn (§7.3, amended for chats). Empty before the first turn finishes.
	SessionID string
	// PendingInput is the §7.4 request this chat is waiting on, verbatim as
	// the API renders it. Non-nil exactly in `awaiting_input`.
	PendingInput json.RawMessage
	// HandoffTaskID names the task this chat was handed off to (task 074).
	// It is the one authoritative edge between the two records; a task's
	// `source_chat_id` is this column read backwards. Non-nil exactly in
	// `handed_off`, unless that task has since been deleted.
	HandoffTaskID *int64
	// LinkedTaskID names the task this chat was opened on (task 119): the
	// chat works in that task's worktree and branch, and while it is open the
	// task is locked. Nil for a free chat. A linked chat's WorktreePath is
	// always empty — the task keeps the §10 claim, and chatrun resolves the
	// task's path at the start of every turn.
	LinkedTaskID *int64
	// OpeningContext is the task context assembled when a linked chat was
	// opened, prepended to its first turn's prompt only.
	OpeningContext string
	// IssueID names the issue this chat was opened on (task 140): it holds
	// that issue's main worktree, as a main-role task does, and its branch is
	// the issue's main branch. Nil for a free or a linked chat.
	IssueID *int64
	// EndSHA is the commit an issue chat's work ended on, stamped when it
	// let go of the main worktree (task 140 decision 3), as Task.EndSHA is.
	EndSHA string
	// QueuePaused is a queue a turn's non-`done` ending stopped from
	// draining (task 156 decision 3): it stays paused until a human resumes
	// or clears it. QueuePauseReason says which ending paused it — a turn
	// failure reason, `interrupted`, or `canceled`.
	QueuePaused      bool
	QueuePauseReason string
	// QueuedCount is how many follow-up messages wait behind the live turn
	// (task 156). It is read with the row, never written through it.
	QueuedCount int
	// Draft is the composer text not yet sent, and Stash the one slot a
	// draft can be set aside in (task 164, §5.5). The daemon owns both so
	// they follow the chat across clients and restarts; both are cleared
	// when the chat ends. DraftUpdatedAt is nil before the first write.
	Draft          string
	Stash          string
	DraftUpdatedAt *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
	// LastViewedAt is when a person last looked at the chat (task 165): one
	// value per chat, shared by every client, since the installation has no
	// per-user identity. Nil = never viewed. Only MarkChatViewed writes it.
	LastViewedAt *time.Time
	// Unread is derived, never stored: the chat's latest terminal turn ended
	// after LastViewedAt (or exists at all when it is nil). See chatUnreadExpr.
	Unread bool
	// ResumeAt and PendingPreamble are the plan for the chat's next turn
	// that a rewind or a fork leaves (task 167 decisions A and G). ResumeAt
	// is the claude assistant-message uuid the next turn resumes SessionID
	// at, forking the session there; PendingPreamble is the bounded seeded
	// context the next turn starts a fresh session with instead, for an
	// adapter that cannot resume at a message. "" is "none" for both.
	ResumeAt        string
	PendingPreamble string
	// ForkedFromChatID and ForkedFromSeq name the chat and turn this chat
	// was forked from (task 167.6). Nil for a chat that is not a fork. The
	// column has no foreign key: the source may since have been permanently
	// deleted, which ExistingChatIDs tells a reader.
	ForkedFromChatID *int64
	ForkedFromSeq    *int
	// ForkedFromAgent is the agent the source chat ran on, recorded at the
	// fork (task 171 decision 5) so the label outlives the source. "" for a
	// chat that is not a fork, and for a fork made before migration 0073.
	ForkedFromAgent string
}

// Linked reports whether the chat is linked to a task (task 119), which is
// what selects §5.5's linked transition table.
func (c *Chat) Linked() bool { return c.LinkedTaskID != nil }

// OnIssue reports whether the chat was opened on an issue (task 140).
func (c *Chat) OnIssue() bool { return c.IssueID != nil }

// Kind is the §5.5 transition table the chat follows.
func (c *Chat) Kind() chatstate.Kind {
	switch {
	case c.Linked():
		return chatstate.KindLinked
	case c.OnIssue():
		return chatstate.KindIssue
	default:
		return chatstate.KindFree
	}
}

// ChatTurn is one exchange: a human message and the agent run it produced
// (spec §5.5, §14). Its accounting columns are step_runs' — tokens, cost,
// duration, pid, exit code, proc identity — because closing the accounting
// gap is half of what chats are for; `step_runs` itself is untouched, and
// `step_runs.task_id` stays NOT NULL.
type ChatTurn struct {
	ID     int64
	ChatID int64
	// Seq is 1-based position in the conversation, unique per chat.
	Seq    int
	Prompt string
	State  chatstate.TurnState
	// FailReason is the shared snake_case vocabulary internal/taskrun and
	// internal/worktree own — `session_lost`, `timeout`, `agent_error`. A
	// reason means the same thing wherever it originated.
	FailReason   string
	ErrorMessage string
	ResultText   string
	SessionID    string
	InputTokens  int64
	OutputTokens int64
	CostUSD      *float64
	ExitCode     *int
	PID          *int
	ProcIdentity *string
	StartedAt    time.Time
	EndedAt      *time.Time
	DurationMS   *int64
	// SessionInputTokens and SessionOutputTokens are the session's running
	// totals as the agent reported them, set only for an adapter whose
	// figures are session-wide (agent.CumulativeUsage, copilot). InputTokens
	// and OutputTokens are then this turn's share: these minus the same
	// session's previous turn's (task 138.11 decision 1, §9.9).
	SessionInputTokens  *int64
	SessionOutputTokens *int64
	// CacheReadTokens and CacheCreationTokens are the turn's cache spend,
	// which InputTokens leaves out (task 157 decision 3); on a
	// CumulativeUsage adapter they are this turn's share of the session
	// cache totals in SessionCacheReadTokens and SessionCacheCreationTokens.
	// ContextTokens is the prompt size of the run's last top-level model
	// call and ContextWindow its model's window (decisions 1 and 2). nil is
	// unreported for every one of them, never zero.
	CacheReadTokens            *int64
	CacheCreationTokens        *int64
	ContextTokens              *int64
	ContextWindow              *int64
	SessionCacheReadTokens     *int64
	SessionCacheCreationTokens *int64
	// Model, Effort and PermissionMode are what the turn ran with (task 162
	// decision 7): its override, else the chat's setting when the row was
	// written. "" is "not recorded" — a turn from before migration 0062 —
	// never back-filled from the chat's current values. Effort is also ""
	// when neither the turn nor the chat named one.
	Model          string
	Effort         string
	PermissionMode string
	// MentionContext is the block the turn's `#issue-N`, `#task-N`, `#pr-N`
	// and `@path#Lx-y` mentions expanded into when it started (task 166
	// decision 2): what rode ahead of Prompt, which stays the text the human
	// typed. "" is "nothing expanded".
	MentionContext string
	// CheckpointSHA is the snapshot commit of the worktree taken before the
	// turn's agent started, referenced as refs/vincent/<install>/chats/<chat>/turn-<seq>,
	// and HeadBefore the HEAD it is parented on (task 167.2). HeadAfter is
	// HEAD when the turn ended. "" is "none": a turn from before migration
	// 0066, or one that ended before its checkpoint was taken.
	CheckpointSHA string
	HeadBefore    string
	HeadAfter     string
	// RewoundAt and RewindID mark a turn a rewind took out of the
	// conversation (task 167 decision F): it and every later turn, all under
	// the one RewindID. Nil and "" for a turn in the conversation. Only
	// RewindChatConversation writes them; the row is otherwise kept as it
	// was, and its tokens and cost still count (§17).
	RewoundAt *time.Time
	RewindID  string
	// Seeded is a turn that started a fresh agent session with a replay of
	// the earlier conversation instead of resuming the agent's own (task 167
	// decision G): every surface says "seeded, not resumed".
	Seeded bool
	// ResumeAnchor is the claude assistant-message uuid the turn resumed its
	// session at (task 167 decision A). "" is "none".
	ResumeAnchor string
}

// TurnSettings are a turn's per-turn overrides of its chat's model, effort
// and permission mode (task 162 decision 6). An empty field is "no override".
type TurnSettings struct {
	Model          string
	Effort         string
	PermissionMode string
}

// Empty reports whether s overrides nothing.
func (s TurnSettings) Empty() bool {
	return s.Model == "" && s.Effort == "" && s.PermissionMode == ""
}

// Resolve is s over c's own settings: each non-empty field wins.
func (s TurnSettings) Resolve(c *Chat) TurnSettings {
	out := TurnSettings{Model: c.Model, Effort: c.Effort, PermissionMode: c.PermissionMode}
	if s.Model != "" {
		out.Model = s.Model
	}
	if s.Effort != "" {
		out.Effort = s.Effort
	}
	if s.PermissionMode != "" {
		out.PermissionMode = s.PermissionMode
	}
	return out
}

// ChatWorktreeClaim is one chat's claim on a data-root directory (§10). It
// mirrors WorktreeClaim, and gc unions the two sets: the roots are shared, so
// a chat's worktree that no set named would be deleted as a stray.
type ChatWorktreeClaim struct {
	ChatID int64
	Path   string
	State  chatstate.State
}
