package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lezli01/vincent/internal/issuestate"
)

// RemoteIssueComment is one provider comment as the importer or a re-pull
// read it: RemoteKey is the provider's comment id, the times its own.
type RemoteIssueComment struct {
	RemoteKey            string // the provider's comment id
	Author, Body         string
	CreatedAt, UpdatedAt time.Time
}

// UpsertRemoteIssueComment writes one provider comment onto issueID, keyed
// by (issue_id, remote_key), always as the sync actor: how an issue's
// thread is copied at import, and appended to by a re-pull (task 172
// decisions 3, 10). A new key inserts with the provider's times and
// announces issue.comment_added; a stored row whose author, body or
// updated_at differs is updated in place — id and created_at kept — and
// announces issue.comment_updated; an equal row writes nothing and
// announces nothing. changed reports whether anything was written. A
// comment deleted on the provider is never seen here and its row stays.
// ErrNotFound for an unknown issue.
func (s *Store) UpsertRemoteIssueComment(ctx context.Context, issueID int64, c RemoteIssueComment) (changed bool, err error) {
	err = s.writeIssue(ctx, func(tx *sql.Tx) (*Event, error) {
		var projectID int64
		err := tx.QueryRowContext(ctx, `SELECT project_id FROM issues WHERE id = ?`, issueID).Scan(&projectID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("issue %d: %w", issueID, ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("read issue %d: %w", issueID, err)
		}
		ev, err := upsertRemoteCommentTx(ctx, tx, projectID, issueID, c, issuestate.Sync)
		changed = ev != nil
		return ev, err
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// upsertRemoteCommentTx is UpsertRemoteIssueComment's body in the caller's
// transaction, attributed to by; the event is nil when nothing was written.
func upsertRemoteCommentTx(ctx context.Context, tx *sql.Tx, projectID, issueID int64, c RemoteIssueComment, by issuestate.Actor) (*Event, error) {
	if c.RemoteKey == "" {
		// '' is what a local comment means (IssueComment.RemoteKey), and the
		// unique index does not cover it: an empty key would append forever.
		return nil, fmt.Errorf("remote comment on issue %d: empty remote key", issueID)
	}
	created, updated := formatTime(c.CreatedAt), formatTime(c.UpdatedAt)
	var (
		id                      int64
		author, body, storedUpd string
	)
	err := tx.QueryRowContext(ctx, `
		SELECT id, author, body, updated_at FROM issue_comments
		WHERE issue_id = ? AND remote_key = ?`, issueID, c.RemoteKey).Scan(&id, &author, &body, &storedUpd)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.ExecContext(ctx, `
			INSERT INTO issue_comments (issue_id, author, body, remote_key, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)`,
			issueID, c.Author, c.Body, c.RemoteKey, created, updated)
		if err != nil {
			return nil, fmt.Errorf("insert remote comment %s on issue %d: %w", c.RemoteKey, issueID, err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return nil, fmt.Errorf("insert remote comment %s on issue %d: %w", c.RemoteKey, issueID, err)
		}
		return issueEvent(EventIssueCommentAdded, projectID, issueID, by, map[string]any{"comment_id": id})
	case err != nil:
		return nil, fmt.Errorf("read remote comment %s on issue %d: %w", c.RemoteKey, issueID, err)
	}
	if author == c.Author && body == c.Body && storedUpd == updated {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE issue_comments SET author = ?, body = ?, updated_at = ? WHERE id = ?`,
		c.Author, c.Body, updated, id); err != nil {
		return nil, fmt.Errorf("update remote comment %s on issue %d: %w", c.RemoteKey, issueID, err)
	}
	return issueEvent(EventIssueCommentUpdated, projectID, issueID, by, map[string]any{"comment_id": id})
}

// IssueIDByRemoteNumber returns the issue whose live remote (issue_id NOT
// NULL) in projectID is provider's issue number in repo; ok is false when
// none is. It serves the comment sync (task 130.16, decision 24.4), which
// must attribute a listed comment to exactly one issue: unlike
// IssueIDsByRemoteNumber it is scoped by repo, so a project whose origin was
// re-pointed never files a comment under the other repo's same number, and
// a tombstone never answers — a comment on a deleted or un-imported issue is
// ignored. GitHub never reuses a number within a repo, so a second live
// row is not expected; should one exist the lowest issue id answers, the
// same deterministic order IssueIDsByRemoteNumber lists in. The repo
// matches case-insensitively, as AdoptPlaceholderRemote's does: GitHub's
// owner and name are, and a case-only change of origin passes the sync's
// gate while the rows not refreshed since keep the old case.
func (s *Store) IssueIDByRemoteNumber(ctx context.Context, projectID int64, provider, repo string, number int) (id int64, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT issue_id FROM issue_remotes
		WHERE project_id = ? AND provider = ? AND repo = ? COLLATE NOCASE AND number = ?
		AND issue_id IS NOT NULL
		ORDER BY issue_id LIMIT 1`, projectID, provider, repo, number).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("look up %s %s#%d: %w", provider, repo, number, err)
	}
	return id, true, nil
}

// IssueIDByRemoteKey returns the issue whose live remote (issue_id NOT
// NULL) in projectID is provider's remote key; ok is false when none is, a
// tombstone included. It is IssueIDByRemoteNumber for a provider whose
// comments are read per issue rather than by a repository-wide listing
// (task 142.4): the importer already holds the issue's key, so no number —
// which such a provider may not have — is needed to attribute its thread.
// The key is unique per (project, provider), so at most one row answers.
//
// "Remote key" here is the issue_remotes.remote_key column — the provider's
// stable id (a GitHub node id, a Jira issue id). It is not what the API's
// GET /v1/issues?remote_key= takes: that parameter is the display key a
// person reads (`PROJ-12`, `owner/repo#12`) and is answered by
// IssueIDsByRemoteRef, which never reads this column.
func (s *Store) IssueIDByRemoteKey(ctx context.Context, projectID int64, provider, remoteKey string) (id int64, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT issue_id FROM issue_remotes
		WHERE project_id = ? AND provider = ? AND remote_key = ?
		AND issue_id IS NOT NULL`, projectID, provider, remoteKey).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("look up %s %s: %w", provider, remoteKey, err)
	}
	return id, true, nil
}
