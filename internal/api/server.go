package api

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lezli01/vincent/internal/agent"
	"github.com/lezli01/vincent/internal/backupsched"
	"github.com/lezli01/vincent/internal/chatrun"
	"github.com/lezli01/vincent/internal/config"
	"github.com/lezli01/vincent/internal/container"
	"github.com/lezli01/vincent/internal/events"
	"github.com/lezli01/vincent/internal/github"
	"github.com/lezli01/vincent/internal/gitx"
	"github.com/lezli01/vincent/internal/mcp"
	"github.com/lezli01/vincent/internal/release"
	"github.com/lezli01/vincent/internal/store"
	"github.com/lezli01/vincent/internal/taskrun"
	"github.com/lezli01/vincent/internal/trigger"
	"github.com/lezli01/vincent/internal/version"
	"github.com/lezli01/vincent/internal/workflow"
	"github.com/lezli01/vincent/internal/worktree"
)

// Deps are the daemon facilities the API serves from.
type Deps struct {
	// Token is the bearer token every non-health request must present.
	Token string
	// Config returns the current effective configuration (hot-reloaded).
	Config func() config.Config
	// StartedAt is the daemon start time, for uptime reporting.
	StartedAt time.Time
	// ListenAddr is the effective bound address.
	ListenAddr string
	// Dirs are the resolved §12.2 directories, reported by /v1/doctor.
	Dirs config.Dirs
	// LogPath is the daemon log file, likewise for /v1/doctor. It is passed
	// in rather than derived because internal/daemon owns that path and
	// nothing here may import it (task 005 decision 6).
	LogPath string
	// TailLog reads the daemon log's trailing lines for /v1/doctor; nil means
	// the report carries the log's stat without a tail.
	TailLog func(path string, n int) ([]string, error)
	// RequestStop triggers a graceful daemon shutdown; it must not block.
	RequestStop func()
	// Logger receives request and panic logs.
	Logger *slog.Logger
	// Store is the persistence layer.
	Store *store.Store
	// Containers resolves a `container.runtime` value to the Runtime that
	// drives it, for the §16 creation gate and `GET /v1/info` (task 061).
	// Nil means container.New; tests substitute a fake so no handler test
	// needs docker.
	Containers func(binary string) container.Runtime
	// Git runs git commands for registration validation.
	Git *gitx.Git
	// GitHub reads GitHub issues and pull requests for the §13.2 GitHub
	// endpoints and the `github_pull` field on POST /v1/tasks. Nil is tolerated
	// (tests without it, and any build that never wires one) — the capability
	// probe then answers "no credential" and the issue endpoints refuse,
	// which is exactly what a daemon with no reachable GitHub reports.
	GitHub *github.Client
	// IssueSources is each provider's issue source as the daemon has it now,
	// for a re-pull (task 172 decision 10, POST /v1/issues/{id}/refresh). Nil
	// answers every re-pull source_unavailable.
	IssueSources IssueSourceFunc
	// JiraHTTP is the HTTP client GET /v1/projects/{id}/jira probes Jira
	// with (task 142.12). Nil is a default client with a sane timeout; tests
	// substitute one bound to an httptest fake.
	JiraHTTP *http.Client
	// Environ is the process environment the Jira credential is resolved
	// from (through config.yaml's environment block). Nil is os.Environ;
	// tests substitute a fixed list so no real variable is read.
	Environ func() []string
	// Worktrees removes task worktrees during forced project deletion.
	Worktrees *worktree.Manager
	// Agents is the adapter registry, for task-override validation.
	Agents *agent.Registry
	// Workflows is the workflow registry (§5.2), serving /v1/workflows.
	Workflows *workflow.Registry
	// Runner applies the §6 human actions. The engine owns them because it
	// owns the live runs they reach and the step_run rows they close; this
	// package only maps them onto HTTP.
	Runner *taskrun.Runner
	// Chats runs chat turns (§5.5, task 063). It is a second runner rather
	// than a mode of the first because a chat turn is never queued and never
	// goes through internal/scheduler (decision 1). Nil is tolerated (tests
	// without one) — the chat action routes then answer 500, the way the
	// task actions do without a Runner.
	Chats *chatrun.Runner
	// Catalog serves /v1/agents and /v1/info agent availability from the
	// §9.6 binary-identity cache: fresh by construction, stat-cheap per
	// request. Nil is tolerated (tests without adapters) — /v1/info then
	// reports no agents and /v1/agents answers 500.
	Catalog *agent.CatalogCache
	// Skills serves GET /v1/chats/{id}/skills from the §9.6 per-directory
	// skill cache (task 124.9, #505): TTLs, single flight and the kept list
	// on a failed probe are the cache's, and the route only maps its answer.
	// The chat runner invalidates the same cache when a turn ends. Nil is
	// tolerated (tests without one) — the route then answers 500.
	Skills *agent.SkillCache
	// WakeRunner nudges task admission after a task is created; it must not
	// block. Nil is tolerated (tests without a runner).
	WakeRunner func()
	// OnProjectsChanged is called after a project is registered, re-pointed,
	// or deleted, so the workflow registry can follow the project scopes
	// (§5.2). Nil is tolerated.
	OnProjectsChanged func()
	// Broker feeds the SSE endpoints (§13.3). Nil is tolerated (tests
	// without streaming); the endpoints then answer 500.
	Broker *events.Broker
	// Reclaimer serves /v1/maintenance and the /v1/info orphan count
	// (task 005, §10). Nil is tolerated (tests without a data dir) — the
	// maintenance endpoints then answer 500 and /v1/info reports no orphans.
	Reclaimer *taskrun.Reclaimer
	// ApplyConfig installs a configuration PATCH /v1/config just wrote, before
	// the response is sent (task 060 decision 5). It is the same function the
	// config.Watch callback calls, so the `listen` pin and the branch_template
	// fallback apply on both paths — one applier, two callers, idempotent.
	// Nil is tolerated (tests without a daemon); the file is still written.
	ApplyConfig func(config.Config)
	// UpdateStatus returns the daemon's cached release check (task 055,
	// §13.2). It serves **only** the cache: GET /v1/update never makes an
	// outbound call, which is what keeps `update.check: false` a literal
	// promise — a request-triggered refresh would have the daemon making
	// exactly the call the user disabled. `vincent update --check` asks
	// GitHub itself instead (decision 3).
	//
	// Nil is tolerated (tests without a poller); the endpoint then reports
	// the never-polled, disabled state, which is the truth for that daemon.
	UpdateStatus func() release.Status
	// BackupStatus returns the scheduled-backup timer's in-memory status
	// (task 115), which GET /v1/doctor renders as its backup group. Nil is
	// tolerated (tests without a timer); the group then reads unknown and
	// never raises a problem.
	BackupStatus func() backupsched.Status
	// Triggers, TriggerRegistry and TriggerWriter serve the §13.2 trigger
	// routes (task 096). The manager arms, dry-runs and ingests; the registry
	// is the files; the writer edits them. Nil is tolerated (tests without
	// triggers) — the routes then answer 500.
	Triggers        *trigger.Manager
	TriggerRegistry *trigger.Registry
	TriggerWriter   *trigger.Writer
}

