package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/taskstate"
)

// Handoffs (spec §5.7, task 137 decisions 1, 2, 12 and 14; migration 0046).
// A handoff is one integration task and the issues it claimed: a task is a
// handoff task because a `handoffs` row points at it, and the claim is a
// handoff_items row the partial unique index allows only one live copy of.
// This file holds the store primitives — the create, the item-outcome write
// and the derived state. The routes and verbs over them are 137.5 and 137.6.

// Handoff events (§13.3). Each is written in the transaction that caused it
// and published after the commit, like every other.
const (
	// EventHandoffCreated is a handoff's create. Payload `{id, task_id,
	// issue_ids, created_by, trigger_id?}`.
	EventHandoffCreated = "handoff.created"
	// EventHandoffItemChanged is one item's outcome changing. Payload
	// `{handoff_id, issue_id, from, to, by}`; from and to are "" for an
	// unresolved item.
	EventHandoffItemChanged = "handoff.item_changed"
	// EventHandoffSettled is a handoff reaching its settled state — its
	// task settled and no item waiting. Payload `{id, task_id}`.
	EventHandoffSettled = "handoff.settled"
)

// HandoffOrigin is who created a handoff: the `created_by` column.
type HandoffOrigin string

// Handoff origins.
const (
	HandoffByHuman   HandoffOrigin = "human"
	HandoffByAgent   HandoffOrigin = "agent"
	HandoffByTrigger HandoffOrigin = "trigger"
)

// HandoffOutcome is what became of one claimed issue. The empty outcome is
// an unresolved item: the claim is live and nothing has been decided.
type HandoffOutcome string

// Handoff item outcomes (task 137 decision 2). The column carries no CHECK,
// so a later outcome needs a row here, not a table rebuild.
const (
	HandoffUnresolved HandoffOutcome = ""
	// HandoffDelivered is the issue's delivery integrated. An item
	// delivered against a delivery keeps the issue out of every later
	// handoff until a new delivery replaces it.
	HandoffDelivered HandoffOutcome = "delivered"
	// HandoffReturned is the issue sent back to its workshop.
	HandoffReturned HandoffOutcome = "returned"
	// HandoffWaiting is the issue parked on something outside the
	// handoff; it keeps its claim after the task settles.
	HandoffWaiting HandoffOutcome = "waiting"
	// HandoffReleased is the claim let go with no verdict.
	HandoffReleased HandoffOutcome = "released"
)

// HandoffOutcomes lists every resolved outcome.
var HandoffOutcomes = []HandoffOutcome{HandoffDelivered, HandoffReturned, HandoffWaiting, HandoffReleased}

// ValidHandoffOutcome reports whether o is a resolved outcome.
func ValidHandoffOutcome(o HandoffOutcome) bool { return slices.Contains(HandoffOutcomes, o) }

// Claims reports whether an item with outcome o holds its issue's claim —
// the predicate idx_handoff_items_claim is written over.
func (o HandoffOutcome) Claims() bool { return o == HandoffUnresolved || o == HandoffWaiting }

// HandoffState is a handoff's derived state. It is never stored: it is read
// from the handoff's task and its items, so it cannot disagree with them.
type HandoffState string

// Handoff states.
const (
	// HandoffLive is a handoff whose task has not settled.
	HandoffLive HandoffState = "live"
	// HandoffWaitingState is a settled task with at least one waiting item.
	HandoffWaitingState HandoffState = "waiting"
	// HandoffSettled is everything else.
	HandoffSettled HandoffState = "settled"
)

// HandoffStateOf is handoffStateExpr in Go, the way issuestate.LaneOf
// mirrors laneExpr: the task's state and the items' outcomes decide it.
func HandoffStateOf(task TaskState, outcomes []HandoffOutcome) HandoffState {
	if !taskstate.Settled(task) {
		return HandoffLive
	}
	if slices.Contains(outcomes, HandoffWaiting) {
		return HandoffWaitingState
	}
	return HandoffSettled
}

// Handoff is one row of `handoffs`, with its derived state.
type Handoff struct {
	ID        int64
	ProjectID int64
	TaskID    int64
	// TriggerID names the trigger that created the handoff, or "".
	TriggerID string
	// GrantJSON is the issue-write grant (137.7); `[]` until then.
	GrantJSON string
	CreatedBy HandoffOrigin
	CreatedAt time.Time
	// State is derived on read; CreateHandoff ignores it.
	State HandoffState
}

// HandoffItem is one claimed issue of a handoff.
type HandoffItem struct {
	HandoffID int64
	IssueID   int64
	// DeliveryTaskID and Delivery are the issue's latest delivery when it
	// was claimed — a snapshot, unchanged by a later follow-up.
	DeliveryTaskID *int64
	Delivery       *Delivery
	// Issue is the claimed issue frozen at claim time, thread included (task
	// 137.8, migration 0048), in the shape a task's issue snapshot has. Nil
	// only on an item claimed before 0048; a render reads the issue row then.
	Issue     *IssueSnapshot
	Outcome   HandoffOutcome
	OutcomeAt *time.Time
	OutcomeBy HandoffOutcomeBy
	Note      string
}

// ErrHandoffNotFound is a handoff id with no row; it wraps ErrNotFound.
var ErrHandoffNotFound = fmt.Errorf("handoff: %w", ErrNotFound)

// IssueNotEligibleError is CreateHandoff refusing an issue it may not claim
// (decision 2): closed, not in `hand_off`, already claimed, or its current
// delivery already delivered. IssueID is the first such issue.
type IssueNotEligibleError struct{ IssueID int64 }

func (e *IssueNotEligibleError) Error() string {
	return fmt.Sprintf("issue %d is not eligible for a handoff", e.IssueID)
}

// ErrIssueNotEligible is what IssueNotEligibleError matches with errors.Is.
var ErrIssueNotEligible = errors.New("issue is not eligible for a handoff")

