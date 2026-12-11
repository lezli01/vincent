package daemon

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/github/fakeissues"
	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// The comment pass and the per-issue backfill (task 130 decision 24,
// 130.16), driven tick by tick against cmd/fakegh the way the issue pass's
// tests are. Requests are counted off the fake's request log, which records
// each one's path and status — so "one comments request, answered 304" is
// read off what the fake answered, not inferred from argv.

// commentBase is the comment corpus's clock: a day after issueBase, so
// every comment postdates the issues it is on.
var commentBase = issueBase.Add(24 * time.Hour)

// commentRow is a REST issue comment by hubot on issue or pull request n.
func commentRow(id int64, n int, body string, at time.Time) map[string]any {
	stamp := at.UTC().Format(time.RFC3339)
	return map[string]any{
		"id":         id,
		"node_id":    fmt.Sprintf("IC_node%d", id),
		"url":        fmt.Sprintf("https://api.github.com/repos/octo/repo/issues/comments/%d", id),
		"html_url":   fmt.Sprintf("https://github.com/octo/repo/issues/%d#issuecomment-%d", n, id),
		"issue_url":  fmt.Sprintf("https://api.github.com/repos/octo/repo/issues/%d", n),
		"body":       body,
		"user":       map[string]any{"login": "hubot"},
		"created_at": stamp,
		"updated_at": stamp,
	}
}

// addComment files a comment row; the fake recomputes the issue's count.
func (c *corpus) addComment(id int64, n int, body string, at time.Time) {
	c.t.Helper()
	c.rows = append(c.rows, commentRow(id, n, body, at))
	c.save()
}

// requestLog points the fake's request log at a fresh file.
func requestLog(t *testing.T) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "requests.log")
	t.Setenv("FAKEGH_REQUESTS_FILE", log)
	return log
}

// countRequests is fakeissues.CountRequests for a GET of path under
// octo/repo, counting every answer.
func countRequests(t *testing.T, log, path string) int {
	t.Helper()
	n, err := fakeissues.CountRequests(log, "GET", "repos/octo/repo/"+path, 0)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *reconcileFixture) comments(t *testing.T, issueID int64) []*store.IssueComment {
	t.Helper()
	list, err := f.store.ListIssueComments(t.Context(), issueID)
	if err != nil {
		t.Fatalf("list comments of issue %d: %v", issueID, err)
	}
	return list
}

func (f *reconcileFixture) commentEvents(t *testing.T, after int64) []store.Event {
	t.Helper()
	return f.eventsAfter(t, after, store.EventIssueCommentAdded, store.EventIssueCommentUpdated)
}

// commentEvent is an issue.comment_* payload: ids and an actor, never text.
type commentEvent struct {
	ID        int64  `json:"id"`
	CommentID int64  `json:"comment_id"`
	By        string `json:"by"`
}

