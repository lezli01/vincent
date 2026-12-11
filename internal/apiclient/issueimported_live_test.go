package apiclient_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/api"
	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/config"
	"github.com/lezli01/vincent/internal/issuesource"
	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
	"github.com/lezli01/vincent/internal/store/storetest"
)

// TestMarkedClientIsAnAgent is task 130.10 decisions 1-2 over the wire: a
// client built in a step's or a chat agent's environment carries the marker
// header, so the real handlers record its close as the agent's — and, an
// imported issue being vincent's own (task 172 decision 13), the close is
// allowed and stays local. Not parallel: it sets the environment the client
// reads.
func TestMarkedClientIsAnAgent(t *testing.T) {
	for _, env := range []string{"VINCENT_TASK_ID", apiclient.EnvChatID} {
		t.Run(env, func(t *testing.T) {
			t.Setenv("VINCENT_TASK_ID", "")
			t.Setenv(apiclient.EnvChatID, "")
			human, st, pid := newIssuesClient(t)
			iss, _, err := st.UpsertRemoteIssue(t.Context(), store.RemoteIssue{
				ProjectID: pid, Provider: "github", RemoteKey: "I_1", Repo: "o/r", Number: 1,
				Title: "imported", State: issuestate.Open,
			}, issuestate.Sync)
			if err != nil {
				t.Fatal(err)
			}
			mark, err := st.MaxEventID(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(env, "7")
			marked := apiclient.New(human.BaseURL(), testToken)
			got, err := marked.CloseIssue(t.Context(), iss.ID, apiclient.CloseIssueRequest{})
			if err != nil || got.State != "closed" || got.Source == nil || got.Source.RemoteState != "open" {
				t.Fatalf("marked close = %+v, %v; want closed here and open upstream", got, err)
			}
			evs, err := st.ListEvents(t.Context(), store.EventFilter{AfterID: mark})
			if err != nil {
				t.Fatal(err)
			}
			var by []string
			for _, e := range evs {
				if e.Type == store.EventIssueStateChanged {
					by = append(by, string(e.Payload))
				}
			}
			if len(by) != 1 || !strings.Contains(by[0], `"by":"agent"`) {
				t.Errorf("issue.state_changed payloads = %v, want one by agent", by)
			}
		})
	}
}

// liveRepullSource answers a GitHub re-pull with a fixed issue and thread.
type liveRepullSource struct {
	issue  issuesource.Issue
	thread []issuesource.Comment
}

func (liveRepullSource) Provider() string { return issuesource.ProviderGitHub }

func (liveRepullSource) Bind(context.Context, store.Project) (issuesource.Binding, bool) {
	return issuesource.NewBinding("o/r", nil), true
}

func (liveRepullSource) Locate(store.IssueRemote) (issuesource.Binding, bool) {
	return issuesource.NewBinding("o/r", nil), true
}

func (liveRepullSource) ListIssues(context.Context, issuesource.Binding, issuesource.ListOptions) (issuesource.Page, error) {
	return issuesource.Page{}, errors.New("not listed")
}

func (s liveRepullSource) GetIssue(context.Context, issuesource.Binding, store.IssueRemote) (issuesource.Issue, error) {
	return s.issue, nil
}

func (s liveRepullSource) ListComments(context.Context, issuesource.Binding, *issuesource.Issue) ([]issuesource.Comment, error) {
	return s.thread, nil
}

func (liveRepullSource) Classify(err error) issuesource.Failure {
	if err == nil {
		return issuesource.Failure{}
	}
	return issuesource.Failure{Reason: issuesource.ReasonUnreachable}
}

// TestIssueUpstreamRoutesOverTheWire round-trips RefreshIssue and
// DismissIssueUpstreamNote (task 172 decisions 8, 10) against the real
// handlers, with a stub tracker behind IssueSources.
func TestIssueUpstreamRoutesOverTheWire(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := storetest.Open(filepath.Join(t.TempDir(), "issues.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	p := &store.Project{Name: "p", Path: t.TempDir(), DefaultBranch: "main"}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	remote := func(title string, state issuestate.State) store.RemoteIssue {
		return store.RemoteIssue{
			ProjectID: p.ID, Provider: "github", RemoteKey: "I_1", Repo: "o/r", Number: 1,
			URL: "https://github.com/o/r/issues/1", Title: title, State: state,
		}
	}
	iss, _, err := st.UpsertRemoteIssue(ctx, remote("first", issuestate.Open), issuestate.Sync)
	if err != nil {
		t.Fatal(err)
	}
	up := remote("renamed", issuestate.Closed)
	up.Body, up.Labels = "new body", []string{"bug"}
	if _, _, err := st.UpsertRemoteIssue(ctx, up, issuestate.Sync); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	src := liveRepullSource{
		issue:  issuesource.Issue{Remote: up, Comments: 1},
		thread: []issuesource.Comment{{Remote: store.RemoteIssueComment{RemoteKey: "IC_1", Author: "octo", Body: "hello", CreatedAt: at, UpdatedAt: at}}},
	}
	s := api.New(api.Deps{
		Token: testToken, Config: config.Default, StartedAt: time.Now(), ListenAddr: "127.0.0.1:0",
		RequestStop: func() {}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Store: st,
		IssueSources: func(string) (issuesource.Source, string) { return src, "" },
	})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	c := apiclient.New(ts.URL, testToken)

	noted, err := c.GetIssue(ctx, iss.ID, "")
	if err != nil || noted.Source == nil || noted.Source.Note == nil || noted.Source.Note.State != "closed" || !noted.Source.Note.Changed {
		t.Fatalf("noted = %+v, %v", noted.Source, err)
	}
	dismissed, err := c.DismissIssueUpstreamNote(ctx, iss.ID)
	if err != nil || dismissed.Source == nil || dismissed.Source.Note != nil || dismissed.Title != "first" {
		t.Fatalf("dismissed = %+v, %v", dismissed, err)
	}
	got, err := c.RefreshIssue(ctx, iss.ID)
	if err != nil {
		t.Fatalf("RefreshIssue: %v", err)
	}
	if got.Title != "renamed" || got.State != "open" || len(got.Labels) != 1 || got.Labels[0] != "bug" || got.Source.Note != nil {
		t.Errorf("re-pulled = %+v", got)
	}
	if thread, err := c.ListIssueComments(ctx, iss.ID); err != nil || len(thread) != 1 || thread[0].RemoteKey != "IC_1" {
		t.Errorf("thread = %+v, %v", thread, err)
	}

	local, err := c.CreateIssue(ctx, apiclient.CreateIssueRequest{ProjectID: p.ID, Title: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.RefreshIssue(ctx, local.ID)
	if reason, _, ok := apiclient.IssueConflict(err); !ok || reason != apiclient.IssueReasonNotImported {
		t.Errorf("local re-pull = %v, want 409 %s", err, apiclient.IssueReasonNotImported)
	}
}