// Is lets errors.Is match ErrIssueNotEligible.
func (e *IssueNotEligibleError) Is(target error) bool { return target == ErrIssueNotEligible }

// IssueInHandoffError is a write that would add work to an issue a live
// handoff item claims (decision 14): a root task created on it, or a
// follow-up re-admitting one of its tasks. The API answers it with 409
// `issue_in_handoff`.
type IssueInHandoffError struct {
	IssueID   int64
	HandoffID int64
}

func (e *IssueInHandoffError) Error() string {
	return fmt.Sprintf("issue %d is claimed by handoff %d", e.IssueID, e.HandoffID)
}

// ErrIssueInHandoff is what IssueInHandoffError matches with errors.Is.
var ErrIssueInHandoff = errors.New("issue is claimed by a handoff")

// Is lets errors.Is match ErrIssueInHandoff.
func (e *IssueInHandoffError) Is(target error) bool { return target == ErrIssueInHandoff }

// claimCond matches a live item on alias hi: unresolved or waiting. It is
// the predicate of idx_handoff_items_claim, spelled once.
const claimCond = `(hi.outcome IS NULL OR hi.outcome = 'waiting')`

// claimedHandoffExpr is the id of the live handoff claiming issue `i`, or
// NULL. The unique index makes it at most one row.
func claimedHandoffExpr() sqlFrag {
	return sqlFrag{sql: `(SELECT hi.handoff_id FROM handoff_items hi WHERE hi.issue_id = i.id AND ` + claimCond + `)`}
}

// handoffEligibleExpr is whether a handoff may claim issue `i` (decision 2),
// as 1 or 0. It is the one rule 137.5's `select:` and 137.10's marker read:
// the issue is in the `hand_off` lane — which laneExpr only yields for an
// open issue — no live item claims it, and no `delivered` item names its
// current delivery, which is the task latestDeliveryExpr picks at the
// head_sha that delivery carries. A follow-up that moves the head makes the
// issue eligible again; one that adds no commits does not. Since #1042 such
// an issue reads lane `open` anyway, so the NOT EXISTS restates what the
// lane already says; it is kept so eligibility does not hang on that. The lane is
// laneExpr's, so when 137.15 makes `hand_off` mean readiness, eligibility
// follows without an edit here.
func handoffEligibleExpr() sqlFrag {
	lane := laneExpr()
	claimed := claimedHandoffExpr()
	delivered := deliveredCurrentFrom()
	args := slices.Clone(lane.args)
	args = append(args, string(issuestate.LaneHandOff))
	args = append(args, claimed.args...)
	args = append(args, delivered.args...)
	return sqlFrag{
		sql: `(` + lane.sql + ` = ? AND ` + claimed.sql + ` IS NULL
			AND NOT EXISTS (SELECT 1 ` + delivered.sql + `))`,
		args: args,
	}
}

// deliveredCurrentFrom is the FROM and WHERE of the `delivered` items, alias
// hd, that name issue `i`'s current delivery: the task latestDeliveryExpr
// picks, at the head_sha that delivery carries. Eligibility is its NOT
// EXISTS; the marker's `delivered` handoff is its row.
func deliveredCurrentFrom() sqlFrag {
	taskID := latestDeliveryTaskExpr()
	delivery := latestDeliveryExpr()
	args := slices.Clone(taskID.args)
	args = append(args, delivery.args...)
	return sqlFrag{
		sql: `FROM handoff_items hd WHERE hd.issue_id = i.id AND hd.outcome = 'delivered'
				AND hd.delivery_task_id = ` + taskID.sql + `
				AND json_extract(hd.delivery_json, '$.head_sha') IS json_extract(` + delivery.sql + `, '$.head_sha')`,
		args: args,
	}
}

// HandoffMarker is an issue's handoff marker (task 137 decisions 5 and 13,
// 137.10): where the issue stands toward a handoff, shown beside its lane
// rather than as a fifth one. It is derived, never stored.
type HandoffMarker string

// Handoff markers. The empty marker is an issue with none.
const (
	// HandoffMarkerPending is an issue a handoff may claim now: in
	// `hand_off` and eligible (handoffEligibleExpr).
	HandoffMarkerPending HandoffMarker = "pending"
	// HandoffMarkerClaimed is an issue an unresolved item claims.
	HandoffMarkerClaimed HandoffMarker = "claimed"
	// HandoffMarkerWaiting is an issue a `waiting` item claims.
	HandoffMarkerWaiting HandoffMarker = "waiting"
	// HandoffMarkerDelivered is an open issue whose current delivery a
	// handoff delivered without closing it. Its lane is `open` (#1042,
	// amending §5.6): the rest of the issue is open work again.
	HandoffMarkerDelivered HandoffMarker = "delivered"
	// HandoffMarkerIdle is an open `in_progress` issue with nothing
	// running: finished work that is not ready.
	HandoffMarkerIdle HandoffMarker = "idle"
)

// HandoffMarkers lists every marker in its documented order.
var HandoffMarkers = []HandoffMarker{
	HandoffMarkerPending, HandoffMarkerClaimed, HandoffMarkerWaiting, HandoffMarkerDelivered, HandoffMarkerIdle,
}

// ValidHandoffMarker reports whether m is one of HandoffMarkers.
func ValidHandoffMarker(m HandoffMarker) bool { return slices.Contains(HandoffMarkers, m) }

// IssueHandoff is an issue's marker and the handoff it names: the claiming
// handoff for `claimed` and `waiting`, the delivering one for `delivered`,
// and none for `pending` and `idle`.
type IssueHandoff struct {
	State     HandoffMarker
	HandoffID *int64
	TaskID    *int64
	// Paused is whether the claiming handoff's task is paused (task
	// 137.11), so a board can say so without a task read per card. Only
	// `claimed` and `waiting` name a claiming task; it is false otherwise.
	Paused bool
}