// AgentStatus is one adapter's availability as reported by /v1/info
// (spec §9.5).
type AgentStatus struct {
	Name          string `json:"name"`
	Available     bool   `json:"available"`
	Path          string `json:"path,omitempty"`
	Version       string `json:"version,omitempty"`
	SupportsInput bool   `json:"supports_input"`
	// VersionVerdict, TestedVersions and RestrictedVerdict are the two health
	// facets task 041 added beside the three /v1/info already carried
	// (installed, authenticated, and the §7.4 protocol half of
	// protocol-compatible). Both are advisory here; the restricted one is
	// what task creation refuses on (§9.4).
	VersionVerdict    string `json:"version_verdict"`
	TestedVersions    string `json:"tested_versions,omitempty"`
	RestrictedVerdict string `json:"restricted_verdict"`
	// LoggedIn is a definite boolean where the adapter's probe answers
	// (claude's `auth status`, codex's `login status`, cursor's `status`) and
	// null where it cannot — a timeout, an unreadable reply, or a claude
	// outside the builds that ship the subcommand. The distinction carries
	// weight: an installed-but-unauthenticated CLI probes as available and
	// then fails every run (spec §9.5).
	LoggedIn *bool  `json:"logged_in"`
	Error    string `json:"error,omitempty"`
	// Quota is this adapter's usage window as the daemon last observed it
	// (task 026); null when nothing has been observed. It is the same block
	// GET /v1/agents carries, and is served here so the board header — which
	// reads /v1/info — needs no second fetch to render a badge.
	Quota *quotaResponse `json:"quota"`
}

// Server is the vincent HTTP API server.
type Server struct {
	// beforeChatHunkApply is a test seam, nil in production: it runs in a
	// reject, with the request's context, once the hunk is found and before
	// it is reverse-applied, so a test can have the client leave exactly
	// there (review F6 of #1037).
	beforeChatHunkApply func(ctx context.Context)

	deps    Deps
	handler http.Handler
	// inner is the route mux below recover → log → auth: what an in-process
	// replay reaches, as MCP's does (task 096 decision 30).
	inner   http.Handler
	httpSrv *http.Server
	// snaps memoizes parsed workflow snapshots for the task list's step
	// columns; entries are immutable, so it needs no invalidation (§18).
	snaps *snapshotCache
	// origins remembers each project path's origin verdict briefly, for
	// project renderings (review F2).
	origins *originCache
	// mcp serves §13.4's Model Context Protocol endpoints from this same
	// listener (task 057 decision 1). It is built here rather than by the
	// daemon so it can be handed the pre-auth mux directly: a tool call is
	// replayed in process against the very handler this method assembles,
	// and re-presenting a token to it would be ceremony, not a check.
	mcp *mcp.Server
	// routes is the registered route table, in registration order. It exists
	// so the MCP tool surface can be asserted against it (task 057) rather
	// than maintained beside it.
	routes []Route
	// workflowMu serializes the workflow write routes' read-modify-write of a
	// workflow file (task 065). It is one mutex for every file rather than
	// one per file: a form submits a handful of operations and the window is
	// a read plus a rename, so contention between two clients editing two
	// different workflows is not worth a map of locks to avoid.
	workflowMu sync.Mutex
	// configMu serializes PATCH /v1/config's read-modify-write of config.yaml
	// (task 060 decision 6). Two patches cannot interleave; a hand-edit
	// racing one is last-writer-wins, the posture every other PATCH here has.
	configMu sync.Mutex
	// statsSource reads the per-project counts of GET /v1/projects?stats=true
	// (task 132.1); nil is the store's ProjectStats. It is a field only so a
	// test can make the read fail and watch the response degrade.
	statsSource func(context.Context) (map[int64]store.ProjectStats, error)
}

