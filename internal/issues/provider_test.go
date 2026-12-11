package issues

import (
	"testing"

	"github.com/lezli01/vincent/internal/issuestate"
)

// TestJiraImportIsLocal: a Jira import is vincent's own exactly as a GitHub
// one is (task 172 decision 1): an ungranted agent closes, reopens and
// comments on it, and Imported says where it came from.
func TestJiraImportIsLocal(t *testing.T) {
	f := newGuardFixtureFrom(t, "jira")
	ctx := t.Context()
	if !Imported(f.other) {
		t.Fatal("a Jira import is not Imported")
	}
	if _, err := f.svc.Close(ctx, issuestate.Agent, f.other.ID, "", nil); err != nil {
		t.Fatalf("agent close: %v", err)
	}
	if _, err := f.svc.Reopen(ctx, issuestate.Agent, f.other.ID); err != nil {
		t.Fatalf("agent reopen: %v", err)
	}
	if _, err := f.svc.Comment(ctx, issuestate.Agent, f.other.ID, "task 1", "landed"); err != nil {
		t.Fatalf("agent comment: %v", err)
	}
}