// TestImportCopiesTheThreadOnce: a new issue is imported with its whole
// thread, read once per issue that has comments and never for one that has
// none; each comment is announced by sync without its text. After that the
// thread is a snapshot (task 172 decision 3): a comment added upstream is
// not copied, and the issue's thread is not read again. No repository-wide
// comment listing is ever made.
func TestImportCopiesTheThreadOnce(t *testing.T) {
	f := newFixture(t, "https://github.com/octo/repo.git")
	log := requestLog(t)
	c := newCorpus(t, issueRow(1, "open"), issueRow(2, "open"),
		commentRow(7001, 1, "first", commentBase), commentRow(7002, 1, "second", commentBase.Add(time.Minute)))
	r := f.reconciler()

	events := f.lastEventID(t)
	r.Tick(t.Context())
	got := f.issues(t)
	one := got[1]
	if one == nil || got[2] == nil {
		t.Fatalf("imported = %v", got)
	}
	thread := f.comments(t, one.ID)
	if len(thread) != 2 || thread[0].Body != "first" || thread[1].Body != "second" || thread[0].RemoteKey != "7001" {
		t.Fatalf("#1's thread = %+v", thread)
	}
	evs := f.commentEvents(t, events)
	if len(evs) != 2 {
		t.Fatalf("comment events = %+v, want two", evs)
	}
	for _, e := range evs {
		var body commentEvent
		var raw map[string]any
		if err := json.Unmarshal(e.Payload, &body); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(e.Payload, &raw); err != nil {
			t.Fatal(err)
		}
		if e.Type != store.EventIssueCommentAdded || body.ID != one.ID || body.By != string(issuestate.Sync) || raw["body"] != nil {
			t.Errorf("comment event = %s %s", e.Type, e.Payload)
		}
	}
	if n := countRequests(t, log, "issues/1/comments"); n != 1 {
		t.Errorf("#1's thread was read %d times, want once", n)
	}
	if n := countRequests(t, log, "issues/2/comments"); n != 0 {
		t.Errorf("#2, with no comments, had its thread read %d times", n)
	}

	c.addComment(7003, 1, "third", commentBase.Add(time.Hour))
	c.edit(1, commentBase.Add(time.Hour), func(map[string]any) {})
	r.Tick(t.Context())
	if thread := f.comments(t, one.ID); len(thread) != 2 {
		t.Errorf("#1's thread after an upstream comment = %+v, want the import's two", thread)
	}
	if n := countRequests(t, log, "issues/1/comments"); n != 1 {
		t.Errorf("#1's thread was read again: %d reads", n)
	}
	if n := countRequests(t, log, "issues/comments"); n != 0 {
		t.Errorf("the repository-wide comment listing was read %d times", n)
	}
}

// TestImportReadsALaterIssuesThread: an issue closed before the project was
// synced is not imported; reopened upstream, it is imported then, with its
// thread.
func TestImportReadsALaterIssuesThread(t *testing.T) {
	f := newFixture(t, "https://github.com/octo/repo.git")
	log := requestLog(t)
	c := newCorpus(t, issueRow(1, "open"), issueRow(5, "closed"), commentRow(7002, 5, "on five", commentBase))
	r := f.reconciler()
	r.Tick(t.Context())
	if got := f.issues(t); got[5] != nil {
		t.Fatalf("closed history was imported: %+v", got[5])
	}
	if n := countRequests(t, log, "issues/5/comments"); n != 0 {
		t.Errorf("an unimported issue's thread was read %d times", n)
	}
	c.edit(5, commentBase.Add(time.Hour), func(row map[string]any) {
		row["state"], row["state_reason"], row["closed_at"] = "open", "reopened", nil
	})
	r.Tick(t.Context())
	five := f.issues(t)[5]
	if five == nil {
		t.Fatal("#5 was not imported once reopened")
	}
	if thread := f.comments(t, five.ID); len(thread) != 1 || thread[0].Body != "on five" || thread[0].RemoteKey != "7002" {
		t.Errorf("#5's thread = %+v", thread)
	}
}

// TestImportCopiesAdoptedPlaceholdersThreads: a backfill placeholder never
// had its thread copied, so adopting it — by the open listing, or by the
// sweep's probe of one closed upstream — brings the thread with it.
func TestImportCopiesAdoptedPlaceholdersThreads(t *testing.T) {
	f := newFixture(t, "https://github.com/octo/repo.git")
	newCorpus(t, issueRow(1, "open"), issueRow(2, "closed"), issueRow(3, "open"),
		commentRow(7001, 1, "on one", commentBase), commentRow(7002, 2, "on two", commentBase))
	one := f.placeholder(t, "octo/repo", 1, issuestate.Open)
	two := f.placeholder(t, "octo/repo", 2, issuestate.Open)
	three := f.placeholder(t, "octo/repo", 3, issuestate.Open)

	f.reconciler().Tick(t.Context())
	for n, c := range map[int]struct {
		id   int64
		body string
	}{1: {one.ID, "on one"}, 2: {two.ID, "on two"}} {
		if thread := f.comments(t, c.id); len(thread) != 1 || thread[0].Body != c.body {
			t.Errorf("#%d's thread after adoption = %+v, want %q", n, thread, c.body)
		}
	}
	if thread := f.comments(t, three.ID); len(thread) != 0 {
		t.Errorf("#3's thread = %+v, want none", thread)
	}
}