// Route is one registered API route.
type Route struct {
	Method string
	Path   string
}

// New assembles the server: routes wrapped in recover → log → auth
// middleware (outermost first; phase 1 decision).
func New(deps Deps) *Server {
	if deps.Workflows == nil {
		// Tests and early boot get a registry with no scopes on disk: the
		// built-in ad-hoc workflow is still served.
		deps.Workflows = workflow.NewRegistry("", workflow.Options{}, deps.Logger)
	}
	s := &Server{deps: deps, origins: newOriginCache(), snaps: newSnapshotCache(func() int {
		if deps.Config == nil {
			return 0
		}
		return deps.Config().Loop.MaxIterations
	})}
	s.handler = s.buildHandler()
	s.httpSrv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		// ReadTimeout bounds reading a whole request, headers and body. Without
		// it a client that sends headers and then dribbles a body holds a
		// connection and a goroutine for as long as it likes (§13.1, amended
		// 2026-08-25). It does not reach §13.3's streams: the deadline covers
		// reading the *request*, and an SSE response outlives it — a client
		// disconnect is still noticed, by the write that then fails.
		ReadTimeout: 30 * time.Second,
		// IdleTimeout closes a kept-alive connection nobody is using; without
		// one an idle connection lives as long as the daemon.
		IdleTimeout: 120 * time.Second,
		// No WriteTimeout, deliberately. §13.3's state and per-task streams are
		// long-lived by contract, and a server-wide write deadline would sever
		// every one of them at the deadline.
	}
	return s
}

// Handler exposes the fully-wrapped handler for tests.
func (s *Server) Handler() http.Handler { return s.handler }

// Inner is the route mux without the §13.1 middleware. It is what a trigger's
// action replays against in process (task 096 decision 30): the event was
// authenticated where it arrived — a poll the daemon ran, a push that passed
// the bearer and its signature — and re-presenting a token here would be
// ceremony, not a check. Never serve it on a listener.
func (s *Server) Inner() http.Handler { return s.inner }

// Routes returns the registered route table in registration order. It is the
// source the §13.4 tool surface is asserted against (task 057).
func (s *Server) Routes() []Route {
	out := make([]Route, len(s.routes))
	copy(out, s.routes)
	return out
}

// MCP returns the §13.4 server, so the daemon can open and close a step's
// per-step session around an agent run (task 057 decision 6).
func (s *Server) MCP() *mcp.Server { return s.mcp }

// StepBridgeHandler is the handler the daemon serves on a container network's
// gateway (task 062.2 decision 1): `/mcp/step/{run_id}` and nothing else. The
// per-run secret is what authenticates that path; `/v1` and `/mcp` answer only
// on the loopback listener, so the daemon token never becomes reachable from a
// bridge. It must be called after Handler, which builds the MCP server.
func (s *Server) StepBridgeHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such endpoint")
	})
	if s.mcp != nil {
		mux.Handle(mcp.StepPathPrefix+"{run_id}", s.mcp.StepHandler())
	}
	return s.recoverMiddleware(s.logMiddleware(mux))
}

// Serve serves on ln until Shutdown; it returns http.ErrServerClosed then.
func (s *Server) Serve(ln net.Listener) error {
	if err := s.httpSrv.Serve(ln); err != nil {
		return fmt.Errorf("serve http: %w", err)
	}
	return nil
}

// Shutdown gracefully drains in-flight requests.
func (s *Server) Shutdown(ctx context.Context) error {
	if err := s.httpSrv.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutdown http: %w", err)
	}
	return nil
}

