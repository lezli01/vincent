package tui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/apiclient"
)

// An imported issue's re-pull and upstream note on the detail (task 172
// decisions 8, 10, 11).

// noteFixture is the detail on an imported issue with a raised note.
func noteFixture() *issueView {
	v := issueFixture()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	v.issue.Source.Note = &apiclient.IssueUpstreamNote{State: "closed", Status: "Done · Won't Do", At: &at}
	return v
}

func init() {
	panelKeyProbes[ctxIssue][issueRepullKey] = func(t *testing.T) {
		v := issueFixture()
		v.update(registryKey(t, issueRepullKey))
		if v.w.act == nil || v.w.act.action != issueActRepull || v.w.act.stage != iaConfirm {
			t.Fatalf("P did not ask before re-pulling: %+v", v.w.act)
		}
	}
	panelKeyProbes[ctxIssue][issueDismissKey] = func(t *testing.T) {
		v := noteFixture()
		_, cmd := v.update(registryKey(t, issueDismissKey))
		if cmd == nil || v.w.act == nil || v.w.act.action != issueActDismiss || v.w.act.stage != iaBusy {
			t.Fatalf("u did not dismiss at once: %+v", v.w.act)
		}
	}
}

// upstreamServer answers the two upstream routes and records which ran.
func upstreamServer(t *testing.T) (*apiclient.Client, func() []string) {
	t.Helper()
	var (
		mu    sync.Mutex
		paths []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":5,"project_id":2,"title":"Dark mode","state":"open","labels":[],` +
			`"source":{"provider":"github","repo":"octo/web","number":41,"ref":"octo/web#41","short_ref":"gh#41",` +
			`"provider_name":"GitHub","note":null},"tasks":{"count":0,"active_ids":[]}}`))
	}))
	t.Cleanup(srv.Close)
	return apiclient.New(srv.URL, "t"), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), paths...)
	}
}

// TestIssueRepullAsksThenCallsRefresh: `P` asks first, says what it
// overwrites, and only `y` calls POST /v1/issues/{id}/refresh.
func TestIssueRepullAsksThenCallsRefresh(t *testing.T) {
	v := noteFixture()
	client, calls := upstreamServer(t)
	v.client = client
	v.update(registryKey(t, issueRepullKey))
	if v.w.act == nil || v.w.act.stage != iaConfirm {
		t.Fatal("P did not open the confirmation")
	}
	lines, _ := v.w.act.lines(400)
	out := strings.Join(lines, "\n")
	for _, want := range []string{"Re-pull issue #5 from GitHub?", "replaced", "state stay"} {
		if !strings.Contains(out, want) {
			t.Errorf("the confirmation is missing %q:\n%s", want, out)
		}
	}
	if len(calls()) != 0 {
		t.Fatal("P called the daemon before y")
	}
	_, cmd := v.update(registryKey(t, "y"))
	if cmd == nil {
		t.Fatal("y ran nothing")
	}
	msg, ok := cmd().(issueActedMsg)
	if !ok || msg.err != nil || msg.action != issueActRepull {
		t.Fatalf("re-pull = %+v", msg)
	}
	if got := calls(); len(got) != 1 || got[0] != "POST /v1/issues/5/refresh" {
		t.Errorf("calls = %v", got)
	}
	if note := actedNote(msg); note != "re-pulled issue #5 from GitHub" {
		t.Errorf("acted note = %q", note)
	}
}

// TestIssueRepullOnALocalIssueSaysSo: a local issue has nothing to re-pull
// from, and the key is withheld from its hints.
func TestIssueRepullOnALocalIssueSaysSo(t *testing.T) {
	v := localIssueFixture()
	v.update(registryKey(t, issueRepullKey))
	if v.w.act != nil || !strings.Contains(v.status().text, "no tracker to re-pull from") {
		t.Fatalf("P on a local issue: act %+v note %q", v.w.act, v.status().text)
	}
	if hasKeyRow(v.liveBindings(bindingsFor(ctxIssue)), issueRepullKey) {
		t.Error("P is offered on a local issue")
	}
	if !hasKeyRow(issueFixture().liveBindings(bindingsFor(ctxIssue)), issueRepullKey) {
		t.Error("P is withheld on an imported issue")
	}
}

// TestIssueDismissCallsTheRoute: `u` posts the dismiss at once; with no
// note it says so and calls nothing, and the key is withheld.
func TestIssueDismissCallsTheRoute(t *testing.T) {
	v := noteFixture()
	client, calls := upstreamServer(t)
	v.client = client
	_, cmd := v.update(registryKey(t, issueDismissKey))
	if cmd == nil {
		t.Fatal("u ran nothing")
	}
	msg, ok := cmd().(issueActedMsg)
	if !ok || msg.err != nil || msg.action != issueActDismiss {
		t.Fatalf("dismiss = %+v", msg)
	}
	if got := calls(); len(got) != 1 || got[0] != "POST /v1/issues/5/upstream/dismiss" {
		t.Errorf("calls = %v", got)
	}

	quiet := issueFixture()
	quiet.client = client
	if _, cmd := quiet.update(registryKey(t, issueDismissKey)); cmd != nil || !strings.Contains(quiet.status().text, "no upstream note") {
		t.Errorf("u with no note: cmd %v note %q", cmd != nil, quiet.status().text)
	}
	if hasKeyRow(quiet.liveBindings(bindingsFor(ctxIssue)), issueDismissKey) {
		t.Error("u is offered with no note")
	}
	if len(calls()) != 1 {
		t.Errorf("u with no note called the daemon: %v", calls())
	}
}

// TestUpstreamNoteText: the note in words, the tracker's status kept.
func TestUpstreamNoteText(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		note *apiclient.IssueUpstreamNote
		want string
	}{
		{nil, ""},
		{&apiclient.IssueUpstreamNote{State: "closed", Status: "not_planned"}, "closed upstream (not_planned)"},
		{&apiclient.IssueUpstreamNote{State: "open"}, "reopened upstream"},
		{&apiclient.IssueUpstreamNote{Changed: true, At: &at}, "changed upstream · 2026-12-01 09:00"},
		{&apiclient.IssueUpstreamNote{State: "closed", Changed: true}, "closed upstream · changed upstream"},
	} {
		iss := apiclient.Issue{Source: &apiclient.IssueSource{Provider: "github", Note: tc.note}}
		if got := upstreamNoteText(iss); got != tc.want {
			t.Errorf("upstreamNoteText(%+v) = %q, want %q", tc.note, got, tc.want)
		}
	}
	if upstreamNoteText(apiclient.Issue{}) != "" {
		t.Error("a local issue has a note")
	}
}

func hasKeyRow(rows []binding, key string) bool {
	for _, b := range rows {
		if b.context == ctxIssue && b.key == key {
			return true
		}
	}
	return false
}

// TestIssueRepullWithheldOnAnUnboundIssue: a rebind left the issue unbound,
// so there is no tracker row to re-pull from (task 172 decision 7).
func TestIssueRepullWithheldOnAnUnboundIssue(t *testing.T) {
	v := issueFixture()
	v.issue.Source.Status = "unbound"
	if hasKeyRow(v.liveBindings(bindingsFor(ctxIssue)), issueRepullKey) {
		t.Error("P is offered on an unbound issue")
	}
}