// HandoffMarkerOf is handoffMarkerExpr in Go, the way HandoffStateOf
// mirrors handoffStateExpr. claim is the outcome of the live item claiming
// the issue, nil when none does; deliveredCurrent is whether a `delivered`
// item names the issue's current delivery. The claim comes first and holds
// in any lane, so an issue whose handoff task restarts work on it keeps its
// marker until the item resolves (decision 5); a closed issue has none.
func HandoffMarkerOf(
	state issuestate.State, lane issuestate.Lane, active bool, claim *HandoffOutcome, deliveredCurrent bool,
) HandoffMarker {
	switch {
	case state == issuestate.Closed:
		return ""
	case claim != nil && *claim == HandoffWaiting:
		return HandoffMarkerWaiting
	case claim != nil:
		return HandoffMarkerClaimed
	case lane == issuestate.LaneHandOff && !deliveredCurrent:
		return HandoffMarkerPending
	case lane == issuestate.LaneOpen && deliveredCurrent:
		return HandoffMarkerDelivered
	case lane == issuestate.LaneInProgress && !active:
		return HandoffMarkerIdle
	}
	return ""
}

// handoffMarkerExpr is HandoffMarkerOf in SQL over the issue alias `i`: the
// marker, or NULL. It is built from claimCond, handoffEligibleExpr, laneExpr
// and activeExpr rather than restating them, so the marker, a `select:` and
// the board cannot disagree about an issue.
func handoffMarkerExpr() sqlFrag {
	eligible, lane, active, delivered := handoffEligibleExpr(), laneExpr(), activeExpr(), deliveredCurrentFrom()
	args := []any{string(issuestate.Closed), string(HandoffMarkerClaimed), string(HandoffMarkerWaiting)}
	args = append(args, eligible.args...)
	args = append(args, string(HandoffMarkerPending))
	args = append(args, lane.args...)
	args = append(args, string(issuestate.LaneOpen))
	args = append(args, delivered.args...)
	args = append(args, string(HandoffMarkerDelivered))
	args = append(args, lane.args...)
	args = append(args, string(issuestate.LaneInProgress))
	args = append(args, active.args...)
	args = append(args, string(HandoffMarkerIdle))
	return sqlFrag{
		sql: `(CASE WHEN i.state = ? THEN NULL
			WHEN EXISTS (SELECT 1 FROM handoff_items hi WHERE hi.issue_id = i.id AND ` + claimCond + `)
				THEN (SELECT CASE WHEN hi.outcome IS NULL THEN ? ELSE ? END
					FROM handoff_items hi WHERE hi.issue_id = i.id AND ` + claimCond + `)
			WHEN ` + eligible.sql + ` = 1 THEN ?
			WHEN ` + lane.sql + ` = ? AND EXISTS (SELECT 1 ` + delivered.sql + `) THEN ?
			WHEN ` + lane.sql + ` = ? AND NOT ` + active.sql + ` THEN ?
			END)`,
		args: args,
	}
}

// markerHandoffColumn is one column of the handoff an issue's marker may
// name, over alias h: the live claim's, else the one whose `delivered` item
// names the current delivery. scanIssue keeps it only for the markers that
// name a handoff. col is a constant column of `handoffs`, never input.
func markerHandoffColumn(col string) sqlFrag {
	claimed, delivered := claimedHandoffExpr(), deliveredCurrentFrom()
	args := slices.Clone(claimed.args)
	args = append(args, delivered.args...)
	return sqlFrag{
		sql: `(SELECT h.` + col + ` FROM handoffs h WHERE h.id = COALESCE(` + claimed.sql + `,
			(SELECT hd.handoff_id ` + delivered.sql + ` ORDER BY hd.handoff_id DESC LIMIT 1)))`,
		args: args,
	}
}

// markerTaskPausedExpr is whether the task of the handoff the marker names
// is paused, as 1 or 0 (task 137.11). issueHandoffOf keeps it only for the
// markers that name a claiming handoff.
func markerTaskPausedExpr() sqlFrag {
	task := markerHandoffColumn("task_id")
	return sqlFrag{
		sql:  `COALESCE((SELECT pt.state = ? FROM tasks pt WHERE pt.id = ` + task.sql + `), 0)`,
		args: append([]any{string(TaskPaused)}, task.args...),
	}
}

// issueHandoffOf builds an issue's marker from the scanned columns.
func issueHandoffOf(marker sql.NullString, handoffID, taskID sql.NullInt64, paused bool) *IssueHandoff {
	if !marker.Valid {
		return nil
	}
	out := &IssueHandoff{State: HandoffMarker(marker.String)}
	switch out.State {
	case HandoffMarkerClaimed, HandoffMarkerWaiting, HandoffMarkerDelivered:
		if handoffID.Valid && taskID.Valid {
			out.HandoffID, out.TaskID = &handoffID.Int64, &taskID.Int64
		}
	}
	switch out.State {
	case HandoffMarkerClaimed, HandoffMarkerWaiting:
		out.Paused = paused && out.TaskID != nil
	}
	return out
}

// handoffStateExpr is HandoffStateOf in SQL over the handoff alias `h`.
func handoffStateExpr() sqlFrag {
	settled := settledTaskStates()
	args := slices.Clone(settled)
	args = append(args, string(HandoffLive), string(HandoffWaiting), string(HandoffWaitingState), string(HandoffSettled))
	return sqlFrag{
		sql: `(CASE WHEN EXISTS (SELECT 1 FROM tasks ht WHERE ht.id = h.task_id AND ht.state NOT IN ` +
			placeholders(len(settled)) + `) THEN ?
			WHEN EXISTS (SELECT 1 FROM handoff_items hw WHERE hw.handoff_id = h.id AND hw.outcome = ?) THEN ?
			ELSE ? END)`,
		args: args,
	}
}

