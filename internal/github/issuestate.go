package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The issue reads the sync uses (task 130.8, task 172): GetIssue, which
// follows no redirect. vincent writes nothing to GitHub's issues (task 172
// decision 1): the state write and the comment write that lived here went
// with the outbox.

// GitHub's `state_reason` values, as an issue read carries them.
const (
	IssueReasonCompleted  = "completed"
	IssueReasonNotPlanned = "not_planned"
	IssueReasonDuplicate  = "duplicate"
	IssueReasonReopened   = "reopened"
)

// GetIssue reads one issue over REST on both legs and follows no redirect:
// a transferred issue is ReasonMoved with Error.Location, a deleted one
// ReasonGone, an absent one (or a pull request) ReasonNotFound — the same
// on the `gh` leg as on the token leg. It is the issue sync's per-issue
// probe (task 130.8), for an open issue the open listing no longer
// carries; Get is the picker's, through `gh issue view`, and reports none
// of the three.
func (c *Client) GetIssue(ctx context.Context, repo Repo, number int) (Issue, error) {
	if number < 1 {
		return Issue{}, newError(ReasonBadRequest, "issue number must be positive, got %d", number)
	}
	cred, err := c.credential(ctx)
	if err != nil {
		return Issue{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, RemoteTimeout)
	defer cancel()
	issue, err := c.apiGetIssue(ctx, cred, repo, number)
	if err != nil {
		c.logf("github issue read failed", "repo", repo.String(), "issue", number,
			"via", cred.via, "reason", ReasonOf(err), "detail", err)
		return Issue{}, err
	}
	return issue, nil
}

// apiGetIssue reads one issue through apiCall, so it reports gone, moved and
// not_found the same way on both legs.
func (c *Client) apiGetIssue(ctx context.Context, cred credential, repo Repo, number int) (Issue, error) {
	resp, err := c.apiCall(ctx, cred, http.MethodGet, issuePath(repo, number), nil, nil)
	if err != nil {
		return Issue{}, err
	}
	return parseAPIIssue(resp.body, repo, number, c.now())
}

// parseAPIIssue is parseRESTIssue plus the check a followed redirect needs:
// `gh api` follows a transfer's 301 by itself (observed with gh 2.100.0,
// captured: gh_2.100.0_api_issue_transferred.txt) and answers 200 with the
// issue in its new repository, so an answer about a different repository or
// number than the one asked for is `moved`, located at the answer's own API
// URL — the same URL the REST leg's 301 names.
func parseAPIIssue(body []byte, repo Repo, number int, now time.Time) (Issue, error) {
	var raw restIssue
	if err := json.Unmarshal(body, &raw); err != nil {
		return Issue{}, newError(ReasonBadResponse, "decode issue: %v", err)
	}
	if raw.Number != 0 && !sameIssue(raw, repo, number) {
		return Issue{}, &Error{
			Reason:   ReasonMoved,
			Detail:   fmt.Sprintf("asked for %s#%d, answered %s", repo, number, raw.URL),
			Location: raw.URL,
		}
	}
	issue, err := parseRESTIssue(body, repo, number, now)
	if err != nil {
		return Issue{}, err
	}
	issue.Comments = raw.Comments
	return issue, nil
}

// sameIssue reports that raw is repo's issue number. A row without a
// repository_url is taken at its number: the check exists to catch a
// redirect, and a fixture or a fake that omits the field is not one.
func sameIssue(raw restIssue, repo Repo, number int) bool {
	if raw.Number != number {
		return false
	}
	if raw.RepositoryURL == "" {
		return true
	}
	u, err := url.Parse(raw.RepositoryURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSuffix(u.Path, "/"), "/repos/"+repo.Owner+"/"+repo.Name)
}

func issuePath(repo Repo, number int) string {
	return fmt.Sprintf("repos/%s/%s/issues/%d", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), number)
}
