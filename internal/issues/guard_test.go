package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// guardFixture is one project with two imported issues in the hand_off
// lane, each delivered by its own main task, and a live handoff over the
// first with grant.
type guardFixture struct {
	svc            *Service
	st             *store.Store
	pid            int64
	claimed, other *store.Issue
	// delivering is claimed's delivering task, otherDelivering other's.
	delivering, otherDelivering *store.Task
	handoff                     *store.Handoff
}

func newGuardFixture(t *testing.T, grant ...string) guardFixture {
	t.Helper()
	return newGuardFixtureFrom(t, "github", grant...)
}

// newGuardFixtureFrom is newGuardFixture with both imports from provider.
func newGuardFixtureFrom(t *testing.T, provider string, grant ...string) guardFixture {
	t.Helper()
	svc, st, pid := newService(t)
	f := guardFixture{svc: svc, st: st, pid: pid}
	f.claimed, f.delivering = handedOffImportFrom(t, st, pid, provider, 1)
	f.other, f.otherDelivering = handedOffImportFrom(t, st, pid, provider, 2)
	gj, err := store.GrantJSON(grant)
	if err != nil {
		t.Fatal(err)
	}
	f.handoff = &store.Handoff{CreatedBy: store.HandoffByHuman, GrantJSON: gj}
	task := guardTask(pid, "handoff", store.TaskRunning)
	if err := st.CreateHandoff(t.Context(), f.handoff, []int64{f.claimed.ID}, task, nil); err != nil {
		t.Fatalf("CreateHandoff: %v", err)
	}
	return f
}

func guardTask(pid int64, title string, state store.TaskState) *store.Task {
	return &store.Task{
		ProjectID: pid, Title: title, WorkflowName: "adhoc", WorkflowSnapshot: "steps: []",
		BaseBranch: "main", BranchName: "vincent/0-" + title, State: state,
	}
}

// handedOffImportFrom is a live import #n from provider whose main task
// finished done with a change delivery: an issue in the hand_off lane.
func handedOffImportFrom(t *testing.T, st *store.Store, pid int64, provider string, n int) (*store.Issue, *store.Task) {
	t.Helper()
	ctx := t.Context()
	key := fmt.Sprintf("I_%d", n)
	iss, _, err := st.UpsertRemoteIssue(ctx, store.RemoteIssue{
		ProjectID: pid, Provider: provider, RemoteKey: key, Repo: "o/r", Number: n,
		Title: key, State: issuestate.Open,
	}, issuestate.Sync)
	if err != nil {
		t.Fatal(err)
	}
	task := guardTask(pid, key, store.TaskRunning)
	task.IssueID, task.IssueWorktree = &iss.ID, store.IssueWorktreeMain
	if err := st.CreateTask(ctx, task, nil); err != nil {
		t.Fatal(err)
	}
	d := &store.Delivery{
		Kind: store.DeliveryChange, Title: key, Body: "b", HeadSHA: "abc",
		Branch: task.BranchName, Base: "main", RecordedAt: time.Now().UTC().Truncate(time.Second),
	}
	done, _, err := st.TransitionTask(ctx, task.ID, store.TaskRunning, store.TaskDone, store.TaskChange{Delivery: d})
	if err != nil {
		t.Fatal(err)
	}
	return iss, done
}

func ptr(v int64) *int64 { return &v }