// issueClaimTx returns the live handoff claiming an issue and that
// handoff's task, or ok false when nothing claims it.
func issueClaimTx(ctx context.Context, tx *sql.Tx, issueID int64) (handoffID, taskID int64, ok bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT h.id, h.task_id FROM handoff_items hi JOIN handoffs h ON h.id = hi.handoff_id
		WHERE hi.issue_id = ? AND `+claimCond, issueID).Scan(&handoffID, &taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, fmt.Errorf("read issue %d claim: %w", issueID, err)
	}
	return handoffID, taskID, true, nil
}

// refuseClaimedIssueTx is decision 14's refusal, inside the transaction of
// the write it guards, so it cannot race a handoff create that commits
// between a check and the insert. acting is the task making the write, when
// one is: the claiming handoff's own task may add work to its issues. It is
// best-effort, like every marker it is read from (spec §16) — the refusal
// is a consistency guard, not a privilege boundary.
func refuseClaimedIssueTx(ctx context.Context, tx *sql.Tx, issueID int64, acting *int64) error {
	handoffID, taskID, ok, err := issueClaimTx(ctx, tx, issueID)
	if err != nil || !ok {
		return err
	}
	if acting != nil && *acting == taskID {
		return nil
	}
	return &IssueInHandoffError{IssueID: issueID, HandoffID: handoffID}
}

// HandoffSelect is a create's `select:` (task 137 decision 8): the eligible
// issues of the handoff's project, filtered and ordered in SQL inside the
// create transaction, so the board, the CLI and a trigger cannot disagree
// about what was taken. An empty list matches everything.
type HandoffSelect struct {
	// Delivery is the latest delivery's kind, any of them.
	Delivery []string
	// Kinds is the issue's kind, any of them.
	Kinds []string
	// Labels must all be carried, case-insensitively, as IssueFilter.Labels.
	Labels []string
	// Max is a LIMIT; 0 takes every eligible issue.
	Max int
}

// ErrNothingToHandOff is a selection that found no eligible issue. The
// create rolls back, so no task is left behind; the API answers it 409
// `nothing_to_hand_off`.
var ErrNothingToHandOff = errors.New("no eligible issue to hand off")

// Capability is one entry of a handoff's grant (task 137 decision 6): a
// closed vocabulary over existing forge-write routes. 137.5 validates and
// stores it; 137.7's guard is the first reader.
type Capability string

// Grant capabilities.
const (
	CapPullCreate  Capability = "pull.create"
	CapPullComment Capability = "pull.comment"
	CapPullMerge   Capability = "pull.merge"
	CapPullClose   Capability = "pull.close"
	CapChecksRerun Capability = "checks.rerun"
)

// The retired issue capabilities (task 172 decisions 4, 16): nothing is
// written to a tracker's issues any more, so there is nothing for them to
// grant. For one release a grant naming them is accepted and they are
// dropped (GrantJSON, with DeprecatedGrants saying which); after it they
// are refused as unknown.
const (
	CapIssueComment Capability = "issue.comment"
	CapIssueClose   Capability = "issue.close"
)

// Capabilities lists the grant vocabulary in its documented order.
var Capabilities = []Capability{
	CapPullCreate, CapPullComment, CapPullMerge, CapPullClose, CapChecksRerun,
}

// RetiredCapabilities are the issue capabilities task 172 retired.
var RetiredCapabilities = []Capability{CapIssueComment, CapIssueClose}

// DeprecatedGrants returns the retired capabilities grant names, in the
// order given and each once, so a caller can warn about what GrantJSON
// drops (task 172 decision 16); nil when it names none.
func DeprecatedGrants(grant []string) []string {
	var out []string
	for _, g := range grant {
		c := Capability(strings.TrimSpace(g))
		if slices.Contains(RetiredCapabilities, c) && !slices.Contains(out, string(c)) {
			out = append(out, string(c))
		}
	}
	return out
}

// GrantJSON validates a grant and encodes it for `grant_json`: every entry
// must be in Capabilities, and the result is deduplicated and in the
// vocabulary's order, so two spellings of one grant store the same text. A
// retired capability is dropped rather than refused, for one release
// (task 172 decision 16).
func GrantJSON(grant []string) (string, error) {
	out := make([]Capability, 0, len(grant))
	for _, g := range grant {
		c := Capability(strings.TrimSpace(g))
		if slices.Contains(RetiredCapabilities, c) {
			continue
		}
		if !slices.Contains(Capabilities, c) {
			return "", fmt.Errorf("unknown grant capability %q", g)
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b Capability) int {
		return slices.Index(Capabilities, a) - slices.Index(Capabilities, b)
	})
	b, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("encode grant: %w", err)
	}
	return string(b), nil
}

// Grant decodes h's grant_json; a malformed column reads as empty.
func (h *Handoff) Grant() []Capability {
	var out []Capability
	_ = json.Unmarshal([]byte(h.GrantJSON), &out)
	return out
}

// NewHandoff is one handoff create: the row to fill in, its task, and the
// issues to claim — IssueIDs or Select, exactly one.
type NewHandoff struct {
	Handoff  *Handoff
	Task     *Task
	IssueIDs []int64
	Select   *HandoffSelect
	// ResolveBranch is insertTaskTx's, for a name that needs the task id.
	ResolveBranch func(id int64) (string, error)
	// Key, when non-nil, is an Idempotency-Key recorded against the
	// handoff's task id in the create transaction (task 040's table, path
	// `/v1/handoffs`).
	Key *IdempotencyKey
	// TitleFor, when non-nil and the task has no title, names the task from
	// the number of issues claimed — known only once a selection has run.
	TitleFor func(n int) string
}

// CreateHandoff creates a handoff, its task and one item per issue in one
// transaction (decision 2), and records handoff.created with it. task is
// inserted through insertTaskTx and must carry no issue: a handoff task
// never moves an issue's lane (task 134 decision 2). Each issue is
// re-checked against handoffEligibleExpr inside the transaction, and its
// latest delivery snapshotted onto the item. The first ineligible issue —
// or one whose insert trips the claim index — fails the whole create with
// *IssueNotEligibleError.
//
// h is filled in: id, project, task id and timestamp.
func (s *Store) CreateHandoff(
	ctx context.Context, h *Handoff, issueIDs []int64, task *Task,
	resolveBranch func(id int64) (string, error),
) error {
	_, err := s.StartHandoff(ctx, NewHandoff{Handoff: h, Task: task, IssueIDs: issueIDs, ResolveBranch: resolveBranch})
	return err
}

// StartHandoff is CreateHandoff over either explicit ids or a selection,
// with an optional idempotency key, and returns the claimed issue ids in
// claim order. A selection is evaluated inside the transaction, so an issue
// another handoff claims between two creates is never taken twice; one that
// finds nothing is ErrNothingToHandOff with everything rolled back.
func (s *Store) StartHandoff(ctx context.Context, in NewHandoff) ([]int64, error) {
	h, task := in.Handoff, in.Task
	if task == nil || task.IssueID != nil || task.ParentTaskID != nil {
		return nil, errors.New("create handoff: the handoff task must be a root task with no issue")
	}
	if (in.Select == nil) == (len(in.IssueIDs) == 0) {
		return nil, errors.New("create handoff: exactly one of issue ids and a selection is required")
	}
	if h.GrantJSON == "" {
		h.GrantJSON = "[]"
	}
	now := time.Now()
	var (
		taskEv, ev *Event
		issueIDs   []int64
	)
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		issueIDs = in.IssueIDs
		if in.Select != nil {
			if issueIDs, err = selectHandoffIssuesTx(ctx, tx, task.ProjectID, in.Select); err != nil {
				return err
			}
			if len(issueIDs) == 0 {
				return ErrNothingToHandOff
			}
		}
		if task.Title == "" && in.TitleFor != nil {
			task.Title = in.TitleFor(len(issueIDs))
		}
		if taskEv, err = insertTaskTx(ctx, tx, task, now, in.ResolveBranch); err != nil {
			return err
		}
		if in.Key != nil {
			if err := insertIdempotencyKeyTx(ctx, tx, in.Key, task.ID, now); err != nil {
				return err
			}
		}
		h.ProjectID, h.TaskID, h.CreatedAt = task.ProjectID, task.ID, now
		res, err := tx.ExecContext(ctx, `
			INSERT INTO handoffs (project_id, task_id, trigger_id, grant_json, created_by, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`,
			h.ProjectID, h.TaskID, nullString(h.TriggerID), h.GrantJSON, string(h.CreatedBy), formatTime(now))
		if err != nil {
			return fmt.Errorf("insert handoff: %w", err)
		}
		if h.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("insert handoff: %w", err)
		}
		for _, issueID := range issueIDs {
			if err := insertHandoffItemTx(ctx, tx, h, issueID); err != nil {
				return err
			}
		}
		h.State = HandoffLive
		body := map[string]any{"id": h.ID, "task_id": h.TaskID, "issue_ids": issueIDs, "created_by": string(h.CreatedBy)}
		if h.TriggerID != "" {
			body["trigger_id"] = h.TriggerID
		}
		ev, err = handoffEvent(EventHandoffCreated, h, body)
		if err != nil {
			return err
		}
		return appendEventTx(ctx, tx, ev)
	})
	if err != nil {
		return nil, err
	}
	s.notify(taskEv, ev)
	return issueIDs, nil
}

// selectHandoffIssuesTx is a selection's query: the project's eligible
// issues, filtered by sel, ordered by issue priority — urgent (1) first, 4
// last of the set ones, then 0 ("none") after them — then by the oldest
// delivery, the delivering task's finished_at, then by id, so the order is
// total; and limited by sel.Max.
func selectHandoffIssuesTx(ctx context.Context, tx *sql.Tx, projectID int64, sel *HandoffSelect) ([]int64, error) {
	eligible, delivery, finished := handoffEligibleExpr(), latestDeliveryExpr(), latestDeliveryColumn("t.finished_at")
	//nolint:gosec // G202: the fragments are constant SQL with bind markers; every value binds
	q := `SELECT i.id FROM issues i WHERE i.project_id = ? AND ` + eligible.sql + ` = 1`
	args := []any{projectID}
	args = append(args, eligible.args...)
	if len(sel.Delivery) > 0 {
		q += ` AND json_extract(` + delivery.sql + `, '$.kind') IN ` + placeholders(len(sel.Delivery))
		args = append(args, delivery.args...)
		for _, d := range sel.Delivery {
			args = append(args, d)
		}
	}
	if len(sel.Kinds) > 0 {
		q += ` AND i.kind IN ` + placeholders(len(sel.Kinds))
		for _, k := range sel.Kinds {
			args = append(args, k)
		}
	}
	for _, name := range sel.Labels {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		// labels.name is COLLATE NOCASE; one EXISTS per name is the AND, as
		// in ListIssues.
		q += ` AND EXISTS (SELECT 1 FROM issue_labels il JOIN labels l ON l.id = il.label_id
			WHERE il.issue_id = i.id AND l.name = ?)`
		args = append(args, name)
	}
	q += ` ORDER BY CASE WHEN i.priority = 0 THEN 1 ELSE 0 END, i.priority, ` + finished.sql + `, i.id`
	args = append(args, finished.args...)
	if sel.Max > 0 {
		q += ` LIMIT ?`
		args = append(args, sel.Max)
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("select handoff issues: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan handoff issue: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("select handoff issues: %w", err)
	}
	return ids, nil
}

// insertHandoffItemTx claims one issue for h, snapshotting its delivery.
func insertHandoffItemTx(ctx context.Context, tx *sql.Tx, h *Handoff, issueID int64) error {
	eligible, taskID, delivery := handoffEligibleExpr(), latestDeliveryTaskExpr(), latestDeliveryExpr()
	args := slices.Clone(eligible.args)
	args = append(args, taskID.args...)
	args = append(args, delivery.args...)
	args = append(args, issueID, h.ProjectID)
	var (
		ok      bool
		deliver sql.NullInt64
		raw     sql.NullString
	)
	err := tx.QueryRowContext(ctx, `SELECT `+eligible.sql+`, `+taskID.sql+`, `+delivery.sql+`
		FROM issues i WHERE i.id = ? AND i.project_id = ?`, args...).Scan(&ok, &deliver, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return &IssueNotEligibleError{IssueID: issueID}
	}
	if err != nil {
		return fmt.Errorf("read issue %d eligibility: %w", issueID, err)
	}
	if !ok {
		return &IssueNotEligibleError{IssueID: issueID}
	}
	snapJSON, err := handoffIssueSnapshotTx(ctx, tx, issueID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO handoff_items (handoff_id, issue_id, delivery_task_id, delivery_json, issue_json) VALUES (?, ?, ?, ?, ?)`,
		h.ID, issueID, deliver, raw, snapJSON)
	if err != nil {
		// The claim index, or the same issue named twice: either way the
		// issue is not one this handoff may claim.
		if strings.Contains(err.Error(), "constraint failed") {
			return &IssueNotEligibleError{IssueID: issueID}
		}
		return fmt.Errorf("insert handoff item: %w", err)
	}
	return nil
}

