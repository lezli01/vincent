-- 0075_independent_issues: an imported issue lives its own lifecycle (task
-- 172, spec §5.6).
--
-- Nothing is written back to a tracker any more (decision 4), so the
-- write-back outbox goes, with whatever it still held: pending and failed
-- writes are dropped, and the release notes say so (decision 15). The sync
-- conflict flags lived on its rows and go with it.
--
-- An imported issue's title, body, labels and state are now its own, and
-- each remote row instead records what the poll last saw upstream
-- (`upstream_*`), so the next pass can tell what moved there, and the
-- upstream note that change leaves (`note_*`, decisions 2, 6, 8):
-- `note_state` is '' (none), 'closed' (closed upstream) or 'open'
-- (reopened upstream), `note_status` the tracker's own words for a close,
-- `note_changed` whether the title, body or labels moved upstream since the
-- import or the last re-pull, and `note_at` when the note was last raised.
--
-- Every issue was a mirror until now, so what it holds is what upstream
-- last showed: the snapshot starts there, with no note (decision 15).
--
-- `remote_status`'s moved and missing go (decision 7): a moved issue is
-- followed silently and a missing one says nothing. The one status left is
-- 'unbound', a remote a rebind left outside the project's binding
-- (decision 14).
--
-- The comment pass goes too: a thread is copied at import and appended to
-- by a re-pull (decisions 3, 10), so the sync row's comment cursor has
-- nothing left to bound.

DROP TABLE issue_sync_outbox;

ALTER TABLE issue_remotes ADD COLUMN upstream_title TEXT NOT NULL DEFAULT '';
ALTER TABLE issue_remotes ADD COLUMN upstream_body TEXT NOT NULL DEFAULT '';
ALTER TABLE issue_remotes ADD COLUMN upstream_labels TEXT NOT NULL DEFAULT '[]';
ALTER TABLE issue_remotes ADD COLUMN upstream_state TEXT NOT NULL DEFAULT 'open';
ALTER TABLE issue_remotes ADD COLUMN upstream_status TEXT NOT NULL DEFAULT '';
ALTER TABLE issue_remotes ADD COLUMN note_state TEXT NOT NULL DEFAULT '';
ALTER TABLE issue_remotes ADD COLUMN note_status TEXT NOT NULL DEFAULT '';
ALTER TABLE issue_remotes ADD COLUMN note_changed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE issue_remotes ADD COLUMN note_at TEXT;

UPDATE issue_remotes SET
    upstream_title = (SELECT i.title FROM issues i WHERE i.id = issue_remotes.issue_id),
    upstream_body = (SELECT i.body FROM issues i WHERE i.id = issue_remotes.issue_id),
    upstream_state = (SELECT CASE i.state WHEN 'closed' THEN 'closed' ELSE 'open' END
        FROM issues i WHERE i.id = issue_remotes.issue_id),
    upstream_labels = COALESCE((SELECT json_group_array(name) FROM (
        SELECT l.name AS name FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = issue_remotes.issue_id ORDER BY lower(l.name), l.name)), '[]')
WHERE issue_id IS NOT NULL;

UPDATE issue_remotes SET remote_status = '' WHERE remote_status IN ('moved', 'missing');

ALTER TABLE issue_sync_state DROP COLUMN comment_watermark;
ALTER TABLE issue_sync_state DROP COLUMN comment_since;
ALTER TABLE issue_sync_state DROP COLUMN comment_etag;

-- A Jira binding's mapping configured the write-back's transitions and the
-- close-reason sets; neither exists any more (decision 16).
UPDATE projects SET jira_mapping_json = '' WHERE jira_mapping_json != '';