func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()
	rt := &router{mux: mux, allowed: map[string][]string{}}
	defer func() { s.routes = rt.routes }()
	rt.handle(http.MethodGet, "/v1/health", s.handleHealth)
	rt.handle(http.MethodGet, "/v1/info", s.handleInfo)
	rt.handle(http.MethodGet, "/v1/config", s.handleConfig)
	rt.handle(http.MethodPatch, "/v1/config", s.handleConfigPatch)
	rt.handle(http.MethodPost, "/v1/config/branch-preview", s.handleBranchPreview)
	rt.handle(http.MethodGet, "/v1/agents", s.handleAgents)
	rt.handle(http.MethodPost, "/v1/agents/{name}/quota", s.handleAgentQuotaReport)
	rt.handle(http.MethodGet, "/v1/doctor", s.handleDoctor)
	rt.handle(http.MethodGet, "/v1/update", s.handleUpdate)
	rt.handle(http.MethodPost, "/v1/doctor/fix", s.handleDoctorFix)
	rt.handle(http.MethodPost, "/v1/daemon/stop", s.handleStop)
	rt.handle(http.MethodPost, "/v1/daemon/backup", s.handleBackup)
	// The global pause (task 149). The read is a tool; the two writes are
	// not, on the line daemon/stop is on (internal/mcp's Excluded).
	rt.handle(http.MethodGet, "/v1/daemon/pause", s.handlePauseGet)
	rt.handle(http.MethodPost, "/v1/daemon/pause", s.handlePause)
	rt.handle(http.MethodPost, "/v1/daemon/continue", s.handleContinue)
	rt.handle(http.MethodGet, "/v1/maintenance/orphans", s.handleOrphans)
	rt.handle(http.MethodPost, "/v1/maintenance/gc", s.handleGC)
	rt.handle(http.MethodGet, "/v1/projects", s.handleProjectList)
	rt.handle(http.MethodPost, "/v1/projects", s.handleProjectCreate)
	rt.handle(http.MethodGet, "/v1/projects/{id}", s.handleProjectGet)
	rt.handle(http.MethodPatch, "/v1/projects/{id}", s.handleProjectPatch)
	rt.handle(http.MethodDelete, "/v1/projects/{id}", s.handleProjectDelete)
	rt.handle(http.MethodGet, "/v1/projects/{id}/branches", s.handleProjectBranches)
	rt.handle(http.MethodGet, "/v1/projects/{id}/github", s.handleProjectGitHub)
	rt.handle(http.MethodGet, "/v1/projects/{id}/github/issues", s.handleProjectGitHubIssues)
	rt.handle(http.MethodGet, "/v1/projects/{id}/jira", s.handleProjectJira)
	// Issue import status and sync now (§5.6, task 130.8). The GET is a
	// tool; the POST is not (internal/mcp's Excluded says why).
	rt.handle(http.MethodGet, "/v1/projects/{id}/issues/sync", s.handleIssueSyncStatus)
	rt.handle(http.MethodPost, "/v1/projects/{id}/issues/sync", s.handleIssueSyncNow)
	rt.handle(http.MethodGet, "/v1/projects/{id}/github/pulls", s.handleProjectGitHubPulls)
	rt.handle(http.MethodGet, "/v1/projects/{id}/issue-labels", s.handleProjectIssueLabels)
	rt.handle(http.MethodGet, "/v1/workflows", s.handleWorkflowList)
	rt.handle(http.MethodPost, "/v1/workflows", s.handleWorkflowCreate)
	rt.handle(http.MethodPatch, "/v1/workflows", s.handleWorkflowPatch)
	rt.handle(http.MethodGet, "/v1/workflows/schema", s.handleWorkflowSchema)
	rt.handle(http.MethodPost, "/v1/workflows/validate", s.handleWorkflowValidate)
	rt.handle(http.MethodGet, "/v1/workflows/definition", s.handleWorkflowDefinition)
	// Event triggers (§13.2, task 096). The three writes and the ingress are
	// not MCP tools (decisions 22 and 31G); the reads and both dry runs are.
	rt.handle(http.MethodGet, "/v1/triggers", s.handleTriggerList)
	rt.handle(http.MethodPost, "/v1/triggers", s.handleTriggerCreate)
	rt.handle(http.MethodGet, "/v1/triggers/schema", s.handleTriggerSchema)
	rt.handle(http.MethodPost, "/v1/triggers/validate", s.handleTriggerValidate)
	rt.handle(http.MethodGet, "/v1/triggers/{id}", s.handleTriggerGet)
	rt.handle(http.MethodPatch, "/v1/triggers/{id}", s.handleTriggerPatch)
	rt.handle(http.MethodDelete, "/v1/triggers/{id}", s.handleTriggerDelete)
	rt.handle(http.MethodPost, "/v1/triggers/{id}/test", s.handleTriggerTest)
	rt.handle(http.MethodPost, "/v1/triggers/{id}/poll", s.handleTriggerPoll)
	rt.handle(http.MethodGet, "/v1/triggers/{id}/deliveries", s.handleTriggerDeliveries)
	rt.handle(http.MethodPost, "/v1/triggers/{id}/events", s.handleTriggerEvents)
	rt.handle(http.MethodPost, "/v1/resolve", s.handleResolve)
	rt.handle(http.MethodGet, "/v1/tasks", s.handleTaskList)
	rt.handle(http.MethodPost, "/v1/tasks", s.handleTaskCreate)
	// One archived task back out of a backup (§13.2, task 117) — the undo for
	// the permanent delete below, and on the same §13.4 exclusion. A literal
	// segment: there is no POST /v1/tasks/{id} for it to shadow.
	rt.handle(http.MethodPost, "/v1/tasks/import", s.handleTaskImport)
	rt.handle(http.MethodGet, "/v1/tasks/{id}", s.handleTaskGet)
	rt.handle(http.MethodPatch, "/v1/tasks/{id}", s.handleTaskPatch)
	// Permanent delete of an archived row (§13.2, task 092). Not a §6 action
	// and never in `available_actions`; the state check is the handler's own,
	// exactly as DELETE /v1/projects/{id} is. Neither DELETE is an MCP tool
	// (§13.4) — they join the destructive-admin exclusion the project delete
	// is already on.
	rt.handle(http.MethodDelete, "/v1/tasks/{id}", s.handleTaskDelete)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/cancel", s.handleTaskCancel)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/pause", s.handleTaskPause)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/resume", s.handleTaskResume)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/retry", s.handleTaskRetry)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/repair", s.handleTaskRepair)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/skip", s.handleTaskSkip)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/approve", s.handleTaskApprove)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/reject", s.handleTaskReject)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/answer", s.handleTaskAnswer)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/archive", s.handleTaskArchive)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/follow_up", s.handleTaskFollowUp)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/chat", s.handleTaskChat)
	rt.handle(http.MethodGet, "/v1/tasks/{id}/workflow", s.handleTaskWorkflow)
	rt.handle(http.MethodGet, "/v1/tasks/{id}/steps", s.handleTaskSteps)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/steps/{step_id}/status", s.handleStepStatus)
	rt.handle(http.MethodGet, "/v1/tasks/{id}/delivery", s.handleTaskDelivery)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/delivery", s.handleTaskDeliver)
	rt.handle(http.MethodGet, "/v1/tasks/{id}/steps/{run_id}/transcript", s.handleTranscript)
	rt.handle(http.MethodGet, "/v1/tasks/{id}/diff", s.handleTaskDiff)
	rt.handle(http.MethodGet, "/v1/tasks/{id}/commits", s.handleTaskCommits)
	rt.handle(http.MethodGet, "/v1/tasks/{id}/github/pull", s.handleTaskGitHubPull)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/github/pull", s.handleTaskGitHubPullLink)
	rt.handle(http.MethodDelete, "/v1/tasks/{id}/github/pull", s.handleTaskGitHubPullUnlink)
	rt.handle(http.MethodGet, "/v1/tasks/{id}/github/pull/checks", s.handleTaskGitHubPullChecks)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/github/pull/create", s.handleTaskGitHubPullCreate)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/github/pull/merge", s.handleTaskGitHubPullMerge)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/github/pull/close", s.handleTaskGitHubPullClose)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/github/pull/reopen", s.handleTaskGitHubPullReopen)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/github/pull/comment", s.handleTaskGitHubPullComment)
	rt.handle(http.MethodPost, "/v1/tasks/{id}/github/pull/checks/rerun", s.handleTaskGitHubPullRerun)
	// Issues (§5.6, §13.2, task 130.3). Every route but the permanent
	// delete is an MCP tool (§13.4); the delete joins task 092's exclusion.
	// GET /v1/issues?project_id=P&remote_number=N maps a GitHub issue number
	// to the vincent issue it was imported as (task 130.11, decision 22.4),
	// and ?remote_key=K does the same for `142` or a Jira `PROJ-12` (task
	// 142.9); each requires project_id.
	rt.handle(http.MethodGet, "/v1/issues", s.handleIssueList)
	rt.handle(http.MethodPost, "/v1/issues", s.handleIssueCreate)
	rt.handle(http.MethodGet, "/v1/issues/{id}", s.handleIssueGet)
	rt.handle(http.MethodPatch, "/v1/issues/{id}", s.handleIssuePatch)
	rt.handle(http.MethodDelete, "/v1/issues/{id}", s.handleIssueDelete)
	rt.handle(http.MethodPost, "/v1/issues/{id}/close", s.handleIssueClose)
	rt.handle(http.MethodPost, "/v1/issues/{id}/reopen", s.handleIssueReopen)
	rt.handle(http.MethodPost, "/v1/issues/{id}/refresh", s.handleIssueRefresh)
	rt.handle(http.MethodPost, "/v1/issues/{id}/upstream/dismiss", s.handleIssueUpstreamDismiss)
	rt.handle(http.MethodPost, "/v1/issues/{id}/ready", s.handleIssueReady)
	rt.handle(http.MethodPost, "/v1/issues/{id}/unready", s.handleIssueUnready)
	rt.handle(http.MethodGet, "/v1/issues/{id}/comments", s.handleIssueComments)
	rt.handle(http.MethodPost, "/v1/issues/{id}/comments", s.handleIssueCommentCreate)
	// Handoffs (§5.7, §13.2, task 137.5): start one over hand-off issues,
	// list them, read one with its items.
	rt.handle(http.MethodPost, "/v1/handoffs", s.handleHandoffCreate)
	rt.handle(http.MethodGet, "/v1/handoffs", s.handleHandoffList)
	rt.handle(http.MethodGet, "/v1/handoffs/{id}", s.handleHandoffGet)
	rt.handle(http.MethodPost, "/v1/handoffs/{id}/items/{issue_id}/deliver", s.handleHandoffItemVerb(store.HandoffDelivered))
	rt.handle(http.MethodPost, "/v1/handoffs/{id}/items/{issue_id}/return", s.handleHandoffItemVerb(store.HandoffReturned))
	rt.handle(http.MethodPost, "/v1/handoffs/{id}/items/{issue_id}/wait", s.handleHandoffItemVerb(store.HandoffWaiting))
	rt.handle(http.MethodPost, "/v1/handoffs/{id}/items/{issue_id}/release", s.handleHandoffItemVerb(store.HandoffReleased))
	// Chats (§5.5, §13.2). They are their own family: nothing here touches
	// the tasks table, and no chat route is an MCP tool (§13.4, decision 2).
	rt.handle(http.MethodGet, "/v1/chats", s.handleChatList)
	// The literal segment outranks {id} in ServeMux, so "search" is never
	// read as a chat id (task 158).
	rt.handle(http.MethodGet, "/v1/chats/search", s.handleChatSearch)
	// "prompts" is a literal segment for the same reason (task 164).
	rt.handle(http.MethodGet, "/v1/chats/prompts", s.handleChatPrompts)
	rt.handle(http.MethodPost, "/v1/chats", s.handleChatCreate)
	rt.handle(http.MethodGet, "/v1/chats/{id}", s.handleChatGet)
	rt.handle(http.MethodPatch, "/v1/chats/{id}", s.handleChatPatch)
	rt.handle(http.MethodDelete, "/v1/chats/{id}", s.handleChatDelete)
	rt.handle(http.MethodPost, "/v1/chats/{id}/send", s.handleChatSend)
	rt.handle(http.MethodGet, "/v1/chats/{id}/draft", s.handleChatDraftGet)
	rt.handle(http.MethodPut, "/v1/chats/{id}/draft", s.handleChatDraftPut)
	rt.handle(http.MethodGet, "/v1/chats/{id}/queue", s.handleChatQueueList)
	rt.handle(http.MethodPatch, "/v1/chats/{id}/queue/{qid}", s.handleChatQueueEdit)
	rt.handle(http.MethodDelete, "/v1/chats/{id}/queue/{qid}", s.handleChatQueueDelete)
	rt.handle(http.MethodPost, "/v1/chats/{id}/queue/resume", s.handleChatQueueResume)
	rt.handle(http.MethodPost, "/v1/chats/{id}/queue/clear", s.handleChatQueueClear)
	rt.handle(http.MethodPost, "/v1/chats/{id}/answer", s.handleChatAnswer)
	rt.handle(http.MethodPost, "/v1/chats/{id}/cancel", s.handleChatCancel)
	rt.handle(http.MethodPost, "/v1/chats/{id}/archive", s.handleChatArchive)
	rt.handle(http.MethodPost, "/v1/chats/{id}/handoff", s.handleChatHandoff)
	// Task 167: a rewind to a turn's checkpoint and a fork from one. Neither
	// runs an agent process.
	rt.handle(http.MethodPost, "/v1/chats/{id}/rewind", s.handleChatRewind)
	rt.handle(http.MethodPost, "/v1/chats/{id}/fork", s.handleChatFork)
	rt.handle(http.MethodPost, "/v1/chats/{id}/compare", s.handleChatCompare)
	rt.handle(http.MethodGet, "/v1/chats/{id}/compare", s.handleChatCompareGet)
	rt.handle(http.MethodPost, "/v1/chats/{id}/compare/keep", s.handleChatCompareKeep)
	rt.handle(http.MethodPost, "/v1/chats/{id}/close", s.handleChatClose)
	rt.handle(http.MethodPost, "/v1/chats/{id}/viewed", s.handleChatViewed)
	rt.handle(http.MethodGet, "/v1/chats/{id}/turns/{seq}/transcript", s.handleChatTurnTranscript)
	rt.handle(http.MethodGet, "/v1/chats/{id}/turns/{seq}/call", s.handleChatCall)
	rt.handle(http.MethodGet, "/v1/chats/{id}/work", s.handleChatWork)
	rt.handle(http.MethodPost, "/v1/chats/{id}/work/stop", s.handleChatWorkStop)
	rt.handle(http.MethodGet, "/v1/chats/{id}/search", s.handleChatTurnSearch)
	rt.handle(http.MethodGet, "/v1/chats/{id}/skills", s.handleChatSkills)
	rt.handle(http.MethodGet, "/v1/chats/{id}/files", s.handleChatFiles)
	rt.handle(http.MethodPost, "/v1/chats/{id}/expand", s.handleChatExpand)
	rt.handle(http.MethodGet, "/v1/chats/{id}/export", s.handleChatExport)
	rt.handle(http.MethodGet, "/v1/chats/{id}/diff", s.handleChatDiff)
	rt.handle(http.MethodGet, "/v1/chats/{id}/diff/stat", s.handleChatDiffStat)
	rt.handle(http.MethodPost, "/v1/chats/{id}/diff/reject", s.handleChatDiffReject)
	rt.handle(http.MethodPost, "/v1/chats/{id}/diff/accept", s.handleChatDiffAccept)
	rt.handle(http.MethodPost, "/v1/chats/{id}/diff/unaccept", s.handleChatDiffUnaccept)
	// A chat's shell passthrough and image attachments (task 170). Both stay
	// off the MCP surface with the rest of the family.
	rt.handle(http.MethodPost, "/v1/chats/{id}/shell", s.handleChatShellRun)
	rt.handle(http.MethodGet, "/v1/chats/{id}/shell", s.handleChatShellList)
	rt.handle(http.MethodGet, "/v1/chats/{id}/shell/{run_id}", s.handleChatShellGet)
	rt.handle(http.MethodGet, "/v1/chats/{id}/shell/{run_id}/output", s.handleChatShellOutput)
	rt.handle(http.MethodPost, "/v1/chats/{id}/shell/{run_id}/attach", s.handleChatShellAttach)
	rt.handle(http.MethodPost, "/v1/chats/{id}/images", s.handleChatImageAdd)
	rt.handle(http.MethodGet, "/v1/chats/{id}/images", s.handleChatImageList)
	rt.handle(http.MethodGet, "/v1/events", s.handleEvents)
	rt.handle(http.MethodGet, "/v1/tasks/{id}/events", s.handleTaskEvents)
	rt.handle(http.MethodGet, "/v1/chats/{id}/events", s.handleChatEvents)
	rt.finish()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such endpoint")
	})
	// §13.4's MCP endpoints ride the same mux, and so the same recover → log
	// → auth chain (task 057 decision 1): loopback only, no TLS, the same
	// bearer token, discovery through the same daemon.json. `/mcp` is the
	// shared endpoint every client reaches; `/mcp/step/{run_id}` is the
	// per-step one the daemon wires an agent step to, which authenticates its
	// own run secret instead and is exempted in authMiddleware. That path
	// alone is also served on a container gateway (StepBridgeHandler, task
	// 062.2 decision 1).
	//
	// The MCP server is handed `mux`, not the wrapped handler: a tool call
	// replayed in process has already been authenticated at the endpoint it
	// arrived on. Passing the wrapped handler would make every tool call
	// re-present a token this process just checked.
	s.mcp = mcp.New(mcp.Deps{
		Handler: mux,
		Logger:  s.deps.Logger,
		Broker:  s.deps.Broker,
		Store:   s.deps.Store,
		Config:  s.deps.Config,
		Version: version.Version(),
	})
	mux.Handle("/mcp", s.mcp.Handler())
	mux.Handle("/mcp/", s.mcp.Handler())
	mux.Handle(mcp.StepPathPrefix+"{run_id}", s.mcp.StepHandler())
	s.inner = mux
	var h http.Handler = mux
	h = s.authMiddleware(h)
	h = s.logMiddleware(h)
	h = s.recoverMiddleware(h)
	return h
}

