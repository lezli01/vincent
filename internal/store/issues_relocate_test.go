package store

import (
	"errors"
	"reflect"
	"testing"

	"github.com/lezli01/vincent/internal/issuestate"
)

// TestRelocateIssueRemote (task 142.12, task 172 decision 7): a moved Jira
// issue's row follows it silently — repo, number, url and key rewritten, the
// status left live, no note — in one write announcing one issue.updated; a
// repeat announces nothing.
func TestRelocateIssueRemote(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	in := jiraRemoteIn(p.ID, "10001", "acme.atlassian.net/ENG", 7)
	iss := mustUpsertRemote(t, s, in)
	updates := func() []Event { return issueEvents(t, s, EventIssueUpdated) }

	to := in
	to.Repo, to.Number, to.URL = "acme.atlassian.net/OPS", 3, "https://acme.atlassian.net/browse/OPS-3"
	if err := s.RelocateIssueRemote(ctx, p.ID, "jira", "nope", to); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown key = %v, want ErrNotFound", err)
	}
	if err := s.RelocateIssueRemote(ctx, p.ID, "jira", "10001", to); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetIssue(ctx, iss.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := got.Remote
	if r.Status != RemoteStatusLive || r.Repo != to.Repo || r.Number != 3 || r.URL != to.URL || r.RemoteKey != "10001" {
		t.Errorf("relocated remote = %+v", r)
	}
	if r.Note.Raised() || got.Attention {
		t.Errorf("a silent follow raised a note: %+v", r.Note)
	}
	if got.State != issuestate.Open || got.Title != in.Title {
		t.Errorf("relocation touched the issue: %+v", got)
	}
	evs := updates()
	if len(evs) != 1 {
		t.Fatalf("issue.updated = %d, want 1", len(evs))
	}
	if m := payloadOf(t, evs[0]); !reflect.DeepEqual(m["changed"], []any{"remote"}) || m["by"] != "sync" {
		t.Errorf("payload = %v", m)
	}
	if err := s.RelocateIssueRemote(ctx, p.ID, "jira", "10001", to); err != nil || len(updates()) != 1 {
		t.Errorf("repeat = %v, %d events", err, len(updates()))
	}

	// A new key is taken when free, and refused when another row holds it.
	mustUpsertRemote(t, s, jiraRemoteIn(p.ID, "10002", "acme.atlassian.net/ENG", 8))
	rekey := to
	rekey.RemoteKey = "10002"
	if err := s.RelocateIssueRemote(ctx, p.ID, "jira", "10001", rekey); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetIssue(ctx, iss.ID); got.Remote.RemoteKey != "10001" {
		t.Errorf("relocation took a held key: %+v", got.Remote)
	}
	rekey.RemoteKey = "20001"
	if err := s.RelocateIssueRemote(ctx, p.ID, "jira", "10001", rekey); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetIssue(ctx, iss.ID); got.Remote.RemoteKey != "20001" {
		t.Errorf("relocation kept the old key: %+v", got.Remote)
	}

	// A tombstone is never touched.
	if err := s.DeleteIssue(ctx, iss.ID, issuestate.Human); err != nil {
		t.Fatal(err)
	}
	before := len(issueEvents(t, s, allIssueEventTypes()...))
	if err := s.RelocateIssueRemote(ctx, p.ID, "jira", "20001", to); err != nil {
		t.Errorf("tombstone = %v", err)
	}
	if after := len(issueEvents(t, s, allIssueEventTypes()...)); after != before {
		t.Errorf("tombstone write appended %d events", after-before)
	}
}
