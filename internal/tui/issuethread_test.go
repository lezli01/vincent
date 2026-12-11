package tui

import (
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
)

// localIssueFixture is the detail on a local issue: no remote.
func localIssueFixture() *issueView {
	v := issueFixture()
	v.issue.Source = nil
	v.issue.Editable = []string{"title", "body", "labels", "kind", "priority"}
	return v
}

func init() {
	panelKeyProbes[ctxIssue]["W"] = func(t *testing.T) {
		v := localIssueFixture()
		v.w.exec = fakeExec(t, func(path string) error {
			return os.WriteFile(path, []byte("written in vi"), 0o600)
		}, nil)
		_, cmd := v.update(registryKey(t, "W"))
		if cmd == nil {
			t.Fatal("W did not open $EDITOR")
		}
		if _, post := v.update(cmd()); post == nil || !v.posting {
			t.Fatal("a saved comment was not posted")
		}
	}
}

// TestIssueCommentKeyOnAnImportedIssue: W is offered on an imported issue
// as on a local one (task 172 decision 1), and withheld only until the
// issue is read.
func TestIssueCommentKeyOnAnImportedIssue(t *testing.T) {
	v := issueFixture() // imported
	if !hasCommentRow(v.liveBindings(bindingsFor(ctxIssue))) {
		t.Fatal("W is withheld on an imported issue")
	}
	v.loaded = false
	if hasCommentRow(v.liveBindings(bindingsFor(ctxIssue))) {
		t.Error("W is offered before the issue is read")
	}
}

func TestIssueThreadRendersEmptyAndFailed(t *testing.T) {
	v := localIssueFixture()
	out := ansi.Strip(v.render(120, 200))
	if !strings.Contains(out, "no comment yet · W writes one") {
		t.Errorf("an empty thread on a local issue does not say how to start one:\n%s", out)
	}
	v.commentsErr = &apiclient.Error{Code: "internal", Message: "boom"}
	if out = ansi.Strip(v.render(120, 200)); !strings.Contains(out, "could not read the comments") {
		t.Errorf("a failed thread read is not shown:\n%s", out)
	}
}