// router registers method-qualified patterns plus one path-level fallback per
// path, so requests with a wrong method get the §13.1 envelope (with Allow)
// instead of ServeMux's plain-text 405.
type router struct {
	mux     *http.ServeMux
	allowed map[string][]string
	routes  []Route
	// paths is every distinct path, in registration order.
	paths []string
}

func (rt *router) handle(method, path string, h http.HandlerFunc) {
	rt.routes = append(rt.routes, Route{Method: method, Path: path})
	if len(rt.allowed[path]) == 0 {
		rt.paths = append(rt.paths, path)
	}
	rt.allowed[path] = append(rt.allowed[path], method)
	rt.mux.HandleFunc(method+" "+path, h)
}

// standardMethods are the methods a per-method 405 fallback is registered for.
var standardMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
	http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace,
}

// finish registers each path's 405 fallback, once every route is known.
//
// A fallback is normally one method-less pattern for the path. ServeMux
// refuses that when the path is a literal sibling of a wildcard route:
// "/v1/triggers/schema" beside "GET /v1/triggers/{id}" has the more specific
// path and the less specific methods, which ServeMux calls a conflict rather
// than picking one (task 096 added the first such pair). A path like that gets
// one fallback per standard method it does not serve instead — each more
// specific than the wildcard route in both respects.
func (rt *router) finish() {
	for _, path := range rt.paths {
		fallback := func(w http.ResponseWriter, r *http.Request) {
			allow := strings.Join(rt.allowed[path], ", ")
			w.Header().Set("Allow", allow)
			writeError(w, http.StatusMethodNotAllowed, CodeMethodNotAllowed,
				fmt.Sprintf("%s is not allowed on %s (allowed: %s)", r.Method, path, allow))
		}
		if !rt.shadowsWildcard(path) {
			rt.mux.HandleFunc(path, fallback)
			continue
		}
		allowed := rt.allowed[path]
		for _, m := range standardMethods {
			// A GET route already answers HEAD.
			if slices.Contains(allowed, m) || (m == http.MethodHead && slices.Contains(allowed, http.MethodGet)) {
				continue
			}
			rt.mux.HandleFunc(m+" "+path, fallback)
		}
	}
}

