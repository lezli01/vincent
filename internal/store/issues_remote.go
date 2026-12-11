package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lezli01/vincent/internal/issuestate"
)

// EventIssueUpstreamChanged announces an upstream note (task 172 decisions
// 2, 6, 9): the poll saw an imported issue close, reopen or change its
// title, body or labels upstream. The vincent issue itself did not change.
// Its payload carries `upstream_state` (open or closed), `status` (the
// tracker's words for a close, when it gave any), `state_changed` and
// `content_changed`; never text (§13.3).
const EventIssueUpstreamChanged = "issue.upstream_changed"

// RemoteIssue is an issue as a provider reports it, which UpsertRemoteIssue
// imports into the project's issue set and later compares against what it
// saw before (task 172).
type RemoteIssue struct {
	ProjectID                 int64
	Provider, RemoteKey, Repo string
	Number                    int
	URL, RemoteJSON           string
	RemoteUpdatedAt           *time.Time
	Title, Body, Author       string
	// Kind seeds a newly imported issue's kind and is otherwise ignored.
	Kind  string
	State issuestate.State
	// Status is the tracker's own words for the issue's state — GitHub's
	// state_reason, Jira's status and resolution — shown verbatim in an
	// upstream note (task 172 decision 16); "" when it gave none.
	Status string
	Labels []string
}

// UpstreamNote is what the poll has seen move upstream since the note was
// last cleared (task 172 decisions 2, 6, 8). The zero value is no note.
type UpstreamNote struct {
	// State is issuestate.Closed for "closed upstream", issuestate.Open for
	// "reopened upstream", and "" when the state did not move.
	State issuestate.State
	// Status is the tracker's words for a close; "" otherwise.
	Status string
	// Changed is whether the title, body or labels moved upstream.
	Changed bool
	// At is when the note was last raised; nil with no note.
	At *time.Time
}

// Raised reports whether there is a note to show.
func (n UpstreamNote) Raised() bool { return n.State != "" || n.Changed }

// Upstream is what the poll last saw of an imported issue (task 172): the
// snapshot an upstream note is judged against, and what a re-pull would
// bring in.
type Upstream struct {
	Title, Body string
	Labels      []string
	State       issuestate.State
	Status      string
}

// UpsertRemoteIssue imports or observes the issue keyed (project, provider,
// remote key). The key is per project (task 130 decision 2), so the same
// remote issue imported into two projects is two issues.
//
// A new key creates the issue — a snapshot of the remote's title, body,
// state and labels — and its remote row, and announces issue.created.
// After that the issue is vincent's (task 172 decision 1): a known key
// never changes the issue's title, body, state or labels. It records what
// upstream now shows on the remote row, follows a changed repo, number or
// URL silently (decision 7; issue.updated {changed: ["remote"]} by sync),
// clears an `unbound` status, and raises an upstream note when the state or
// the content moved since the poll last looked (decisions 2, 6), announced
// as issue.upstream_changed. A tombstoned key — its issue was deleted here
// — is never resurrected: the result is (nil, false, nil) and nothing is
// written.
func (s *Store) UpsertRemoteIssue(ctx context.Context, in RemoteIssue, by issuestate.Actor) (iss *Issue, created bool, err error) {
	if err := checkActor(by); err != nil {
		return nil, false, err
	}
	if in.Provider == "" || in.RemoteKey == "" {
		return nil, false, errors.New("remote issue needs a provider and a remote key")
	}
	var (
		id        int64
		tombstone bool
	)
	err = s.writeIssueEvents(ctx, func(tx *sql.Tx) ([]*Event, error) {
		if err := projectExistsTx(ctx, tx, in.ProjectID); err != nil {
			return nil, err
		}
		var (
			remoteID int64
			issueID  sql.NullInt64
		)
		err := tx.QueryRowContext(ctx, `
			SELECT id, issue_id FROM issue_remotes WHERE project_id = ? AND provider = ? AND remote_key = ?`,
			in.ProjectID, in.Provider, in.RemoteKey).Scan(&remoteID, &issueID)
		now := time.Now()
		switch {
		case errors.Is(err, sql.ErrNoRows):
			created = true
			// No lane event: there is no lane it moved from (task 134.6
			// decision 5).
			ev, err := insertRemoteIssueTx(ctx, tx, in, now, by, &id)
			return []*Event{ev}, err
		case err != nil:
			return nil, fmt.Errorf("read issue remote: %w", err)
		case !issueID.Valid:
			tombstone = true
			return nil, nil
		}
		id = issueID.Int64
		return observeRemoteIssueTx(ctx, tx, in, remoteID, id, now, by)
	})
	if err != nil || tombstone {
		return nil, false, err
	}
	iss, err = s.GetIssue(ctx, id)
	if err != nil {
		return nil, false, err
	}
	return iss, created, nil
}

