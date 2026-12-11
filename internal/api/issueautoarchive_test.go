package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lezli01/vincent/internal/chatstate"
	"github.com/lezli01/vincent/internal/issuearchive"
	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/scheduler"
	"github.com/lezli01/vincent/internal/store"
	"github.com/lezli01/vincent/internal/testutil/wait"
	"github.com/lezli01/vincent/internal/worktree"
)

// lockedBuffer is a log sink the worker writes from its own goroutine.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// withIssueArchiver wires the auto-archive worker (task 143.3) into a task
// harness the way daemon.Run does: a broker subscriber beside the
// scheduler's wake, over the harness's real runner.
func (h *taskHarness) withIssueArchiver(t *testing.T) *lockedBuffer {
	t.Helper()
	log := &lockedBuffer{}
	w := issuearchive.New(issuearchive.Deps{
		Store:    h.store,
		Archiver: h.runner,
		Logger:   slog.New(slog.NewTextHandler(log, nil)),
	})
	h.store.SetEventHook(func(e *store.Event) {
		if h.sched != nil && scheduler.WakeOn(e) {
			h.sched.Wake()
		}
		w.OnEvent(e)
	})
	w.Start(t.Context())
	return log
}

func (h *taskHarness) closeIssue(t *testing.T, id int64) {
	t.Helper()
	resp, body := h.doJSON(t, http.MethodPost, fmt.Sprintf("/v1/issues/%d/close", id),
		map[string]any{"reason": "completed"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("close issue %d: %d %s", id, resp.StatusCode, body)
	}
}

func (h *taskHarness) waitArchived(t *testing.T, id int64) {
	t.Helper()
	wait.Until(t, fmt.Sprintf("task %d archived", id), func() bool {
		task, err := h.store.GetTask(t.Context(), id)
		return err == nil && task.State == store.TaskArchived
	})
}

// archiveEvent is task id's task.state_changed → archived payload.
func (h *taskHarness) archiveEvent(t *testing.T, id int64) map[string]any {
	t.Helper()
	evs, err := h.store.ListEvents(t.Context(), store.EventFilter{
		Types: []string{store.EventTaskStateChanged}, TaskID: id,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		var p map[string]any
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p["to"] == "archived" {
			return p
		}
	}
	t.Fatalf("task %d has no archive event", id)
	return nil
}

// TestClosingAnIssueArchivesItsSettledTasks is task 143.3 end to end over
// a real runner and real worktrees: an API close archives the issue's done
// task unattended and says so on the event; a dirty worktree is refused,
// logged and left intact; a root that settles after the close is archived
// when it does; and a sync close (issue.updated) counts as a close.
func TestClosingAnIssueArchivesItsSettledTasks(t *testing.T) {
	h := newTaskHarness(t, 0, true)
	log := h.withIssueArchiver(t)
	ctx := t.Context()

	// An API close.
	iss := h.issue(t)
	done := h.createTask(t, map[string]any{"issue_id": iss.ID, "title": "work"})
	h.waitForState(t, done.ID, "done")
	h.closeIssue(t, iss.ID)
	h.waitArchived(t, done.ID)
	p := h.archiveEvent(t, done.ID)
	if p["archived_by"] != issuearchive.ArchivedBy || p["issue_id"] != float64(iss.ID) {
		t.Errorf("archive payload = %v, want archived_by %q and issue_id %d", p, issuearchive.ArchivedBy, iss.ID)
	}

	// A dirty worktree is never forced.
	dirtyIss := h.issue(t)
	dirty := h.createTask(t, map[string]any{"issue_id": dirtyIss.ID, "title": "dirty"})
	h.waitForState(t, dirty.ID, "done")
	before, err := h.store.GetTask(ctx, dirty.ID)
	if err != nil || before.WorktreePath == "" {
		t.Fatalf("dirty task = %+v, %v; want a worktree", before, err)
	}
	if err := os.WriteFile(filepath.Join(before.WorktreePath, "untracked.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.closeIssue(t, dirtyIss.ID)
	wait.Until(t, "the dirty refusal logged", func() bool {
		return strings.Contains(log.String(), fmt.Sprintf("task=%d issue=%d reason=worktree_dirty", dirty.ID, dirtyIss.ID))
	})
	got, err := h.store.GetTask(ctx, dirty.ID)
	if err != nil || got.State != store.TaskDone || got.WorktreePath == "" {
		t.Fatalf("dirty task after the close = %+v, %v; want done with its worktree", got, err)
	}
	if _, err := os.Stat(got.WorktreePath); err != nil {
		t.Errorf("dirty task's worktree: %v", err)
	}

	// A root still working at the close is archived once it settles.
	lateIss := h.issue(t)
	late := h.createTask(t, map[string]any{"issue_id": lateIss.ID, "title": "late", "paused": true})
	h.closeIssue(t, lateIss.ID)
	if got, _ := h.store.GetTask(ctx, late.ID); got.State == store.TaskArchived {
		t.Fatal("an unsettled task was archived")
	}
	if resp, body := h.doJSON(t, http.MethodPost, fmt.Sprintf("/v1/tasks/%d/resume", late.ID), nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("resume: %d %s", resp.StatusCode, body)
	}
	h.waitArchived(t, late.ID)

	// An upstream close changes nothing here (task 172 decision 2), so it
	// archives nothing; the local close of the imported issue does.
	remote, _, err := h.store.UpsertRemoteIssue(ctx, store.RemoteIssue{
		ProjectID: h.projectID, Provider: "github", RemoteKey: "o/r#9", Repo: "o/r", Number: 9,
		Title: "imported", Author: "someone", State: issuestate.Open,
	}, issuestate.Sync)
	if err != nil {
		t.Fatalf("UpsertRemoteIssue: %v", err)
	}
	synced := h.createTask(t, map[string]any{"issue_id": remote.ID, "title": "synced"})
	h.waitForState(t, synced.ID, "done")
	if _, _, err := h.store.UpsertRemoteIssue(ctx, store.RemoteIssue{
		ProjectID: h.projectID, Provider: "github", RemoteKey: "o/r#9", Repo: "o/r", Number: 9,
		Title: "imported", Author: "someone", State: issuestate.Closed, Status: "completed",
	}, issuestate.Sync); err != nil {
		t.Fatalf("upstream close: %v", err)
	}
	if got, _ := h.store.GetIssue(ctx, remote.ID); got.State != issuestate.Open {
		t.Fatalf("an upstream close closed the issue")
	}
	if got, _ := h.store.GetTask(ctx, synced.ID); got.State == store.TaskArchived {
		t.Fatal("an upstream close archived a task")
	}
	h.closeIssue(t, remote.ID)
	h.waitArchived(t, synced.ID)
}

// TestHandoffDeliveryCloseArchives: a handoff item delivered with a close
// closes the issue and resolves the item in one transaction, so the claim
// never holds the archive; the issue's done task is archived (task 143.3
// test 1, review F8).
func TestHandoffDeliveryCloseArchives(t *testing.T) {
	h := newTaskHarness(t, 0, true)
	h.withIssueArchiver(t)
	iss := h.issue(t)
	done := h.createTask(t, map[string]any{"issue_id": iss.ID, "title": "work"})
	h.waitForState(t, done.ID, "done")

	ho := startHandoff(t, h, iss.ID)
	wantStatus(t, http.StatusOK)(h.postMarked(t, itemVerbPath(ho.ID, strconv.FormatInt(iss.ID, 10), "deliver"),
		map[string]any{"close": "completed"}))
	if got, err := h.store.GetIssue(t.Context(), iss.ID); err != nil || got.State != issuestate.Closed {
		t.Fatalf("issue after deliver --close = %+v, %v; want closed", got, err)
	}
	h.waitArchived(t, done.ID)
	if p := h.archiveEvent(t, done.ID); p["archived_by"] != issuearchive.ArchivedBy {
		t.Errorf("archive payload = %v, want archived_by %q", p, issuearchive.ArchivedBy)
	}
}

// TestLinkedChatHoldsTheArchiveUntilClosed: a chat linked to a done task of
// the issue (task 119) locks it, so the close is refused and logged; closing
// the chat publishes the chat.closed the worker maps back to the issue
// through linked_task_id, and the task is archived then. The chat itself is
// never archived (task 143.3 tests 8 and 9, review F8).
func TestLinkedChatHoldsTheArchiveUntilClosed(t *testing.T) {
	h := newLinkedHarness(t)
	log := h.withIssueArchiver(t)
	ctx := t.Context()
	iss := h.issue(t)
	task := h.createTask(t, map[string]any{"issue_id": iss.ID, "title": "work"})
	setState(t, h.taskHarness, task.ID, store.TaskRunning)
	if _, _, err := h.store.TransitionTask(ctx, task.ID, store.TaskRunning, store.TaskDone, store.TaskChange{}); err != nil {
		t.Fatalf("→ done: %v", err)
	}
	stored, err := h.store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.wt.CreateAndClaim(ctx, h.repo, worktree.TaskOwner(task.ID),
		stored.BranchName, stored.BaseBranch, false, func(c worktree.Created) error {
			path := c.Path
			return h.store.SetTaskProgress(ctx, task.ID, nil, &path, nil)
		}); err != nil {
		t.Fatalf("create worktree: %v", err)
	}
	chat := h.openChat(t, task.ID)

	h.closeIssue(t, iss.ID)
	wait.Until(t, "the lock refusal logged", func() bool {
		return strings.Contains(log.String(), fmt.Sprintf("task=%d issue=%d reason=task_locked_by_chat", task.ID, iss.ID))
	})
	if got, _ := h.store.GetTask(ctx, task.ID); got.State != store.TaskDone {
		t.Fatalf("locked task = %s, want done", got.State)
	}

	if code, body := h.post(t, fmt.Sprintf("/v1/chats/%d/close", chat.ID), nil); code != http.StatusOK {
		t.Fatalf("close chat: %d %s", code, body)
	}
	h.waitArchived(t, task.ID)
	c, err := h.store.GetChat(ctx, chat.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.State == chatstate.Archived {
		t.Error("the linked chat was archived")
	}
}

// TestHumanArchiveOfRefusedSideWorkReleasesTheMain is #985 over the real
// path (review F1): a dirty side task is refused at the close and holds the
// issue's main task (review F3); archiving the side task by hand through
// POST /v1/tasks/{id}/archive emits the archive event the worker wakes on —
// issue_id from the store's state payload, no archived_by — and the held
// main task is archived then, with nothing else to wake the issue.
func TestHumanArchiveOfRefusedSideWorkReleasesTheMain(t *testing.T) {
	h := newTaskHarness(t, 0, true)
	log := h.withIssueArchiver(t)
	ctx := t.Context()

	iss := h.issue(t)
	main := h.createTask(t, map[string]any{"issue_id": iss.ID, "title": "main"})
	h.waitForState(t, main.ID, "done")
	side := h.createTask(t, map[string]any{
		"issue_id": iss.ID, "title": "side", "merge_back": map[string]any{"on_conflict": "block"},
	})
	h.waitForState(t, side.ID, "done")
	sideTask, err := h.store.GetTask(ctx, side.ID)
	if err != nil || sideTask.WorktreePath == "" {
		t.Fatalf("side task = %+v, %v; want a worktree", sideTask, err)
	}
	if err := os.WriteFile(filepath.Join(sideTask.WorktreePath, "untracked.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	h.closeIssue(t, iss.ID)
	wait.Until(t, "the side refusal and the main hold logged", func() bool {
		s := log.String()
		return strings.Contains(s, fmt.Sprintf("task=%d issue=%d reason=worktree_dirty", side.ID, iss.ID)) &&
			strings.Contains(s, fmt.Sprintf("main task held for refused side work\" task=%d issue=%d", main.ID, iss.ID))
	})
	if got, _ := h.store.GetTask(ctx, main.ID); got.State != store.TaskDone {
		t.Fatalf("held main task = %s, want done", got.State)
	}

	resp, body := h.doJSON(t, http.MethodPost, fmt.Sprintf("/v1/tasks/%d/archive", side.ID),
		map[string]any{"force": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("archive side task: %d %s", resp.StatusCode, body)
	}
	if p := h.archiveEvent(t, side.ID); p["issue_id"] != float64(iss.ID) || p["archived_by"] != nil {
		t.Errorf("human archive payload = %v, want issue_id %d and no archived_by", p, iss.ID)
	}
	h.waitArchived(t, main.ID)
	if p := h.archiveEvent(t, main.ID); p["archived_by"] != issuearchive.ArchivedBy {
		t.Errorf("main archive payload = %v, want archived_by %q", p, issuearchive.ArchivedBy)
	}
}
