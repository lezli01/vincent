package store

import (
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/issuestate"
)

func remoteIn(projectID int64, key string, number int) RemoteIssue {
	return RemoteIssue{
		ProjectID: projectID, Provider: "github", RemoteKey: key, Repo: "o/r", Number: number,
		URL: "https://github.com/o/r/issues/1", RemoteJSON: `{"n":1}`, Title: "remote " + key,
		State: issuestate.Open,
	}
}

func mustUpsertRemote(t *testing.T, s *Store, in RemoteIssue) *Issue {
	t.Helper()
	iss, _, err := s.UpsertRemoteIssue(t.Context(), in, issuestate.Sync)
	if err != nil || iss == nil {
		t.Fatalf("UpsertRemoteIssue(%s) = %+v, %v", in.RemoteKey, iss, err)
	}
	return iss
}

func TestIssueSyncStateRoundTrip(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p1 := testProject(t, s, "p1")
	p2 := testProject(t, s, "p2")

	if _, err := s.GetIssueSyncState(ctx, p1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no row = %v, want ErrNotFound", err)
	}
	if err := s.PutIssueSyncState(ctx, IssueSyncState{ProjectID: 999, Provider: "github", OK: true}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project = %v, want ErrNotFound", err)
	}

	at := func(h int) *time.Time {
		v := time.Date(2026, 9, 1, h, 0, 0, 123456789, time.UTC)
		return &v
	}
	want := IssueSyncState{
		ProjectID: p2.ID, Provider: "github", Repo: "o/r", Watermark: at(1), Since: at(2), ETag: `W/"e"`,
		LastAttemptAt: at(3), LastOKAt: at(4), OK: true, ImportComplete: true,
		LastFullScanAt: at(5), RateLimitedUntil: at(6), RequestedAt: at(7),
		RemoteProjectID: "10042", ImportCursor: "10317",
	}
	if err := s.PutIssueSyncState(ctx, want); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssueSyncState(ctx, IssueSyncState{ProjectID: p1.ID, Provider: "github", OK: true}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetIssueSyncState(ctx, p2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("round trip:\n got %+v\nwant %+v", *got, want)
	}
	all, err := s.ListIssueSyncStates(ctx)
	if err != nil || len(all) != 2 || all[0].ProjectID != p1.ID || all[1].ProjectID != p2.ID {
		t.Errorf("list = %+v, %v", all, err)
	}
	if all[0].Watermark != nil || all[0].RequestedAt != nil || all[0].ImportComplete ||
		all[0].RemoteProjectID != "" || all[0].ImportCursor != "" {
		t.Errorf("sparse row = %+v", all[0])
	}

	// The row goes with its project.
	if err := s.DeleteProjectCascade(ctx, p2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetIssueSyncState(ctx, p2.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("after project delete = %v, want ErrNotFound", err)
	}
}

func TestIssueSyncChangedOnlyOnTransitions(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	put := func(ok bool, reason string) {
		t.Helper()
		if err := s.PutIssueSyncState(ctx, IssueSyncState{ProjectID: p.ID, Provider: "github", OK: ok, Reason: reason}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int { return len(issueEvents(t, s, EventIssueSyncChanged)) }

	put(true, "") // a first ok write is no transition
	if n := count(); n != 0 {
		t.Fatalf("first ok write = %d events", n)
	}
	put(true, "") // identical rewrite
	if n := count(); n != 0 {
		t.Fatalf("identical rewrite = %d events", n)
	}
	put(false, "auth") // ok -> failing
	put(false, "rate_limited")
	if n := count(); n != 1 {
		t.Fatalf("ok->fail->fail = %d events, want 1", n)
	}
	put(true, "") // failing -> ok
	evs := issueEvents(t, s, EventIssueSyncChanged)
	if len(evs) != 2 {
		t.Fatalf("fail->ok = %d events, want 2", len(evs))
	}
	if m := payloadOf(t, evs[0]); m["project_id"] != float64(p.ID) || m["ok"] != false || m["reason"] != "auth" {
		t.Errorf("failing payload = %v", m)
	}
	if m := payloadOf(t, evs[1]); m["ok"] != true || m["reason"] != nil {
		t.Errorf("recovered payload = %v", m)
	}
	if evs[0].ProjectID == nil || *evs[0].ProjectID != p.ID || evs[0].TaskID != nil {
		t.Errorf("event scope = project %v task %v", evs[0].ProjectID, evs[0].TaskID)
	}

	// A project with no row that first fails announces it.
	q := testProject(t, s, "p2")
	if err := s.PutIssueSyncState(ctx, IssueSyncState{ProjectID: q.ID, Provider: "github", Reason: "gh"}); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 3 {
		t.Errorf("first failing write = %d events total, want 3", n)
	}
}

func TestDeleteIssueSyncState(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	put := func(provider string, ok bool) {
		t.Helper()
		if err := s.PutIssueSyncState(ctx, IssueSyncState{ProjectID: p.ID, Provider: provider, OK: ok, Reason: map[bool]string{false: "auth"}[ok]}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int { return len(issueEvents(t, s, EventIssueSyncChanged)) }

	// Another provider's row is not this provider's to drop.
	put(IssueProviderJira, true)
	if err := s.DeleteIssueSyncState(ctx, p.ID, IssueProviderGitHub); err != nil {
		t.Fatal(err)
	}
	if st, err := s.GetIssueSyncState(ctx, p.ID); err != nil || st.Provider != IssueProviderJira {
		t.Fatalf("a jira row after a github delete = %+v, %v", st, err)
	}

	// An ok row goes without a word: no row counts as ok.
	put(IssueProviderGitHub, true)
	if err := s.DeleteIssueSyncState(ctx, p.ID, IssueProviderGitHub); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetIssueSyncState(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an ok github row survived its delete: %v", err)
	}
	if n := count(); n != 0 {
		t.Fatalf("deleting an ok row = %d events, want 0", n)
	}

	// A failing row's delete is a transition back to ok.
	put(IssueProviderGitHub, false)
	if err := s.DeleteIssueSyncState(ctx, p.ID, IssueProviderGitHub); err != nil {
		t.Fatal(err)
	}
	evs := issueEvents(t, s, EventIssueSyncChanged)
	if len(evs) != 2 {
		t.Fatalf("fail then delete = %d events, want 2", len(evs))
	}
	if m := payloadOf(t, evs[1]); m["ok"] != true || m["project_id"] != float64(p.ID) {
		t.Errorf("delete payload = %v", m)
	}

	// No row at all is nothing to do.
	if err := s.DeleteIssueSyncState(ctx, p.ID, IssueProviderGitHub); err != nil {
		t.Errorf("deleting no row: %v", err)
	}
}

func TestRequestIssueSync(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	var got atomic.Int64
	s.OnIssueSyncRequested(func(id int64) {
		// The store must hold nothing the callback could need.
		if _, err := s.GetIssueSyncState(t.Context(), id); err != nil {
			t.Errorf("read from callback: %v", err)
		}
		got.Store(id)
	})

	if err := s.RequestIssueSync(ctx, 999, "github"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project = %v, want ErrNotFound", err)
	}
	if got.Load() != 0 {
		t.Errorf("callback ran for a refused request")
	}
	before := time.Now().Add(-time.Second)
	if err := s.RequestIssueSync(ctx, p.ID, "github"); err != nil {
		t.Fatal(err)
	}
	if got.Load() != p.ID {
		t.Errorf("callback got %d, want %d", got.Load(), p.ID)
	}
	st, err := s.GetIssueSyncState(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.RequestedAt == nil || st.RequestedAt.Before(before) || !st.OK || st.Provider != "github" {
		t.Errorf("state = %+v", st)
	}
	if n := len(issueEvents(t, s, EventIssueSyncChanged)); n != 0 {
		t.Errorf("request wrote %d sync events", n)
	}

	// A request on an existing row stamps only requested_at.
	st.Repo, st.OK, st.Reason, st.RequestedAt = "o/r", false, "auth", nil
	if err := s.PutIssueSyncState(ctx, *st); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestIssueSync(ctx, p.ID, "github"); err != nil {
		t.Fatal(err)
	}
	again, _ := s.GetIssueSyncState(ctx, p.ID)
	if again.RequestedAt == nil || again.OK || again.Reason != "auth" || again.Repo != "o/r" {
		t.Errorf("after second request = %+v", again)
	}
}

// TestRequestIssueSyncStampsProvider covers the provider-stamped "sync now" (task
// 142.7): the row records which provider was asked, a later request from
// another provider re-stamps it, and only a provider that syncs is accepted.
func TestRequestIssueSyncStampsProvider(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	var calls atomic.Int64
	s.OnIssueSyncRequested(func(id int64) {
		if id != p.ID {
			t.Errorf("callback got %d, want %d", id, p.ID)
		}
		calls.Add(1)
	})

	if err := s.RequestIssueSync(ctx, p.ID, IssueProviderJira); err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("callback ran %d times, want 1", n)
	}
	st, err := s.GetIssueSyncState(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Provider != IssueProviderJira || st.RequestedAt == nil || !st.OK {
		t.Errorf("after jira request = %+v", st)
	}

	if err := s.RequestIssueSync(ctx, p.ID, IssueProviderGitHub); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.GetIssueSyncState(ctx, p.ID); again.Provider != IssueProviderGitHub || again.RequestedAt == nil {
		t.Errorf("after github request = %+v", again)
	}

	for _, bad := range []string{IssueProviderNone, IssueProviderDerive, "gitlab"} {
		if err := s.RequestIssueSync(ctx, p.ID, bad); err == nil {
			t.Errorf("provider %q accepted", bad)
		}
	}
	if err := s.RequestIssueSync(ctx, 999, IssueProviderJira); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project = %v, want ErrNotFound", err)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("callback ran %d times, want 2 (refused requests must not wake)", n)
	}
	if n := len(issueEvents(t, s, EventIssueSyncChanged)); n != 0 {
		t.Errorf("requests wrote %d sync events", n)
	}
}

// TestPutIssueSyncStateKeepsALaterRequest is the regression test for an
// attempt's write erasing a "sync now" recorded while the attempt ran: the
// importer read the row, the request landed, and the attempt's write of
// requested_at = nil dropped it, so the wake found nothing to serve.
func TestPutIssueSyncStateKeepsALaterRequest(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	attempt := time.Now().Add(-time.Minute).UTC()
	st := IssueSyncState{ProjectID: p.ID, Provider: "github", OK: true, LastAttemptAt: &attempt}
	if err := s.RequestIssueSync(ctx, p.ID, "github"); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssueSyncState(ctx, st); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetIssueSyncState(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.RequestedAt == nil {
		t.Fatalf("a request made during the attempt was cleared: %+v", got)
	}

	// An attempt that started after the request serves it, and clears it.
	later := time.Now().Add(time.Minute).UTC()
	st.LastAttemptAt = &later
	if err := s.PutIssueSyncState(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetIssueSyncState(ctx, p.ID); got.RequestedAt != nil {
		t.Errorf("a served request survived: %+v", got)
	}
}

// TestObserveKeepsLocalContent: a known issue's content is vincent's (task
// 172 decision 3). Observing it again — whatever moved upstream — changes
// neither its title nor its kind and priority.
func TestObserveKeepsLocalContent(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	in := remoteIn(p.ID, "I_k", 1)
	in.Kind = "bug"
	iss := mustUpsertRemote(t, s, in)
	if iss.Kind != "bug" {
		t.Fatalf("created kind = %q, want bug", iss.Kind)
	}
	kind, prio := "feature", 1
	if _, err := s.UpdateIssue(ctx, iss.ID, iss.Version, IssuePatch{Kind: &kind, Priority: &prio}, issuestate.Human); err != nil {
		t.Fatal(err)
	}
	in.Kind, in.Title = "chore", "retitled"
	same := mustUpsertRemote(t, s, in)
	if same.Kind != "feature" || same.Priority != 1 || same.Title != iss.Title {
		t.Errorf("after an upstream edit = kind %q priority %d title %q", same.Kind, same.Priority, same.Title)
	}
	if same.Remote.Upstream.Title != "retitled" || !same.Remote.Note.Changed {
		t.Errorf("upstream %+v note %+v, want the new title noted", same.Remote.Upstream, same.Remote.Note)
	}
}

// TestTombstoneStaysKnown: a deleted import is never re-imported, and its
// key stays known.
func TestTombstoneStaysKnown(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	in := remoteIn(p.ID, "I_m", 1)
	iss := mustUpsertRemote(t, s, in)
	if iss.Remote.Status != RemoteStatusLive {
		t.Fatalf("new remote status = %q", iss.Remote.Status)
	}
	if err := s.DeleteIssue(ctx, iss.ID, issuestate.Human); err != nil {
		t.Fatal(err)
	}
	if known, err := s.RemoteIssueKnown(ctx, p.ID, "github", "I_m"); err != nil || !known {
		t.Errorf("tombstone known = %v, %v", known, err)
	}
	before := len(issueEvents(t, s, allIssueEventTypes()...))
	if got, created, err := s.UpsertRemoteIssue(ctx, in, issuestate.Sync); got != nil || created || err != nil {
		t.Errorf("tombstone re-import = %+v, %v, %v", got, created, err)
	}
	if after := len(issueEvents(t, s, allIssueEventTypes()...)); after != before {
		t.Errorf("tombstone write appended %d events", after-before)
	}
	if known, err := s.RemoteIssueKnown(ctx, p.ID, "github", "I_never"); err != nil || known {
		t.Errorf("unseen key known = %v, %v", known, err)
	}
}

// setUnbound marks a remote unbound directly, as a rebind does.
func setUnbound(t *testing.T, s *Store, key string) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE issue_remotes SET remote_status = ? WHERE remote_key = ?`, RemoteStatusUnbound, key); err != nil {
		t.Fatal(err)
	}
}

func TestListOpenRemoteIssues(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	q := testProject(t, s, "p2")
	open := mustUpsertRemote(t, s, remoteIn(p.ID, "I_open", 1))
	closedIn := remoteIn(p.ID, "I_closed", 2)
	closedIn.State = issuestate.Closed
	mustUpsertRemote(t, s, closedIn)
	gone := mustUpsertRemote(t, s, remoteIn(p.ID, "I_gone", 3))
	mustUpsertRemote(t, s, remoteIn(p.ID, "I_unbound", 4))
	// Closed here but open upstream: still in the sweep's set, because the
	// local state is vincent's own.
	closedHere := mustUpsertRemote(t, s, remoteIn(p.ID, "I_closed_here", 5))
	mustUpsertRemote(t, s, remoteIn(q.ID, "I_other", 6))
	mustCreateIssue(t, s, NewIssue{ProjectID: p.ID, Title: "local"})
	if err := s.DeleteIssue(ctx, gone.ID, issuestate.Human); err != nil {
		t.Fatal(err)
	}
	setUnbound(t, s, "I_unbound")
	mustTransition(t, s, closedHere.ID, issuestate.Close, issuestate.Completed, issuestate.Human)

	list, err := s.ListOpenRemoteIssues(ctx, p.ID, "github")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, r := range list {
		keys = append(keys, r.RemoteKey)
	}
	if !reflect.DeepEqual(keys, []string{"I_open", "I_closed_here"}) {
		t.Fatalf("open remotes = %v", keys)
	}
	if r := list[0]; r.IssueID == nil || *r.IssueID != open.ID || r.SyncedAt == nil || r.Number != 1 || r.Status != RemoteStatusLive {
		t.Errorf("open remote = %+v", r)
	}
	if other, err := s.ListOpenRemoteIssues(ctx, p.ID, "gitlab"); err != nil || len(other) != 0 {
		t.Errorf("other provider = %+v, %v", other, err)
	}
}

func TestRequestIssueSyncWritesItsProvider(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p")
	if err := s.RequestIssueSync(ctx, p.ID, "jira"); err != nil {
		t.Fatal(err)
	}
	st, err := s.GetIssueSyncState(ctx, p.ID)
	if err != nil || st.Provider != "jira" {
		t.Errorf("state = %+v, %v; want provider jira", st, err)
	}
}

func mustTransition(t *testing.T, s *Store, id int64, a issuestate.Action, r issuestate.Reason, by issuestate.Actor) *Issue {
	t.Helper()
	iss, err := s.TransitionIssue(t.Context(), id, a, r, nil, by)
	if err != nil {
		t.Fatalf("TransitionIssue(%d, %s): %v", id, a, err)
	}
	return iss
}

// TestImportedIssueIDs: a live link maps its key to the issue; an unbound
// remote, a tombstone, another project and an unknown key do not.
func TestImportedIssueIDs(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	p := testProject(t, s, "p1")
	other := testProject(t, s, "p2")
	live := mustUpsertRemote(t, s, remoteIn(p.ID, "I_live", 1))
	mustUpsertRemote(t, s, remoteIn(p.ID, "I_moved", 2))
	mustUpsertRemote(t, s, remoteIn(other.ID, "I_other", 3))
	gone := mustUpsertRemote(t, s, remoteIn(p.ID, "I_gone", 4))
	setUnbound(t, s, "I_moved")
	if err := s.DeleteIssue(ctx, gone.ID, issuestate.Human); err != nil {
		t.Fatal(err)
	}
	got, err := s.ImportedIssueIDs(ctx, p.ID, "github", []string{"I_live", "I_moved", "I_other", "I_gone", "I_none"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"I_live": live.ID}; !reflect.DeepEqual(got, want) {
		t.Errorf("ImportedIssueIDs = %v, want %v", got, want)
	}
	if got, err := s.ImportedIssueIDs(ctx, p.ID, "github", nil); err != nil || len(got) != 0 {
		t.Errorf("no keys = %v, %v", got, err)
	}
}