// shadowsWildcard reports whether another registered path matches everything
// path does through a wildcard where path has a literal.
func (rt *router) shadowsWildcard(path string) bool {
	segs := strings.Split(path, "/")
	isWild := func(s string) bool { return strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") }
	for _, other := range rt.paths {
		oseg := strings.Split(other, "/")
		if other == path || len(oseg) != len(segs) {
			continue
		}
		covers, general := true, false
		for i := range segs {
			a, b := segs[i], oseg[i]
			switch {
			case a == b, isWild(a) && isWild(b):
			case isWild(b):
				general = true
			default:
				covers = false
			}
			if !covers {
				break
			}
		}
		if covers && general {
			return true
		}
	}
	return false
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"version": version.Version(),
	})
}

// infoResponse is the GET /v1/info body (initial shape, phase 1 decision;
// agent availability joined in T1.7).
type infoResponse struct {
	Version       string `json:"version"`
	Commit        string `json:"commit"`
	Built         string `json:"built"`
	PID           int    `json:"pid"`
	StartedAt     string `json:"started_at"`
	UptimeSeconds int64  `json:"uptime_seconds"`
	Listen        string `json:"listen"`
	// ConfigPath is the config.yaml this daemon watches, so a client can offer
	// to open it.
	ConfigPath       string `json:"config_path,omitempty"`
	MaxParallelTasks int    `json:"max_parallel_tasks"`
	// Slots is how much of that cap is in use right now (§11). It rides
	// beside MaxParallelTasks because the two are only meaningful together:
	// "3" is not a status, "3 of 6" is.
	Slots  infoSlots     `json:"slots"`
	Agents []AgentStatus `json:"agents"`
	// Orphans is how many data-root directories no task row claims right now
	// (task 005, §10). It rides /v1/info rather than /v1/health because
	// health is deliberately {status, version} and is the one unauthenticated
	// endpoint (§13.1) — the shape of a user's disk does not belong on it.
	// Computed per request from a readdir and the id queries, with no size
	// walk, so it is never stale after a gc run.
	Orphans int `json:"orphans"`
	// Database is the store's on-disk footprint (task 029, §17).
	Database infoDatabase `json:"database"`
	// Container reports the §16 container runtime the way Agents reports the
	// adapters: presence, path-free, and never a verdict on an image (task
	// 061). A machine with no runtime is a healthy machine — this is
	// information, not a problem.
	Container map[string]any `json:"container"`
}