// handoffIssueSnapshotTx freezes the issue an item claims (task 137.8,
// decision 2 of its brief): NewIssueSnapshot with the thread, read in the
// claim transaction exactly as a task's create reads it, so the item and its
// snapshot commit together.
func handoffIssueSnapshotTx(ctx context.Context, tx *sql.Tx, issueID int64) (any, error) {
	iss, err := getIssue(ctx, tx, issueID)
	if err != nil {
		return nil, err
	}
	snap := NewIssueSnapshot(iss, time.Now())
	if snap.Comments, err = issueSnapshotCommentsTx(ctx, tx, issueID); err != nil {
		return nil, err
	}
	return marshalIssueSnapshot(snap)
}

// handoffEvent builds a handoff event: the project, and the handoff's task
// as the event's task, so the task's own stream carries it.
func handoffEvent(evType string, h *Handoff, body map[string]any) (*Event, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal %s event: %w", evType, err)
	}
	pid, tid := h.ProjectID, h.TaskID
	return &Event{Type: evType, ProjectID: &pid, TaskID: &tid, Payload: payload}, nil
}

const handoffColumns = `h.id, h.project_id, h.task_id, h.trigger_id, h.grant_json, h.created_by, h.created_at`

// GetHandoff returns one handoff with its derived state.
func (s *Store) GetHandoff(ctx context.Context, id int64) (*Handoff, error) {
	return getHandoff(ctx, s.db, `h.id = ?`, id)
}

