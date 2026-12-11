package jiramap

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/lezli01/vincent/internal/issuestate"
)

// Bounds repeated from internal/issues, which this package cannot import (it
// imports the store). Keep them equal; internal/issues' tests assert it.
const (
	// MaxKindBytes is issues.MaxKindBytes.
	MaxKindBytes = 32
	// MaxLabelBytes is issues.MaxLabelBytes.
	MaxLabelBytes = 64
)

// kindPattern is issues' kindPattern, repeated for the same reason.
var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// FromJira maps an issue's fields onto §5.6's state: closed iff the status
// category is "done". The resolution never decides openness, and no close
// reason is derived: vincent no longer mirrors a tracker's close (task 172
// decision 2), so an upstream close is shown in the tracker's own words —
// StatusText — rather than mapped.
func FromJira(f Fields) issuestate.State {
	if f.Status == nil || f.Status.StatusCategory.Key != CategoryDone {
		return issuestate.Open
	}
	return issuestate.Closed
}

// StatusText is the tracker's own words for the issue's state, as an
// upstream note shows them (task 172 decision 16): the status name, then
// the resolution after " · " when there is one — "Done · Won't Do". "" when
// the issue carries no status.
func StatusText(f Fields) string {
	if f.Status == nil {
		return ""
	}
	out := strings.TrimSpace(f.Status.Name)
	if f.Resolution != nil {
		if res := strings.TrimSpace(f.Resolution.Name); res != "" {
			if out == "" {
				return res
			}
			out += " · " + res
		}
	}
	return out
}

// KindSeed normalizes an issue type name into a kind for a newly imported
// issue (task 130 decision 15.4, narrowed: seeded on first import only):
// lower-cased, trimmed, runs of spaces to "-". It is "" unless the result is
// a valid kind that fits MaxKindBytes.
func KindSeed(issuetypeName string) string {
	k := strings.Join(strings.Fields(strings.ToLower(issuetypeName)), "-")
	if len(k) > MaxKindBytes || !kindPattern.MatchString(k) {
		return ""
	}
	return k
}

// Labels keeps the labels that fit MaxLabelBytes, in order, and counts the
// ones it dropped. Jira allows 255 characters; vincent does not.
func Labels(in []string) (kept []string, dropped int) {
	for _, l := range in {
		if len(l) > MaxLabelBytes {
			dropped++
			continue
		}
		kept = append(kept, l)
	}
	return kept, dropped
}

// remoteRecord is the remote_json an imported Jira issue stores. Its first
// keys are GitHub's spelling where they mean the same thing, so the store's
// snapshot decoder (internal/store/issuesnapshot.go) reads them unchanged:
// `state` ("open"/"closed"), `assignee` and `assignees` (display names),
// `created_at` (RFC 3339). The rest are Jira's own fields. Struct order makes
// the encoding deterministic.
//
// `key` is the issue key (ABC-123), which Jira carries beside `fields`, not
// in it. The store reads a non-GitHub issue's display key from it at read
// time (store.RemotePayloadKey, task 142.8), so a record without it renders
// an empty ref everywhere the issue is cited.
type remoteRecord struct {
	Key       string    `json:"key"`
	State     string    `json:"state"`
	Assignee  string    `json:"assignee,omitempty"`
	Assignees []string  `json:"assignees,omitempty"`
	CreatedAt time.Time `json:"created_at,omitzero"`

	Status            string       `json:"status,omitempty"`
	StatusCategory    string       `json:"status_category,omitempty"`
	Resolution        string       `json:"resolution,omitempty"`
	IssueType         string       `json:"issue_type,omitempty"`
	Priority          string       `json:"priority,omitempty"`
	AssigneeAccountID string       `json:"assignee_account_id,omitempty"`
	Reporter          string       `json:"reporter,omitempty"`
	ReporterAccountID string       `json:"reporter_account_id,omitempty"`
	Parent            string       `json:"parent,omitempty"`
	IssueLinks        []remoteLink `json:"issue_links,omitempty"`
	Components        []string     `json:"components,omitempty"`
	Created           string       `json:"created,omitempty"`
	ResolutionDate    string       `json:"resolution_date,omitempty"`
}

// remoteLink is one issue link: its type, which side the other issue is on,
// and that issue's key.
type remoteLink struct {
	Type      string `json:"type"`
	Direction string `json:"direction"`
	Key       string `json:"key"`
}

// jiraTimeLayouts are the forms Jira writes a timestamp in: its own
// millisecond-and-numeric-offset form, then RFC 3339 for safety.
var jiraTimeLayouts = []string{"2006-01-02T15:04:05.000-0700", "2006-01-02T15:04:05-0700", time.RFC3339Nano}

func parseJiraTime(s string) time.Time {
	for _, layout := range jiraTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// RemoteJSON encodes the remote_json record of the issue whose key is key
// (the top-level `key` of Jira's issue, beside f). Only the state, which is
// category-only, is derived; everything else is Jira's value as read.
func RemoteJSON(key string, f Fields) json.RawMessage {
	r := remoteRecord{Key: key, State: string(issuestate.Open)}
	if f.Status != nil {
		if f.Status.StatusCategory.Key == CategoryDone {
			r.State = string(issuestate.Closed)
		}
		r.Status = f.Status.Name
		r.StatusCategory = f.Status.StatusCategory.Key
	}
	if f.Resolution != nil {
		r.Resolution = f.Resolution.Name
	}
	if f.IssueType != nil {
		r.IssueType = f.IssueType.Name
	}
	if f.Priority != nil {
		r.Priority = f.Priority.Name
	}
	if f.Assignee != nil {
		r.Assignee = f.Assignee.DisplayName
		r.AssigneeAccountID = f.Assignee.AccountID
		if r.Assignee != "" {
			r.Assignees = []string{r.Assignee}
		}
	}
	if f.Reporter != nil {
		r.Reporter = f.Reporter.DisplayName
		r.ReporterAccountID = f.Reporter.AccountID
	}
	if f.Parent != nil {
		r.Parent = f.Parent.Key
	}
	for _, l := range f.IssueLinks {
		switch {
		case l.OutwardIssue != nil:
			r.IssueLinks = append(r.IssueLinks, remoteLink{Type: l.Type.Name, Direction: "outward", Key: l.OutwardIssue.Key})
		case l.InwardIssue != nil:
			r.IssueLinks = append(r.IssueLinks, remoteLink{Type: l.Type.Name, Direction: "inward", Key: l.InwardIssue.Key})
		}
	}
	for _, c := range f.Components {
		r.Components = append(r.Components, c.Name)
	}
	r.Created = f.Created
	r.CreatedAt = parseJiraTime(f.Created)
	r.ResolutionDate = f.ResolutionDate
	// remoteRecord holds strings, slices and a time.Time: it cannot fail to
	// encode.
	b, err := json.Marshal(r)
	if err != nil {
		panic("jiramap: encoding remote record: " + err.Error())
	}
	return b
}
