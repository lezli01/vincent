package tui

import (
	"strconv"
	"strings"

	"github.com/lezli01/vincent/internal/apiclient"
)

// An imported issue's upstream note and re-pull (task 172 decisions 8, 10,
// 11). An imported issue is vincent's own: nothing here writes to its
// tracker, and the tracker changes nothing here. The poll notes what moved
// upstream; on the issue screen `P` takes upstream's content in again —
// after a y/n, because it overwrites local edits — and `u` sets the note
// aside. Neither carries a vocabulary term, on `i` and `X`'s precedent.
const (
	issueRepullKey  = "P"
	issueDismissKey = "u"
)

// The two upstream actions, as the prompt and actedNote spell them.
const (
	issueActRepull  = "re-pull"
	issueActDismiss = "dismiss note"
)

// newIssueRepull is `P` on iss: the re-pull's y/n, or a note saying why
// there is nothing to re-pull from.
func newIssueRepull(client *apiclient.Client, iss apiclient.Issue) (*issueAction, string) {
	if !repullable(iss) {
		return nil, "issue #" + strconv.FormatInt(iss.ID, 10) + " has no tracker to re-pull from"
	}
	return &issueAction{client: client, issue: iss, action: issueActRepull, stage: iaConfirm}, ""
}

// newIssueDismiss is `u` on iss: the dismiss, run at once — the next
// upstream change raises the note again — or a note saying there is none.
func newIssueDismiss(client *apiclient.Client, iss apiclient.Issue) (*issueAction, string) {
	if iss.Source == nil || iss.Source.Note == nil {
		return nil, "issue #" + strconv.FormatInt(iss.ID, 10) + " has no upstream note"
	}
	return &issueAction{client: client, issue: iss, action: issueActDismiss}, ""
}

// repullable is whether iss has a live remote a re-pull can read: imported,
// and not left unbound by a rebind (task 172 decision 14).
func repullable(iss apiclient.Issue) bool {
	return iss.Source != nil && iss.Source.Status == ""
}

// repullConfirmText is the re-pull's question.
func repullConfirmText(iss apiclient.Issue) []string {
	return []string{
		"Re-pull issue #" + strconv.FormatInt(iss.ID, 10) + " from " + issueProvider(&iss) + "?",
		"Its title, description and labels are replaced with the tracker's, and comments added there since are appended; " +
			"local comments and the issue's state stay as they are.",
	}
}

// upstreamNoteText is the issue's upstream note in words, "" when none is
// raised: what moved on the tracker since it was last cleared.
func upstreamNoteText(iss apiclient.Issue) string {
	if iss.Source == nil || iss.Source.Note == nil {
		return ""
	}
	n := iss.Source.Note
	var parts []string
	switch n.State {
	case "closed":
		s := "closed upstream"
		if n.Status != "" {
			s += " (" + n.Status + ")"
		}
		parts = append(parts, s)
	case "open":
		parts = append(parts, "reopened upstream")
	}
	if n.Changed {
		parts = append(parts, "changed upstream")
	}
	if len(parts) == 0 {
		return ""
	}
	out := strings.Join(parts, " · ")
	if n.At != nil {
		out += " · " + n.At.Local().Format("2006-01-02 15:04")
	}
	return out
}

// upstreamActedNote is actedNote's wording for the two upstream actions.
func upstreamActedNote(msg issueActedMsg) string {
	ref := "issue #" + strconv.FormatInt(msg.id, 10)
	if msg.err != nil {
		return msg.action + " " + ref + ": " + errString(msg.err)
	}
	if msg.action == issueActRepull {
		return "re-pulled " + ref + " from " + issueProvider(&msg.issue)
	}
	return "dismissed the upstream note on " + ref
}
