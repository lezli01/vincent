package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// The issue routes (§5.6, §13.2, task 130.3). The wire types are this
// package's own; the server's DTOs stay unexported in internal/api, and the
// live tests keep the two from drifting.

// Issue 409 reasons, as they arrive in Error.Details["reason"].
const (
	// IssueReasonChanged is a PATCH whose version is stale; IssueConflict
	// returns the current issue it carries.
	IssueReasonChanged = "issue_changed"
	// IssueReasonForgeWrite is an agent's pull-request write without a
	// grant (task 137.7): only a human's act, or a handoff a human granted,
	// writes to a forge. A client whose environment marks it as a step or a
	// chat agent gets it too. No issue write reaches a forge (task 172).
	IssueReasonForgeWrite = "forge_write_needs_human"
	// IssueReasonNotImported is a re-pull of a local issue, or one a rebind
	// left unbound (task 172 decision 14).
	IssueReasonNotImported = "issue_not_imported"
	// IssueReasonSourceUnavailable is a re-pull whose provider is switched
	// off or not wired; details.why carries disabled or no_client.
	IssueReasonSourceUnavailable = "source_unavailable"
	// IssueReasonUpstreamUnreadable is a re-pull of an issue its tracker no
	// longer lets the daemon read; details.why carries the reason.
	IssueReasonUpstreamUnreadable = "upstream_unreadable"
	// IssueReasonUpstreamFailed is a re-pull whose read failed otherwise —
	// rate limited, unreachable; details.why carries the reason.
	IssueReasonUpstreamFailed = "upstream_failed"
	// IssueReasonWorkRunning is a ready or unready while one of the issue's
	// root tasks has not settled (task 137 decision 13).
	IssueReasonWorkRunning = "issue_work_running"
	// IssueReasonNoFinishedWork is a ready or unready on an issue with no
	// finished main-line root task: there is no delivery to mark.
	IssueReasonNoFinishedWork = "issue_no_finished_work"
	// IssueReasonNotHandOff is an unready on an issue outside the hand_off
	// lane; details.lane carries the lane it is in.
	IssueReasonNotHandOff = "issue_not_hand_off"
	// IssueReasonInHandoff is a ready or unready on an issue a live handoff
	// item claims (task 137 decision 14); details.handoff_id names it.
	IssueReasonInHandoff = "issue_in_handoff"
)

// IssueUpstreamNote is an imported issue's upstream note (task 172
// decisions 2, 6, 8): what moved upstream since the note was last cleared.
// It changes nothing about the issue.
type IssueUpstreamNote struct {
	// State is "closed" (closed upstream), "open" (reopened upstream), or
	// empty when the state did not move.
	State string `json:"state,omitempty"`
	// Status is the tracker's own words for a close ("Done · Won't Do",
	// "not_planned"); empty when it gave none.
	Status string `json:"status,omitempty"`
	// Changed is whether the title, body or labels moved upstream since the
	// import or the last re-pull.
	Changed bool       `json:"changed"`
	At      *time.Time `json:"at,omitempty"`
}

// IssueSource is where an imported issue came from. It carries no
// authority over the issue (task 172 decision 1).
type IssueSource struct {
	Provider string `json:"provider"`
	Repo     string `json:"repo"`
	Number   int    `json:"number,omitempty"`
	URL      string `json:"url,omitempty"`
	// RemoteState is the state the poll last saw upstream, open or closed,
	// and RemoteStatus the tracker's words for it when it gave any.
	RemoteState  string `json:"remote_state,omitempty"`
	RemoteStatus string `json:"remote_status,omitempty"`
	// LastSyncedAt is when the poll last looked at the issue upstream;
	// nil when it never has.
	LastSyncedAt *time.Time `json:"last_synced_at,omitempty"`
	// Status is "unbound" when a rebind left the remote outside the
	// project's binding (task 172 decision 14): no longer watched, and not
	// re-pullable. Empty while it is live.
	Status string `json:"status,omitempty"`
	// Note is the upstream note; nil while none is raised.
	Note *IssueUpstreamNote `json:"note"`
	// Key, Ref, ShortRef and ProviderName are rendered by the daemon (task
	// 142.8); print them rather than building a reference from Repo and
	// Number. Ref is the full reference (`owner/repo#142`, `PROJ-12`),
	// ShortRef the compact one a list may print when every imported row
	// shares one provider and repo (`gh#142`), ProviderName the display
	// name (`GitHub`, `Jira`).
	Key          string `json:"key,omitempty"`
	Ref          string `json:"ref"`
	ShortRef     string `json:"short_ref"`
	ProviderName string `json:"provider_name"`
}