func insertRemoteIssueTx(ctx context.Context, tx *sql.Tx, in RemoteIssue, now time.Time, by issuestate.Actor, id *int64) (*Event, error) {
	state := issuestate.Normalize(in.State)
	var reason issuestate.Reason
	if state == issuestate.Closed {
		// Closed history is not imported (the importer skips it), but a
		// caller that does import one gets the plain reason: the tracker's
		// own words are kept on the remote row, not mapped (decision 16).
		reason = issuestate.Completed
	}
	var err error
	*id, err = insertIssueTx(ctx, tx, NewIssue{
		ProjectID: in.ProjectID, Title: in.Title, Body: in.Body, Kind: in.Kind, Author: in.Author,
	}, state, reason, now)
	if err != nil {
		return nil, err
	}
	labels := normalizeLabelNames(in.Labels)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO issue_remotes (issue_id, project_id, provider, remote_key, repo, number, url,
			remote_json, remote_updated_at, synced_at,
			upstream_title, upstream_body, upstream_labels, upstream_state, upstream_status)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		*id, in.ProjectID, in.Provider, in.RemoteKey, in.Repo, remoteNumber(in.Number), in.URL,
		nullString(in.RemoteJSON), formatTimePtr(in.RemoteUpdatedAt), formatTime(now),
		in.Title, in.Body, encodeLabelNames(labels), string(state), in.Status); err != nil {
		return nil, fmt.Errorf("insert issue remote: %w", err)
	}
	if err := replaceIssueLabelsTx(ctx, tx, in.ProjectID, *id, labels, in.Provider); err != nil {
		return nil, err
	}
	return issueEvent(EventIssueCreated, in.ProjectID, *id, by, nil)
}

// remoteRow is the part of an issue_remotes row observing and re-pulling
// read before they write.
type remoteRow struct {
	repo     string
	number   int
	url      string
	status   string
	upstream Upstream
	note     UpstreamNote
}

func readRemoteRowTx(ctx context.Context, tx *sql.Tx, remoteID int64) (*remoteRow, error) {
	var (
		r                     remoteRow
		number                sql.NullInt64
		labels, state         string
		noteState, noteStatus string
		noteAt                sql.NullString
		noteChanged           bool
		upstreamTitle, upBdy  string
	)
	err := tx.QueryRowContext(ctx, `
		SELECT repo, number, url, remote_status, upstream_title, upstream_body, upstream_labels,
			upstream_state, upstream_status, note_state, note_status, note_changed, note_at
		FROM issue_remotes WHERE id = ?`, remoteID).Scan(&r.repo, &number, &r.url, &r.status,
		&upstreamTitle, &upBdy, &labels, &state, &r.upstream.Status, &noteState, &noteStatus,
		&noteChanged, &noteAt)
	if err != nil {
		return nil, fmt.Errorf("read issue remote %d: %w", remoteID, err)
	}
	r.number = int(number.Int64)
	r.upstream.Title, r.upstream.Body = upstreamTitle, upBdy
	r.upstream.Labels = decodeLabelNames(labels)
	r.upstream.State = issuestate.Normalize(issuestate.State(state))
	if r.note, err = scanNote(noteState, noteStatus, noteChanged, noteAt); err != nil {
		return nil, err
	}
	return &r, nil
}

