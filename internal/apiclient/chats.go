package apiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Chat is one conversation (spec §5.5, §13.2). The wire types live here, in
// the one client both the TUI and the CLI consume, so client and server
// cannot drift without a *live_test.go noticing.
type Chat struct {
	ID        int64  `json:"id"`
	ProjectID int64  `json:"project_id"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Agent     string `json:"agent"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	// PermissionMode is what the chat's turns run under.
	PermissionMode string `json:"permission_mode,omitempty"`
	// TurnCount is how many turns the chat has, on the list and single reads.
	TurnCount int    `json:"turn_count,omitempty"`
	Branch    string `json:"branch"`
	// AdoptedBranch says the chat runs on a branch vincent did not cut
	// (task 125).
	AdoptedBranch bool            `json:"adopted_branch"`
	BaseBranch    string          `json:"base_branch"`
	BaseSHA       string          `json:"base_sha,omitempty"`
	BaseRefresh   *BaseRefresh    `json:"base_refresh"`
	WorktreePath  string          `json:"worktree_path,omitempty"`
	SessionID     string          `json:"session_id,omitempty"`
	PendingInput  json.RawMessage `json:"pending_input,omitempty"`
	// HandoffTaskID is the task this chat's worktree and branch were handed
	// to (task 074). Set exactly in `handed_off`.
	HandoffTaskID *int64 `json:"handoff_task_id,omitempty"`
	// LinkedTaskID is the task this chat was opened on (task 119). Such a
	// chat works in that task's worktree and branch rather than its own, and
	// while it is open the task is locked; it ends in `closed`, never in
	// `archived` or `handed_off`.
	LinkedTaskID *int64 `json:"linked_task_id,omitempty"`
	// IssueID is the issue this chat was opened on (task 140): it holds the
	// issue's main worktree, on the issue's main branch, and ends in
	// `closed`, `archived` or `handed_off`.
	IssueID *int64 `json:"issue_id,omitempty"`
	// EndSHA is the commit an issue chat's work ended on, once it let go of
	// the main worktree.
	EndSHA string `json:"end_sha,omitempty"`
	// QueuedCount is how many follow-up messages wait behind the live turn
	// (task 156); QueuePaused and QueuePauseReason say whether a turn that
	// did not end `done` stopped them from draining, and why.
	QueuedCount      int    `json:"queued_count"`
	QueuePaused      bool   `json:"queue_paused"`
	QueuePauseReason string `json:"queue_pause_reason,omitempty"`
	// WaitingOn is how many background subagents and commands a turn whose
	// agent has answered is held open for (task 175), 0 otherwise.
	WaitingOn int `json:"waiting_on"`
	// CanSteer says whether a message can be written into the running turn;
	// SteerReason says why not (task 156 decision 4).
	CanSteer    bool   `json:"can_steer"`
	SteerReason string `json:"steer_reason,omitempty"`
	// HasDraft says the chat holds an unsent draft (task 164): the board's
	// `✎ draft` mark. Draft and Stash are the text, carried only by
	// GetChat — a list leaves them empty.
	HasDraft bool   `json:"has_draft"`
	Draft    string `json:"draft,omitempty"`
	Stash    string `json:"stash,omitempty"`
	// DraftUpdatedAt is when Draft and Stash were last written; GetChat
	// only. It is what orders a read against this client's own saves.
	DraftUpdatedAt *time.Time `json:"draft_updated_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	// LastViewedAt is when a person last looked at the chat (task 165), nil
	// when nobody ever has. It is the daemon's, shared by every client.
	LastViewedAt *time.Time `json:"last_viewed_at"`
	// Unread says a turn finished since LastViewedAt (task 165); the daemon
	// derives it, so a client never compares timestamps itself.
	Unread bool `json:"unread"`
	// Warnings are non-fatal notes on a create, such as a chat opened on a
	// closed issue, or a first message that was not sent (task 161).
	Warnings []string `json:"warnings,omitempty"`
	// FirstTurn is the turn a create's `message` started (task 161): set
	// only on a create's answer, and nil when no message was given or the
	// send was refused — the chat exists either way, and Warnings says why.
	FirstTurn *ChatTurn `json:"first_turn,omitempty"`
	// RewoundStates are the states earlier code rewinds saved, oldest first
	// (task 167); GetChat only.
	RewoundStates []ChatRewoundState `json:"rewound_states,omitempty"`
	// ForkedFrom is set on a chat a fork created.
	ForkedFrom *ChatForkedFrom `json:"forked_from,omitempty"`
	// ResumePending says how the chat's next turn will pick up after a
	// conversation rewind: "resumed" (from a point in the agent's session) or
	// "seeded" (a fresh session given the earlier turns). "" when no rewind
	// is pending.
	ResumePending string `json:"resume_pending,omitempty"`
	// PendingPreamble is the seeded context the next turn will receive —
	// turn 0 (task 171) — present only while ResumePending is "seeded".
	PendingPreamble string `json:"pending_preamble,omitempty"`
}

// ChatSkills is GET /v1/chats/{id}/skills: the skills the chat's agent CLI
// would load in the chat's directory, and how a message invokes one (§5.5,
// §13.2, task 124.9). Listing and invoking are separate verdicts, each
// "supported", "unsupported" or "unknown" with agent.InputVerdict's meaning;
// an empty Skills is "none" only when ListVerdict is "supported".
type ChatSkills struct {
	ChatID int64  `json:"chat_id"`
	Agent  string `json:"agent"`
	// WorkDir is the directory the chat's next turn would start in — its own
	// worktree, or its linked task's — and so the one the list is about.
	WorkDir     string `json:"work_dir"`
	ListVerdict string `json:"list_verdict"`
	// UnavailableReason says why there is no list; "" when there is one or
	// the answer is only unknown.
	UnavailableReason string `json:"unavailable_reason"`
	// ProbeError is the latest probe's failure; nil when it answered. Beside
	// a "supported" list it means the list is an earlier one the daemon kept.
	ProbeError *string `json:"probe_error"`
	// ProbedAt is when the served list was obtained; nil when there is none.
	ProbedAt       *time.Time `json:"probed_at"`
	InvokeVerdict  string     `json:"invoke_verdict"`
	InvokeSigil    string     `json:"invoke_sigil"`
	InvokePosition string     `json:"invoke_position"`
	// BuiltinSkills says what became of the rows the CLI marks as its own
	// (task 124.16): "listed" when the skills it bundles are among Skills,
	// flagged Builtin; "after_first_turn" when it has such rows and no turn
	// has yet said which of them are skills rather than built-in commands, so
	// they are all withheld; "" when the question does not arise.
	BuiltinSkills string `json:"builtin_skills"`
	// Skills is in the CLI's order, and names may repeat: key nothing by
	// name.
	Skills   []ChatSkill        `json:"skills"`
	Problems []ChatSkillProblem `json:"problems"`
}

// ChatSkill is one skill as the chat's agent CLI reported it. Every field is
// the CLI's own word, "" where it said nothing (task 124 decision 8).
type ChatSkill struct {
	Name string `json:"name"`
	// Invocation is the exact text to insert to invoke this skill, built by
	// the daemon's adapter; a client never builds its own. "" when the
	// adapter cannot invoke skills.
	Invocation   string   `json:"invocation"`
	Description  string   `json:"description"`
	ArgumentHint string   `json:"argument_hint"`
	Aliases      []string `json:"aliases"`
	Scope        string   `json:"scope"`
	Plugin       string   `json:"plugin"`
	Path         string   `json:"path"`
	// Builtin is a skill the CLI ships itself, served only once a turn has
	// proven it is a skill and not a built-in command (task 124.16).
	Builtin bool `json:"builtin"`
}

// ChatSkillProblem is an entry the chat's agent CLI found and could not load.
type ChatSkillProblem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// ChatFiles is GET /v1/chats/{id}/files: the files of the directory the
// chat's next turn would start in, each with the exact text that mentions it
// (§5.5, §13.2, task 126.6).
//
// The mention facts are flat siblings rather than a nested object, the way
// ChatSkills carries InvokeSigil and InvokePosition (§9.6's rule, task 126
// decision 37), which leaves `Mention` on a row meaning one thing: its
// ready-to-insert text.
type ChatFiles struct {
	ChatID int64  `json:"chat_id"`
	Agent  string `json:"agent"`
	// WorkDir is the directory the listing is about — the chat's own
	// worktree, or its linked task's. It is a host path even when the task
	// runs in a container, where ChatSkills.WorkDir is a container path; the
	// two agree only because the worktree is bind-mounted at its own path
	// (task 126 decision 40).
	WorkDir string `json:"work_dir"`
	// MentionSigil and MentionPosition are the chat adapter's static mention
	// syntax, and MentionExpands whether its CLI puts the file in front of
	// the model itself rather than leaving the model to read it with a tool.
	//
	// An empty MentionSigil means this adapter cannot mention files, and is
	// the signal not to offer a picker: the paths are still served, because
	// they are true regardless of who reads them (task 126 decision 38).
	MentionSigil    string `json:"mention_sigil"`
	MentionPosition string `json:"mention_position"`
	MentionExpands  bool   `json:"mention_expands"`
	// Files is git's own order — workspace-relative, forward-slash on every
	// platform, unsorted — and is an array even when empty, never null.
	Files []ChatFile `json:"files"`
	// Truncated says rows were cut, by the daemon's ceiling or by a lower
	// limit the caller asked for.
	Truncated bool `json:"truncated"`
}

// ChatFile is one file of the chat's workspace.
type ChatFile struct {
	Path string `json:"path"`
	// Mention is the exact text to insert to mention this path, built by the
	// daemon's adapter; a client never builds its own, because the quoting
	// rule has one definition and it lives there. "" when the adapter cannot
	// mention files.
	Mention string `json:"mention"`
}

// ChatTurn is one exchange in a chat.
type ChatTurn struct {
	ID           int64      `json:"id"`
	ChatID       int64      `json:"chat_id"`
	Seq          int        `json:"seq"`
	Prompt       string     `json:"prompt"`
	State        string     `json:"state"`
	FailReason   string     `json:"fail_reason,omitempty"`
	ErrorMessage string     `json:"error_message,omitempty"`
	ResultText   string     `json:"result_text,omitempty"`
	SessionID    string     `json:"session_id,omitempty"`
	InputTokens  int64      `json:"input_tokens"`
	OutputTokens int64      `json:"output_tokens"`
	CostUSD      *float64   `json:"cost_usd"`
	ExitCode     *int       `json:"exit_code,omitempty"`
	StartedAt    time.Time  `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`
	DurationMS   *int64     `json:"duration_ms,omitempty"`
	// CacheReadTokens and CacheCreationTokens are the turn's cache spend,
	// which input_tokens leaves out; ContextTokens is the prompt size of the
	// run's last model call and ContextWindow its model's window (task 157,
	// §5.5, §9.2). Each is absent when the adapter did not report it — never
	// zero for "unknown".
	CacheReadTokens     *int64 `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens *int64 `json:"cache_creation_tokens,omitempty"`
	ContextTokens       *int64 `json:"context_tokens,omitempty"`
	ContextWindow       *int64 `json:"context_window,omitempty"`
	// Model, Effort and PermissionMode are what the turn ran with (task 162
	// decision 7); all empty on a turn from before they were recorded,
	// which a client renders as "not recorded".
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	// MentionContext is what the turn's mentions expanded into when it
	// started (task 166), "" when nothing did. Prompt is the typed text.
	MentionContext string `json:"mention_context,omitempty"`
	// CheckpointSHA is the snapshot of the worktree taken before the turn
	// ran (task 167), HeadBefore and HeadAfter the branch tip on either side
	// of it. All empty on a turn from before checkpoints, or one whose
	// checkpoint failed — such a turn is never a rewind or fork target.
	CheckpointSHA string `json:"checkpoint_sha,omitempty"`
	HeadBefore    string `json:"head_before,omitempty"`
	HeadAfter     string `json:"head_after,omitempty"`
	// RewoundAt is set on a turn a conversation rewind left behind (task 167
	// decision 9), and RewindID groups the turns one rewind marked. The
	// daemon serves every turn; a client hides these by default.
	RewoundAt *time.Time `json:"rewound_at,omitempty"`
	RewindID  string     `json:"rewind_id,omitempty"`
	// Seeded says the turn started a fresh session seeded with the earlier
	// turns rather than resuming one (task 167 decision 1): every surface
	// says "seeded, not resumed", because it never is.
	Seeded bool `json:"seeded"`
	// ResumeAnchor is the point in the agent's session a later turn can
	// resume from, "" when the adapter records none.
	ResumeAnchor string `json:"resume_anchor,omitempty"`
	// Rewind says what may be done from this turn, nil when the daemon did
	// not say.
	Rewind *ChatTurnRewind `json:"rewind,omitempty"`
}

