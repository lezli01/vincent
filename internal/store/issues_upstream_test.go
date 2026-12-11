package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/issuestate"
)

// The upstream note and the re-pull (task 172 decisions 2, 6, 8, 10).

// TestUpstreamNoteRaisesAndClears: an edit upstream raises the note and the
// attention badge; a dismiss clears it with one issue.updated; the next
// change raises it again; a local close clears it too, and an unchanged
// observation leaves it alone.
func TestUpstreamNoteRaisesAndClears(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	in := remoteIn(p.ID, "I_n", 1)
	iss := mustUpsertRemote(t, s, in)
	if iss.Remote.Note.Raised() || iss.Attention {
		t.Fatalf("a fresh import has a note: %+v", iss.Remote.Note)
	}

	in.Body = "edited upstream"
	got := mustUpsertRemote(t, s, in)
	if n := got.Remote.Note; !n.Changed || n.State != "" || !got.Attention || got.Body != iss.Body {
		t.Fatalf("after an upstream edit: note %+v attention %v body %q", n, got.Attention, got.Body)
	}
	before := len(issueEvents(t, s, allIssueEventTypes()...))
	if again := mustUpsertRemote(t, s, in); !again.Remote.Note.Changed {
		t.Errorf("an unchanged observation cleared the note")
	}
	if after := len(issueEvents(t, s, allIssueEventTypes()...)); after != before {
		t.Errorf("an unchanged observation wrote %d events", after-before)
	}

	dismissed, err := s.DismissIssueUpstreamNote(ctx, iss.ID, issuestate.Human)
	if err != nil {
		t.Fatal(err)
	}
	if dismissed.Remote.Note.Raised() || dismissed.Attention {
		t.Errorf("after dismiss: note %+v attention %v", dismissed.Remote.Note, dismissed.Attention)
	}
	evs := issueEvents(t, s, EventIssueUpdated)
	if len(evs) != 1 {
		t.Fatalf("issue.updated = %d, want 1", len(evs))
	}
	if m := payloadOf(t, evs[0]); !reflect.DeepEqual(m["changed"], []any{"upstream"}) || m["by"] != "human" {
		t.Errorf("dismiss payload = %v", m)
	}
	if _, err := s.DismissIssueUpstreamNote(ctx, iss.ID, issuestate.Human); err != nil {
		t.Errorf("dismissing no note = %v", err)
	}
	if n := len(issueEvents(t, s, EventIssueUpdated)); n != 1 {
		t.Errorf("dismissing no note wrote an event")
	}

	in.State, in.Status = issuestate.Closed, "completed"
	got = mustUpsertRemote(t, s, in)
	if n := got.Remote.Note; n.State != issuestate.Closed || n.Status != "completed" || n.Changed {
		t.Errorf("after an upstream close: note %+v", n)
	}
	closed := mustTransition(t, s, iss.ID, issuestate.Close, issuestate.Completed, issuestate.Human)
	if closed.Remote.Note.Raised() || closed.Attention {
		t.Errorf("a local close left the note: %+v", closed.Remote.Note)
	}

	local := mustCreateIssue(t, s, NewIssue{ProjectID: p.ID, Title: "local"})
	if _, err := s.DismissIssueUpstreamNote(ctx, local.ID, issuestate.Human); err != nil {
		t.Errorf("dismiss on a local issue = %v, want a no-op", err)
	}
	if _, err := s.DismissIssueUpstreamNote(ctx, 9999, issuestate.Human); !errors.Is(err, ErrNotFound) {
		t.Errorf("dismiss on an unknown issue = %v, want ErrNotFound", err)
	}
}