// IssueTasks is the root tasks an issue started: how many, and which are
// still unsettled.
type IssueTasks struct {
	Count     int     `json:"count"`
	ActiveIDs []int64 `json:"active_ids"`
}

// IssueMainWorktree is an issue's main worktree: its branch, and the
// admitted, unsettled main task holding it and that task's state — both nil
// when it is free — or the live chat opened on the issue holding it (task
// 140). At most one of OccupantTaskID and OccupantChatID is set.
type IssueMainWorktree struct {
	Branch         string  `json:"branch"`
	OccupantTaskID *int64  `json:"occupant_task_id"`
	OccupantChatID *int64  `json:"occupant_chat_id"`
	OccupantState  *string `json:"occupant_state"`
}

// Issue is one issue. A row from ListIssues leaves Body, AvailableActions,
// Tasks and Editable zero — a list never carries them; GetIssue and every
// write fill them.
type Issue struct {
	ID              int64        `json:"id"`
	ProjectID       int64        `json:"project_id"`
	Title           string       `json:"title"`
	State           string       `json:"state"`
	CloseReason     string       `json:"close_reason,omitempty"`
	DuplicateOf     *int64       `json:"duplicate_of,omitempty"`
	Kind            string       `json:"kind"`
	Priority        int          `json:"priority"`
	Author          string       `json:"author"`
	CreatedByTaskID *int64       `json:"created_by_task_id,omitempty"`
	Labels          []string     `json:"labels"`
	Source          *IssueSource `json:"source"`
	Active          bool         `json:"active"`
	TaskCount       int          `json:"task_count"`
	// Lane is the board lane — open, in_progress, hand_off or done (task
	// 134 decision 2); Attention is whether a root task is waiting on a
	// person (decision 3) or an upstream note is raised (task 172).
	Lane      string `json:"lane"`
	Attention bool   `json:"attention"`
	// MainWorktree is the issue's main branch and the main task occupying
	// it (task 134 decisions 2, 8); nil while the issue has no main branch.
	MainWorktree *IssueMainWorktree `json:"main_worktree,omitempty"`
	// SideActive counts the unsettled, unarchived side tasks;
	// MergeBacksPending the unsettled, unarchived merge-back tasks (task
	// 134.16 decision 1).
	SideActive        int `json:"side_active"`
	MergeBacksPending int `json:"merge_backs_pending"`
	// Delivery is what the issue's latest finished main-line root task
	// delivered (task 137.2): a summary on a list row, in full from
	// GetIssue. Nil while no finished task has one.
	Delivery *Delivery `json:"delivery"`
	// Handoff is the issue's handoff marker (task 137.10); nil when it has
	// none.
	Handoff   *IssueHandoff `json:"handoff"`
	Version   int64         `json:"version"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
	ClosedAt  *time.Time    `json:"closed_at,omitempty"`

	Body             string     `json:"body,omitempty"`
	AvailableActions []string   `json:"available_actions,omitempty"`
	Tasks            IssueTasks `json:"tasks"`
	Editable         []string   `json:"editable,omitempty"`
	// Prefill is what CreateTaskRequest.IssueID would fill in under the
	// workflow GetIssue named (task 130.7); nil when it named none. The
	// daemon computes it with the function the create runs.
	Prefill *GitHubPrefill `json:"prefill,omitempty"`
	// Handoffs is every handoff that ever claimed the issue, newest first,
	// with this issue's item outcome (task 137.11). GetIssue and the writes
	// fill it; a list row leaves it nil.
	Handoffs []IssueHandoffEntry `json:"handoffs,omitempty"`
}

// IssueHandoffEntry is one handoff that took an issue: its state, its task,
// and the issue's item outcome — "" while unresolved.
type IssueHandoffEntry struct {
	HandoffID int64      `json:"handoff_id"`
	TaskID    int64      `json:"task_id"`
	State     string     `json:"state"`
	Outcome   string     `json:"outcome"`
	OutcomeAt *time.Time `json:"outcome_at"`
	OutcomeBy string     `json:"outcome_by"`
}

// IssueHandoff is an issue's handoff marker: State is pending, claimed,
// waiting, delivered or idle. HandoffID and TaskID name the claiming
// handoff for claimed and waiting, the delivering one for delivered, and
// are nil for pending and idle.
type IssueHandoff struct {
	State     string `json:"state"`
	HandoffID *int64 `json:"handoff_id"`
	TaskID    *int64 `json:"task_id"`
	// Paused is whether the claiming handoff's task is paused (task
	// 137.11); false for pending, delivered and idle.
	Paused bool `json:"paused"`
}

// IssueListOptions filters ListIssues. Zero values mean "no filter".
type IssueListOptions struct {
	ProjectID int64
	States    []string
	Lanes     []string // open, in_progress, hand_off, done; any of them
	Handoffs  []string // pending, claimed, waiting, delivered, idle; any of them
	Labels    []string // every one must match
	Kind      string
	Query     string // substring of title or body
	Source    string // "local", "github" or "jira"
	Sort      string // "updated" (default) or "created"
	Limit     int
	Offset    int
	// RemoteNumber narrows to the issue imported from that GitHub issue
	// number (task 130.11, decision 22.4); the daemon requires ProjectID
	// beside it. It is how a script holding a GitHub number finds the issue
	// id CreateTaskRequest.IssueID takes, now `github_issue` is gone.
	RemoteNumber int
	// RemoteKey narrows to the issue imported from that tracker reference —
	// `142` for GitHub, `PROJ-12` for Jira, case-insensitive (task 142.9,
	// issue #905). The daemon requires ProjectID beside it and refuses it
	// together with RemoteNumber.
	RemoteKey string
}

func (o IssueListOptions) query() string {
	v := url.Values{}
	if o.ProjectID != 0 {
		v.Set("project_id", strconv.FormatInt(o.ProjectID, 10))
	}
	for _, s := range o.States {
		v.Add("state", s)
	}
	for _, l := range o.Lanes {
		v.Add("lane", l)
	}
	for _, h := range o.Handoffs {
		v.Add("handoff", h)
	}
	for _, l := range o.Labels {
		v.Add("label", l)
	}
	for k, s := range map[string]string{"kind": o.Kind, "q": o.Query, "source": o.Source, "sort": o.Sort} {
		if s != "" {
			v.Set(k, s)
		}
	}
	if o.Limit > 0 {
		v.Set("limit", strconv.Itoa(o.Limit))
	}
	if o.Offset > 0 {
		v.Set("offset", strconv.Itoa(o.Offset))
	}
	if o.RemoteNumber > 0 {
		v.Set("remote_number", strconv.Itoa(o.RemoteNumber))
	}
	if o.RemoteKey != "" {
		v.Set("remote_key", o.RemoteKey)
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

// CreateIssueRequest is POST /v1/issues' body. The author is not a field:
// the daemon derives it.
type CreateIssueRequest struct {
	ProjectID int64    `json:"project_id"`
	Title     string   `json:"title"`
	Body      string   `json:"body,omitempty"`
	Labels    []string `json:"labels,omitempty"`
	Kind      string   `json:"kind,omitempty"`
	Priority  int      `json:"priority,omitempty"`
}

// IssuePatch is PATCH /v1/issues/{id}'s body. Version is the one the caller
// read; nil fields are unchanged. Labels replaces the set and excludes
// AddLabels/RemoveLabels.
type IssuePatch struct {
	Version      int64     `json:"version"`
	Title        *string   `json:"title,omitempty"`
	Body         *string   `json:"body,omitempty"`
	Labels       *[]string `json:"labels,omitempty"`
	AddLabels    []string  `json:"add_labels,omitempty"`
	RemoveLabels []string  `json:"remove_labels,omitempty"`
	Kind         *string   `json:"kind,omitempty"`
	Priority     *int      `json:"priority,omitempty"`
}

// CloseIssueRequest is POST /v1/issues/{id}/close's body. An empty Reason
// is completed; DuplicateOf needs Reason "duplicate".
type CloseIssueRequest struct {
	Reason      string `json:"reason,omitempty"`
	DuplicateOf *int64 `json:"duplicate_of,omitempty"`
}

// IssueLabel is one entry of a project's label catalogue.
type IssueLabel struct {
	Name        string `json:"name"`
	Color       string `json:"color,omitempty"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source"`
	IssueCount  int    `json:"issue_count"`
}