// GetHandoffByTask returns the handoff whose task is taskID.
func (s *Store) GetHandoffByTask(ctx context.Context, taskID int64) (*Handoff, error) {
	return getHandoff(ctx, s.db, `h.task_id = ?`, taskID)
}

func getHandoff(ctx context.Context, q issueQuerier, where string, arg int64) (*Handoff, error) {
	state := handoffStateExpr()
	row := q.QueryRowContext(ctx, `SELECT `+handoffColumns+`, `+state.sql+` FROM handoffs h WHERE `+where,
		append(slices.Clone(state.args), arg)...)
	h, err := scanHandoff(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w (%s %d)", ErrHandoffNotFound, where, arg)
	}
	if err != nil {
		return nil, fmt.Errorf("get handoff: %w", err)
	}
	return h, nil
}

// HandoffFilter narrows ListHandoffs; zero values match everything.
type HandoffFilter struct {
	ProjectID int64
	// States is any of the derived states.
	States []HandoffState
	// IssueID is a handoff with an item for this issue, live or not.
	IssueID int64
}

// ListHandoffs returns the handoffs f matches, newest first, without items.
func (s *Store) ListHandoffs(ctx context.Context, f HandoffFilter) ([]*Handoff, error) {
	state := handoffStateExpr()
	//nolint:gosec // G202: handoffColumns and the state fragment are constant SQL; every value binds
	q := `SELECT ` + handoffColumns + `, ` + state.sql + ` FROM handoffs h WHERE 1 = 1`
	args := slices.Clone(state.args)
	if f.ProjectID != 0 {
		q += ` AND h.project_id = ?`
		args = append(args, f.ProjectID)
	}
	if len(f.States) > 0 {
		q += ` AND ` + state.sql + ` IN ` + placeholders(len(f.States))
		args = append(args, state.args...)
		for _, st := range f.States {
			args = append(args, string(st))
		}
	}
	if f.IssueID != 0 {
		q += ` AND EXISTS (SELECT 1 FROM handoff_items hf WHERE hf.handoff_id = h.id AND hf.issue_id = ?)`
		args = append(args, f.IssueID)
	}
	q += ` ORDER BY h.created_at DESC, h.id DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list handoffs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*Handoff
	for rows.Next() {
		h, err := scanHandoff(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list handoffs: %w", err)
	}
	return out, nil
}

// scanHandoff reads one handoffColumns row followed by its derived state.
func scanHandoff(row interface{ Scan(...any) error }) (*Handoff, error) {
	var (
		h              Handoff
		trigger        sql.NullString
		createdAt, st  string
		createdByValue string
	)
	if err := row.Scan(&h.ID, &h.ProjectID, &h.TaskID, &trigger, &h.GrantJSON, &createdByValue, &createdAt, &st); err != nil {
		return nil, err
	}
	h.TriggerID, h.CreatedBy, h.State = trigger.String, HandoffOrigin(createdByValue), HandoffState(st)
	var err error
	if h.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, fmt.Errorf("handoff %d created_at: %w", h.ID, err)
	}
	return &h, nil
}

// ListHandoffItems returns a handoff's items, by issue id, and the
// handoff's derived state, read in the same statement.
func (s *Store) ListHandoffItems(ctx context.Context, handoffID int64) ([]*HandoffItem, HandoffState, error) {
	h, err := s.GetHandoff(ctx, handoffID)
	if err != nil {
		return nil, "", err
	}
	items, err := listHandoffItems(ctx, s.db, handoffID)
	if err != nil {
		return nil, "", err
	}
	return items, h.State, nil
}

func listHandoffItems(ctx context.Context, q issueQuerier, handoffID int64) ([]*HandoffItem, error) {
	rows, err := q.QueryContext(ctx, `SELECT handoff_id, issue_id, delivery_task_id, delivery_json,
		outcome, outcome_at, outcome_by, note, issue_json FROM handoff_items WHERE handoff_id = ? ORDER BY issue_id`, handoffID)
	if err != nil {
		return nil, fmt.Errorf("list handoff %d items: %w", handoffID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []*HandoffItem
	for rows.Next() {
		var (
			it                     HandoffItem
			deliver                sql.NullInt64
			raw, outcome, at, byAs sql.NullString
			issueRaw               sql.NullString
		)
		if err := rows.Scan(&it.HandoffID, &it.IssueID, &deliver, &raw, &outcome, &at, &byAs, &it.Note, &issueRaw); err != nil {
			return nil, fmt.Errorf("scan handoff item: %w", err)
		}
		if deliver.Valid {
			it.DeliveryTaskID = &deliver.Int64
		}
		if it.Delivery, err = unmarshalDelivery(raw); err != nil {
			return nil, fmt.Errorf("handoff %d issue %d: %w", it.HandoffID, it.IssueID, err)
		}
		if it.Issue, err = unmarshalIssueSnapshot(issueRaw.String, issueRaw.Valid); err != nil {
			return nil, fmt.Errorf("handoff %d issue %d: %w", it.HandoffID, it.IssueID, err)
		}
		it.Outcome, it.OutcomeBy = HandoffOutcome(outcome.String), HandoffOutcomeBy(byAs.String)
		if at.Valid {
			ts, err := parseTime(at.String)
			if err != nil {
				return nil, fmt.Errorf("handoff %d issue %d outcome_at: %w", it.HandoffID, it.IssueID, err)
			}
			it.OutcomeAt = &ts
		}
		out = append(out, &it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list handoff %d items: %w", handoffID, err)
	}
	return out, nil
}

// SetHandoffItemOutcome resolves one item — the primitive 137.6's verbs
// call. It writes outcome_at and records handoff.item_changed in the same
// transaction and, when the write leaves the handoff settled, handoff.settled
// after it. Setting the outcome an item already has is a no-op: nothing is
// written and nothing announced. Moving an item that no longer claims its
// issue back to one that does trips the claim index when another handoff
// has claimed the issue since, and fails with *IssueNotEligibleError.
func (s *Store) SetHandoffItemOutcome(
	ctx context.Context, handoffID, issueID int64, outcome HandoffOutcome, by HandoffOutcomeBy, note string,
) (*HandoffItem, error) {
	if !ValidHandoffOutcome(outcome) {
		return nil, fmt.Errorf("unknown handoff outcome %q", outcome)
	}
	if !ValidHandoffOutcomeBy(by) {
		return nil, fmt.Errorf("unknown handoff outcome actor %q", by)
	}
	var (
		out      *HandoffItem
		ev       *Event
		settleEv *Event
	)
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		h, err := getHandoff(ctx, tx, `h.id = ?`, handoffID)
		if err != nil {
			return err
		}
		items, err := listHandoffItems(ctx, tx, handoffID)
		if err != nil {
			return err
		}
		idx := slices.IndexFunc(items, func(it *HandoffItem) bool { return it.IssueID == issueID })
		if idx < 0 {
			return fmt.Errorf("handoff %d issue %d: %w", handoffID, issueID, ErrNotFound)
		}
		it := items[idx]
		from := it.Outcome
		if from == outcome {
			out = it
			return nil
		}
		if ev, err = updateItemOutcomeTx(ctx, tx, h, it, outcome, by, note, time.Now()); err != nil {
			return err
		}
		out = it
		if err := appendEventTx(ctx, tx, ev); err != nil {
			return err
		}
		after, err := getHandoff(ctx, tx, `h.id = ?`, handoffID)
		if err != nil {
			return err
		}
		if h.State != HandoffSettled && after.State == HandoffSettled {
			settleEv, err = handoffSettledTx(ctx, tx, after)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	s.notify(ev, settleEv)
	return out, nil
}

// handoffSettledTx appends handoff.settled for h.
func handoffSettledTx(ctx context.Context, tx *sql.Tx, h *Handoff) (*Event, error) {
	ev, err := handoffEvent(EventHandoffSettled, h, map[string]any{"id": h.ID, "task_id": h.TaskID})
	if err != nil {
		return nil, err
	}
	if err := appendEventTx(ctx, tx, ev); err != nil {
		return nil, err
	}
	return ev, nil
}

// handoffTaskSettleTx is the settle hook of a task transition: when the
// transition settles a handoff's task, every item still unresolved is
// released, `outcome_by: settle` (task 137.6) — one handoff.item_changed
// each — and, when that leaves the handoff settled (no item waiting),
// handoff.settled follows. All of them are chained after cause so the
// caller's one notify publishes them after the commit, in order.
func handoffTaskSettleTx(ctx context.Context, tx *sql.Tx, cause *Event, taskID int64, from, to TaskState) error {
	if taskstate.Settled(from) || !taskstate.Settled(to) {
		return nil
	}
	h, err := getHandoff(ctx, tx, `h.task_id = ?`, taskID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	items, err := listHandoffItems(ctx, tx, h.ID)
	if err != nil {
		return err
	}
	tail := cause
	for tail.follow != nil {
		tail = tail.follow
	}
	now := time.Now()
	for _, it := range items {
		if it.Outcome != HandoffUnresolved {
			continue
		}
		ev, err := updateItemOutcomeTx(ctx, tx, h, it, HandoffReleased, HandoffBySettle, "", now)
		if err != nil {
			return err
		}
		if err := appendEventTx(ctx, tx, ev); err != nil {
			return err
		}
		tail.follow, tail = ev, ev
	}
	after, err := getHandoff(ctx, tx, `h.id = ?`, h.ID)
	if err != nil || after.State != HandoffSettled {
		return err
	}
	ev, err := handoffSettledTx(ctx, tx, after)
	if err != nil {
		return err
	}
	tail.follow = ev
	return nil
}

// issueHandoffKey is the context key WithIssueHandoff stores under.
type issueHandoffKey struct{}

// WithIssueHandoff marks the issue writes made with ctx as made by handoff
// id (task 137.4): TransitionIssue and AddIssueComment then carry
// `handoff_id` on the issue event they record. It rides the context rather
// than every signature because only 137.6's and 137.7's handoff paths set
// it, and every other caller stays as it is.
func WithIssueHandoff(ctx context.Context, handoffID int64) context.Context {
	return context.WithValue(ctx, issueHandoffKey{}, handoffID)
}

// issueHandoffExtra adds ctx's handoff id, if any, to an issue event's extra
// payload.
func issueHandoffExtra(ctx context.Context, extra map[string]any) map[string]any {
	id, ok := ctx.Value(issueHandoffKey{}).(int64)
	if !ok {
		return extra
	}
	if extra == nil {
		extra = map[string]any{}
	}
	extra["handoff_id"] = id
	return extra
}

// IssueClaim returns the live handoff in projectID claiming issueID, or ok
// false when none does. It is scoped to the project so a refusal naming the
// claim cannot reveal another project's handoff.
func (s *Store) IssueClaim(ctx context.Context, projectID, issueID int64) (handoffID int64, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT h.id FROM handoff_items hi JOIN handoffs h ON h.id = hi.handoff_id
		WHERE hi.issue_id = ? AND h.project_id = ? AND `+claimCond, issueID, projectID).Scan(&handoffID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read issue %d claim: %w", issueID, err)
	}
	return handoffID, true, nil
}