// TestRepullIssue: a re-pull replaces the title, body and labels with
// upstream's, appends the comments not seen yet and keeps the local ones,
// never touches the state, and clears the note.
func TestRepullIssue(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	in := remoteIn(p.ID, "I_r", 1)
	in.Labels = []string{"bug"}
	iss := mustUpsertRemote(t, s, in)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.UpsertRemoteIssueComment(ctx, iss.ID, RemoteIssueComment{
		RemoteKey: "c1", Author: "octo", Body: "first", CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
	title := "mine"
	edited, err := s.UpdateIssue(ctx, iss.ID, iss.Version, IssuePatch{Title: &title}, issuestate.Human)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddIssueComment(ctx, iss.ID, "me", "local note", "", issuestate.Human); err != nil {
		t.Fatal(err)
	}
	mustTransition(t, s, iss.ID, issuestate.Close, issuestate.Completed, issuestate.Human)

	in.Title, in.Body, in.Labels = "upstream title", "upstream body", []string{"enhancement"}
	mustUpsertRemote(t, s, in)
	thread := []RemoteIssueComment{
		{RemoteKey: "c1", Author: "octo", Body: "first", CreatedAt: at, UpdatedAt: at},
		{RemoteKey: "c2", Author: "octo", Body: "second", CreatedAt: at.Add(time.Hour), UpdatedAt: at.Add(time.Hour)},
	}
	got, err := s.RepullIssue(ctx, iss.ID, in, thread, issuestate.Agent)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "upstream title" || got.Body != "upstream body" || !reflect.DeepEqual(got.Labels, []string{"enhancement"}) {
		t.Errorf("after re-pull = %+v", got)
	}
	if got.State != issuestate.Closed || got.Version <= edited.Version {
		t.Errorf("state %s version %d, want closed and a new version", got.State, got.Version)
	}
	if got.Remote.Note.Raised() || got.Attention || got.Remote.Upstream.Title != "upstream title" {
		t.Errorf("remote after re-pull = %+v", got.Remote)
	}
	comments, err := s.ListIssueComments(ctx, iss.ID)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, c := range comments {
		bodies = append(bodies, c.Body)
	}
	// Oldest first by creation time: the thread keeps the provider's times.
	slices.Sort(bodies)
	if !slices.Equal(bodies, []string{"first", "local note", "second"}) {
		t.Errorf("thread = %v, want the local comment kept and the new one appended", bodies)
	}
	if ev := issueEvents(t, s, EventIssueUpdated); len(ev) == 0 || payloadOf(t, ev[len(ev)-1])["by"] != "agent" {
		t.Errorf("the re-pull was not announced as the agent's")
	}

	other := in
	other.RemoteKey = "I_other"
	if _, err := s.RepullIssue(ctx, iss.ID, other, nil, issuestate.Human); !errors.Is(err, ErrIssueChanged) {
		t.Errorf("re-pull of another remote = %v, want ErrIssueChanged", err)
	}
	local := mustCreateIssue(t, s, NewIssue{ProjectID: p.ID, Title: "local"})
	if _, err := s.RepullIssue(ctx, local.ID, in, nil, issuestate.Human); !errors.Is(err, ErrNotImported) {
		t.Errorf("re-pull of a local issue = %v, want ErrNotImported", err)
	}
	setUnbound(t, s, "I_r")
	if _, err := s.RepullIssue(ctx, iss.ID, in, nil, issuestate.Human); !errors.Is(err, ErrNotImported) {
		t.Errorf("re-pull of an unbound issue = %v, want ErrNotImported", err)
	}
}

// TestMigrateFreezesTheSnapshot is 0075 on a 0074 database: what an
// imported issue held is its upstream snapshot, with no note; moved and
// missing remotes are live again; the outbox and its unsent rows are gone;
// a Jira mapping is cleared (task 172 decision 15).
func TestMigrateFreezesTheSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vincent.db")
	migrateTo(t, path, 74)
	func() {
		db, err := sql.Open("sqlite", dsn(path))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		now := formatTime(time.Now())
		for _, q := range []string{
			`INSERT INTO projects (id, name, path, default_branch, created_at, updated_at, jira_mapping_json)
				VALUES (1, 'p', '/p', 'main', '` + now + `', '` + now + `', '{"done":"x"}')`,
			`INSERT INTO issues (id, project_id, title, body, state, close_reason, created_at, updated_at)
				VALUES (1, 1, 'imported', 'b', 'closed', 'completed', '` + now + `', '` + now + `')`,
			`INSERT INTO issues (id, project_id, title, created_at, updated_at)
				VALUES (2, 1, 'moved', '` + now + `', '` + now + `')`,
			`INSERT INTO labels (id, project_id, name, source) VALUES (1, 1, 'zeta', 'github'), (2, 1, 'Alpha', 'github')`,
			`INSERT INTO issue_labels (issue_id, label_id) VALUES (1, 1), (1, 2)`,
			`INSERT INTO issue_remotes (issue_id, project_id, provider, remote_key, repo, number, synced_at)
				VALUES (1, 1, 'github', 'I_1', 'o/r', 1, '` + now + `')`,
			`INSERT INTO issue_remotes (issue_id, project_id, provider, remote_key, repo, number, synced_at, remote_status)
				VALUES (2, 1, 'github', 'I_2', 'o/r', 2, '` + now + `', 'moved')`,
			`INSERT INTO issue_sync_outbox (issue_id, desired_json, base_json, next_attempt_at, origin, created_at, updated_at)
				VALUES (1, '{}', '{}', '` + now + `', 'human', '` + now + `', '` + now + `')`,
		} {
			if _, err := db.Exec(q); err != nil {
				t.Fatalf("seed 0074: %v\n%s", err, q)
			}
		}
	}()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open migrated: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := t.Context()
	got, err := s.GetIssue(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	up := got.Remote.Upstream
	if up.Title != "imported" || up.Body != "b" || up.State != issuestate.Closed || !reflect.DeepEqual(up.Labels, []string{"Alpha", "zeta"}) {
		t.Errorf("snapshot = %+v", up)
	}
	if got.Remote.Note.Raised() || got.Attention || got.State != issuestate.Closed {
		t.Errorf("issue after migrate = state %s note %+v", got.State, got.Remote.Note)
	}
	moved, err := s.GetIssue(ctx, 2)
	if err != nil || moved.Remote.Status != RemoteStatusLive {
		t.Errorf("moved remote after migrate = %+v, %v; want live", moved.Remote, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'issue_sync_outbox'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("outbox table after migrate = %d, %v", n, err)
	}
	p, err := s.GetProject(ctx, 1)
	if err != nil || p.IssueSource.JiraMappingJSON != "" {
		t.Errorf("project after migrate = %+v, %v; want the mapping cleared", p, err)
	}
}
