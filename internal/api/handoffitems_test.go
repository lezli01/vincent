package api

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// Task 137.6: POST /v1/handoffs/{id}/items/{issue_id}/{verb}.

func startHandoff(t *testing.T, h *taskHarness, ids ...int64) handoffBody {
	t.Helper()
	return wantStatus(t, http.StatusCreated)(h.postMarked(t, "/v1/handoffs", map[string]any{
		"project_id": h.projectID, "workflow": handoffWorkflowName, "issue_ids": ids, "paused": true,
	}))
}

func itemVerbPath(handoffID int64, sel, verb string) string {
	return fmt.Sprintf("/v1/handoffs/%d/items/%s/%s", handoffID, sel, verb)
}

func outcomeOf(t *testing.T, b handoffBody, issueID int64) handoffItemBody {
	t.Helper()
	for _, it := range b.Items {
		if it.IssueID == issueID {
			return it
		}
	}
	t.Fatalf("no item for issue %d in %+v", issueID, b.Items)
	return handoffItemBody{}
}

// TestHandoffItemVerbs: deliver, release and return over the route, with
// outcome_by read from the caller, and the refusals.
func TestHandoffItemVerbs(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	a := handOffIssue(t, h, store.NewIssue{Title: "a"})
	b := handOffIssue(t, h, store.NewIssue{Title: "b"})
	c := handOffIssue(t, h, store.NewIssue{Title: "c"})
	d := handOffIssue(t, h, store.NewIssue{Title: "d"})
	ho := startHandoff(t, h, a.ID, b.ID, c.ID, d.ID)

	got := wantStatus(t, http.StatusOK)(h.postMarked(t, itemVerbPath(ho.ID, strconv.FormatInt(a.ID, 10), "deliver"),
		map[string]any{"close": "none", "note": "in main"}))
	if it := outcomeOf(t, got, a.ID); it.Outcome != "delivered" || it.OutcomeBy != "human" || it.Note != "in main" {
		t.Errorf("delivered item = %+v", it)
	}
	if iss, _ := h.store.GetIssue(ctx, a.ID); iss.State == issuestate.Closed {
		t.Error("close none closed the issue")
	}

	// The handoff's own task, by its marker.
	got = wantStatus(t, http.StatusOK)(h.postMarked(t, itemVerbPath(ho.ID, strconv.FormatInt(b.ID, 10), "release"),
		nil, headerTaskMarker, strconv.FormatInt(ho.TaskID, 10)))
	if it := outcomeOf(t, got, b.ID); it.Outcome != "released" || it.OutcomeBy != "handoff" {
		t.Errorf("released item = %+v", it)
	}

	// Return with a follow-up lands on the issue's latest main task.
	main, err := h.store.LatestIssueMainTask(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	got = wantStatus(t, http.StatusOK)(h.postMarked(t, itemVerbPath(ho.ID, strconv.FormatInt(c.ID, 10), "return"),
		map[string]any{"follow_up": "fix the tests", "paused": true}, headerTaskMarker, "4242"))
	if it := outcomeOf(t, got, c.ID); it.Outcome != "returned" || it.OutcomeBy != "agent" {
		t.Errorf("returned item = %+v", it)
	}
	if task, _ := h.store.GetTask(ctx, main.ID); task.State != store.TaskPaused || task.PendingFollowUp == nil ||
		task.PendingFollowUp.Prompt != "fix the tests" {
		t.Errorf("main task after return = %s %+v", task.State, task.PendingFollowUp)
	}

	// Repeating an item's own outcome is a no-op, not a 409 (review F3): it
	// answers 200 and writes nothing, its comment and close included.
	got = wantStatus(t, http.StatusOK)(h.postMarked(t, itemVerbPath(ho.ID, strconv.FormatInt(a.ID, 10), "deliver"),
		map[string]any{"comment": "again", "close": "completed", "note": "twice"}))
	if it := outcomeOf(t, got, a.ID); it.Note != "in main" {
		t.Errorf("a repeated deliver rewrote the item: %+v", it)
	}
	if iss, _ := h.store.GetIssue(ctx, a.ID); iss.State == issuestate.Closed {
		t.Error("a repeated deliver closed the issue")
	}
	if cs, _ := h.store.ListIssueComments(ctx, a.ID); len(cs) != 0 {
		t.Errorf("a repeated deliver posted %d comment(s)", len(cs))
	}

	// Refusals.
	resp, body := h.postMarked(t, itemVerbPath(ho.ID, strconv.FormatInt(a.ID, 10), "release"), nil)
	if det := wantReason(t, "resolved", resp, body, reasonHandoffItemResolved); det["outcome"] != "delivered" {
		t.Errorf("resolved details = %v", det)
	}
	resp, body = h.postMarked(t, itemVerbPath(ho.ID, strconv.FormatInt(d.ID, 10), "release"), map[string]any{"close": "completed"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("close on release: %d %s", resp.StatusCode, body)
	}
	resp, body = h.postMarked(t, itemVerbPath(ho.ID, strconv.FormatInt(d.ID, 10), "return"), map[string]any{"side": true})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("side without follow_up: %d %s", resp.StatusCode, body)
	}
	resp, body = h.postMarked(t, itemVerbPath(ho.ID, "999999", "wait"), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("not an item: %d %s", resp.StatusCode, body)
	}
	resp, body = h.postMarked(t, itemVerbPath(999999, strconv.FormatInt(d.ID, 10), "wait"), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown handoff: %d %s", resp.StatusCode, body)
	}

	// --all moves only what is unresolved: d.
	got = wantStatus(t, http.StatusOK)(h.postMarked(t, itemVerbPath(ho.ID, "all", "wait"), nil))
	if it := outcomeOf(t, got, d.ID); it.Outcome != "waiting" {
		t.Errorf("--all left d %s", it.Outcome)
	}
	if it := outcomeOf(t, got, a.ID); it.Outcome != "delivered" {
		t.Errorf("--all moved a to %s", it.Outcome)
	}
}

// TestHandoffReturnSide: a side return creates a merge_back task on the
// issue running the latest main task's workflow.
func TestHandoffReturnSide(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	a := handOffIssue(t, h, store.NewIssue{Title: "a"})
	// The side task is cut from the issue's main branch, which the main
	// task's admission would have created.
	main, err := h.store.LatestIssueMainTask(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, h.repo, "branch", "-q", main.BranchName)
	ho := startHandoff(t, h, a.ID)
	wantStatus(t, http.StatusOK)(h.postMarked(t, itemVerbPath(ho.ID, strconv.FormatInt(a.ID, 10), "return"),
		map[string]any{"follow_up": "try another way", "side": true, "paused": true}))
	tasks, err := h.store.ListTasks(ctx, store.TaskFilter{ProjectID: h.projectID})
	if err != nil {
		t.Fatal(err)
	}
	var side *store.Task
	for i := range tasks {
		if task := &tasks[i]; task.IssueID != nil && *task.IssueID == a.ID && task.IssueWorktree == store.IssueWorktreeSide {
			side = task
		}
	}
	if side == nil {
		t.Fatal("no side task was created")
	}
	if side.Description != "try another way" || side.MergeOnConflict != store.MergeOnConflictBlock ||
		side.WorkflowName != "adhoc" || side.State != store.TaskPaused {
		t.Errorf("side task = %+v", side)
	}
}

// TestHandoffDeliverImportedByAgent: an imported issue is vincent's own
// (task 172 decision 13), so a step's deliver closes and comments on it as
// it would on a local one — as the agent, with no grant — and nothing is
// written to its tracker.
func TestHandoffDeliverImportedByAgent(t *testing.T) {
	for _, provider := range []string{"github", "jira"} {
		t.Run(provider, func(t *testing.T) { testHandoffDeliverImportedByAgent(t, provider) })
	}
}

func testHandoffDeliverImportedByAgent(t *testing.T, provider string) {
	h := newActionHarness(t)
	ctx := t.Context()
	iss, _, err := h.store.UpsertRemoteIssue(ctx, store.RemoteIssue{
		ProjectID: h.projectID, Provider: provider, RemoteKey: "gh-1", Repo: "o/r", Number: 1,
		Title: "imported", State: issuestate.Open,
	}, issuestate.Sync)
	if err != nil {
		t.Fatal(err)
	}
	task := h.createTask(t, map[string]any{"project_id": h.projectID, "issue_id": iss.ID})
	setState(t, h, task.ID, store.TaskRunning)
	dl := &store.Delivery{Kind: store.DeliveryChange, Title: "x", HeadSHA: "abc", RecordedAt: time.Now().UTC()}
	if _, _, err := h.store.TransitionTask(ctx, task.ID, store.TaskRunning, store.TaskDone, store.TaskChange{Delivery: dl}); err != nil {
		t.Fatal(err)
	}
	ho := startHandoff(t, h, iss.ID)
	path := itemVerbPath(ho.ID, strconv.FormatInt(iss.ID, 10), "deliver")
	got := wantStatus(t, http.StatusOK)(h.postMarked(t, path, map[string]any{"comment": "shipped"}, headerTaskMarker, "4242"))
	if it := outcomeOf(t, got, iss.ID); it.Outcome != "delivered" || it.OutcomeBy != "agent" {
		t.Errorf("item = %+v", it)
	}
	closed, err := h.store.GetIssue(ctx, iss.ID)
	if err != nil {
		t.Fatal(err)
	}
	if issuestate.Normalize(closed.State) != issuestate.Closed {
		t.Errorf("issue state = %s, want closed", closed.State)
	}
	comments, err := h.store.ListIssueComments(ctx, iss.ID)
	if err != nil || len(comments) != 1 || comments[0].Body != "shipped" {
		t.Errorf("comments = %+v, %v; want the deliver's comment", comments, err)
	}
}

// TestHandoffRetiredGrantIsDropped is task 172 decision 16: a handoff
// started with the retired issue.close and issue.comment is accepted, and
// the grant it stores names only what is still a capability.
func TestHandoffRetiredGrantIsDropped(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	iss, _, err := h.store.UpsertRemoteIssue(ctx, store.RemoteIssue{
		ProjectID: h.projectID, Provider: "github", RemoteKey: "gh-1", Repo: "o/r", Number: 1,
		Title: "imported", State: issuestate.Open,
	}, issuestate.Sync)
	if err != nil {
		t.Fatal(err)
	}
	task := h.createTask(t, map[string]any{"project_id": h.projectID, "issue_id": iss.ID})
	setState(t, h, task.ID, store.TaskRunning)
	dl := &store.Delivery{Kind: store.DeliveryChange, Title: "x", HeadSHA: "abc", RecordedAt: time.Now().UTC()}
	if _, _, err := h.store.TransitionTask(ctx, task.ID, store.TaskRunning, store.TaskDone, store.TaskChange{Delivery: dl}); err != nil {
		t.Fatal(err)
	}
	ho := wantStatus(t, http.StatusCreated)(h.postMarked(t, "/v1/handoffs", map[string]any{
		"project_id": h.projectID, "workflow": handoffWorkflowName, "issue_ids": []int64{iss.ID}, "paused": true,
		"grant": []string{"issue.close", "pull.merge", "issue.comment"},
	}))
	if len(ho.Grant) != 1 || ho.Grant[0] != "pull.merge" {
		t.Errorf("grant = %v, want only pull.merge", ho.Grant)
	}
}

// TestHandoffDeliverImportedLeftOpenByAgent is review F3 on #1042: whether
// an item closes is decided per item, so a step's deliver with no `close`
// over an imported issue whose delivery suggested `none` closes nothing and
// needs no grant. It is accepted and the issue stays open.
func TestHandoffDeliverImportedLeftOpenByAgent(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	iss, _, err := h.store.UpsertRemoteIssue(ctx, store.RemoteIssue{
		ProjectID: h.projectID, Provider: "github", RemoteKey: "gh-1", Repo: "o/r", Number: 1,
		Title: "imported", State: issuestate.Open,
	}, issuestate.Sync)
	if err != nil {
		t.Fatal(err)
	}
	task := h.createTask(t, map[string]any{"project_id": h.projectID, "issue_id": iss.ID})
	setState(t, h, task.ID, store.TaskRunning)
	dl := &store.Delivery{
		Kind: store.DeliveryChange, Title: "x", HeadSHA: "abc", RecordedAt: time.Now().UTC(),
		CloseReason: store.DeliveryLeaveOpen,
	}
	if _, _, err := h.store.TransitionTask(ctx, task.ID, store.TaskRunning, store.TaskDone, store.TaskChange{Delivery: dl}); err != nil {
		t.Fatal(err)
	}
	ho := startHandoff(t, h, iss.ID)
	path := itemVerbPath(ho.ID, "all", "deliver")
	got := wantStatus(t, http.StatusOK)(h.postMarked(t, path, nil, headerTaskMarker, "4242"))
	if it := outcomeOf(t, got, iss.ID); it.Outcome != "delivered" || it.OutcomeBy != "agent" {
		t.Errorf("item = %+v", it)
	}
	after, err := h.store.GetIssue(ctx, iss.ID)
	if err != nil {
		t.Fatal(err)
	}
	if issuestate.Normalize(after.State) != issuestate.Open {
		t.Errorf("issue state = %s, want open", after.State)
	}
}