// ChatTurnRewind is what a rewind or fork to one turn would be allowed to do
// (task 167): each of Code, Conversation and Fork is "" when allowed and
// otherwise the refusal's reason — chat_checkpoint_unavailable,
// chat_rewind_foreign_commits, chat_turn_live, chat_turn_rewound or
// chat_terminal — the same code the endpoint's 409 would carry, so a client
// can grey an option out with the reason it would have been refused.
// ConversationSeeded says a conversation rewind here would be seeded, not
// resumed.
type ChatTurnRewind struct {
	Code               string `json:"code"`
	Conversation       string `json:"conversation"`
	Fork               string `json:"fork"`
	ConversationSeeded bool   `json:"conversation_seeded"`
}

// ChatRewoundState is one pre-rewind state a code rewind saved (task 167
// decision 2): the k-th `rewound-<k>` ref and its commit, which a forward
// rewind (`RewindRequest.Rewound`) restores. Blocked is "" when that forward
// rewind is allowed, else its refusal reason.
type ChatRewoundState struct {
	K       int    `json:"k"`
	Ref     string `json:"ref"`
	SHA     string `json:"sha"`
	Blocked string `json:"blocked"`
}

// ChatForkedFrom names the chat and turn a fork was cut from (task 167
// decision 11).
type ChatForkedFrom struct {
	ChatID int64 `json:"chat_id"`
	Seq    int   `json:"seq"`
	// Agent is the source's agent (task 171), "" on a fork from before it
	// was recorded.
	Agent string `json:"agent,omitempty"`
}