// IssueComment is one comment of an issue's thread (task 130.16). Remote
// marks one mirrored from GitHub, read-only; RemoteKey is its GitHub id.
type IssueComment struct {
	ID        int64     `json:"id"`
	IssueID   int64     `json:"issue_id"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	Remote    bool      `json:"remote"`
	RemoteKey string    `json:"remote_key,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// The thread's events on §13.3's stream. Each payload is IssueCommentEvent:
// ids and the actor, never the text.
const (
	EventIssueCommentAdded   = "issue.comment_added"
	EventIssueCommentUpdated = "issue.comment_updated"
)

// IssueCommentEvent is the payload of EventIssueCommentAdded and
// EventIssueCommentUpdated: the issue, the comment, and who wrote it (human,
// agent or sync — an update is always sync's, a mirrored edit).
type IssueCommentEvent struct {
	ID        int64  `json:"id"`
	CommentID int64  `json:"comment_id"`
	By        string `json:"by"`
}

// ListIssueComments reads an issue's thread, oldest first.
func (c *Client) ListIssueComments(ctx context.Context, issueID int64) ([]IssueComment, error) {
	var out struct {
		Comments []IssueComment `json:"comments"`
	}
	if err := c.get(ctx, fmt.Sprintf("/v1/issues/%d/comments", issueID), &out); err != nil {
		return nil, err
	}
	return out.Comments, nil
}

// AddIssueComment adds a local comment; the daemon derives its author. One
// on an issue with a live remote is a 409 whose reason is
// IssueReasonMirrored: nothing is ever posted to GitHub.
func (c *Client) AddIssueComment(ctx context.Context, issueID int64, body string) (IssueComment, error) {
	var out IssueComment
	req := struct {
		Body string `json:"body"`
	}{body}
	if err := c.post(ctx, fmt.Sprintf("/v1/issues/%d/comments", issueID), req, &out); err != nil {
		return IssueComment{}, err
	}
	return out, nil
}

// ListIssues lists issues, most recently updated first unless Sort says
// otherwise. Rows carry no body.
func (c *Client) ListIssues(ctx context.Context, opts IssueListOptions) ([]Issue, error) {
	var out []Issue
	if err := c.get(ctx, "/v1/issues"+opts.query(), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CreateIssue files an issue. A non-empty idempotencyKey makes the create
// replayable: re-sending the same request with the same key returns the
// issue the first send created (§13.1).
func (c *Client) CreateIssue(ctx context.Context, req CreateIssueRequest, idempotencyKey string) (Issue, error) {
	var hdr http.Header
	if idempotencyKey != "" {
		hdr = http.Header{"Idempotency-Key": {idempotencyKey}}
	}
	var out Issue
	if err := c.sendWith(ctx, http.MethodPost, "/v1/issues", hdr, req, &out); err != nil {
		return Issue{}, err
	}
	return out, nil
}

// GetIssue fetches one issue in full.
//
// A non-empty workflow asks for Issue.Prefill as well: what a task created
// from this issue with that workflow would be prefilled with.
func (c *Client) GetIssue(ctx context.Context, id int64, workflow string) (Issue, error) {
	var out Issue
	path := fmt.Sprintf("/v1/issues/%d", id)
	if workflow != "" {
		path += "?" + url.Values{"workflow": {workflow}}.Encode()
	}
	if err := c.get(ctx, path, &out); err != nil {
		return Issue{}, err
	}
	return out, nil
}

// PatchIssue edits an issue at the version the caller read. A stale version
// is a 409 IssueConflict can read the current issue out of.
func (c *Client) PatchIssue(ctx context.Context, id int64, p IssuePatch) (Issue, error) {
	var out Issue
	if err := c.send(ctx, http.MethodPatch, fmt.Sprintf("/v1/issues/%d", id), p, &out); err != nil {
		return Issue{}, err
	}
	return out, nil
}

// CloseIssue closes an open issue.
func (c *Client) CloseIssue(ctx context.Context, id int64, req CloseIssueRequest) (Issue, error) {
	var out Issue
	if err := c.post(ctx, fmt.Sprintf("/v1/issues/%d/close", id), req, &out); err != nil {
		return Issue{}, err
	}
	return out, nil
}

// ReopenIssue reopens a closed issue.
func (c *Client) ReopenIssue(ctx context.Context, id int64) (Issue, error) {
	var out Issue
	if err := c.post(ctx, fmt.Sprintf("/v1/issues/%d/reopen", id), struct{}{}, &out); err != nil {
		return Issue{}, err
	}
	return out, nil
}

// RefreshIssue re-pulls an imported issue from its tracker (task 172
// decision 10): its title, body and labels are replaced with upstream's,
// unseen upstream comments appended, its note cleared; its state is never
// touched. It overwrites local edits, so an interactive client confirms
// first. A 409 carries details.reason issue_not_imported,
// source_unavailable, upstream_unreadable or upstream_failed.
func (c *Client) RefreshIssue(ctx context.Context, id int64) (Issue, error) {
	var out Issue
	if err := c.post(ctx, fmt.Sprintf("/v1/issues/%d/refresh", id), struct{}{}, &out); err != nil {
		return Issue{}, err
	}
	return out, nil
}

// DismissIssueUpstreamNote clears an imported issue's upstream note (task
// 172 decision 8) and changes nothing else.
func (c *Client) DismissIssueUpstreamNote(ctx context.Context, id int64) (Issue, error) {
	var out Issue
	if err := c.post(ctx, fmt.Sprintf("/v1/issues/%d/upstream/dismiss", id), struct{}{}, &out); err != nil {
		return Issue{}, err
	}
	return out, nil
}

// MarkIssueReady marks the issue's latest finished work ready to hand off
// (task 137 decision 13), moving it to the hand_off lane. A 409 carries
// details.reason issue_work_running, issue_no_finished_work or
// issue_in_handoff, whose details.handoff_id names the claiming handoff.
func (c *Client) MarkIssueReady(ctx context.Context, id int64) (*Issue, error) {
	var out Issue
	if err := c.post(ctx, fmt.Sprintf("/v1/issues/%d/ready", id), struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MarkIssueUnready withdraws an issue from the hand_off lane until it is
// marked ready again or new work finishes. Besides MarkIssueReady's 409s it
// can answer issue_not_hand_off, with details.lane the issue's lane.
func (c *Client) MarkIssueUnready(ctx context.Context, id int64) (*Issue, error) {
	var out Issue
	if err := c.post(ctx, fmt.Sprintf("/v1/issues/%d/unready", id), struct{}{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteIssue permanently deletes an issue, in any state. An imported one
// leaves a tombstone so it is never imported again; upstream is untouched.
// An issue with a main task still unsettled is a 409 IssueHasLiveMainTask
// decodes (task 134.12).
func (c *Client) DeleteIssue(ctx context.Context, id int64) error {
	return c.send(ctx, http.MethodDelete, fmt.Sprintf("/v1/issues/%d", id), nil, nil)
}

// ForceDeletedIssue is what DELETE /v1/issues/{id}?force=true removed (task
// 153): the issue's holding tasks and chats, and what their cleanup left.
type ForceDeletedIssue struct {
	TaskIDs  []int64  `json:"task_ids"`
	ChatIDs  []int64  `json:"chat_ids"`
	Warnings []string `json:"warnings"`
}

// ForceDeleteIssue deletes an issue whose ordinary delete is held by an
// unsettled main or side task or an open issue chat (task 153): those are
// force-deleted first (ForceDeleteTask, ForceDeleteChat), then the issue. A
// holder with a live process refuses the whole call, before anything is
// removed, with a 409 whose DeleteRefused reason is `live_process`.
func (c *Client) ForceDeleteIssue(ctx context.Context, id int64) (ForceDeletedIssue, error) {
	var out ForceDeletedIssue
	err := c.send(ctx, http.MethodDelete, fmt.Sprintf("/v1/issues/%d?force=true", id), nil, &out)
	return out, err
}

// IssueHasLiveMainTask reports whether err is an issue delete refused
// because one of its main tasks has not settled (409
// `issue_has_live_main_task`, task 134.12), and if so which task: finish
// or cancel it, then delete again.
func IssueHasLiveMainTask(err error) (taskID int64, ok bool) {
	return conflictID(err, "issue_has_live_main_task", "task_id")
}

// ListIssueLabels fetches a project's label catalogue.
func (c *Client) ListIssueLabels(ctx context.Context, projectID int64) ([]IssueLabel, error) {
	var out []IssueLabel
	if err := c.get(ctx, fmt.Sprintf("/v1/projects/%d/issue-labels", projectID), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// IssueSyncStatus is a project's issue import status (task 130.8): GET and
// POST /v1/projects/{id}/issues/sync.
type IssueSyncStatus struct {
	// Enabled is the provider's enabled with a non-zero poll_interval
	// (github's or jira's): whether its sync loop imports at all. False for
	// a project whose issue source resolves to none.
	Enabled  bool   `json:"enabled"`
	Provider string `json:"provider"`
	Repo     string `json:"repo"`
	// Site is the bound Jira site when the project's issue source is jira
	// (task 142.6); empty otherwise.
	Site string `json:"site,omitempty"`
	// Source is the bound source as the daemon renders it (task 142.14):
	// `owner/repo` for GitHub, `<site>/<PROJECTKEY>` for Jira; empty for
	// none or while no repository is known. Print it; never build one.
	Source string `json:"source,omitempty"`
	// ProviderName is the provider's display name (`GitHub`, `Jira`);
	// empty for none.
	ProviderName string `json:"provider_name,omitempty"`
	// LastSyncedAt is when an import last succeeded; nil when none has.
	LastSyncedAt *time.Time `json:"last_synced_at,omitempty"`
	OK           bool       `json:"ok"`
	// Reason names why OK is false: github_disabled (a GitHub project's
	// switch), disabled (a Jira project's), poll_disabled, pending,
	// rate_limited, not_github, source_not_github, no_credential, no_client,
	// origin_changed, binding_changed, or one of the provider's
	// unavailability reasons.
	Reason           string     `json:"reason,omitempty"`
	ImportComplete   bool       `json:"import_complete"`
	RateLimitedUntil *time.Time `json:"rate_limited_until,omitempty"`
}

// IssueSyncStatus reads a project's issue import status. It never starts a
// sync.
func (c *Client) IssueSyncStatus(ctx context.Context, projectID int64) (IssueSyncStatus, error) {
	var out IssueSyncStatus
	if err := c.get(ctx, fmt.Sprintf("/v1/projects/%d/issues/sync", projectID), &out); err != nil {
		return IssueSyncStatus{}, err
	}
	return out, nil
}

// SyncIssues asks the daemon to sync a project's issues now. The daemon
// answers 202 at once with the status as it stands; the sync itself runs on
// the importer's own goroutine.
func (c *Client) SyncIssues(ctx context.Context, projectID int64) (IssueSyncStatus, error) {
	var out IssueSyncStatus
	if err := c.post(ctx, fmt.Sprintf("/v1/projects/%d/issues/sync", projectID), struct{}{}, &out); err != nil {
		return IssueSyncStatus{}, err
	}
	return out, nil
}

// IssueConflict reports whether err is an issue 409 and, if so, its reason
// and — for IssueReasonChanged — the issue as it is now.
func IssueConflict(err error) (reason string, current *Issue, ok bool) {
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusConflict {
		return "", nil, false
	}
	reason = e.Details["reason"]
	if raw, has := e.RawDetails["issue"]; has {
		var iss Issue
		if json.Unmarshal(raw, &iss) == nil {
			current = &iss
		}
	}
	return reason, current, true
}
