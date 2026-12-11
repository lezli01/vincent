package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/issuesource"
	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// The issue-provider seam (task 142.4) against a source that is not GitHub:
// its remote keys are "PROJ-n", it has no issue numbers and no
// placeholders. Whatever the importer does for it, it does through
// issuesource.Source alone, and it never writes to it (task 172).

const stubProvider = "stub"

type stubIssue struct {
	key      string
	open     bool
	updated  time.Time
	hidden   bool  // left out of every listing, as a lagging or lost one is
	getErr   error // what GetIssue answers instead of the issue
	comments []string
	// commentsErr is what ListComments answers instead of the thread.
	commentsErr error
}

type stubError struct{ reason string }

func (e *stubError) Error() string { return "stub: " + e.reason }

type stubSource struct {
	issues map[string]*stubIssue
	calls  []string
}

var _ issuesource.Source = (*stubSource)(nil)

func newStubSource(issues ...*stubIssue) *stubSource {
	s := &stubSource{issues: map[string]*stubIssue{}}
	for _, is := range issues {
		s.issues[is.key] = is
	}
	return s
}

func (*stubSource) Provider() string { return stubProvider }

func (*stubSource) Bind(context.Context, store.Project) (issuesource.Binding, bool) {
	return issuesource.NewBinding("PROJ", nil), true
}

func (*stubSource) Locate(rem store.IssueRemote) (issuesource.Binding, bool) {
	return issuesource.NewBinding("PROJ", nil), rem.RemoteKey != ""
}

func (s *stubSource) mapped(is *stubIssue) issuesource.Issue {
	updated := is.updated
	ri := store.RemoteIssue{
		Provider: stubProvider, RemoteKey: is.key, Repo: "PROJ",
		URL: "https://stub.example/browse/" + is.key, RemoteJSON: "{}",
		Title: "stub " + is.key, State: issuestate.Open, RemoteUpdatedAt: &updated,
	}
	if !is.open {
		ri.State, ri.Status = issuestate.Closed, "Done"
	}
	return issuesource.Issue{Remote: ri, Comments: len(is.comments)}
}

func (s *stubSource) ListIssues(_ context.Context, _ issuesource.Binding, opts issuesource.ListOptions) (issuesource.Page, error) {
	s.calls = append(s.calls, "list")
	var rows []*stubIssue
	for _, is := range s.issues {
		if is.hidden || (opts.OpenOnly && !is.open) || is.updated.Before(opts.Since) {
			continue
		}
		rows = append(rows, is)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].updated.Before(rows[j].updated) })
	var page issuesource.Page
	for _, is := range rows {
		page.Issues = append(page.Issues, s.mapped(is))
	}
	return page, nil
}

func (s *stubSource) GetIssue(_ context.Context, _ issuesource.Binding, rem store.IssueRemote) (issuesource.Issue, error) {
	s.calls = append(s.calls, "get "+rem.RemoteKey)
	is, ok := s.issues[rem.RemoteKey]
	if !ok {
		return issuesource.Issue{}, &stubError{issuesource.ReasonNotFound}
	}
	if is.getErr != nil {
		return issuesource.Issue{}, is.getErr
	}
	return s.mapped(is), nil
}

func (s *stubSource) ListComments(_ context.Context, _ issuesource.Binding, is *issuesource.Issue) ([]issuesource.Comment, error) {
	s.calls = append(s.calls, "comments "+is.Remote.RemoteKey)
	if err := s.issues[is.Remote.RemoteKey].commentsErr; err != nil {
		return nil, err
	}
	var out []issuesource.Comment
	for i, body := range s.issues[is.Remote.RemoteKey].comments {
		at := issueBase.Add(time.Duration(i) * time.Second)
		out = append(out, issuesource.Comment{Remote: store.RemoteIssueComment{
			RemoteKey: fmt.Sprintf("%s-c%d", is.Remote.RemoteKey, i), Author: "stubber", Body: body,
			CreatedAt: at, UpdatedAt: at,
		}})
	}
	return out, nil
}

func (*stubSource) Classify(err error) issuesource.Failure {
	if err == nil {
		return issuesource.Failure{}
	}
	var se *stubError
	if errors.As(err, &se) {
		return issuesource.Failure{Reason: se.reason}
	}
	return issuesource.Failure{Reason: issuesource.ReasonUnreachable}
}

// stubIssues is the fixture project's stub-provider issues by remote key.
func (f *reconcileFixture) stubIssues(t *testing.T) map[string]*store.Issue {
	t.Helper()
	list, err := f.store.ListIssues(t.Context(), store.IssueFilter{ProjectID: f.project.ID})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*store.Issue{}
	for _, iss := range list {
		if iss.Remote != nil && iss.Remote.Provider == stubProvider {
			out[iss.Remote.RemoteKey] = iss
		}
	}
	return out
}

