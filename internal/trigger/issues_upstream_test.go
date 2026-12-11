package trigger

import (
	"fmt"
	"testing"

	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// TestIssuesUpstreamChanged (task 172 decision 9): the poll's
// issue.upstream_changed — an imported issue closed or edited on its
// tracker, which changes nothing locally — maps to the opt-in
// upstream_changed with what moved, by sync; an action-less trigger never
// sees it.
func TestIssuesUpstreamChanged(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	if err := st.CreateProject(ctx, &store.Project{Name: "p", Path: "/p", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	in := store.RemoteIssue{
		ProjectID: 1, Provider: "github", RemoteKey: "I_1", Repo: "o/r", Number: 1,
		Title: "t", Author: "octo", State: issuestate.Open,
	}
	iss, _, err := st.UpsertRemoteIssue(ctx, in, issuestate.Sync)
	if err != nil {
		t.Fatal(err)
	}
	in.State, in.Status, in.Title = issuestate.Closed, "not_planned", "t (edited)"
	if _, _, err := st.UpsertRemoteIssue(ctx, in, issuestate.Sync); err != nil {
		t.Fatal(err)
	}
	evs, err := st.ListEvents(ctx, store.EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var e *store.Event
	for i := range evs {
		if evs[i].Type == store.EventIssueUpstreamChanged {
			e = &evs[i]
		}
	}
	if e == nil {
		t.Fatal("no issue.upstream_changed in the events table")
	}

	named := issuesHandoffDef(t, "match:\n  action: upstream_changed\n  upstream_state: closed\nallowed_actors: [octo]\n")
	got, err := issueEventsFor(ctx, st, named, e)
	if err != nil || len(got) != 1 {
		t.Fatalf("events = %v, %v", got, err)
	}
	ev := got[0]
	for k, want := range map[string]any{
		"action": ActionUpstreamChanged, "issue_id": iss.ID, "by": "sync", "upstream_state": "closed",
		"state_changed": true, "content_changed": true, "upstream_status": "not_planned",
		// The local issue did not move.
		"state": "open",
	} {
		if fmt.Sprint(ev[k]) != fmt.Sprint(want) {
			t.Errorf("%s = %v, want %v", k, ev[k], want)
		}
	}
	if _, ok := ev["from"]; ok {
		t.Errorf("from is set on upstream_changed: %v", ev)
	}
	for _, match := range []string{"allowed_actors: [octo]\n", "match:\n  action: [closed, lane_changed]\nallowed_actors: [octo]\n"} {
		evs, err := issueEventsFor(ctx, st, issuesHandoffDef(t, match), e)
		if err != nil || len(evs) != 0 {
			t.Errorf("match %q saw %v, %v", match, evs, err)
		}
	}
}

// TestIssuesUpstreamChangedTrust: upstream_changed always arrives by sync,
// so a trigger that can match it needs allowed_actors.
func TestIssuesUpstreamChangedTrust(t *testing.T) {
	if _, errs := Parse([]byte(issuesDoc("u", "match:\n  action: upstream_changed\n")), "u"); !hasPath(errs, "allowed_actors") {
		t.Errorf("upstream_changed without allowed_actors: %v, want it required", errs)
	}
	if _, errs := Parse([]byte(issuesDoc("u", "match:\n  action: upstream_changed\nallowed_actors: [me]\n")), "u"); len(errs) > 0 {
		t.Errorf("upstream_changed with allowed_actors refused: %v", errs)
	}
}

// TestRetiredGrantIsAccepted: issue.close and issue.comment were retired
// (task 172 decision 16): a start_handoff naming them still loads for one
// release, and the handoff it starts drops them.
func TestRetiredGrantIsAccepted(t *testing.T) {
	for _, grant := range []string{"[issue.close]", "[issue.comment, pull.merge]"} {
		if _, errs := Parse([]byte(handoffSrc("  select: {}\n  grant: "+grant+"\n", "")), "train"); len(errs) > 0 {
			t.Errorf("grant %s refused: %v", grant, errs)
		}
	}
	if _, errs := Parse([]byte(handoffSrc("  select: {}\n  grant: [issue.delete]\n", "")), "train"); !hasPath(errs, "action.grant") {
		t.Errorf("an unknown capability was accepted: %v", errs)
	}
}