// TestForgeWriteGuard is task 137.7's one guard: a human is allowed as
// itself; an agent only as a live handoff's task, for a capability its
// grant names, on a target in its scope — and then as `handoff`. Since task
// 172 it guards pull-request writes only.
func TestForgeWriteGuard(t *testing.T) {
	f := newGuardFixture(t, "pull.merge")
	ctx := t.Context()
	handoffTask := ptr(f.handoff.TaskID)

	if v, err := f.svc.ForgeWrite(ctx, Caller{By: issuestate.Human}, store.CapPullMerge, Target{TaskID: 999}); err != nil || v.By != issuestate.Human {
		t.Errorf("human = %+v, %v; want allowed as human", v, err)
	}
	allowed := []struct {
		name string
		cap  store.Capability
		t    Target
	}{
		{"merge the handoff task's pull", store.CapPullMerge, Target{TaskID: f.handoff.TaskID}},
		{"merge an item's delivering task's pull", store.CapPullMerge, Target{TaskID: f.delivering.ID}},
	}
	for _, tc := range allowed {
		v, err := f.svc.ForgeWrite(ctx, Caller{By: issuestate.Agent, TaskID: handoffTask}, tc.cap, tc.t)
		if err != nil || v.By != issuestate.Handoff || v.HandoffID != f.handoff.ID {
			t.Errorf("%s = %+v, %v; want allowed as handoff %d", tc.name, v, err, f.handoff.ID)
		}
	}
	refused := []struct {
		name string
		c    Caller
		cap  store.Capability
		t    Target
	}{
		{"no acting task (a chat marker)", Caller{By: issuestate.Agent}, store.CapPullMerge, Target{TaskID: f.handoff.TaskID}},
		{"a task that is no handoff's", Caller{By: issuestate.Agent, TaskID: ptr(f.delivering.ID)}, store.CapPullMerge, Target{TaskID: f.delivering.ID}},
		{"a pull outside the scope", Caller{By: issuestate.Agent, TaskID: handoffTask}, store.CapPullMerge, Target{TaskID: f.otherDelivering.ID}},
		{"a capability not granted", Caller{By: issuestate.Agent, TaskID: handoffTask}, store.CapPullCreate, Target{TaskID: f.handoff.TaskID}},
	}
	for _, tc := range refused {
		if _, err := f.svc.ForgeWrite(ctx, tc.c, tc.cap, tc.t); !errors.Is(err, ErrForgeWriteNeedsHuman) {
			t.Errorf("%s = %v, want ErrForgeWriteNeedsHuman", tc.name, err)
		}
	}

	if _, _, err := f.st.TransitionTask(ctx, f.handoff.TaskID, store.TaskRunning, store.TaskDone, store.TaskChange{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ForgeWrite(ctx, Caller{By: issuestate.Agent, TaskID: handoffTask}, store.CapPullMerge,
		Target{TaskID: f.handoff.TaskID}); !errors.Is(err, ErrForgeWriteNeedsHuman) {
		t.Errorf("a settled handoff = %v, want ErrForgeWriteNeedsHuman", err)
	}
}

// TestImportedIssueWritesAreLocal: an imported issue is vincent's own (task
// 172 decisions 1, 13). An agent with no grant closes, reopens, comments on
// and edits one exactly as a local issue, attributed to itself; nothing is
// queued for its tracker, and a retired issue grant is dropped.
func TestImportedIssueWritesAreLocal(t *testing.T) {
	f := newGuardFixture(t, "issue.close", "issue.comment", "pull.merge")
	ctx := t.Context()
	h, err := f.st.GetHandoff(ctx, f.handoff.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Grant(); len(got) != 1 || got[0] != store.CapPullMerge {
		t.Errorf("grant = %v, want the retired issue capabilities dropped", got)
	}
	if _, err := f.svc.Close(ctx, issuestate.Agent, f.other.ID, "", nil); err != nil {
		t.Fatalf("agent close of an imported issue: %v", err)
	}
	ev := lastEvent(t, f.st, store.EventIssueStateChanged)
	if ev.payload["by"] != string(issuestate.Agent) {
		t.Errorf("state event payload = %v, want by agent", ev.payload)
	}
	if _, err := f.svc.Reopen(ctx, issuestate.Agent, f.other.ID); err != nil {
		t.Fatalf("agent reopen of an imported issue: %v", err)
	}
	if _, err := f.svc.Comment(ctx, issuestate.Agent, f.other.ID, "task 1", "landed"); err != nil {
		t.Fatalf("agent comment on an imported issue: %v", err)
	}
	if _, err := f.svc.Comment(ctx, issuestate.Human, f.other.ID, "me", "hi"); err != nil {
		t.Fatalf("human comment on an imported issue: %v", err)
	}
	got, err := f.svc.Get(ctx, f.other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ed := Editable(got); len(ed) != 5 {
		t.Errorf("Editable = %v, want every field", ed)
	}
	title := "renamed here"
	if _, err := f.svc.Update(ctx, issuestate.Agent, f.other.ID, got.Version, store.IssuePatch{Title: &title}); err != nil {
		t.Fatalf("agent edit of an imported title: %v", err)
	}
}

type decodedEvent struct{ payload map[string]any }

func lastEvent(t *testing.T, st *store.Store, typ string) decodedEvent {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), store.EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Type == typ {
			var payload map[string]any
			if err := json.Unmarshal(evs[i].Payload, &payload); err != nil {
				t.Fatal(err)
			}
			return decodedEvent{payload: payload}
		}
	}
	t.Fatalf("no %s event", typ)
	return decodedEvent{}
}