func (f *reconcileFixture) commentBodies(t *testing.T, issueID int64) []string {
	t.Helper()
	cs, err := f.store.ListIssueComments(t.Context(), issueID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range cs {
		out = append(out, c.Body)
	}
	return out
}

// TestStubSourceImportsProbesAndSweeps: an issue with no number and a
// provider other than GitHub is imported with its thread, and the sweep
// asks after what the listing lost (task 172 decision 7): a closed one
// raises its note and stays open here, a gone and an unreadable one are
// left exactly as they were. A comment added upstream later is not copied:
// the thread is a snapshot until a re-pull.
func TestStubSourceImportsProbesAndSweeps(t *testing.T) {
	f := newFixture(t, "https://github.com/octo/repo.git")
	newCorpus(t) // GitHub has nothing; only the stub's issues are under test
	src := newStubSource(
		&stubIssue{key: "PROJ-1", open: true, updated: issueBase.Add(time.Minute), comments: []string{"first", "second"}},
		&stubIssue{key: "PROJ-2", open: true, updated: issueBase.Add(2 * time.Minute)},
		&stubIssue{key: "PROJ-3", open: true, updated: issueBase.Add(3 * time.Minute)},
		&stubIssue{key: "PROJ-4", open: true, updated: issueBase.Add(4 * time.Minute)},
	)
	r := f.reconciler()
	r.issueSrc = src
	now := issueBase.Add(time.Hour)
	r.now = func() time.Time { return now }
	r.Tick(t.Context())

	st := f.syncState(t)
	if !st.OK || st.Provider != stubProvider || st.Repo != "PROJ" || !st.ImportComplete {
		t.Fatalf("sync state after the first tick: %+v", st)
	}
	got := f.stubIssues(t)
	if len(got) != 4 {
		t.Fatalf("imported %d stub issues, want 4: %v", len(got), got)
	}
	if rem := got["PROJ-1"].Remote; rem.Number != 0 || rem.Repo != "PROJ" {
		t.Errorf("PROJ-1's remote: %+v", rem)
	}
	if bodies := f.commentBodies(t, got["PROJ-1"].ID); !slices.Equal(bodies, []string{"first", "second"}) {
		t.Errorf("PROJ-1's thread = %q, want first, second", bodies)
	}

	// A comment lands on PROJ-1, which moves its update time; PROJ-2 closes
	// but the listing lags; PROJ-3 is deleted; PROJ-4 can no longer be read.
	src.issues["PROJ-1"].comments = append(src.issues["PROJ-1"].comments, "third")
	src.issues["PROJ-1"].updated = issueBase.Add(10 * time.Minute)
	src.issues["PROJ-2"].open, src.issues["PROJ-2"].hidden = false, true
	src.issues["PROJ-3"].hidden, src.issues["PROJ-3"].getErr = true, &stubError{issuesource.ReasonGone}
	src.issues["PROJ-4"].hidden, src.issues["PROJ-4"].getErr = true, &stubError{issuesource.ReasonNotFound}
	now = now.Add(fullScanEvery + time.Hour) // the sweep is due
	src.calls = nil
	r.Tick(t.Context())

	if st := f.syncState(t); !st.OK {
		t.Fatalf("sync state after the sweep: %+v", st)
	}
	got = f.stubIssues(t)
	if bodies := f.commentBodies(t, got["PROJ-1"].ID); !slices.Equal(bodies, []string{"first", "second"}) {
		t.Errorf("PROJ-1's thread = %q, want the import's snapshot", bodies)
	}
	if is := got["PROJ-2"]; is == nil || is.State != issuestate.Open || is.Remote.Note.State != issuestate.Closed ||
		is.Remote.Note.Status != "Done" || !is.Attention {
		t.Errorf("PROJ-2, closed on the provider: %+v", is)
	}
	for _, key := range []string{"PROJ-3", "PROJ-4"} {
		is := got[key]
		if is == nil || is.State != issuestate.Open || is.Remote.Status != store.RemoteStatusLive || is.Remote.Note.Raised() {
			t.Errorf("%s, unreadable on the provider, changed: %+v", key, is)
		}
	}
	for _, want := range []string{"get PROJ-2", "get PROJ-3", "get PROJ-4"} {
		if !slices.Contains(src.calls, want) {
			t.Errorf("the second tick never made %q: %v", want, src.calls)
		}
	}
	if slices.Contains(src.calls, "comments PROJ-1") {
		t.Errorf("the second tick read a known issue's thread: %v", src.calls)
	}
}

// TestStubSourceThreadReadFailureWritesNothing: a new issue's thread is
// read before it is written, so a failing read imports nothing and the
// next tick asks again.
func TestStubSourceThreadReadFailureWritesNothing(t *testing.T) {
	f := newFixture(t, "https://github.com/octo/repo.git")
	newCorpus(t)
	src := newStubSource(&stubIssue{
		key: "PROJ-1", open: true, updated: issueBase.Add(time.Minute), comments: []string{"first"},
		commentsErr: &stubError{issuesource.ReasonUnreachable},
	})
	r := f.reconciler()
	r.issueSrc = src
	r.now = func() time.Time { return issueBase.Add(time.Hour) }
	r.Tick(t.Context())
	if st := f.syncState(t); st.OK || st.Reason != issuesource.ReasonUnreachable {
		t.Errorf("sync state after a failed thread read: %+v", st)
	}
	if got := f.stubIssues(t); len(got) != 0 {
		t.Fatalf("a failed thread read imported %v", got)
	}

	src.issues["PROJ-1"].commentsErr = nil
	r.Tick(t.Context())
	got := f.stubIssues(t)
	if is := got["PROJ-1"]; is == nil {
		t.Fatal("the next tick did not import PROJ-1")
	}
	if bodies := f.commentBodies(t, got["PROJ-1"].ID); !slices.Equal(bodies, []string{"first"}) {
		t.Errorf("PROJ-1's thread = %q", bodies)
	}
}

// TestIssueSyncNamesNoGitHubClient holds the seam (task 142.4): the
// importer reaches GitHub only through issuesource.
func TestIssueSyncNamesNoGitHubClient(t *testing.T) {
	banned := regexp.MustCompile(`\bgithub\.(Client|Repo|Reason\w*|Error|Issue\b|IssueComment|ListSinceOptions)`)
	b, err := os.ReadFile(filepath.Join(".", "issuesync.go"))
	if err != nil {
		t.Fatal(err)
	}
	if m := banned.FindAllString(string(b), -1); len(m) > 0 {
		t.Errorf("issuesync.go names %v; it must go through issuesource", m)
	}
}
