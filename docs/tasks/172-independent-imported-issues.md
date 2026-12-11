# 172 — Imported issues live their own lifecycle

**Status:** ✅ done (7/7) · **Opened:** 2026-12-11

The author asked to "lighten the binding between a vincent issue and its
source": once an issue is imported from GitHub or Jira, it lives in vincent
on its own terms, and nothing vincent does is reflected back — "do not close
a Jira ticket just because the vincent issue moved to done". The decisions
below were settled in one design session on 2026-12-11, from the options put
to the author.

Conventions for this file are in [the tasks README](README.md).

## What this reverses

- **Task 130 decision 9** ("Sync: state two-way, content a read-only mirror,
  GitHub wins") — **superseded**. State flows in neither direction after
  import; content is a snapshot (decisions 1–3 below).
- **Task 130 decision 10** ("Only a human writes back") — **superseded**:
  nothing writes back, so there is no write to reserve for a human
  (decisions 4 and 13).
- **Task 142 decision 3** ("Jira write-back goes natively through the
  existing outbox") and the transition-choosing decisions built on it
  (overrides, resolution sets, `no_transition`, `ambiguous_transition`,
  `transition_needs_fields`, `no_write_scope`, `resolution_overridden`) —
  **superseded** (decisions 4 and 16).
- **Task 137's `issue.close` and `issue.comment` grants** — **superseded**
  (decisions 4 and 16). The pull-request grants are untouched.
- **Task 142's `moved` and `missing` sync states** — **superseded**
  (decision 7).
- **Task 143** is **kept** as written: a close by any route still archives.
  What changes is that a close in the tracker is no longer a route
  (decision 2), so 143's Jira scenario (gate scenario 7) is rewritten.

## Tasks

All seven land in one pull request (decision 17).

- [x] **172.1** This document, its index row, and the dated §5.6 / §12.3
  amendments to [the spec](../spec.md) stating the new model. *Done
  2026-12-11:* a task 172 note heads §5.6 and supersedes in place every
  passage on mirroring, write-back, the outbox, Jira transitions and
  `mapping`, `moved`/`missing`, the comment pass and the issue grants; §3
  gains row 41 (rows 36, 38 and 39 amended), and §5.1, §5.7, §12.3, §12.4,
  §13.2 (the refresh and dismiss routes, the DTO's `source.note`,
  `remote_status` and `status: unbound`, the dropped `commentable`, `sync`
  and write counts), §13.3 (`issue.upstream_changed`), §13.4
  (`issue_refresh`, `issue_upstream_dismiss`), §14 (migration 0075), §15
  (view 13's `P`, `u` and `upstream` fact), §16 and §18 carry dated notes.
- [x] **172.2** Remove write-back: the issue outbox and its drain, the Jira
  write half's use for issues (`Transitions`, `DoTransition`, `AddComment`
  callers), `jiramap`'s transition chooser, GitHub issue close/reopen/comment
  writes, the `forge_write_needs_human` refusal for issues, and the
  `issue_mirrored` lock. Pull-request writes stay. ✓ 2026-12-11 — the outbox, its
  drain and `jiramap`'s chooser are deleted; `internal/github` loses
  `SetIssueState`, `CreateIssueComment` and the repository-wide comment
  listing.
- [x] **172.3** Snapshot import: the poll still imports new open issues
  (decision 5); an already-imported issue's local fields, state and thread
  are never changed by a pass. Moved issues have their key and URL followed
  silently (decision 7). ✓ 2026-12-11 — `store.UpsertRemoteIssue`; the open-set sweep
  never deletes or marks.
- [x] **172.4** Upstream notes: the pass compares an imported issue's
  upstream state and content against what it last saw, records a note
  (closed upstream with the raw status and resolution, reopened upstream,
  changed upstream since import), raises the issue's `!` attention, and emits
  `issue.upstream_changed`, matchable by triggers. Dismiss, re-pull and a
  local close or reopen clear it (decisions 2, 6, 8, 9). ✓ 2026-12-11 — the
  `upstream_changed` trigger action, opt-in, `by: sync`.
- [x] **172.5** Re-pull: `vincent issue refresh`, an API endpoint, an MCP
  tool and a TUI key on the issue. Overwrites title, body and labels after a
  confirmation, appends unseen upstream comments, keeps local comments, never
  touches state (decisions 10, 11). A rebind leaves uncovered issues
  "source unbound" (decision 14). ✓ 2026-12-11 — `POST /v1/issues/{id}/refresh` and
  `/upstream/dismiss`, `issue_refresh` and `issue_upstream_dismiss`, the
  TUI's `P` and `u`, `vincent issue refresh` and `dismiss`.
- [x] **172.6** Upgrade: an append-only migration that drops unsent and
  failed issue writes, clears the sync conflict flags, and keeps every
  issue's current content and state as its snapshot; the Jira binding's
  `mapping` and the `issue.close`/`issue.comment` grants accepted, ignored
  and warned about for one release (decisions 15, 16). ✓ 2026-12-11 —
  migration 0075.
- [x] **172.7** Documentation, skills and gates: `guides/jira.md`,
  `guides/issues.md`, `guides/handoff.md`, `guides/triggers.md`, the API,
  CLI and configuration references, the security model, `features.md`;
  `skills/vincent-triggers/` and `update-triggers`' checklist for the new
  event; the gates that asserted write-back or mirroring (`130`, `134`,
  `137`, `142`, `143`) rewritten to assert independence. The changelog entry
  marks this a breaking change. *Documentation done 2026-12-11:* the
  user-facing pages — `features.md`, `faq.md`, `privacy.md`,
  `security-model.md`, the docs index, `getting-started/concepts.md`, the
  Jira, issues, handoff, triggers, MCP, TUI and troubleshooting guides, and
  the API, CLI, configuration and workflow-schema references — describe
  independent imported issues, the upstream note, re-pull and dismiss, the
  deprecated `mapping`/`--jira-mapping` and the retired grants; the example
  triggers under `docs/examples/triggers/` no longer grant `issue.close` or
  `issue.comment`. ✓ 2026-12-11 — the gates `130`, `137`, `142` and `143`
  (and their records under `docs/gates/`) now assert independence and pass
  end to end on macOS; `134` asserted no write-back and is unchanged; the
  `examples/*.yaml` headers, both skills (versions bumped) and the
  screenshot seed are updated. Re-capturing `tui-issue*.png` is left to the
  pre-release `scripts/screenshots.sh` run, and the changelog entry to the
  release curation (below).

## Release notes

`CHANGELOG.md` is written by Release Please and curated at release, so the
breaking-change entry for this task is recorded here for that curation and
for the pull request body:

> **Breaking: imported issues are no longer written back.** An issue
> imported from GitHub or Jira is now a snapshot that lives its own
> lifecycle in vincent: closing, reopening, editing or commenting on it —
> by a person, an agent or a handoff — never reaches its tracker, and a
> change on the tracker raises an upstream note (the `!` badge, an
> `upstream` line, `issue.upstream_changed`, the trigger action
> `upstream_changed`) instead of changing the issue. `vincent issue refresh`
> (`P` in the TUI, `POST /v1/issues/{id}/refresh`, MCP `issue_refresh`)
> takes the tracker's title, description, labels and new comments back;
> `vincent issue dismiss` (`u`) clears the note. On upgrade, any close,
> reopen or comment still queued for a tracker — pending or failed — is
> dropped and never sent, and every imported issue's current content
> becomes its snapshot. A tracker close no longer resolves a waiting
> handoff item nor starts the auto-archive. The Jira binding's `mapping`
> (`--jira-mapping`) and the handoff grants `issue.close` and
> `issue.comment` are deprecated: accepted, ignored and logged for one
> release, then refused. `issue_mirrored` and the issue-sync write counts
> are gone, and `moved`/`missing` remotes are live again.

## Decisions

Taken 2026-12-11 by the author.

1. **An imported issue is independent once imported.** Nothing vincent does
   to it — a close, a reopen, a lane move to `done`, a comment — reaches the
   tracker. *Beaten:* stopping only vincent → tracker writes while keeping
   tracker → vincent state (one-way sync), and full independence with no
   signal at all.
2. **The tracker never changes the issue's state either; it leaves a note.**
   A close or reopen upstream is recorded as an upstream note on the issue,
   not applied. Silently working a ticket cancelled upstream is the risk this
   guards against. Since a tracker close no longer closes the vincent issue,
   it no longer auto-archives (task 143 is unchanged; the route is gone).
3. **Content is a snapshot, editable locally.** Title, body, labels and the
   thread are copied at import and are then the issue's own; `issue_mirrored`
   is removed. *Beaten:* keep mirroring with only state decoupled (half a
   decoupling), and per-field "refresh until edited locally" (needs
   per-field provenance — the heavy binding this task removes), and a pure
   snapshot with no way back (decision 10 keeps one).
4. **Nothing writes to a tracker's issues.** The issue outbox, Jira
   transitions and their mapping, the conflict states and the handoff
   `issue.close`/`issue.comment` grants are removed. Pull-request writes
   (open, merge, close, reopen, comment, re-run) are unaffected.
   *Beaten:* keeping the grants as the one write path, an explicit "close
   upstream too" action, and both. Any of these can return later as a
   feature of its own; none survives as residue of the sync.
5. **The poll keeps importing new issues.** New open issues still arrive on
   `github`/`jira` poll intervals, under the same JQL and bound projects, so
   triggers on new issues keep working; each is independent once imported.
   *Beaten:* on-demand import only, and poll plus single-issue import (the
   latter may come later).
6. **The poll watches state and "changed since import".** A note says the
   issue closed upstream (with the raw status and resolution text), reopened
   upstream, or that its content changed upstream since import or the last
   re-pull. *Beaten:* state only, and notes for moved and gone issues too.
7. **Moved issues are followed silently; missing ones say nothing until
   asked.** A Jira issue moved to another bound project has its stored key and
   URL updated so watching and re-pull keep working. An issue the pass cannot
   read raises no note; a re-pull of it fails with "no longer readable
   upstream". The `moved` and `missing` states go.
8. **A note raises the issue's `!` attention.** It is cleared by an explicit
   dismiss, by a re-pull, or by a local close or reopen; a later upstream
   change raises it again. *Beaten:* a quiet note replaced by the next one,
   and a badge only a dismiss clears.
9. **A note is an event: `issue.upstream_changed`**, carrying the upstream
   state, matchable by an `issues` trigger. Any automation on it is one the
   user writes and arms. *Beaten:* UI-only notes.
10. **Re-pull overwrites fields and merges the thread.** Title, body and
    labels are replaced with upstream's after a confirmation; upstream
    comments not seen yet are appended; local comments stay; state is never
    touched. *Beaten:* wholesale replacement of the upstream thread, and a
    per-field picker.
11. **Re-pull is offered everywhere, agents included**: a TUI key on the
    issue, `vincent issue refresh`, an API endpoint and an MCP tool. It only
    reads upstream and writes locally. *Beaten:* human-only.
12. **`Closes #N` stays in the pull-request form's prefilled body.** It is
    GitHub's own behaviour, visible and editable in the form, and the person
    sends it. *Beaten:* `Refs #N`, and no reference.
13. **Agents treat an imported issue as a local one.** With nothing reaching
    a tracker, `forge_write_needs_human` has nothing to protect for issues;
    the rules for local issues apply. *Beaten:* keeping the refusal as
    policy.
14. **A rebind stops watching, it does not detach.** Issues the new binding
    does not cover stay as they are and read "source unbound": no notes, no
    re-pull. Binding back resumes watching them, with no duplicates.
    *Beaten:* detaching them for good into plain local issues.
15. **Upgrade drops unsent writes and freezes.** A migration discards pending
    and failed issue writes (the release notes say so), clears the sync
    flags, and keeps each issue's current content and state as its snapshot.
    *Beaten:* flushing pending writes once before freezing, and re-pulling
    every issue once.
16. **Removed knobs are tolerated for one release, then refused.** A Jira
    binding's `mapping` on `POST`/`PATCH /v1/projects`, and the
    `issue.close`/`issue.comment` grants in handoffs and trigger files, are
    accepted, ignored and warned about (`vincent trigger validate` flags
    them) for one release, then refused. Notes show Jira's raw status and
    resolution text, so the resolution sets have no remaining use.
    *Beaten:* refusing immediately, and keeping the resolution sets to word
    notes in vincent's vocabulary.
17. **One task, one pull request.** *Beaten:* the same task shipped as three
    phased pull requests.
18. **Replace, not a setting.** Decoupled is the only behaviour; the change
    is recorded as breaking in the changelog. *Beaten:* a setting defaulting
    to either side, which would double the surface this task shrinks.