// observeRemoteIssueTx records what the poll now sees of an imported issue
// (task 172): the remote row is refreshed and its upstream snapshot moved
// on, and the issue itself is never written. A changed state or content
// raises the upstream note and its issue.upstream_changed; a changed
// location is followed and announced as issue.updated {changed: ["remote"]}.
func observeRemoteIssueTx(ctx context.Context, tx *sql.Tx, in RemoteIssue, remoteID, id int64, now time.Time, by issuestate.Actor) ([]*Event, error) {
	cur, err := readRemoteRowTx(ctx, tx, remoteID)
	if err != nil {
		return nil, err
	}
	state := issuestate.Normalize(in.State)
	labels := normalizeLabelNames(in.Labels)
	stateMoved := state != cur.upstream.State
	contentMoved := in.Title != cur.upstream.Title || in.Body != cur.upstream.Body ||
		!sameLabelSet(cur.upstream.Labels, labels)
	located := cur.repo != in.Repo || cur.number != in.Number || cur.url != in.URL || cur.status != RemoteStatusLive

	note := cur.note
	if stateMoved {
		note.State, note.Status = state, ""
		if state == issuestate.Closed {
			note.Status = in.Status
		}
	}
	if contentMoved {
		note.Changed = true
	}
	if stateMoved || contentMoved {
		note.At = &now
	}
	// The remote row is refreshed on every observation — synced_at is the
	// record that the poll happened, whether or not anything moved.
	if _, err := tx.ExecContext(ctx, `
		UPDATE issue_remotes SET repo = ?, number = ?, url = ?, remote_json = ?, remote_updated_at = ?,
			synced_at = ?, remote_status = '',
			upstream_title = ?, upstream_body = ?, upstream_labels = ?, upstream_state = ?, upstream_status = ?,
			note_state = ?, note_status = ?, note_changed = ?, note_at = ?
		WHERE id = ?`,
		in.Repo, remoteNumber(in.Number), in.URL, nullString(in.RemoteJSON), formatTimePtr(in.RemoteUpdatedAt),
		formatTime(now),
		in.Title, in.Body, encodeLabelNames(labels), string(state), in.Status,
		string(note.State), note.Status, note.Changed, formatTimePtr(note.At),
		remoteID); err != nil {
		return nil, fmt.Errorf("update issue remote: %w", err)
	}
	var (
		projectID int64
		evs       []*Event
	)
	if err := tx.QueryRowContext(ctx, `SELECT project_id FROM issues WHERE id = ?`, id).Scan(&projectID); err != nil {
		return nil, fmt.Errorf("read issue %d: %w", id, err)
	}
	if located {
		ev, err := issueEvent(EventIssueUpdated, projectID, id, by, map[string]any{"changed": []string{"remote"}})
		if err != nil {
			return nil, err
		}
		evs = append(evs, ev)
	}
	if stateMoved || contentMoved {
		extra := map[string]any{
			"upstream_state": string(state), "state_changed": stateMoved, "content_changed": contentMoved,
		}
		if stateMoved && state == issuestate.Closed && in.Status != "" {
			extra["status"] = in.Status
		}
		ev, err := issueEvent(EventIssueUpstreamChanged, projectID, id, by, extra)
		if err != nil {
			return nil, err
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

// clearNoteTx clears the upstream note of issue id's remote, if it has one
// raised, and reports whether it did (task 172 decision 8).
func clearNoteTx(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `
		UPDATE issue_remotes SET note_state = '', note_status = '', note_changed = 0, note_at = NULL
		WHERE issue_id = ? AND (note_state != '' OR note_changed != 0)`, id)
	if err != nil {
		return false, fmt.Errorf("clear upstream note of issue %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("clear upstream note of issue %d: %w", id, err)
	}
	return n > 0, nil
}

// DismissIssueUpstreamNote clears an imported issue's upstream note (task
// 172 decision 8) and announces issue.updated {changed: ["upstream"]}. A
// note not raised — or an issue with no remote — is a no-op that announces
// nothing. ErrNotFound for an unknown issue.
func (s *Store) DismissIssueUpstreamNote(ctx context.Context, id int64, by issuestate.Actor) (*Issue, error) {
	if err := checkActor(by); err != nil {
		return nil, err
	}
	err := s.writeIssue(ctx, func(tx *sql.Tx) (*Event, error) {
		var projectID int64
		err := tx.QueryRowContext(ctx, `SELECT project_id FROM issues WHERE id = ?`, id).Scan(&projectID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("issue %d: %w", id, ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("read issue %d: %w", id, err)
		}
		cleared, err := clearNoteTx(ctx, tx, id)
		if err != nil || !cleared {
			return nil, err
		}
		return issueEvent(EventIssueUpdated, projectID, id, by, map[string]any{"changed": []string{"upstream"}})
	})
	if err != nil {
		return nil, err
	}
	return s.GetIssue(ctx, id)
}

// ErrNotImported is a re-pull of an issue with no live remote: a local
// issue, or one whose remote a rebind left unbound (task 172 decision 14).
var ErrNotImported = errors.New("issue has no live remote to re-pull from")

// RepullIssue brings upstream's current content into an imported issue
// (task 172 decision 10): in is the issue as its provider reports it now,
// read by the caller, and thread its comments. The title, body and labels
// are replaced with upstream's; each upstream comment is upserted, so ones
// not seen yet are appended and local comments stay; the state is never
// touched. The remote row's snapshot moves to in and its note is cleared.
// It announces issue.updated naming what moved ("upstream" when only the
// note cleared), issue.labels_changed when the labels did, and a comment
// event per comment written. ErrNotFound for an unknown issue,
// ErrNotImported for one with no live remote, and ErrIssueChanged when in
// is not the remote the issue is linked to.
func (s *Store) RepullIssue(ctx context.Context, id int64, in RemoteIssue, thread []RemoteIssueComment, by issuestate.Actor) (*Issue, error) {
	if err := checkActor(by); err != nil {
		return nil, err
	}
	err := s.writeIssueEvents(ctx, func(tx *sql.Tx) ([]*Event, error) {
		cur, err := getIssue(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		rem := cur.Remote
		if rem == nil || rem.Status != RemoteStatusLive {
			return nil, fmt.Errorf("issue %d: %w", id, ErrNotImported)
		}
		if rem.Provider != in.Provider || rem.RemoteKey != in.RemoteKey {
			return nil, fmt.Errorf("issue %d is linked to %s %s, not %s %s: %w",
				id, rem.Provider, rem.RemoteKey, in.Provider, in.RemoteKey, ErrIssueChanged)
		}
		now := time.Now()
		labels := normalizeLabelNames(in.Labels)
		state := issuestate.Normalize(in.State)
		if _, err := tx.ExecContext(ctx, `
			UPDATE issue_remotes SET repo = ?, number = ?, url = ?, remote_json = ?, remote_updated_at = ?,
				synced_at = ?, upstream_title = ?, upstream_body = ?, upstream_labels = ?, upstream_state = ?,
				upstream_status = ?, note_state = '', note_status = '', note_changed = 0, note_at = NULL
			WHERE id = ?`,
			in.Repo, remoteNumber(in.Number), in.URL, nullString(in.RemoteJSON), formatTimePtr(in.RemoteUpdatedAt),
			formatTime(now), in.Title, in.Body, encodeLabelNames(labels), string(state), in.Status,
			rem.ID); err != nil {
			return nil, fmt.Errorf("re-pull issue %d: %w", id, err)
		}
		var changed []string
		if in.Title != cur.Title {
			changed = append(changed, "title")
		}
		if in.Body != cur.Body {
			changed = append(changed, "body")
		}
		if rem.Note.Raised() {
			changed = append(changed, "upstream")
		}
		if rem.Repo != in.Repo || rem.Number != in.Number || rem.URL != in.URL {
			changed = append(changed, "remote")
		}
		var evs []*Event
		if in.Title != cur.Title || in.Body != cur.Body {
			if _, err := tx.ExecContext(ctx, `
				UPDATE issues SET title = ?, body = ?, version = version + 1, updated_at = ? WHERE id = ?`,
				in.Title, in.Body, formatTime(now), id); err != nil {
				return nil, fmt.Errorf("re-pull issue %d: %w", id, err)
			}
		}
		if len(changed) > 0 {
			slices.Sort(changed)
			ev, err := issueEvent(EventIssueUpdated, cur.ProjectID, id, by, map[string]any{"changed": changed})
			if err != nil {
				return nil, err
			}
			evs = append(evs, ev)
		}
		if !sameLabelSet(cur.Labels, labels) {
			ev, err := replaceLabelsAndAnnounceSourceTx(ctx, tx, cur, labels, in.Provider, by)
			if err != nil {
				return nil, err
			}
			evs = append(evs, ev)
		}
		for i := range thread {
			ev, err := upsertRemoteCommentTx(ctx, tx, cur.ProjectID, id, thread[i], by)
			if err != nil {
				return nil, err
			}
			if ev != nil {
				evs = append(evs, ev)
			}
		}
		return evs, nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetIssue(ctx, id)
}

// scanNote reads the note columns.
func scanNote(state, status string, changed bool, at sql.NullString) (UpstreamNote, error) {
	n := UpstreamNote{State: issuestate.State(state), Status: status, Changed: changed}
	t, err := parseTimePtr(at)
	if err != nil {
		return UpstreamNote{}, err
	}
	n.At = t
	return n, nil
}

// encodeLabelNames is a label set as the upstream_labels column stores it:
// a JSON array, normalized and sorted, so two spellings of one set compare
// equal.
func encodeLabelNames(names []string) string {
	if len(names) == 0 {
		return "[]"
	}
	b, err := json.Marshal(normalizeLabelNames(names))
	if err != nil {
		return "[]"
	}
	return string(b)
}

// decodeLabelNames reads upstream_labels; a malformed column reads empty.
func decodeLabelNames(raw string) []string {
	var out []string
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

// remoteNumber stores a zero number as NULL: a provider without numbers has
// none, which is not issue #0.
func remoteNumber(n int) any {
	if n == 0 {
		return nil
	}
	return n
}