// infoSlots is the §11 concurrency picture: how many tasks hold a slot, how
// many of those are fan-out lanes rather than roots, and how many are parked
// on a question rather than burning CPU. A client renders "used / cap" from
// Used alone; the other two are what makes the number explicable when it does
// not match the rows a board is showing.
//
// A COUNT over `tasks` is admissible on this hot endpoint where §17's row
// counts were not (see infoDatabase below). Two things separate them: the
// `tasks` table is human-sized — a busy install has hundreds of rows, not the
// millions an events table accumulates — and the scheduler already runs this
// exact subquery on every admission pass, so the daemon is paying for it
// regardless. The events count is a scan that exists for no other reason and
// grows without bound; that one still lives on /v1/doctor.
type infoSlots struct {
	Used          int `json:"used"`
	Lanes         int `json:"lanes"`
	AwaitingInput int `json:"awaiting_input"`
}

// infoDatabase is the byte half of §17's database figures: the file plus the
// two sidecars WAL mode keeps beside it.
//
// **Only** the byte figures ride here. Row counts, the retention span and the
// workflow-snapshot total are scans, and this endpoint is polled by the board,
// the projects view and the daemon view on every debounced refresh — the same
// rule that admitted `orphans` ("a readdir plus the id queries — no size walk,
// no git — so it is cheap") is what keeps a COUNT(*) over a multi-million-row
// events table off it. Three os.Stat calls are cheap in that sense; a scan is
// not. The scans live on GET /v1/doctor, which is deliberately cold and needs
// no cache anywhere (task 029 decision 1).
type infoDatabase struct {
	Path       string `json:"path"`
	SizeBytes  int64  `json:"size_bytes"`
	WALBytes   int64  `json:"wal_bytes"`
	SHMBytes   int64  `json:"shm_bytes"`
	TotalBytes int64  `json:"total_bytes"`
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.Config()
	// Availability rides the same binary-identity cache as /v1/agents
	// (T2.11): a CLI installed or upgraded after daemon start is visible on
	// the next request, and the two endpoints can never disagree.
	agents := []AgentStatus{}
	entries := s.catalogEntries(r.Context(), false)
	quotas := s.agentQuotas(r.Context(), entries)
	for _, ce := range entries {
		e := ce.entry
		agents = append(agents, AgentStatus{
			Name:              ce.name,
			Available:         e.Availability.Found,
			Path:              e.Availability.Path,
			Version:           e.Availability.Version,
			SupportsInput:     e.Availability.SupportsInput,
			VersionVerdict:    string(e.Availability.VersionVerdict),
			TestedVersions:    e.Availability.TestedVersions,
			RestrictedVerdict: string(e.RestrictedVerdict()),
			LoggedIn:          e.Availability.LoggedIn,
			Error:             e.Availability.Error,
			Quota:             quotas[ce.name],
		})
	}
	// A failed count degrades to zero with a log line: /v1/info is what every
	// client polls for daemon identity, and a readdir problem must not take
	// the whole payload down with it.
	orphans := 0
	if s.deps.Reclaimer != nil {
		n, err := s.deps.Reclaimer.Count(r.Context())
		if err != nil {
			s.deps.Logger.Warn("count orphans", "error", err)
		} else {
			orphans = n
		}
	}
	writeJSON(w, http.StatusOK, infoResponse{
		Version:          version.Version(),
		Commit:           version.Commit(),
		Built:            version.Date(),
		PID:              os.Getpid(),
		StartedAt:        s.deps.StartedAt.UTC().Format(time.RFC3339),
		UptimeSeconds:    int64(time.Since(s.deps.StartedAt).Seconds()),
		Listen:           s.deps.ListenAddr,
		ConfigPath:       s.configPath(),
		MaxParallelTasks: cfg.MaxParallelTasks,
		Slots:            s.infoSlots(r.Context()),
		Agents:           agents,
		Orphans:          orphans,
		Database:         s.infoDatabase(),
		Container:        s.containerInfo(r.Context()),
	})
}

