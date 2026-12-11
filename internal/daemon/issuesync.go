package daemon

import (
	"context"
	"strings"
	"time"

	"github.com/lezli01/vincent/internal/issuesource"
	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// The issue importer (task 130.8, task 172, spec §5.6): on its provider's
// tick (issuesyncer.go) it imports each bound project's new issues into the
// project's own issue set, notes what moved upstream on the ones it already
// has, and records how the last attempt went on the project's
// issue_sync_state row.
//
// It talks to an issuesource.Source, never to a provider's client (task 142
// decision 2, which supersedes task 130 decision 15.1): the source lists,
// reads and maps, and this file keeps the policy — watermarks, the initial
// import, incremental passes, the sweep's cadence, tombstones and failure
// recording. Its posture is the opposite of the pull request half's on one
// point — a failure is never quiet. It is logged and recorded with its
// reason, because a sync that silently stopped is an issue list that
// silently lies; issue.sync_changed announces only the transitions, so a
// failing project is one event, not one per tick.
//
// An imported issue is vincent's own (task 172 decision 1). The importer
// never writes its title, body, labels, state or thread after the import,
// and nothing a provider says deletes it: a close or an edit upstream
// raises the issue's upstream note (store.UpsertRemoteIssue), a moved issue
// the source can still read is followed silently, and one it cannot read
// says nothing until a re-pull asks (decision 7). An issue's thread is
// copied when it is imported, and appended to only by a re-pull.

const (
	// issueProvider is the GitHub source's provider column value, which
	// the GitHub-only paths (triggers, tests) still name.
	issueProvider = issuesource.ProviderGitHub
	// importPageCap bounds one initial-import pass: 500 open issues a tick,
	// resumed from the watermark on the next.
	importPageCap = 5
	// sinceOverlap is how far behind the watermark an incremental poll asks
	// from. GitHub's `since` is on GitHub's clock and its listing is not
	// instantly consistent, so a little overlap catches a row indexed late;
	// re-reading an unchanged row writes nothing.
	sinceOverlap = 2 * time.Minute
	// fullScanEvery paces the open-set sweep for moved issues, which no
	// `since` listing reports: an issue moved out of the binding is simply
	// not in it.
	fullScanEvery = 24 * time.Hour
	// fullScanCalls bounds the sweep's listing at this many capped walks
	// (10,000 open issues); a repository larger than that is swept for
	// nothing, rather than having its unscanned tail reported missing.
	fullScanCalls = 10
)

// syncReasonOriginChanged is a project whose origin no longer names the
// repository its issues were imported from. The API lane reads it, so it is
// fixed. (not_github and source_not_github are no longer the importer's to
// write, task 142.7: a project resolving to none gets no sync row, and the
// API derives what to say about it from its binding and origin.)
const syncReasonOriginChanged = "origin_changed"

// syncIssues runs one GitHub import attempt for project through the
// syncer's GitHub source. The caller has resolved project to github on a
// github.com origin (gitHubPass), and b and bound are its binding, derived
// once per project per tick so the importer and the pull request half act
// on one reading of origin (review F1). haveClient is whether a client is
// wired. The two gates config owns (github.enabled, poll_interval) are the
// caller's and are already passed.
//
// The pass runs under the project's issue-source gate (review F1): a rebind
// that commits while it waits leaves it a stale project, so it re-reads the
// project and stands down for this tick if the binding or path moved; a
// rebind that arrives mid-pass cancels its context, and nothing more is
// written — not even the sync row the rebind deleted.
func (s *IssueSyncer) syncIssues(ctx context.Context, project store.Project, b issuesource.Binding, bound, haveClient bool) {
	src := s.issueSrc
	ctx, _, st, done, ok := s.beginPass(ctx, project, src.Provider())
	if !ok {
		return
	}
	defer done()
	if !bound {
		// A source other than GitHub's (a test's stub) that cannot bind the
		// project: like a project resolving to none, it gets no row.
		return
	}
	now := s.clock()
	if s.backingOff(st, now) && haveClient {
		// Backing off until the provider's reset.
		return
	}
	next := *st
	next.Provider = src.Provider()
	next.LastAttemptAt = &now
	next.RequestedAt = nil
	// The gates, in order, before any call: a project that fails one makes
	// none. Without a git runner the origin cannot be read, which is a
	// missing client rather than a verdict about the origin.
	var err error
	switch {
	case !haveClient:
		next.OK, next.Reason = false, syncReasonNoClient
	case st.Repo != "" && !strings.EqualFold(st.Repo, b.String()):
		// The binding is never re-keyed: issues imported from one repository
		// are not refreshed from another because origin now points there. A
		// rename GitHub redirects is not this — the node id matches through
		// the upsert — so this is a human re-pointing origin, and a human
		// decides what it means.
		next.OK, next.Reason = false, syncReasonOriginChanged
	default:
		err = s.runImport(ctx, src, project, b, st, &next, now)
	}
	s.finishPass(ctx, project, b, st, next, err)
}

// issuePass is one import attempt for one bound project: the source, the
// binding, and the sync row it advances as it goes, so progress made before
// a failure is kept.
type issuePass struct {
	r       *IssueSyncer
	src     issuesource.Source
	project store.Project
	b       issuesource.Binding
	st      *store.IssueSyncState
}

func (p *issuePass) provider() string { return p.src.Provider() }

// adopts is whether the source's rows may be backfill placeholders.
func (p *issuePass) adopts() bool {
	_, ok := p.src.(issuesource.PlaceholderAdopter)
	return ok
}

// importIssues is one pass: the initial import until it completes, an
// incremental poll after, and the daily open-set sweep — at once when a
// human asked for the sync, who is likelier than the clock to know an
// issue just went.
func (p *issuePass) importIssues(ctx context.Context, now time.Time, requested bool) error {
	st := p.st
	if !st.ImportComplete {
		if err := p.initialImport(ctx, now); err != nil {
			return err
		}
	} else if err := p.incremental(ctx, now); err != nil {
		return err
	}
	if !st.ImportComplete {
		// The sweep needs the import's open set to compare against.
		return nil
	}
	if !requested && st.LastFullScanAt != nil && now.Sub(*st.LastFullScanAt) < fullScanEvery {
		return nil
	}
	if err := p.sweepOpenSet(ctx); err != nil {
		return err
	}
	st.LastFullScanAt = &now
	return nil
}

// initialImport walks the open issues from the watermark, importPageCap
// pages at a time. Closed history is not imported: an issue closed before
// the project was synced is not work anybody here will pick up.
//
// A source whose open walk is ordered by id (Jira's) resumes from the
// cursor its truncated page returned (ImportCursor) instead of from the
// watermark. Its walk is not ordered by update time, so the watermark at
// its end says nothing about an issue read on an earlier tick and changed
// since: the import records when it began in Since — which nothing else
// reads until the import completes — and the first incremental bound is
// no later than that. A source resuming by time never sets a cursor, and
// its import is exactly as it was.
func (p *issuePass) initialImport(ctx context.Context, now time.Time) error {
	st := p.st
	var since time.Time
	if st.Watermark != nil {
		since = *st.Watermark
	}
	page, err := p.src.ListIssues(ctx, p.b, issuesource.ListOptions{
		OpenOnly: true, Since: since, PageCap: importPageCap, After: st.ImportCursor,
	})
	if err != nil {
		return err
	}
	st.Repo = p.b.String()
	if err := p.applyIssues(ctx, page); err != nil {
		return err
	}
	switch {
	case !page.Truncated:
		st.ImportComplete = true
		st.ETag = ""
		st.Since = earlierOf(sinceFrom(st.Watermark), st.Since)
		st.ImportCursor = ""
	case page.ResumeAfter != "":
		if st.Since == nil {
			begin := now.Add(-sinceOverlap)
			st.Since = &begin
		}
		st.ImportCursor = page.ResumeAfter
	}
	return nil
}

// incremental asks for everything updated since the stored bound, with the
// stored ETag. The bound moves only when the watermark does, so an idle
// repository is asked the same question every tick and answers 304: one
// request, nothing charged.
//
// A source that resumes a truncated listing by cursor (Jira's, ordered by
// id) is walked the way initialImport walks: the cursor goes in
// ImportCursor and is handed back until the walk ends, and the bound is
// held at when the walk began, because an issue the walk passed may change
// before it ends and the watermark at the end says nothing about it.
// Resuming such a window by time could not get past one holding more
// changes than a walk reads (review F1 on #943). A source resuming by time
// never sets a cursor, and its pass is exactly as it was.
func (p *issuePass) incremental(ctx context.Context, now time.Time) error {
	st := p.st
	if st.Since == nil {
		st.Since = sinceFrom(st.Watermark)
	}
	var since time.Time
	if st.Since != nil {
		since = *st.Since
	}
	page, err := p.src.ListIssues(ctx, p.b, issuesource.ListOptions{Since: since, ETag: st.ETag, After: st.ImportCursor})
	if err != nil {
		return err
	}
	st.Repo = p.b.String()
	if page.Unchanged {
		return nil
	}
	before := st.Watermark
	if err := p.applyIssues(ctx, page); err != nil {
		return err
	}
	st.ETag = page.ETag
	switch {
	case page.Truncated && page.ResumeAfter != "":
		if st.ImportCursor == "" {
			begin := now.Add(-sinceOverlap)
			st.Since = &begin
		}
		st.ImportCursor = page.ResumeAfter
		st.ETag = ""
	case st.ImportCursor != "":
		// The walk ended: the next pass asks from when it began.
		st.ImportCursor = ""
		st.Since = earlierOf(sinceFrom(st.Watermark), st.Since)
		st.ETag = ""
	case !sameTime(before, st.Watermark) || laterBound(st.Since, sinceFrom(st.Watermark)):
		// A new question: the stored ETag answered the old one. The second
		// clause is an id-ordered walk's bound (initialImport, and the
		// walk above), held at the walk's start until a pass has read
		// everything since; a source resuming by time always has its bound
		// at the watermark's.
		st.Since = sinceFrom(st.Watermark)
		st.ETag = ""
	}
	return nil
}

// applyIssues imports or observes a listing's issues and advances the
// watermark. The inclusive `since` repeats the boundary rows: within a page
// a remote key is written once, and across passes the repeat observes an
// unchanged row, which writes no event.
func (p *issuePass) applyIssues(ctx context.Context, page issuesource.Page) error {
	st := p.st
	seen := map[string]bool{}
	for i := range page.Issues {
		is := &page.Issues[i]
		key := is.Remote.RemoteKey
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		st.Watermark = laterOf(st.Watermark, is.UpdatedAt())
		if err := p.applyIssue(ctx, is); err != nil {
			return err
		}
	}
	// ResumeSince counts pull request rows too, so a window holding only
	// pull requests still moves the cursor.
	st.Watermark = laterOf(st.Watermark, page.ResumeSince)
	return nil
}

// applyIssue writes one provider issue (task 172). A backfill placeholder
// with its number is adopted first (task 130 decision 22.3). A closed issue
// nothing here knows is skipped — closed history is not imported — and a
// tombstoned one is never resurrected: the upsert refuses it. An issue
// imported now brings its thread with it, read before the write so a
// failing read writes nothing and the next tick asks again; a known one is
// only observed (store.UpsertRemoteIssue), and its thread is left alone
// until a re-pull (decision 10).
func (p *issuePass) applyIssue(ctx context.Context, is *issuesource.Issue) error {
	r := p.r
	thread, err := p.threadToImport(ctx, is)
	if err != nil {
		return err
	}
	if adopted, err := p.adoptPlaceholder(ctx, is, thread); err != nil || adopted {
		return err
	}
	if is.Closed() {
		known, err := r.store.RemoteIssueKnown(ctx, p.project.ID, p.provider(), is.Remote.RemoteKey)
		if err != nil || !known {
			return err
		}
	}
	iss, created, err := r.store.UpsertRemoteIssue(ctx, p.remoteIssue(is), issuestate.Sync)
	if err != nil {
		return err
	}
	if created {
		r.logger.Debug("imported issue", "project", p.project.ID, "provider", p.provider(),
			"repo", is.Remote.Repo, "issue", is.Remote.Number, "key", is.Remote.RemoteKey)
		return p.writeComments(ctx, iss.ID, thread)
	}
	return nil
}

// remoteIssue is is as the store imports it into this pass's project.
func (p *issuePass) remoteIssue(is *issuesource.Issue) store.RemoteIssue {
	ri := is.Remote
	ri.ProjectID = p.project.ID
	return ri
}

// adoptPlaceholder re-keys the never-synced backfill placeholder with
// is's repository and number onto is's remote key (task 130 decision 22.3)
// and writes thread onto it — the placeholder never had one copied. It
// reports false when there is none, when the remote key is already known,
// or when the source has no placeholders — then the usual upsert applies.
func (p *issuePass) adoptPlaceholder(ctx context.Context, is *issuesource.Issue, thread []issuesource.Comment) (bool, error) {
	if !p.adopts() {
		return false, nil
	}
	r := p.r
	adopted, err := r.store.AdoptPlaceholderRemote(ctx, p.remoteIssue(is), issuestate.Sync)
	if err != nil || !adopted {
		return false, err
	}
	r.logger.Debug("adopted backfilled issue", "project", p.project.ID, "repo", is.Remote.Repo, "issue", is.Remote.Number)
	if len(thread) == 0 {
		return true, nil
	}
	id, ok, err := r.store.IssueIDByRemoteNumber(ctx, p.project.ID, p.provider(), is.Remote.Repo, is.Remote.Number)
	if err != nil || !ok {
		return true, err
	}
	return true, p.writeComments(ctx, id, thread)
}

// threadToImport reads is's whole thread when this write is about to bring
// is in for the first time — imported, or a backfill placeholder adopted —
// and the provider counts comments on it. A count of zero costs nothing,
// and an issue already known gets none: its thread is a snapshot,
// refreshed only by a re-pull (task 172 decisions 3, 10).
//
// The read comes before the write on purpose: were it after, a read failing
// on a rate limit would leave the issue imported and the next tick no longer
// seeing it as new, so its thread would never be read. Read first, a
// failure writes nothing and the next tick asks again.
func (p *issuePass) threadToImport(ctx context.Context, is *issuesource.Issue) ([]issuesource.Comment, error) {
	if is.Comments <= 0 {
		return nil, nil
	}
	r := p.r
	known, err := r.store.RemoteIssueKnown(ctx, p.project.ID, p.provider(), is.Remote.RemoteKey)
	if err != nil || known {
		return nil, err
	}
	if is.Closed() {
		// A closed issue nothing here knows is skipped unless it adopts a
		// placeholder — which, its remote key being unknown, is the live
		// row with its number.
		if !p.adopts() {
			return nil, nil
		}
		_, ok, err := r.store.IssueIDByRemoteNumber(ctx, p.project.ID, p.provider(), is.Remote.Repo, is.Remote.Number)
		if err != nil || !ok {
			return nil, err
		}
	}
	return p.src.ListComments(ctx, p.b, is)
}

// sweepOpenSet finds the imported issues that were open upstream when the
// poll last looked but that the binding's open listing no longer has, and
// asks after each one (task 172 decision 7): one closed upstream is
// observed — it raises the issue's note — and one that moved where the
// source can still read it is followed, silently. One that cannot be read
// — deleted, hidden, transferred out of reach — is left as it is: it says
// nothing until a re-pull asks. Nothing here deletes or changes an issue.
// A source with a bulk read (issuesource.BulkGetter) is asked BulkGetMax at
// a time. An id-ordered open walk resumes by its cursor, a time-ordered one
// by its time.
func (p *issuePass) sweepOpenSet(ctx context.Context) error {
	r := p.r
	open := map[string]bool{}
	var (
		since time.Time
		after string
	)
	for calls := 0; ; calls++ {
		if calls == fullScanCalls {
			r.logger.Warn("issue sync: open set too large to sweep", "project", p.project.ID, "repo", p.b.String())
			return nil
		}
		page, err := p.src.ListIssues(ctx, p.b, issuesource.ListOptions{OpenOnly: true, Since: since, After: after})
		if err != nil {
			return err
		}
		for i := range page.Issues {
			open[page.Issues[i].Remote.RemoteKey] = true
		}
		if !page.Truncated {
			break
		}
		since, after = page.ResumeSince, page.ResumeAfter
	}
	local, err := r.store.ListOpenRemoteIssues(ctx, p.project.ID, p.provider())
	if err != nil {
		return err
	}
	bulk, _ := p.src.(issuesource.BulkGetter)
	var batch []store.IssueRemote
	for _, rem := range local {
		if open[rem.RemoteKey] {
			continue
		}
		if _, ok := p.src.Locate(rem); !ok {
			// Not addressable on the provider (for GitHub: no number), so
			// there is nothing to ask.
			continue
		}
		if store.IsPlaceholderRemote(rem) && !strings.EqualFold(rem.Repo, p.b.String()) {
			// A backfill placeholder from another repository (task 130
			// decision 22.3): its number means nothing in this one, so it
			// is never probed and stays as the backfill left it.
			continue
		}
		if bulk != nil {
			if batch = append(batch, rem); len(batch) == issuesource.BulkGetMax {
				if err := p.probeBatch(ctx, bulk, batch); err != nil {
					return err
				}
				batch = nil
			}
			continue
		}
		if err := p.probeIssue(ctx, rem); err != nil {
			return err
		}
	}
	if len(batch) > 0 {
		return p.probeBatch(ctx, bulk, batch)
	}
	return nil
}

// probeBatch is the sweep's read of up to BulkGetMax remotes the open
// listing lacked, through a source that reads many in one call (Jira's
// bulkfetch). An absent one is left alone; a moved one is followed to
// where it went; any other is observed, as a single probe's answer is.
func (p *issuePass) probeBatch(ctx context.Context, bulk issuesource.BulkGetter, batch []store.IssueRemote) error {
	got, err := bulk.GetIssues(ctx, p.b, batch)
	if err != nil {
		return err
	}
	for _, rem := range batch {
		bi, ok := got[rem.RemoteKey]
		switch {
		case !ok:
			p.unreadable(rem, "")
		case bi.MovedTo != "":
			err = p.relocate(ctx, rem, &bi.Issue)
		default:
			_, _, err = p.r.store.UpsertRemoteIssue(ctx, p.remoteIssue(&bi.Issue), issuestate.Sync)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// relocate follows rem to is's new repository, number, key and URL — a
// source that read the issue where it went (task 142.12) — silently (task
// 172 decision 7).
func (p *issuePass) relocate(ctx context.Context, rem store.IssueRemote, is *issuesource.Issue) error {
	r := p.r
	if err := r.store.RelocateIssueRemote(ctx, p.project.ID, p.provider(), rem.RemoteKey, p.remoteIssue(is)); err != nil {
		return err
	}
	r.logger.Info("followed an issue that moved on its provider", "project", p.project.ID,
		"provider", p.provider(), "repo", p.b.String(), "issue", rem.Number,
		"to_repo", is.Remote.Repo, "to_issue", is.Remote.Number)
	return nil
}

// unreadable logs a remote the sweep could not read where it was. Nothing
// is written (task 172 decision 7).
func (p *issuePass) unreadable(rem store.IssueRemote, why string) {
	p.r.logger.Debug("issue no longer readable on its provider", "project", p.project.ID,
		"provider", p.provider(), "repo", p.b.String(), "issue", rem.Number, "reason", why)
}

// probeIssue is one single-issue read for a remote the open listing lacked.
func (p *issuePass) probeIssue(ctx context.Context, rem store.IssueRemote) error {
	r := p.r
	is, err := p.src.GetIssue(ctx, p.b, rem)
	switch f := p.src.Classify(err); {
	case err == nil:
		// Usually closed; open is the listing lagging, and observing is
		// right either way. A backfill placeholder has no remote key to
		// compare, so its answer adopts it (task 130 decision 22.3).
		if store.IsPlaceholderRemote(rem) {
			thread, err := p.threadToImport(ctx, &is)
			if err != nil {
				return err
			}
			if adopted, err := p.adoptPlaceholder(ctx, &is, thread); err != nil || adopted {
				return err
			}
		}
		_, _, err := r.store.UpsertRemoteIssue(ctx, p.remoteIssue(&is), issuestate.Sync)
		return err
	case f.Reason == issuesource.ReasonMoved && is.Remote.Repo != "":
		// A source that read the issue where it went (Jira): the row
		// follows it there.
		return p.relocate(ctx, rem, &is)
	case f.Reason == issuesource.ReasonMoved, f.Reason == issuesource.ReasonGone,
		f.Reason == issuesource.ReasonNotFound:
		p.unreadable(rem, f.Reason)
		return nil
	default:
		return err
	}
}

// writeComments copies a thread onto issueID.
func (p *issuePass) writeComments(ctx context.Context, issueID int64, thread []issuesource.Comment) error {
	for i := range thread {
		if _, err := p.r.store.UpsertRemoteIssueComment(ctx, issueID, thread[i].Remote); err != nil {
			return err
		}
	}
	return nil
}

// sinceFrom is the incremental bound for a watermark: nil (no bound) before
// anything was seen.
func sinceFrom(watermark *time.Time) *time.Time {
	if watermark == nil {
		return nil
	}
	since := watermark.Add(-sinceOverlap)
	return &since
}

// earlierOf is the earlier of two bounds, nil when both are.
func earlierOf(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.Before(*a)) {
		return b
	}
	return a
}

// laterBound is whether next is a bound later than cur.
func laterBound(cur, next *time.Time) bool {
	return next != nil && (cur == nil || next.After(*cur))
}

func laterOf(cur *time.Time, t time.Time) *time.Time {
	if t.IsZero() || (cur != nil && !t.After(*cur)) {
		return cur
	}
	t = t.UTC()
	return &t
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
