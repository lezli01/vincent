package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/issuesource"
	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// The re-pull and the note's dismiss (task 172 decisions 8, 10, 11).

// repullSource is a GitHub-shaped issuesource.Source over a fixed answer.
// Its fields are set between requests under mu, which the handlers' reads
// take too, so the race detector sees the order.
type repullSource struct {
	mu       sync.Mutex
	issue    issuesource.Issue
	thread   []issuesource.Comment
	getErr   error
	listErr  error
	gets     int
	commentN int
}

type repullErr struct{ reason string }

func (e *repullErr) Error() string { return "stub: " + e.reason }

func (*repullSource) Provider() string { return issuesource.ProviderGitHub }

func (*repullSource) Bind(context.Context, store.Project) (issuesource.Binding, bool) {
	return issuesource.NewBinding("o/r", nil), true
}

func (*repullSource) Locate(rem store.IssueRemote) (issuesource.Binding, bool) {
	return issuesource.NewBinding("o/r", nil), rem.Number > 0
}

func (*repullSource) ListIssues(context.Context, issuesource.Binding, issuesource.ListOptions) (issuesource.Page, error) {
	return issuesource.Page{}, errors.New("not listed in a re-pull")
}

// set changes the answer under the lock.
func (s *repullSource) set(f func(*repullSource)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

func (s *repullSource) GetIssue(context.Context, issuesource.Binding, store.IssueRemote) (issuesource.Issue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets++
	if s.getErr != nil {
		return issuesource.Issue{}, s.getErr
	}
	return s.issue, nil
}

func (s *repullSource) ListComments(context.Context, issuesource.Binding, *issuesource.Issue) ([]issuesource.Comment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commentN++
	return s.thread, s.listErr
}

func (*repullSource) Classify(err error) issuesource.Failure {
	var re *repullErr
	if errors.As(err, &re) {
		return issuesource.Failure{Reason: re.reason}
	}
	if err != nil {
		return issuesource.Failure{Reason: issuesource.ReasonUnreachable}
	}
	return issuesource.Failure{}
}

// sourceSwitch is what the harness's IssueSources answers, changed between
// requests under its lock.
type sourceSwitch struct {
	mu  sync.Mutex
	src issuesource.Source
	why string
	on  bool
}

func (w *sourceSwitch) set(src issuesource.Source, why string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.src, w.why, w.on = src, why, true
}

// newRepullHarness is newIssueHarness with IssueSources wired to a switch
// that starts off: every provider answers no_client as if unwired.
func newRepullHarness(t *testing.T) (*issueHarness, *sourceSwitch) {
	t.Helper()
	h := newIssueHarness(t)
	w := &sourceSwitch{}
	h.srv.deps.IssueSources = func(provider string) (issuesource.Source, string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !w.on {
			return nil, sourceReasonNoClient
		}
		if provider != issuesource.ProviderGitHub || w.src == nil {
			return nil, w.why
		}
		return w.src, ""
	}
	return h, w
}

func TestIssueRefreshRepulls(t *testing.T) {
	t.Parallel()
	h, sw := newRepullHarness(t)
	ctx := t.Context()
	iss := h.imported(t, "I_1", 1)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if _, err := h.st.UpsertRemoteIssueComment(ctx, iss.ID, store.RemoteIssueComment{
		RemoteKey: "c1", Author: "octo", Body: "first", CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
	h.must(t, http.StatusOK, http.MethodPost, fmt.Sprintf("/v1/issues/%d/close", iss.ID), nil)
	h.must(t, http.StatusCreated, http.MethodPost, fmt.Sprintf("/v1/issues/%d/comments", iss.ID), map[string]any{"body": "mine"})

	up := h.remoteIn("I_1", 1)
	up.Title, up.Body, up.Labels = "upstream title", "upstream body", []string{"enhancement"}
	if _, _, err := h.st.UpsertRemoteIssue(ctx, up, issuestate.Sync); err != nil {
		t.Fatal(err)
	}
	src := &repullSource{
		issue: issuesource.Issue{Remote: up, Comments: 2},
		thread: []issuesource.Comment{
			{Remote: store.RemoteIssueComment{RemoteKey: "c1", Author: "octo", Body: "first", CreatedAt: at, UpdatedAt: at}},
			{Remote: store.RemoteIssueComment{RemoteKey: "c2", Author: "octo", Body: "second", CreatedAt: at.Add(time.Hour), UpdatedAt: at.Add(time.Hour)}},
		},
	}
	sw.set(src, "")
	before := h.must(t, http.StatusOK, http.MethodGet, fmt.Sprintf("/v1/issues/%d", iss.ID), nil)
	if before.Source.Note == nil || !before.Attention {
		t.Fatalf("before the re-pull: note %+v attention %v", before.Source.Note, before.Attention)
	}

	got := h.must(t, http.StatusOK, http.MethodPost, fmt.Sprintf("/v1/issues/%d/refresh", iss.ID), nil)
	if got.Title != "upstream title" || got.Body != "upstream body" || !slices.Equal(got.Labels, []string{"enhancement"}) {
		t.Errorf("re-pulled = %+v", got)
	}
	if got.State != "closed" || got.Source.Note != nil || got.Attention {
		t.Errorf("state %s note %+v attention %v, want closed and no note", got.State, got.Source.Note, got.Attention)
	}
	var bodies []string
	for _, c := range h.comments(t, iss.ID) {
		bodies = append(bodies, c.Body)
	}
	slices.Sort(bodies)
	if !slices.Equal(bodies, []string{"first", "mine", "second"}) {
		t.Errorf("thread = %v", bodies)
	}
	src.set(func(s *repullSource) {
		if s.gets != 1 || s.commentN != 1 {
			t.Errorf("reads = %d gets, %d comment listings", s.gets, s.commentN)
		}
	})

	// An agent may re-pull too (decision 11), and an empty body is fine.
	resp, out := h.do(t, http.MethodPost, fmt.Sprintf("/v1/issues/%d/refresh", iss.ID), "{}", headerTaskMarker, "12")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("agent re-pull = %d: %s", resp.StatusCode, out)
	}
}

func TestIssueRefreshRefusals(t *testing.T) {
	t.Parallel()
	h, sw := newRepullHarness(t)
	iss := h.imported(t, "I_1", 1)
	path := fmt.Sprintf("/v1/issues/%d/refresh", iss.ID)
	reason := func(name string, wantReason, wantWhy string) {
		t.Helper()
		resp, out := h.do(t, http.MethodPost, path, nil)
		d := conflict(t, resp, out)
		if detailString(t, d, "reason") != wantReason {
			t.Errorf("%s = %s, want %s", name, out, wantReason)
		}
		if wantWhy != "" && detailString(t, d, "why") != wantWhy {
			t.Errorf("%s why = %s, want %s", name, out, wantWhy)
		}
	}

	reason("no client", issueReasonSourceUnavailable, sourceReasonNoClient)
	sw.set(nil, "disabled")
	reason("disabled", issueReasonSourceUnavailable, "disabled")

	src := &repullSource{getErr: &repullErr{issuesource.ReasonNotFound}}
	sw.set(src, "")
	reason("not found", issueReasonUpstreamUnreadable, issuesource.ReasonNotFound)
	for _, c := range []struct{ name, why, want string }{
		{"gone", issuesource.ReasonGone, issueReasonUpstreamUnreadable},
		{"moved out of reach", issuesource.ReasonMoved, issueReasonUpstreamUnreadable},
		{"rate limited", issuesource.ReasonRateLimited, issueReasonUpstreamFailed},
	} {
		src.set(func(s *repullSource) { s.getErr = &repullErr{c.why} })
		reason(c.name, c.want, c.why)
	}
	src.set(func(s *repullSource) { s.getErr, s.issue = nil, issuesource.Issue{Remote: h.remoteIn("I_other", 1)} })
	reason("another issue", issueReasonUpstreamUnreadable, issuesource.ReasonMoved)
	src.set(func(s *repullSource) {
		s.issue = issuesource.Issue{Remote: h.remoteIn("I_1", 1), Comments: 1}
		s.listErr = &repullErr{issuesource.ReasonRateLimited}
	})
	reason("comments failing", issueReasonUpstreamFailed, issuesource.ReasonRateLimited)
	if got, _ := h.st.GetIssue(t.Context(), iss.ID); got.Version != iss.Version {
		t.Errorf("a refused re-pull wrote the issue: version %d -> %d", iss.Version, got.Version)
	}

	local := h.create(t, map[string]any{"title": "local"})
	resp, out := h.do(t, http.MethodPost, fmt.Sprintf("/v1/issues/%d/refresh", local.ID), nil)
	if d := conflict(t, resp, out); detailString(t, d, "reason") != issueReasonNotImported {
		t.Errorf("local re-pull = %s", out)
	}
	p, err := h.st.GetProject(t.Context(), h.pid)
	if err != nil {
		t.Fatal(err)
	}
	p.IssueSource = store.IssueSource{Provider: store.IssueProviderNone}
	if err := h.st.UpdateProjectRebind(t.Context(), p, &store.Rebind{OldProvider: store.IssueProviderGitHub}); err != nil {
		t.Fatal(err)
	}
	reason("unbound", issueReasonNotImported, "")
	if resp, out := h.do(t, http.MethodPost, "/v1/issues/9999/refresh", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown issue = %d: %s", resp.StatusCode, out)
	}
}

func TestIssueUpstreamDismiss(t *testing.T) {
	t.Parallel()
	h := newIssueHarness(t)
	iss := h.imported(t, "I_1", 1)
	up := h.remoteIn("I_1", 1)
	up.State = issuestate.Closed
	if _, _, err := h.st.UpsertRemoteIssue(t.Context(), up, issuestate.Sync); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/v1/issues/%d/upstream/dismiss", iss.ID)
	got := h.must(t, http.StatusOK, http.MethodPost, path, nil)
	if got.Source == nil || got.Source.Note != nil || got.Attention || got.State != "open" || got.Source.RemoteState != "closed" {
		t.Errorf("dismissed = %+v / %+v", got, got.Source)
	}
	if again := h.must(t, http.StatusOK, http.MethodPost, path, "{}"); again.Version != got.Version {
		t.Errorf("a second dismiss changed the issue")
	}
	if resp, out := h.do(t, http.MethodPost, "/v1/issues/9999/upstream/dismiss", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown issue = %d: %s", resp.StatusCode, out)
	}
}
