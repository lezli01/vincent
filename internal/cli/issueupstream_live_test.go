package cli

import (
	"strconv"
	"strings"
	"testing"

	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// `vincent issue refresh` and `vincent issue dismiss` (task 172 decisions
// 8, 10, 11) against the real API handlers. The harness wires no issue
// source, so a re-pull of an imported issue reaches the route and is
// answered source_unavailable: that is the proof the route ran.

func TestIssueRefresh(t *testing.T) {
	h := newLiveHarness(t)
	imported, _, err := h.st.UpsertRemoteIssue(t.Context(), store.RemoteIssue{
		ProjectID: h.projectID, Provider: "github", RemoteKey: "I_1", Repo: "o/r", Number: 1,
		Title: "From GitHub", State: issuestate.Open,
	}, issuestate.Sync)
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(imported.ID, 10)

	// Off a terminal it refuses without --yes, before calling the daemon.
	_, errOut, code := runCLIStdin(t, "y\n", "issue", "refresh", id)
	if code != 1 || !strings.Contains(errOut, "pass --yes to confirm") {
		t.Errorf("refresh without --yes: exit %d (%s)", code, errOut)
	}

	_, errOut, code = runCLI(t, "issue", "refresh", id, "--yes")
	if code != 1 || !strings.Contains(errOut, "tracker is not available") {
		t.Errorf("refresh --yes with no source: exit %d (%s), want the route's source_unavailable", code, errOut)
	}

	local := issueJSON(t, "issue", "add", "--project", h.project(), "--title", "ours")
	_, errOut, code = runCLI(t, "issue", "refresh", strconv.FormatInt(local.ID, 10), "--yes")
	if code != 1 || errOut == "" {
		t.Errorf("refresh of a local issue: exit %d (%s), want issue_not_imported", code, errOut)
	}
}

func TestIssueDismiss(t *testing.T) {
	h := newLiveHarness(t)
	ctx := t.Context()
	in := store.RemoteIssue{
		ProjectID: h.projectID, Provider: "github", RemoteKey: "I_1", Repo: "o/r", Number: 1,
		Title: "From GitHub", State: issuestate.Open,
	}
	imported, _, err := h.st.UpsertRemoteIssue(ctx, in, issuestate.Sync)
	if err != nil {
		t.Fatal(err)
	}
	in.State = issuestate.Closed
	if _, _, err := h.st.UpsertRemoteIssue(ctx, in, issuestate.Sync); err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(imported.ID, 10)
	if iss := issueJSON(t, "issue", "show", id); iss.Source == nil || iss.Source.Note == nil || iss.State != "open" {
		t.Fatalf("before = %+v, want an open issue with a note", iss)
	}
	out, errOut, code := runCLI(t, "issue", "dismiss", id)
	if code != 0 || !strings.Contains(out, "dismissed the upstream note on") {
		t.Fatalf("dismiss: exit %d, %q (%s)", code, out, errOut)
	}
	if iss := issueJSON(t, "issue", "show", id); iss.Source == nil || iss.Source.Note != nil || iss.State != "open" {
		t.Errorf("after = %+v, want the note gone and the issue still open", iss)
	}
}
