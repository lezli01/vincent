package tui

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
	"github.com/lezli01/vincent/internal/testrepo"
)

// The issue screens (§15 views 12 and 13, task 130.9) against the **real**
// API handlers over httptest, which is what keeps the apiclient's Issue and
// the server's DTO from drifting.

func issuesListView(t *testing.T, h *newTaskLiveHarness) *issuesView {
	t.Helper()
	v, ok := h.m.views[viewIssues].(*issuesView)
	if !ok {
		t.Fatalf("view %d is %T, want *issuesView", viewIssues, h.m.views[viewIssues])
	}
	return v
}

func issueDetailView(t *testing.T, h *newTaskLiveHarness) *issueView {
	t.Helper()
	v, ok := h.m.views[viewIssue].(*issueView)
	if !ok {
		t.Fatalf("view %d is %T, want *issueView", viewIssue, h.m.views[viewIssue])
	}
	return v
}

func (h *newTaskLiveHarness) send(msg tea.Msg) {
	_, cmd := h.m.Update(msg)
	h.p.push(cmd)
}

// One walk through both screens, because every step after the first depends
// on what the one before it left on screen: the list scoped to the selected
// project and swapped by a switch (task 132.11), `/` and `s`, `enter` into
// the detail, a linked task's workspace and back, live refreshes on issue.*
// and task events, and an imported issue's `o`.
func TestIssueScreensAgainstTheRealAPI(t *testing.T) {
	rec := &requestRecorder{}
	h := newNewTaskLiveHarnessWith(t, liveOptions{wrap: rec.wrap})
	ctx := context.Background()

	// A second project, with no GitHub integration either: issues are
	// vincent's own, and the list is not gated on a probe.
	other := &store.Project{Name: "second", Path: testrepo.Init(t, "main"), DefaultBranch: "main"}
	if err := h.st.CreateProject(ctx, other); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	local, err := h.st.CreateIssue(ctx, store.NewIssue{
		ProjectID: h.projectID, Title: "Crash on start", Body: "It **crashes**.", Kind: "bug",
		Labels: []string{"p1"}, Priority: 1, Author: "human",
	}, issuestate.Human)
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	imported, _, err := h.st.UpsertRemoteIssue(ctx, store.RemoteIssue{
		ProjectID: other.ID, Provider: "github", RemoteKey: "I_41", Repo: "octo/web", Number: 41,
		URL: "https://github.com/octo/web/issues/41", RemoteJSON: `{"state":"open"}`,
		Title: "Dark mode", Author: "octocat", State: issuestate.Open,
	}, issuestate.Human)
	if err != nil {
		t.Fatalf("UpsertRemoteIssue: %v", err)
	}
	issueID := local.ID
	task := &store.Task{
		ProjectID: h.projectID, Title: "fix the crash", WorkflowName: "implement",
		BaseBranch: "main", BranchName: "vincent/1-fix-the-crash", State: store.TaskBlocked, IssueID: &issueID,
		WorktreePath: t.TempDir(), // a linked chat needs one (task 119)
	}
	if err := h.st.CreateTask(ctx, task, nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	list := issuesListView(t, h)
	h.send(selectViewMsg{id: viewIssues})
	h.p.until(10*time.Second, "the issues list", func() bool {
		return list.loaded && len(list.rows()) == 1
	})
	// Only the selected project's issue: the other project's is never sent,
	// because every listing carries project_id.
	for _, r := range rec.matching("GET /v1/issues") {
		if !strings.Contains(r, "project_id=") {
			t.Errorf("the issues list asked for every project's issues: %s", r)
		}
	}
	// The section is the real handler's lane, never one the TUI derived:
	// the blocked task keeps its issue in progress (task 134.8).
	if rows := list.rows(); rows[0].issue.Lane != "in_progress" || issueSections[rows[0].section].lane != "in_progress" {
		t.Fatalf("the issue with a blocked task is in section %q (lane %q), want in_progress",
			issueSections[rows[0].section].lane, rows[0].issue.Lane)
	}
	out := ansi.Strip(list.render(160, 40))
	for _, want := range []string{"Crash on start", "1 task", "p1", "◐ In progress"} {
		if !strings.Contains(out, want) {
			t.Errorf("the list is missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"Dark mode", "octo/web#41", "second"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("the list shows %q from another project:\n%s", unwanted, out)
		}
	}

	// `/` narrows client-side, and the project's name is no longer a term.
	h.sendKey(keyPress("/"))
	h.typeText("live")
	h.sendKey(keyPress("enter"))
	if rows := list.rows(); len(rows) != 0 {
		t.Fatalf("filter by the project's name left %d rows, want none", len(rows))
	}
	h.sendKey(keyPress("esc"))
	if len(list.rows()) != 1 {
		t.Fatalf("esc did not clear the filter: %d rows", len(list.rows()))
	}

	// A switch swaps the list for the other project's, with the view kept.
	h.p.push(h.m.selectProject(apiclient.Project{ID: other.ID, Name: other.Name}, "test"))
	h.p.until(10*time.Second, "the second project's issues", func() bool {
		rows := list.rows()
		return list.loaded && len(rows) == 1 && rows[0].issue.ID == imported.ID
	})
	if h.m.active != viewIssues {
		t.Fatalf("a switch left the issues list for view %d", h.m.active)
	}

	// `o` on the imported issue hands its page to a browser.
	opened := withLiveFakeOpener(t)
	h.sendKey(keyPress("o"))
	h.p.until(5*time.Second, "the browser hand-off", func() bool { return len(opened()) == 1 })
	if got := opened(); got[0] != "https://github.com/octo/web/issues/41" {
		t.Fatalf("o opened %v", got)
	}
	h.p.until(5*time.Second, "the hand-off's note to clear", func() bool { return list.status().text == "" })

	// And back.
	h.p.push(h.m.selectProject(apiclient.Project{ID: h.projectID, Name: "live"}, "test"))
	h.p.until(10*time.Second, "the first project's issues again", func() bool {
		rows := list.rows()
		return list.loaded && len(rows) == 1 && rows[0].issue.ID == local.ID
	})

	// The done column starts hidden: only open issues are listed. `s` shows
	// it, listing every state, and `s` again hides it.
	if got := ansi.Strip(list.render(160, 40)); strings.Contains(got, "✓ Done") {
		t.Errorf("the done column is drawn by default:\n%s", got)
	}
	reqs := rec.matching("GET /v1/issues?")
	if last := reqs[len(reqs)-1]; !strings.Contains(last, "state=open") {
		t.Errorf("the default listing does not ask for open issues: %s", last)
	}
	h.sendKey(keyPress("s"))
	h.p.until(10*time.Second, "the listing with done shown", func() bool {
		return list.showDone && list.loaded && !list.loading && len(list.issues) == 1
	})
	if got := ansi.Strip(list.render(160, 40)); !strings.Contains(got, "✓ Done") {
		t.Errorf("the done column is not drawn after s:\n%s", got)
	}
	reqs = rec.matching("GET /v1/issues?")
	if last := reqs[len(reqs)-1]; strings.Contains(last, "state=") {
		t.Errorf("the listing with done shown still filters by state: %s", last)
	}
	h.sendKey(keyPress("s"))
	h.p.until(10*time.Second, "the open listing again", func() bool {
		return !list.showDone && !list.loading && len(list.issues) == 1
	})

	// An issue.updated re-lists with no keypress.
	renamed := "Crash on start (macOS)"
	cur, err := h.st.UpdateIssue(ctx, local.ID, local.Version, store.IssuePatch{Title: &renamed}, issuestate.Human)
	if err != nil {
		t.Fatalf("UpdateIssue: %v", err)
	}
	h.p.until(10*time.Second, "the renamed row", func() bool {
		return strings.Contains(ansi.Strip(list.render(160, 40)), renamed)
	})

	// enter opens the detail on the selected issue.
	list.selectIssue(local.ID)
	detail := issueDetailView(t, h)
	h.sendKey(keyPress("enter"))
	h.p.until(10*time.Second, "the issue detail", func() bool {
		return h.m.active == viewIssue && detail.loaded && detail.id == local.ID && len(detail.tasks) == 1
	})
	out = ansi.Strip(detail.render(120, 60))
	for _, want := range []string{renamed, "urgent", "bug", "1 task (1 active), 0 chats — tab for the work"} {
		if !strings.Contains(out, want) {
			t.Errorf("the detail is missing %q:\n%s", want, out)
		}
	}

	// tab moves to the Work tab (task 144), which lists the task.
	h.sendKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if detail.tab != issueTabWork || h.m.active != viewIssue {
		t.Fatalf("tab on the issue: tab %v, active view %d; want the Work tab", detail.tab, h.m.active)
	}
	out = ansi.Strip(detail.render(120, 60))
	for _, want := range []string{"fix the crash", "1 task, 1 active", "no chat yet"} {
		if !strings.Contains(out, want) {
			t.Errorf("the Work tab is missing %q:\n%s", want, out)
		}
	}

	// enter on the linked task opens its workspace; esc comes back here,
	// on the tab it left.
	h.sendKey(keyPress("enter"))
	h.p.until(10*time.Second, "the linked task's workspace", func() bool { return h.m.active == viewTask })
	h.sendKey(keyPress("esc"))
	h.p.until(10*time.Second, "esc back to the issue", func() bool { return h.m.active == viewIssue })
	if detail.tab != issueTabWork {
		t.Errorf("esc back from the task left the issue on tab %v, want Work", detail.tab)
	}

	// An issue.updated on this issue re-reads the detail.
	again := "Crash on start (all platforms)"
	if _, err := h.st.UpdateIssue(ctx, local.ID, cur.Version, store.IssuePatch{Title: &again}, issuestate.Human); err != nil {
		t.Fatalf("UpdateIssue: %v", err)
	}
	h.p.until(10*time.Second, "the detail to re-read", func() bool { return detail.issue.Title == again })

	// A task.state_changed on the linked task re-reads the detail — which
	// keeps listing the settled task (task 130 decision 16.3) — and the
	// list's active marker goes out.
	if _, _, err := h.st.TransitionTask(ctx, task.ID, store.TaskBlocked, store.TaskAborted, store.TaskChange{}); err != nil {
		t.Fatalf("TransitionTask: %v", err)
	}
	h.p.until(10*time.Second, "the detail to show the settled task", func() bool {
		return len(detail.tasks) == 1 && detail.tasks[0].State == string(store.TaskAborted) &&
			len(detail.issue.Tasks.ActiveIDs) == 0
	})
	h.p.until(10*time.Second, "the list's active marker to go out", func() bool {
		for _, iss := range list.issues {
			if iss.ID == local.ID {
				return !iss.Active && iss.TaskCount == 1
			}
		}
		return false
	})

	// The Work tab against the real chat filter (#931): a closed chat linked
	// to the task, a chat on the issue, and the task archived — each lands
	// through the live refresh, with no key press.
	linked := &store.Chat{Title: "talk the task", Agent: "claude", PermissionMode: "full_auto"}
	if err := h.st.OpenLinkedChat(ctx, task.ID, store.TaskAborted, linked); err != nil {
		t.Fatalf("OpenLinkedChat: %v", err)
	}
	if _, err := h.st.CloseChat(ctx, linked.ID); err != nil {
		t.Fatalf("CloseChat: %v", err)
	}
	onIssue := &store.Chat{
		ProjectID: h.projectID, Title: "talk the issue", Agent: "claude", PermissionMode: "full_auto",
		BaseBranch: "main", IssueID: &issueID,
	}
	if err := h.st.CreateIssueChat(ctx, onIssue, func(int64) string { return "vincent/issue-chat" }); err != nil {
		t.Fatalf("CreateIssueChat: %v", err)
	}
	if _, _, err := h.st.TransitionTask(ctx, task.ID, store.TaskAborted, store.TaskArchived, store.TaskChange{}); err != nil {
		t.Fatalf("TransitionTask: %v", err)
	}
	h.p.until(10*time.Second, "the Work tab's chats and the archived task", func() bool {
		return len(detail.chats) == 2 && len(detail.tasks) == 1 && detail.tasks[0].ArchivedAt != nil
	})
	out = ansi.Strip(detail.render(120, 60))
	// The archived task's row says archived once (review F3).
	if strings.Contains(out, "archived · archived") {
		t.Errorf("the archived task says archived twice:\n%s", out)
	}
	for _, want := range []string{
		"#" + strconv.FormatInt(task.ID, 10) + "  fix the crash  archived",
		"chat #" + strconv.FormatInt(linked.ID, 10) + "  talk the task  on task #" + strconv.FormatInt(task.ID, 10) + " · closed",
		"chat #" + strconv.FormatInt(onIssue.ID, 10) + "  talk the issue  on the issue · idle",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the Work tab is missing %q:\n%s", want, out)
		}
	}
	// enter on each chat opens it, and its esc comes back to the issue.
	// pressChat's reason: the chat workspace's per-chat stream is not under
	// the root's context and survives esc, and an open SSE connection holds
	// httptest's Close. Cleanups run last-registered first, so this one runs
	// before the server's.
	chatWS := h.m.views[viewChat].(*chatView)
	t.Cleanup(func() {
		if chatWS.streamStop != nil {
			chatWS.streamStop()
		}
	})
	for _, id := range []int64{onIssue.ID, linked.ID} {
		for i, row := range detail.selectRows() {
			if row.chat != nil && row.chat.ID == id {
				detail.cursor = i
			}
		}
		detail.render(120, 60)
		h.sendKey(keyPress("enter"))
		h.p.until(10*time.Second, "the chat", func() bool { return h.m.active == viewChat })
		h.sendKey(keyPress("esc"))
		h.p.until(10*time.Second, "esc back to the issue from the chat", func() bool { return h.m.active == viewIssue })
	}

	// esc returns to the list with the selection kept.
	h.sendKey(keyPress("esc"))
	h.p.until(5*time.Second, "esc back to the list", func() bool { return h.m.active == viewIssues })
	if row, ok := list.current(); !ok || row.issue.ID != local.ID {
		t.Fatalf("the list lost its selection: %+v", row)
	}
}

// `S` is the list's sync now: one POST to the selected project's sync route,
// recorded on the daemon's side, and the answer worded in the list's note.
// `R` beside it never makes that request (task 130 decision 2).
func TestIssueSyncKeyAgainstTheRealAPI(t *testing.T) {
	rec := &requestRecorder{}
	h := newNewTaskLiveHarnessWith(t, liveOptions{wrap: rec.wrap})
	// A project resolving to no issue source records no request (task
	// 142.7), so the project must be GitHub-based for "sync now" to land.
	addLiveRemote(t, h.repo, "https://github.com/octo/repo.git")
	ctx := context.Background()

	list := issuesListView(t, h)
	h.send(selectViewMsg{id: viewIssues})
	h.p.until(10*time.Second, "the issues list", func() bool { return list.loaded })

	h.sendKey(keyPress("R"))
	h.p.until(10*time.Second, "the re-read", func() bool { return !list.loading })
	if got := rec.matching("POST /v1/projects/"); len(got) != 0 {
		t.Fatalf("R asked for a sync: %v", got)
	}

	h.sendKey(keyPress("S"))
	h.p.until(10*time.Second, "the sync answer", func() bool {
		return strings.HasPrefix(list.status().text, "sync requested")
	})
	want := "POST /v1/projects/" + strconv.FormatInt(h.projectID, 10) + "/issues/sync"
	if got := rec.matching("POST /v1/projects/"); len(got) != 1 || !strings.HasPrefix(got[0], want) {
		t.Fatalf("S sent %v, want one %s", got, want)
	}
	st, err := h.st.GetIssueSyncState(ctx, h.projectID)
	if err != nil || st.RequestedAt == nil {
		t.Fatalf("the daemon recorded no sync request: %+v, %v", st, err)
	}
}