// CreateChatRequest is the POST /v1/chats body. An omitted agent resolves
// server-side to one that can resume a session (§9.1); an omitted base_branch
// to the project's default.
type CreateChatRequest struct {
	ProjectID  int64  `json:"project_id"`
	Title      string `json:"title,omitempty"`
	Agent      string `json:"agent,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	// BranchName and ExistingBranch run the chat on a branch that already
	// exists instead of cutting one (§10, task 125). Neither is meaningful
	// without the other.
	BranchName     string `json:"branch_name,omitempty"`
	ExistingBranch bool   `json:"existing_branch,omitempty"`
	// IssueID opens the chat on an issue's main worktree (task 140).
	IssueID *int64 `json:"issue_id,omitempty"`
	// Message is sent as the chat's first turn in the same request (task
	// 161). With it, Title may be empty: the daemon derives one from the
	// message's first line.
	Message string `json:"message,omitempty"`
	// PermissionMode is the chat's mode; omitted is full-auto (task 162).
	PermissionMode string `json:"permission_mode,omitempty"`
}

// PatchChatRequest is PATCH /v1/chats/{id} (task 162 decision 5). A nil
// field is left as it is; an empty Model or Effort returns it to the
// adapter's default.
type PatchChatRequest struct {
	Title          *string `json:"title,omitempty"`
	Model          *string `json:"model,omitempty"`
	Effort         *string `json:"effort,omitempty"`
	PermissionMode *string `json:"permission_mode,omitempty"`
	// PendingPreamble replaces the seeded context of a chat whose next turn
	// is seeded (task 171); it is sent alone, and "" clears it.
	PendingPreamble *string `json:"pending_preamble,omitempty"`
}

// PatchChat changes a chat's title, model, effort or permission mode. A change
// made during a live turn applies from the next one. Refusals: 400
// `agent_cannot_change_on_resume` and `agent_cannot_restrict_resume`, 409 for
// a terminal chat or a linked chat whose task runs restricted, and 409
// `chat_preamble_not_pending` for a preamble edit on a chat that is not
// seeded-pending.
func (c *Client) PatchChat(ctx context.Context, id int64, req PatchChatRequest) (*Chat, error) {
	var out Chat
	if err := c.send(ctx, http.MethodPatch, fmt.Sprintf("/v1/chats/%d", id), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TurnSettings are one turn's overrides of its chat's model, effort and
// permission mode (task 162 decision 6). An empty field is no override.
type TurnSettings struct {
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
}

// CreateChat starts a chat: a title, a project, an agent, and a worktree and
// branch of its own. The daemon makes the worktree before it answers, so the
// call is held to worktreeTimeout, not the loopback deadline.
func (c *Client) CreateChat(ctx context.Context, req CreateChatRequest) (*Chat, error) {
	var out Chat
	if err := c.sendVia(ctx, c.worktrees, http.MethodPost, "/v1/chats", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RenameChat is PATCH /v1/chats/{id} with a title (task 161). It is legal in
// every state, and the chat's branch keeps the slug it was cut with.
func (c *Client) RenameChat(ctx context.Context, id int64, title string) (*Chat, error) {
	var out Chat
	body := map[string]string{"title": title}
	if err := c.send(ctx, http.MethodPatch, fmt.Sprintf("/v1/chats/%d", id), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListChatsOptions narrows GET /v1/chats. It is the shape ListTasksOptions
// has, with the same parameter names on the wire (§13.2, task 092): issue #298
// settled that one vocabulary covers both entities, and the archived board
// pages and date-bounds chats exactly as it does tasks.
//
// It replaced two bare arguments. A third and a fourth would have been two
// more call sites to touch for every parameter after them.
type ListChatsOptions struct {
	ProjectID int64
	// TaskID narrows to the chats opened on one task (task 119) — at most
	// one of them open, and any number closed. Closed is terminal, so the
	// closed ones come back only with Archived set, as on any other listing.
	TaskID int64
	// IssueID narrows to the chats that concern one issue (#931): opened on
	// it, linked to any of its tasks — fan-out lanes included — or handed off
	// into one. Zero leaves the parameter off.
	IssueID int64
	// Archived selects how terminal chats are treated, and reuses ListTasks'
	// ArchivedScope because the wire parameter is the same one (§13.2,
	// amended 2026-09-01). The zero value — ArchivedExclude — leaves the
	// parameter off and takes the server's default, which is to hide every
	// terminal state: `archived`, `handed_off` and `closed`.
	Archived ArchivedScope
	Limit    int
	Offset   int
	// ArchivedBefore and ArchivedSince bound when the chat ended. The daemon
	// measures them over `updated_at`, which for a terminal chat *is* when it
	// ended (task 074 decision 6, task 079 decision 2).
	ArchivedBefore time.Time
	ArchivedSince  time.Time
}

func (o ListChatsOptions) query() string {
	q := url.Values{}
	if o.ProjectID > 0 {
		q.Set("project_id", strconv.FormatInt(o.ProjectID, 10))
	}
	if o.TaskID > 0 {
		q.Set("task_id", strconv.FormatInt(o.TaskID, 10))
	}
	if o.IssueID > 0 {
		q.Set("issue_id", strconv.FormatInt(o.IssueID, 10))
	}
	if o.Archived != ArchivedExclude {
		q.Set("archived", string(o.Archived))
	}
	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}
	if o.Offset > 0 {
		q.Set("offset", strconv.Itoa(o.Offset))
	}
	if !o.ArchivedBefore.IsZero() {
		q.Set("archived_before", o.ArchivedBefore.UTC().Format(time.RFC3339))
	}
	if !o.ArchivedSince.IsZero() {
		q.Set("archived_since", o.ArchivedSince.UTC().Format(time.RFC3339))
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

// ListChats fetches chats, optionally narrowed to one project. Tasks never
// appear here, and chats never appear in ListTasks.
func (c *Client) ListChats(ctx context.Context, opts ListChatsOptions) ([]Chat, error) {
	path := "/v1/chats" + opts.query()
	var out struct {
		Chats []Chat `json:"chats"`
	}
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return out.Chats, nil
}

// GetChat fetches one chat with its whole conversation, in order.
func (c *Client) GetChat(ctx context.Context, id int64) (*Chat, []ChatTurn, error) {
	var out struct {
		Chat  Chat       `json:"chat"`
		Turns []ChatTurn `json:"turns"`
	}
	if err := c.get(ctx, fmt.Sprintf("/v1/chats/%d", id), &out); err != nil {
		return nil, nil, err
	}
	return &out.Chat, out.Turns, nil
}

// ChatSkills fetches the skills a chat's agent CLI would load in the chat's
// directory (task 124.9). refresh asks the daemon to probe again rather than
// answer from its cache.
//
// Every call is held to the probe deadline, refresh or not: a cold cache
// spawns the agent CLI to answer, which is not loopback-fast.
func (c *Client) ChatSkills(ctx context.Context, id int64, refresh bool) (*ChatSkills, error) {
	path := fmt.Sprintf("/v1/chats/%d/skills", id)
	if refresh {
		path += "?refresh=true"
	}
	var out ChatSkills
	if err := c.getVia(ctx, c.probeClient(true), path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ChatFiles fetches the files of the directory the chat's next turn would
// start in, each with its ready-to-insert mention (task 126.6). A limit above
// zero lowers the daemon's own ceiling; it can never raise it, and zero or
// less means "the daemon's ceiling", which is what an unset limit sends.
//
// It uses the plain REST client and not the probe deadline ChatSkills takes:
// nothing here spawns an agent CLI, only one short-lived `git ls-files`.
// That leaves a known gap standing — requestTimeout is 10s while the
// server-side query is bounded at gitx.QueryTimeout, 30s — so a worktree on a
// cold network filesystem would have this client give up first. Borrowing the
// probe's three minutes to close it would mean a picker that can hang for
// three minutes, which is worse.
func (c *Client) ChatFiles(ctx context.Context, id int64, limit int) (*ChatFiles, error) {
	path := fmt.Sprintf("/v1/chats/%d/files", id)
	if limit > 0 {
		path += fmt.Sprintf("?limit=%d", limit)
	}
	var out ChatFiles
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ChatMention is one `#issue-N`, `#task-N`, `#pr-N` or `@path#Lx-y` token
// in a chat message (task 166).
type ChatMention struct {
	Kind  string `json:"kind"`
	Token string `json:"token"`
	ID    int64  `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	From  int    `json:"from,omitempty"`
	To    int    `json:"to,omitempty"`
}

// ChatExpansion is POST /v1/chats/{id}/expand's answer: what a draft's
// mentions would expand into if it were sent now (task 166 decision 6).
type ChatExpansion struct {
	ChatID         int64         `json:"chat_id"`
	Context        string        `json:"context"`
	Prompt         string        `json:"prompt"`
	Resolved       []ChatMention `json:"resolved"`
	Unresolved     []ChatMention `json:"unresolved"`
	Bytes          int           `json:"bytes"`
	TokensEstimate int           `json:"tokens_estimate"`
}

// ExpandChat previews a draft's mentions. It is not a turn: it holds no
// slot and writes nothing, and a terminal chat answers 409.
func (c *Client) ExpandChat(ctx context.Context, id int64, message string) (*ChatExpansion, error) {
	body := struct {
		Message string `json:"message"`
	}{message}
	var out ChatExpansion
	if err := c.post(ctx, fmt.Sprintf("/v1/chats/%d/expand", id), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SendChat starts a turn. A 409 with code `chat_cap_reached` means
// `max_parallel_chats` chats are already running — the send is refused, not
// queued (§11).
func (c *Client) SendChat(ctx context.Context, id int64, message string) (*ChatSend, error) {
	return c.SendChatWith(ctx, id, message, TurnSettings{})
}

// SendChatWith is SendChat with per-turn overrides (task 162 decision 6):
// that turn — or the queued message, when it drains — runs with them, and
// the chat keeps its own settings.
func (c *Client) SendChatWith(ctx context.Context, id int64, message string, ov TurnSettings) (*ChatSend, error) {
	var raw json.RawMessage
	body := struct {
		Message string `json:"message"`
		TurnSettings
	}{message, ov}
	if err := c.post(ctx, fmt.Sprintf("/v1/chats/%d/send", id), body, &raw); err != nil {
		return nil, err
	}
	var queued struct {
		Queued  bool               `json:"queued"`
		Message *ChatQueuedMessage `json:"queued_message"`
	}
	if err := json.Unmarshal(raw, &queued); err != nil {
		return nil, fmt.Errorf("decode chat send: %w", err)
	}
	if queued.Queued {
		return &ChatSend{Queued: queued.Message}, nil
	}
	var turn ChatTurn
	if err := json.Unmarshal(raw, &turn); err != nil {
		return nil, fmt.Errorf("decode chat send: %w", err)
	}
	return &ChatSend{Turn: &turn}, nil
}

// ChatSend is what a send did (task 156): started a turn on an idle chat, or
// queued the message behind a live one. Exactly one field is set.
type ChatSend struct {
	Turn   *ChatTurn
	Queued *ChatQueuedMessage
}

// ChatQueuedMessage is a follow-up message waiting behind a chat's live turn
// (task 156).
type ChatQueuedMessage struct {
	ID       int64  `json:"id"`
	ChatID   int64  `json:"chat_id"`
	Position int    `json:"position"`
	Prompt   string `json:"prompt"`
	// TurnSettings are the message's own overrides (task 162).
	TurnSettings
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ChatQueue is GET /v1/chats/{id}/queue: the queued messages in the order
// they will run, and the pause holding them.
type ChatQueue struct {
	Messages    []ChatQueuedMessage `json:"messages"`
	Paused      bool                `json:"paused"`
	PauseReason string              `json:"pause_reason,omitempty"`
}

// ChatQueue lists a chat's queued messages.
func (c *Client) ChatQueue(ctx context.Context, id int64) (*ChatQueue, error) {
	var out ChatQueue
	if err := c.get(ctx, fmt.Sprintf("/v1/chats/%d/queue", id), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EditChatQueued replaces a queued message's text. A message that already
// started is a 409.
func (c *Client) EditChatQueued(ctx context.Context, id, qid int64, message string) (*ChatQueuedMessage, error) {
	var out ChatQueuedMessage
	body := map[string]string{"message": message}
	if err := c.send(ctx, http.MethodPatch, fmt.Sprintf("/v1/chats/%d/queue/%d", id, qid), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteChatQueued removes a queued message. A message that already started
// is a 409.
func (c *Client) DeleteChatQueued(ctx context.Context, id, qid int64) error {
	return c.send(ctx, http.MethodDelete, fmt.Sprintf("/v1/chats/%d/queue/%d", id, qid), nil, nil)
}

// ResumeChatQueue lifts a paused queue; on an idle chat the oldest message
// starts at once.
func (c *Client) ResumeChatQueue(ctx context.Context, id int64) (*ChatQueue, error) {
	var out ChatQueue
	if err := c.post(ctx, fmt.Sprintf("/v1/chats/%d/queue/resume", id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ClearChatQueue deletes every queued message and lifts the pause.
func (c *Client) ClearChatQueue(ctx context.Context, id int64) error {
	return c.post(ctx, fmt.Sprintf("/v1/chats/%d/queue/clear", id), nil, nil)
}

// AnswerChat answers a chat's pending §7.4 input request.
func (c *Client) AnswerChat(ctx context.Context, id int64, resp InputResponse) error {
	return c.post(ctx, fmt.Sprintf("/v1/chats/%d/answer", id), resp, nil)
}

// CancelChat stops a chat's live turn.
func (c *Client) CancelChat(ctx context.Context, id int64) error {
	return c.post(ctx, fmt.Sprintf("/v1/chats/%d/cancel", id), nil, nil)
}

// ArchiveChat archives a chat, removing its worktree and taking an empty
// branch with it. force is the way past a dirty worktree, as on a task.
func (c *Client) ArchiveChat(ctx context.Context, id int64, force bool) (*Chat, error) {
	path := fmt.Sprintf("/v1/chats/%d/archive", id)
	if force {
		path += "?force=true"
	}
	var out Chat
	if err := c.post(ctx, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MarkChatViewed records that the chat was looked at (task 165) and returns
// it with its unread mark re-derived. The daemon stamps its own clock and
// never moves the mark backwards, so calling it on every open is safe; a
// view that advanced the mark is announced to every client as chat.viewed.
func (c *Client) MarkChatViewed(ctx context.Context, id int64) (*Chat, error) {
	var out Chat
	if err := c.post(ctx, fmt.Sprintf("/v1/chats/%d/viewed", id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CloseChat ends a chat opened on a task (task 119): a live turn is cancelled
// first, the chat moves to `closed`, and the task's lock lifts. The worktree
// and branch are the task's and are left exactly as they are.
//
// It returns the chat as it now stands. A free chat is a 409 — archive is how
// one of those ends — and so is a chat already closed.
func (c *Client) CloseChat(ctx context.Context, id int64) (*Chat, error) {
	var out Chat
	if err := c.post(ctx, fmt.Sprintf("/v1/chats/%d/close", id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// HandoffChat hands the chat's worktree and branch to a new task (task 074).
// The request is a task-create body: `project_id`, `base_branch` and
// `branch_name` are the chat's and are ignored.
//
// It returns the created task and the chat as it now stands — terminal, and
// naming the task. A 409 means the chat was not idle, had nothing to hand
// over, or its worktree is mid-merge or mid-rebase; a 400 means the task
// itself did not validate, and in every case the chat is untouched.
func (c *Client) HandoffChat(ctx context.Context, id int64, req CreateTaskRequest) (TaskDetail, Chat, error) {
	var out struct {
		Task TaskDetail `json:"task"`
		Chat Chat       `json:"chat"`
	}
	if err := c.post(ctx, "/v1/chats/"+strconv.FormatInt(id, 10)+"/handoff", req, &out); err != nil {
		return TaskDetail{}, Chat{}, err
	}
	return out.Task, out.Chat, nil
}

// StreamChat subscribes to GET /v1/chats/{id}/events: that chat's durable
// events interleaved with its live output (§13.3). It is the per-task stream's
// twin — Last-Event-ID resumes the durable events, live output is ephemeral
// and never replayed — so a reconnect catches up by re-fetching the running
// turn's transcript and discarding chunks at or before its NextOffset.
func (c *Client) StreamChat(ctx context.Context, chatID int64, opts StreamOptions) <-chan Note {
	ch := make(chan Note)
	go c.streamLoop(ctx, "/v1/chats/"+strconv.FormatInt(chatID, 10)+"/events", opts, ch)
	return ch
}

// ChatTurnTranscript fetches one turn's transcript in normalized form,
// returning the records and the offset to resume from. The turn is named by
// its 1-based seq, not by a run id: a chat turn is its own run.
func (c *Client) ChatTurnTranscript(
	ctx context.Context, chatID int64, seq int, opts TranscriptOptions,
) (records []TranscriptRecord, nextOffset int64, err error) {
	path := fmt.Sprintf("/v1/chats/%d/turns/%d/transcript%s", chatID, seq, opts.query("normalized"))
	resp, nextOffset, err := c.transcriptAt(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	records, err = decodeTranscript(resp.Body)
	return records, nextOffset, err
}

// ChatTurnTranscriptRaw fetches the same byte range in the agent's own
// dialect, returning the file's bytes unaltered plus the offset to resume
// from. Like TranscriptRaw, and for the same reason, it never goes through
// decodeTranscript: that decoder drops a line it cannot parse, and the caller
// asked for what the file says.
func (c *Client) ChatTurnTranscriptRaw(
	ctx context.Context, chatID int64, seq int, opts TranscriptOptions,
) (data []byte, nextOffset int64, err error) {
	return c.transcriptRawAt(ctx,
		fmt.Sprintf("/v1/chats/%d/turns/%d/transcript%s", chatID, seq, opts.query("raw")))
}

// ChatExportOptions selects an export's rendering (§13.2 GET
// /v1/chats/{id}/export, task 159). Format is "md", "html" or "json"; empty
// is the daemon's default, md.
type ChatExportOptions struct {
	Format   string
	WithDiff bool
	// IncludeRewound keeps the turns a rewind left behind (task 167
	// decision 9); the daemon leaves them out by default.
	IncludeRewound bool
}

// ChatExport is one rendered export: its bytes, its Content-Type, and the
// file name the daemon suggests in Content-Disposition (which only the TUI
// uses — the CLI never invents a name).
type ChatExport struct {
	Body        []byte
	ContentType string
	Filename    string
}

// ChatExport fetches GET /v1/chats/{id}/export. The daemon renders; the
// client only carries the bytes, so every client writes the same document.
//
// It is read on the stream client for DiffStream's reason: an export with
// its diff is bounded only by the worktree, and requestTimeout bounds the
// wait for the headers, not the read.
func (c *Client) ChatExport(ctx context.Context, chatID int64, opts ChatExportOptions) (*ChatExport, error) {
	q := url.Values{}
	if opts.Format != "" {
		q.Set("format", opts.Format)
	}
	if opts.WithDiff {
		q.Set("diff", "true")
	}
	if opts.IncludeRewound {
		q.Set("include_rewound", "true")
	}
	path := "/v1/chats/" + strconv.FormatInt(chatID, 10) + "/export"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("build export request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	headers := time.AfterFunc(requestTimeout, cancel)
	resp, err := c.stream.Do(req)
	if !headers.Stop() && err == nil {
		_ = resp.Body.Close()
		err = context.DeadlineExceeded
	}
	if err != nil {
		return nil, fmt.Errorf("GET chat export: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, decodeError(resp)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read chat export: %w", err)
	}
	out := &ChatExport{Body: body, ContentType: resp.Header.Get("Content-Type")}
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		out.Filename = params["filename"]
	}
	return out, nil
}

// ChatExportMarkdown is the whole conversation as the Markdown document the
// daemon renders (task 163, #1013): ChatExport with format md, returned as a
// string. The client holds no renderer of its own.
func (c *Client) ChatExportMarkdown(ctx context.Context, chatID int64) (string, error) {
	out, err := c.ChatExport(ctx, chatID, ChatExportOptions{Format: "md"})
	if err != nil {
		return "", err
	}
	return string(out.Body), nil
}

// ChatSearchTurn is one turn GET /v1/chats/{id}/search matched (task 160
// decision 2): the turn's seq and how often the query occurs in it.
type ChatSearchTurn struct {
	Seq     int `json:"seq"`
	Matches int `json:"matches"`
	// Source is "transcript", or "result_text" when the transcript file has
	// gone to retention and only the turn row was searched.
	Source    string `json:"source"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ChatSearch is the answer to a chat search: the matching turns in seq
// order and the sum of their counts. It carries no text — the client
// fetches a matched turn through ChatTurnTranscript.
type ChatSearch struct {
	Query string           `json:"query"`
	Total int              `json:"total"`
	Turns []ChatSearchTurn `json:"turns"`
}

// SearchChat runs a case-insensitive plain-substring search over every turn
// of one chat on the daemon, loaded by the client or not.
func (c *Client) SearchChat(ctx context.Context, id int64, query string) (*ChatSearch, error) {
	var out ChatSearch
	path := fmt.Sprintf("/v1/chats/%d/search?q=%s", id, url.QueryEscape(query))
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