// infoSlots counts the §11 slot holders for the payload. A nil store or a
// failed count degrades to zeros with a log line, for the same reason the
// orphan count does: identity is what every client polls this endpoint for,
// and one broken figure must not take the whole payload down.
func (s *Server) infoSlots(ctx context.Context) infoSlots {
	if s.deps.Store == nil {
		return infoSlots{}
	}
	c, err := s.deps.Store.SlotCounts(ctx)
	if err != nil {
		s.deps.Logger.Warn("count slots", "error", err)
		return infoSlots{}
	}
	return infoSlots{Used: c.Total, Lanes: c.Lanes, AwaitingInput: c.AwaitingInput}
}

// infoDatabase stats the store's files. A failed stat degrades to zeros with a
// log line, for the same reason the orphan count does: identity is what every
// client polls this endpoint for, and a stat problem must not take the payload
// down with it.
func (s *Server) infoDatabase() infoDatabase {
	if s.deps.Store == nil {
		return infoDatabase{}
	}
	out := infoDatabase{Path: s.deps.Store.Path()}
	sizes, err := s.deps.Store.FileSizes()
	if err != nil {
		s.deps.Logger.Warn("stat database", "error", err)
		return out
	}
	out.SizeBytes, out.WALBytes = sizes.MainBytes, sizes.WALBytes
	out.SHMBytes, out.TotalBytes = sizes.SHMBytes, sizes.TotalBytes
	return out
}

func (s *Server) handleStop(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusAccepted, map[string]bool{"stopping": true})
	s.deps.RequestStop()
}
