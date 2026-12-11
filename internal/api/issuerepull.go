package api

import (
	"fmt"
	"net/http"

	"github.com/lezli01/vincent/internal/issuesource"
	"github.com/lezli01/vincent/internal/store"
)

// The upstream routes (task 172 decisions 8, 10, 11). An imported issue is
// vincent's own once imported: nothing reaches its tracker, and the tracker
// changes nothing here. What the poll sees move upstream is a note on the
// issue; these two routes are what a person, a script or an agent does
// about it — take upstream's content in again, or set the note aside.

// The 409 reasons a re-pull adds. issueReasonNotImported is issues.go's.
const (
	// issueReasonSourceUnavailable is a re-pull whose provider is switched
	// off or not wired; details.why carries the provider's own reason
	// (disabled, no_client).
	issueReasonSourceUnavailable = "source_unavailable"
	// issueReasonUpstreamUnreadable is a re-pull of an issue its tracker no
	// longer lets the daemon read — deleted, hidden, transferred out of
	// reach (task 172 decision 7: a missing issue says nothing until a
	// re-pull asks). details.why carries the provider's reason.
	issueReasonUpstreamUnreadable = "upstream_unreadable"
	// issueReasonUpstreamFailed is a re-pull whose read failed for another
	// reason — rate limited, unreachable, unauthorized; details.why carries
	// it. Nothing was written.
	issueReasonUpstreamFailed = "upstream_failed"
	// sourceReasonNoClient is source_unavailable's why when the daemon wired
	// no IssueSources at all.
	sourceReasonNoClient = "no_client"
)

// IssueSourceFunc is the provider's issue source as the daemon has it now:
// nil and a reason (disabled, no_client) when its switches are off or no
// client is wired. The daemon wires it; nil answers every re-pull
// source_unavailable.
type IssueSourceFunc func(provider string) (issuesource.Source, string)

// handleIssueRefresh implements POST /v1/issues/{id}/refresh, the re-pull
// (task 172 decision 10): the issue is read from its tracker now, and its
// title, body and labels replaced with upstream's, its unseen upstream
// comments appended and its note cleared. The state is never touched.
// Clients confirm before they call it — it overwrites local edits — and an
// agent may call it too (decision 11): it reads upstream and writes only
// here. Its body, if any, is `{}`. 409 issue_not_imported for a local or
// unbound issue, source_unavailable, upstream_unreadable or
// upstream_failed when the read cannot happen; nothing is written then.
func (s *Server) handleIssueRefresh(w http.ResponseWriter, r *http.Request) {
	id, ok := issueIDFromPath(w, r)
	if !ok {
		return
	}
	var req struct{}
	if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	iss, err := s.deps.Store.GetIssue(ctx, id)
	if err != nil {
		s.writeIssueError(w, r, id, "re-pull issue", err)
		return
	}
	rem := iss.Remote
	if rem == nil || rem.IssueID == nil || rem.Status != store.RemoteStatusLive {
		s.writeIssueError(w, r, id, "re-pull issue", store.ErrNotImported)
		return
	}
	var (
		src issuesource.Source
		why = sourceReasonNoClient
	)
	if s.deps.IssueSources != nil {
		src, why = s.deps.IssueSources(rem.Provider)
	}
	if src == nil {
		writeConflict(w, "the issue's tracker is not available: "+why,
			map[string]string{"reason": issueReasonSourceUnavailable, "why": why})
		return
	}
	project, err := s.deps.Store.GetProject(ctx, iss.ProjectID)
	if err != nil {
		s.internalError(w, "get project", err)
		return
	}
	b, bound := src.Locate(*rem)
	if loc, ok := src.(issuesource.ProjectLocator); ok {
		b, bound = loc.LocateIn(ctx, *project, *rem)
	}
	if !bound {
		s.writeIssueError(w, r, id, "re-pull issue", store.ErrNotImported)
		return
	}
	is, err := src.GetIssue(ctx, b, *rem)
	if err != nil {
		f := src.Classify(err)
		switch {
		case f.Reason == issuesource.ReasonMoved && is.Remote.Repo != "":
			// A source that read the issue where it went (Jira): the
			// re-pull takes it from there, and the row follows (decision 7).
		case f.Reason == issuesource.ReasonNotFound || f.Reason == issuesource.ReasonGone ||
			f.Reason == issuesource.ReasonMoved:
			writeConflict(w, fmt.Sprintf("issue %d is no longer readable upstream", id),
				map[string]string{"reason": issueReasonUpstreamUnreadable, "why": f.Reason})
			return
		default:
			s.deps.Logger.Warn("re-pull issue", "issue", id, "provider", rem.Provider, "error", err)
			writeConflict(w, "reading the issue upstream failed: "+f.Reason,
				map[string]string{"reason": issueReasonUpstreamFailed, "why": f.Reason})
			return
		}
	}
	if is.Remote.RemoteKey != rem.RemoteKey {
		// An answer about another issue: the moved case a source that
		// cannot follow it reports this way.
		writeConflict(w, fmt.Sprintf("issue %d is no longer readable upstream", id),
			map[string]string{"reason": issueReasonUpstreamUnreadable, "why": issuesource.ReasonMoved})
		return
	}
	var thread []store.RemoteIssueComment
	if is.Comments > 0 {
		comments, err := src.ListComments(ctx, b, &is)
		if err != nil {
			f := src.Classify(err)
			s.deps.Logger.Warn("re-pull issue comments", "issue", id, "provider", rem.Provider, "error", err)
			writeConflict(w, "reading the issue's comments upstream failed: "+f.Reason,
				map[string]string{"reason": issueReasonUpstreamFailed, "why": f.Reason})
			return
		}
		for i := range comments {
			thread = append(thread, comments[i].Remote)
		}
	}
	in := is.Remote
	in.ProjectID = iss.ProjectID
	out, err := s.deps.Store.RepullIssue(ctx, id, in, thread, issueActor(r))
	if err != nil {
		s.writeIssueError(w, r, id, "re-pull issue", err)
		return
	}
	writeJSON(w, http.StatusOK, s.renderIssue(ctx, out))
}

// handleIssueUpstreamDismiss implements POST /v1/issues/{id}/upstream/dismiss
// (task 172 decision 8): the issue's upstream note is cleared, and nothing
// else changes. Dismissing no note is a no-op that answers the issue. Its
// body, if any, is `{}`.
func (s *Server) handleIssueUpstreamDismiss(w http.ResponseWriter, r *http.Request) {
	id, ok := issueIDFromPath(w, r)
	if !ok {
		return
	}
	var req struct{}
	if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	iss, err := s.deps.Store.DismissIssueUpstreamNote(ctx, id, issueActor(r))
	if err != nil {
		s.writeIssueError(w, r, id, "dismiss upstream note", err)
		return
	}
	writeJSON(w, http.StatusOK, s.renderIssue(ctx, iss))
}
