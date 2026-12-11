---
title: Jira issue sync
---

# Jira issue sync

A vincent project can take its issues from one or more Jira Cloud projects
instead of GitHub. Bound to a Jira site, the daemon imports those projects' open issues
into vincent's own [issues](issues.md) and keeps watching them on a timer.
An imported issue is a snapshot that lives its own life in vincent: it has a
lane, starts tasks, can be handed off, edited, closed and commented on — and
**vincent never writes anything to Jira**. When the ticket changes in Jira,
the issue gets an [upstream note](issues.md#imported-issues) instead, and
you decide whether to take Jira's version in.

vincent speaks to Jira Cloud's REST API itself; there is no CLI to install.
Jira Data Center and Jira Server are not supported.

## Binding a project

A project's **issue source** is one setting, stored by the daemon: `derive`
(the default, which follows `origin` to GitHub or to nothing), `none`,
`github` or `jira`. A project has exactly one. Bind it with the
[issue-source flags](../reference/cli.md#issue-source-flags):

```sh
vincent project edit 1 --issue-source jira \
  --jira-site https://acme.atlassian.net --jira-project ENG
```

A binding can name any number of projects on its site, each with its own
optional JQL. Repeat `--jira-project`, giving a project's JQL after a colon:

```sh
vincent project edit 1 --issue-source jira \
  --jira-site https://acme.atlassian.net \
  --jira-project ENG --jira-project 'OPS:type = Bug'
```

The same binding is the `issue_source` object of
[`POST` and `PATCH /v1/projects`](../reference/api.md#issue-source), and the
**jira site** row and the **jira project** and **jql** rows of the TUI's
project form, one pair per project. **+ add a jira project** adds a pair, and
clearing a project's key and JQL removes it.

- **The site** is an absolute `https://` base URL with no path, user, query or
  fragment. `http://` is accepted only on `localhost`, a 127.0.0.0/8 address or
  `[::1]`.
- **The projects** are one or more Jira project keys on the site, such as
  `ENG`, up to 50. The site and the credential are shared by all of them.
- **Each project's JQL** is optional: one line, no `ORDER BY`. It narrows
  that project's issues only and never replaces the project, so
  `--jira-project 'ENG:labels = backend'` imports only `ENG`'s issues
  labelled `backend`, and leaves another bound project's issues alone. On a
  binding with one project, `--jira-jql` sets that project's JQL.

The binding lives in the daemon's database, never in a file in the
repository — see the [security model](../security-model.md#credentials) for
why.

Changing the provider, the site or the set of project keys is a **rebind**.
The previous source's imported issues are kept, marked `unbound` — no longer
watched, and not re-pullable — and the project's sync starts over. When only
the keys change, the issues of the projects still bound stay live: adding a
project imports it from scratch, and removing one marks only its issues
`unbound`. Changing only a JQL or the projects' order is not a rebind.
Binding back marks the kept issues live again. An issue moved in Jira from
one bound project to another stays live under its new key.

The `--jira-mapping` flag and the API's `mapping` field configured how
vincent wrote closes back to Jira. Nothing is written back any more, so both
are **deprecated**: they are accepted and ignored with a warning, and will be
removed in a later release.

## Credentials

vincent stores no Jira credential. The daemon reads two environment
variables, **by name**, on every request:

| Variable | Holds | Renamed by |
|---|---|---|
| `JIRA_USER` | The e-mail address of the Atlassian account | [`jira.user_env`](../reference/configuration.md#jira) |
| `JIRA_API_TOKEN` | An API token of that account | [`jira.token_env`](../reference/configuration.md#jira) |

`config.yaml` holds the variable names, never the values, and nothing about
the credential is written to the database or the log. The values are read per
request, but from the environment the daemon started with: a new token set
under [`environment.set`](../reference/configuration.md#environment) takes
effect on the next sync pass with no restart, while one exported in a shell
reaches the daemon only when it is restarted from that shell.

The variables must be set **in the daemon's environment**. One exported in
your shell is enough when that shell started the daemon. Under
[`vincent service install`](running-at-login.md), which does not inherit your
login shell, set them under
[`environment.set`](../reference/configuration.md#environment) in
`config.yaml` — an owner-only file, but the token is in it in plain text; the
[security model](../security-model.md#credentials) states the trade-off.

While either variable is unset, the project's sync reports `no_credential`
and imports nothing.

## Checking it

- [`vincent jira status --project ID`](../reference/cli.md#vincent-jira-status)
  checks one binding on demand: is the site reachable, is the credential
  accepted, and does each bound project exist and is it visible to the
  account — naming the first project that fails. It stores nothing and never syncs.
- [`vincent doctor`](../reference/cli.md#vincent-doctor)'s `JIRA` group shows
  the `jira.enabled` switch, whether the daemon sees each credential variable,
  one row per bound site and one per Jira project. It asks each distinct site
  one question, and only when probed — see
  [Troubleshooting](troubleshooting.md#jira) for why it never retries.
- [`vincent issue sync`](../reference/cli.md#vincent-issue-sync) shows the
  project's sync status and asks for a pass now; `S` on the TUI's issues list
  does the same.

## What syncs and how

The first pass imports the project's open issues, narrowed by the binding's
JQL. Each later pass, every
[`jira.poll_interval`](../reference/configuration.md#jira) (5 minutes by
default), reads what changed since the last one, closed issues included: a
new issue is imported, and one vincent already has is only **compared**.
If its status category, title, description or labels moved, the issue's
[upstream note](issues.md#imported-issues) is raised; the issue itself is
not changed.

![An issue imported from Jira in the TUI: MOB-7 with its labels, `source
MOB-7`, the description, the two public comments copied from Jira and marked
`· jira` — a third, restricted to a role, is not among them — and the Source
section with the Jira browse URL](../assets/tui-issue-jira.png)

- **Open or closed.** A Jira issue counts as closed if and only if its
  status is in Jira's *Done* category. Every other status — *To Do*,
  *In Progress*, *In Review*, any custom one — is open. That decides the
  state an issue is imported with, and what "closed upstream" means
  afterwards; Jira's in-progress statuses are not vincent lanes: an issue's
  [lane](issues.md) comes from the vincent work on it, not from its Jira
  status.
- **Jira's own words.** A close upstream is shown in Jira's terms, its
  status and resolution — `closed upstream (Done · Won't Do)` — and never
  mapped onto one of vincent's close reasons. When you close the issue here,
  you pick the reason.
- **Kind** is seeded from the Jira issue type on the import, and stays yours
  to change. **Priority** stays local and is never read from Jira.
- **Labels** are copied; one longer than vincent's label limit is dropped.
- **Body and comments** are converted from Jira's rendered HTML to Markdown.
  The thread is copied at import, and a [re-pull](issues.md#imported-issues)
  appends what was added in Jira since. A copied comment is marked `· jira`
  and read-only; you and your agents can add comments of your own, which stay
  in vincent.

## Nothing is written to Jira

vincent's Jira traffic is reads only. Closing, reopening, editing or
commenting on a Jira-imported issue — by you, by an agent, by a
[handoff](handoff.md) — changes vincent's copy and nothing else, so the
account behind `JIRA_API_TOKEN` needs only to **browse** the bound projects.
Move the ticket in Jira yourself when the work is done; pull-request
prefills still carry the issue key, so Jira's development panel can link
the work.

## Moved and missing issues

An issue moved to another Jira project is followed: its key and browse URL
are updated to the new ones, and nothing else is said. An issue vincent can
no longer read — deleted, no longer visible to the account, archived, or
outside the binding's JQL — is simply left as it is. vincent **never
deletes** a Jira-imported issue: the issue, its tasks and its thread stay. A
[re-pull](issues.md#imported-issues) of an issue Jira no longer shows fails
with `upstream_unreadable`.

## Restricted comments

A Jira comment restricted to a group or role is **never copied**, at import
or by a re-pull. A comment copied while it was public, and restricted in
Jira afterwards, keeps the body it had.

## Jira issues in workflows and triggers

A task created from a Jira issue gets:

- the title `PROJ-12 <title>`, and the body followed by a
  `Jira issue PROJ-12: <url>` line, all editable before the task exists;
- `.Issue.Source.Key` in templates, and `VINCENT_ISSUE_KEY` in the
  environment of command, check and agent steps, holding `PROJ-12`.

A Jira issue has no number: `.Issue.Number` is zero, `number` and
`source.number` are `null` in the `VINCENT_ISSUE_FILE` snapshot, and
`VINCENT_ISSUE_NUMBER` is not set. A workflow serving both trackers reads the
key. The `github_issue`, `assignee` and `milestone` prefill fields stay
GitHub-only. See [Writing workflows](workflows.md) for `.Issue`.

An [`issues` trigger](triggers.md#issues-watch-the-projects-issues) fires on
Jira-imported issues like any other, as `by: sync`. A Jira `labeled` or
Jira-imported issues like any other. The sync itself produces only two of
its actions: `opened`, when an issue is imported, and `upstream_changed`,
when an issue is closed, reopened or edited in Jira (opt in by naming it in
`on`). `closed`, `reopened`, `labeled` and `unlabeled` are changes made in
vincent; a move between two open Jira statuses is never an event. Both sync
events are untrusted, so an `issues` trigger that can match one must name
`allowed_actors`, which for a Jira issue are reporter display names (see
[Trust](triggers.md#issues-watch-the-projects-issues)).

Do not narrow the binding's JQL to a status to start work when an issue
reaches *Ready for Dev*. vincent stops watching an issue the binding's JQL
stops matching (see [Moved and missing issues](#moved-and-missing-issues)),
so the moment someone moves it on to *In Progress* its Jira close no longer
raises a note and it can no longer be re-pulled. Keep the binding's JQL on
something an issue keeps while it is worked on, such as a label, and start
Ready-for-Dev work with a
[poll-script trigger](triggers.md#a-jira-status-starts-work-unattended). A
poll-script trigger also fits a Jira project vincent does not sync, or JQL
beyond what the binding narrows to. There is no `type: jira`.

## Turning it off

- `jira.enabled: false` in `config.yaml` makes no Jira call at all.
- `jira.poll_interval: 0` stops the sync pass.
- `vincent project edit ID --issue-source none` (or `derive`) unbinds one
  project; its Jira issues are kept and marked `unbound`.

Either switch also refuses a re-pull, with `source_unavailable`.

## Troubleshooting

Every sync and re-pull reason, and what to do about it, is in
[Troubleshooting → Jira](troubleshooting.md#jira).