// IssueHandoffEntry is one handoff that took an issue, with this issue's
// item outcome (task 137.11): the issue detail's Handoff section.
type IssueHandoffEntry struct {
	HandoffID int64
	TaskID    int64
	State     HandoffState
	Outcome   HandoffOutcome
	OutcomeAt *time.Time
	OutcomeBy HandoffOutcomeBy
}

// ListIssueHandoffs returns every handoff that ever claimed issueID, newest
// first, each with the issue's own item outcome — one statement, so the
// detail never reads a handoff's items to find one row.
func (s *Store) ListIssueHandoffs(ctx context.Context, issueID int64) ([]IssueHandoffEntry, error) {
	state := handoffStateExpr()
	//nolint:gosec // G202: the state fragment is constant SQL; every value binds
	q := `SELECT h.id, h.task_id, ` + state.sql + `, hi.outcome, hi.outcome_at, hi.outcome_by
		FROM handoff_items hi JOIN handoffs h ON h.id = hi.handoff_id
		WHERE hi.issue_id = ? ORDER BY h.created_at DESC, h.id DESC`
	rows, err := s.db.QueryContext(ctx, q, append(slices.Clone(state.args), issueID)...)
	if err != nil {
		return nil, fmt.Errorf("list issue %d handoffs: %w", issueID, err)
	}
	defer func() { _ = rows.Close() }()
	out := []IssueHandoffEntry{}
	for rows.Next() {
		var (
			e                 IssueHandoffEntry
			st                string
			outcome, at, byAs sql.NullString
		)
		if err := rows.Scan(&e.HandoffID, &e.TaskID, &st, &outcome, &at, &byAs); err != nil {
			return nil, fmt.Errorf("scan issue handoff: %w", err)
		}
		e.State, e.Outcome, e.OutcomeBy = HandoffState(st), HandoffOutcome(outcome.String), HandoffOutcomeBy(byAs.String)
		if at.Valid {
			ts, err := parseTime(at.String)
			if err != nil {
				return nil, fmt.Errorf("handoff %d issue %d outcome_at: %w", e.HandoffID, issueID, err)
			}
			e.OutcomeAt = &ts
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list issue %d handoffs: %w", issueID, err)
	}
	return out, nil
}

// HandoffIDsByTask maps each of taskIDs that is a handoff's task to its
// handoff (task 137.11): one indexed query for a list page.
func (s *Store) HandoffIDsByTask(ctx context.Context, taskIDs []int64) (map[int64]int64, error) {
	out := map[int64]int64{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(taskIDs))
	for i, id := range taskIDs {
		args[i] = id
	}
	//nolint:gosec // G202: placeholders is constant SQL; every value binds
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, id FROM handoffs WHERE task_id IN `+placeholders(len(taskIDs)), args...)
	if err != nil {
		return nil, fmt.Errorf("handoffs by task: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var taskID, id int64
		if err := rows.Scan(&taskID, &id); err != nil {
			return nil, fmt.Errorf("scan handoff by task: %w", err)
		}
		out[taskID] = id
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("handoffs by task: %w", err)
	}
	return out, nil
}
