# Engineering work records

These are maintainer planning and decision records, not the product
documentation. If you want to install or use vincent, start with the
[feature tour](../features.md) or [documentation home](../README.md).

One document is kept per substantial piece of work, numbered in the order it
was opened and carrying both its task list and the decisions behind it.
Completed records stay in place so pull requests and code comments retain stable
citations. Current user-visible behavior belongs in the user documentation;
the living engineering specification records implementation contracts.

## Index

| ID | Work | Status |
|---|---|---|
| [001](001-configurable-branch-names.md) | Configurable branch names | ✅ done (11/11) |
| [002](002-homebrew-tap.md) | Homebrew tap for macOS | ✅ done (6/6) |
| [003](003-usage-limit-classification.md) | Classify agent usage limits and auth expiry | ✅ done (7/7) |
| [004](004-go-toolchain-pin.md) | Pin the Go toolchain and automate its patch bumps | ⚠ blocked on the owner (5/6) |
| [005](005-orphaned-worktree-gc.md) | Reclaim orphaned worktrees: `vincent gc` and a startup reconcile | ✅ done (8/8) |
| [006](006-vincent-doctor.md) | `vincent doctor` — one diagnostic report | ✅ done (8/8) |
| [007](007-release-please.md) | Release Please automation | ✅ done (6/6) |
| [008](008-archive-branch-cleanup.md) | Archive cleanup: delete a branch with no commits past its base | ✅ done (7/7) |
| [009](009-configurable-tasks-view.md) | A configurable tasks view, grouped by project then workflow | ✅ done (6/6) |
| [010](010-workflow-platform-restrictions.md) | Restricting a workflow to platforms (`platforms:`) | ✅ done (6/6) |
| [011](011-bulk-task-selection.md) | Selecting several tasks for one action | ✅ done (5/5) |
| [012](012-diff-view-file-grouping.md) | A diff tab grouped by file, folded shut | ✅ done (5/5) |
| [013](013-interactive-workflow-agent-gating.md) | Gating workflows that require mid-run interaction | ✅ done (8/8) |
| [014](014-workflow-fan-out.md) | Parallel steps and workflow fan-out | ✅ done (14/14) |
| [015](015-conditional-steps.md) | Conditions between steps (`if:`, `type: condition`) | ✅ done (10/10) |
| [016](016-workflow-loops.md) | Loops in workflows (`type: loop`, `type: break`) | ✅ done (10/10) |
| [017](017-workflow-visualization.md) | Workflow visualization in the TUI | ⚠ verification blocked (8/9) |
| [018](018-control-flow-review.md) | Control-flow review: four correctness fixes | ✅ done (9/9) |
| [019](019-workflow-includes.md) | Including one workflow in another (`type: include`) | ✅ done (10/10) |
| [020](020-guided-takeover-layouts.md) | Guided takeover layouts for task, project, and workflow views | ✅ done (7/7) |
| [021](021-package-distribution-channels.md) | WinGet, Scoop, mise, deb, and rpm distribution | ⚠ verification blocked (6/7) |
| [022](022-workflow-fields.md) | Workflow-declared task fields | ⚠ verification blocked (6/7) |
| [023](023-vincent-workflow-authoring-skill.md) | Portable, cost-aware vincent workflow authoring skill | ✅ done (10/10) |
| [024](024-create-workflow-builtin.md) | `create-workflow`, a built-in that writes workflows | ✅ done (7/7) |
| [025](025-ad-hoc-repair-agent.md) | An ad-hoc repair agent for a blocked step | ✅ done (8/8) |
| [026](026-agent-quota-visibility.md) | Reporting each agent's usage-quota state in the daemon and TUI | ✅ done (7/7) |
| [027](027-follow-up-runs.md) | Follow-up runs on a done or aborted task | ✅ done (10/10) |
| [028](028-retry-backoff.md) | `retry_backoff`: pacing step retries through task 003's admission hold | ✅ done (5/5) |
| [029](029-database-size-reporting.md) | Reporting the database's footprint, row counts and retention span | ✅ done (6/6) |
| [030](030-daemon-backup-and-restore.md) | `vincent daemon backup` / `restore` | ✅ done (6/6) |
| [031](031-native-process-identity.md) | Exact native process identity for the §12.4 PID-reuse guard | ✅ done (5/5) |
| [032](032-macos-notarization.md) | macOS Developer ID signing and notarization | ✅ built, never activated (6/6, 032.7 dropped) |
| [033](033-task-cost-cap.md) | `max_task_cost_usd`: a per-task cost cap enforced at attempt boundaries | ✅ done (4/4) |
| [034](034-workflow-init.md) | `vincent workflow init`, a CLI on-ramp for authoring a workflow | ✅ done (5/5) |
| [035](035-github-issue-selection.md) | Select a GitHub issue when creating a task | ✅ done (12/12) |
| [036](036-step-status-message.md) | A step-authored status message, live and terminal | ✅ done (7/7) |
| [037](037-update-workflows-builtin.md) | `update-workflows`, a built-in that maintains the ones you have | ✅ done (5/5) |
| [038](038-release-signing-posture.md) | Release signing posture for an MIT project | ⚠ blocked on the owner (1/7) |
| [039](039-unsigned-releases-by-default.md) | A missing certificate must not destroy a release | ⚠ verification blocked (6/7) |
| [040](040-api-idempotency-keys.md) | Idempotency keys for `POST /v1/tasks` | ✅ done (7/7) |
| [041](041-adapter-compatibility-health.md) | Adapter version compatibility and protocol health | ✅ done (5/5) |
| [042](042-gosec-static-analysis.md) | gosec in the normal static-analysis gate, with reviewed suppressions | ✅ done (5/5) |
| [043](043-workflow-origin.md) | Persisting where a task's workflow definition came from | ✅ done (6/6) |
| [044](044-workflow-render-preview.md) | `vincent workflow render` — a template dry run | ✅ done (6/6) |
| [045](045-cli-task-fields-file.md) | Task fields from a file or stdin in `vincent task add` | ✅ done (4/4) |
| [046](046-notify-hook.md) | A notify hook: letting the daemon signal a human outside the TUI | ✅ done (6/6) |
| [047](047-cli-logs-and-transcripts.md) | `vincent daemon logs` and `vincent task transcript` | ✅ done (5/5) |
| [048](048-cli-human-actions.md) | A command line for every §6 human action | ✅ done (6/6) |
| [049](049-full-screen-task-workspace.md) | Board-only home and full-screen task workspace | ✅ done (8/8) |
| [050](050-board-column-widths-and-wrapping.md) | Cap the board TITLE column and wrap overflowing cells | ✅ done (2/2) |
| [051](051-live-workflow-graph-tab.md) | Live workflow graph tab on the task workspace | ✅ done (5/5) |
| [052](052-github-pull-requests.md) | List a GitHub project's open pull requests and link them to board tasks | ✅ done (7/7) |
| [053](053-workflow-step-detail.md) | A full step-detail modal in the workflow graph | ⚠ verification blocked (4/5) |
| [054](054-collapsible-board-groups.md) | Collapsible groups on the task board | ✅ done (1/1) |
| [055](055-release-check-and-self-update.md) | Check for a newer release, and offer an in-place update | ✅ done (2/2) |
| [056](056-fetch-base-branch.md) | Fetch the base branch before creating a task worktree | ✅ done (1/1) |
| [057](057-daemon-mcp-server.md) | Serve MCP from the daemon so agents can drive vincent directly | ✅ done (9/9) |
| [058](058-enum-task-fields.md) | Enum task fields: workflow-declared value sets, selectable in New task | ✅ done (1/1) |
| [059](059-popup-task-details-tab.md) | A task-details tab inside the answer, repair and follow-up popups | ✅ done (5/5) |
| [060](060-daemon-configuration-editing.md) | Edit the daemon configuration from the TUI | ✅ done (8/8) |
| [061](061-container-step-execution.md) | Run a task's steps inside a container: the exec seam | ✅ done (1/1) |
| [062](062-agent-steps-in-containers.md) | Agent steps inside the task's container | ✅ done (2/2) |
| [063](063-free-chat.md) | Free chat: conversational agent sessions beside tasks | ✅ done (3/3) |
| [064](064-task-from-pull-request.md) | Create a task from a pull request, on the PR's head branch | ✅ done (9/9) |
| [065](065-workflow-editor-in-the-tui.md) | A workflow editor in the TUI: create, edit and fork through structured forms | ✅ done (13/13) |
| [066](066-claude-stream-json-surface.md) | Surface more of claude's stream-json in the output view | 🔄 in progress (4/5) |
| [067](067-chats-in-the-tui.md) | A chats view in the TUI: a chats board beside the task board | ✅ done (1/1) |
| [068](068-pull-request-tab.md) | Pull request tab on the task workspace, with checks and PR actions | ✅ done (5/5) |
| [069](069-open-a-pull-request-from-vincent.md) | Open a pull request from vincent itself | ✅ done (8/8) |
| [070](070-codex-stream-surface.md) | Extend codex output parsing to the full exec event schema, and support thread resume | ✅ done (5/5) |
| [071](071-chat-workspace-verbosity.md) | The chat workspace renders through the output pane at a shared verbosity level | ✅ done (1/1) |
| [072](072-codex-and-cursor-in-chat.md) | Chats on codex and cursor | ✅ done (1/1) |
| [073](073-assistant-markdown-in-output.md) | Assistant Markdown in the output pane | ✅ done (1/1) |
| [074](074-chat-handoff.md) | Hand off a chat's worktree and branch to a task | ✅ done (1/1) |
| [075](075-rich-markdown-blocks.md) | Tables, links and code blocks in the output pane | ✅ done (1/1) |
| [076](076-reader-actions-on-assistant-markdown.md) | Rendered/raw toggle and copy actions for assistant Markdown | ✅ done (1/1) |
| [077](077-stable-assistant-markdown-while-streaming.md) | Consecutive assistant records as one Markdown document, with identities, a paused anchor and a render memo | ✅ done (1/1) |
| [078](078-chat-workspace-mouse-wheel.md) | The mouse wheel scrolls the chat conversation, with the footer clip and the task popup's wheel gate fixed alongside | ✅ done (1/1) |
| [079](079-terminal-chats-leave-the-board.md) | Terminal chats leave the chats board: an `archived` filter, a stopped clock and a truthful archive refusal | ✅ done (1/1) |
| [080](080-fan-out-dag.md) | `needs:` between fan-out lanes, a round scheduler derived from the graph, and lanes derived from an earlier step's output | ✅ done (2/2) |
| [081](081-eager-fan-out-scheduling.md) | `schedule: eager` on a `fan_out` step: a lane starts when its own `needs:` merge, woken by a settled-child watermark | ✅ done (1/1) |
| [082](082-reported-agent-quota.md) | The real usage quota codex's app-server and Claude Code's status line now report, merged over the observed window on `GET /v1/agents` | ✅ done (1/1) |
| [083](083-loop-legibility.md) | A loop's real extent and running body step on the rollup, and openable iteration/round tiers in the timeline that never lose the cursor | ✅ done (1/1) |
| [084](084-fan-out-observability.md) | Make a fan-out run observable: lanes as expandable board rows, `l`/`U`/`esc` through the workspace, `?by=lane` diff attribution, and the lane DAG drawn | ✅ done (5/5) |
| [085](085-chat-workspace-ux.md) | A fourth output level, `quiet`, below `compact`; the chat's user turn as a right-aligned bubble; the composer inside a titled border | ✅ done (1/1) |
| [086](086-editor-and-graph-misreport.md) | Make the workflow editor's value column a schema-keyed table with a coverage test, carry `lane:`/`max_lanes:` through to the client, and draw a fan-out derived from a lane template | ✅ done (2/2) |
| [087](087-editor-cannot-write.md) | Give the workflow editor a multi-line pane, descents into every block, `a`/`d`/`K`/`J` structural edits and pickers for the closed sets | ✅ done (4/4) |
| [088](088-step-details-tab.md) | Record what each attempt was *given* — the rendered prompt, script, `check:`, `if:` and `for_each` list, plus the §8.6 provenance, the permission mode, the timeouts, the shell and the working directory — and read it back on a Step Details tab bound to `6`, moving Pull Request to `7` | ✅ done (3/3) |
| [089](089-in-progress-indicator.md) | One animated in-progress indicator — a braille frame and an elapsed clock — for the chat workspace, the chats board, the task workspace's output pane and `vincent chat send` | ✅ done (1/1) |
| [090](090-cascading-fan-out-retry.md) | One `retry` on a fan-out parent parked in `awaiting_children` re-admits every blocked descendant, without writing the parent's own row | ✅ done (5/5) |
| [091](091-usage-limit-auto-continue.md) | `usage_limit_auto_continue`: whether a recognized quota stop waits the window out or blocks for a human | ✅ done (5/5) |
| [092](092-archived-boards-and-delete.md) | Archived boards for tasks and chats, with a permanent delete of an archived row | ✅ done (7/7) |
| [093](093-tui-key-vocabulary.md) | A key vocabulary for the TUI, one operation to one key, enforced by the binding registry | ✅ done (6/6) |
| [094](094-footer-width-and-hidden-keys.md) | The footer fills its width, and a `+N` says how many keys it is hiding | ✅ done (5/5) |
| [095](095-published-skill-installation.md) | Report whether vincent's published skills are installed, and install them | ✅ done (10/10) |
| [096](096-event-triggers.md) | Event triggers: starting vincent work from GitHub, Jira, Trello and CI systems | ✅ done (6/6) |
| [097](097-workflow-graph-run-colours.md) | Color the task Workflow tab graph by run state | ✅ done (4/4) |
| [098](098-trigger-authoring-skill-and-builtins.md) | The `vincent-triggers` skill and the `create-trigger` and `update-triggers` built-ins | ✅ done (6/6) |
| [099](099-fresh-base-fast-forward.md) | Fresh base: fast-forward the local base branch and show what a task started from | ✅ done (6/6) |
| [100](100-cli-task-diff.md) | `vincent task diff`, with per-lane attribution | ✅ done (4/4) |
| [101](101-cli-holds-and-step-inputs.md) | Show admission holds and recorded step inputs in `vincent task show` | ✅ done (4/4) |
| [102](102-cli-pull-request-link-and-checks.md) | `vincent github pr link`, `unlink`, `show` and `checks` | ✅ done (3/3) |
| [103](103-cli-chat-transcript.md) | `vincent chat transcript`: read and follow a chat turn's transcript | ✅ done (4/4) |
| [104](104-cli-agents.md) | `vincent agents`: login state, build verdict and quota from the command line | ✅ done (4/4) |
| [105](105-cli-project-edit.md) | `vincent project edit`: change a registered project's settings from the command line | ✅ done (4/4) |
| [106](106-adapter-wide-usage-limit-hold.md) | Hold every task on an adapter once one of them hits its usage limit | ✅ done (5/5) |
| [107](107-claude-auth-probe.md) | Probe claude's login state with `claude auth status` | ✅ done (5/5) |
| [108](108-cursor-stream-surface.md) | Read cursor's run header and result metadata | ✅ done (4/4) |
| [109](109-claude-subagent-nesting.md) | Render claude subagent runs nested in the output pane and the transcript commands | 🔄 in progress (4/5) |
| [110](110-claude-edit-deltas.md) | Show edit deltas in claude tool results | 🔄 in progress (4/5) |
| [111](111-osc-8-hyperlinks.md) | Opt-in OSC 8 hyperlinks in the output pane | ✅ done (4/4) |
| [112](112-link-picker.md) | Open and copy links from assistant Markdown | ✅ done (3/3) |
| [113](113-control-flow-examples.md) | Example workflows that show control flow | ✅ done (4/4) |
| [114](114-help-in-text-fields-and-list-wheel.md) | Help while a text field has the keyboard, and the wheel on the list boards | ✅ done (4/4) |
| [115](115-scheduled-daemon-backups.md) | Scheduled daemon backups with retention | ✅ done (6/6) |
| [116](116-tree-cost-cap.md) | `max_tree_cost_usd`: a cost cap across a whole fan-out tree | ✅ done (6/6) |
| [117](117-single-task-import.md) | `vincent task import`: restore one archived task from a backup | ✅ done (6/6) |
| [118](118-user-configurable-tui-keymap.md) | A user-configurable TUI keymap: `tui.keys` rebinds an operation on every surface, held to §15's three clauses | ✅ done (6/6) |
| [119](119-chat-on-a-step.md) | Chat on a stopped task: a conversation in the task's own worktree, locking the task while it is open | ✅ done (10/10) |
| [120](120-docs-site-search-and-heading-links.md) | A searchable documentation site, with copyable heading links | ✅ done (6/6) |
| [121](121-scheduled-triggers.md) | Scheduled triggers: a `type: schedule` source with cron and interval semantics | ✅ done (1/1) |
| [122](122-trigger-overrun-handling.md) | `overrun:` and `concurrency_key:`: what a trigger does when its own previous work is still running | ✅ done (7/7) |
| [123](123-update-global-workflows.md) | `update-workflows` with `global: true`: update the global workflows through an approved proposal | ✅ done (6/6) |
| [124](124-chat-agent-skills.md) | Chat skills: see the skills a chat's agent loads, and invoke one from a message | 🔄 in progress (20/21) |
| [125](125-run-on-an-existing-branch.md) | Run a task or chat on an existing branch, in the main checkout when that branch is already checked out | ✅ done (9/9) |
| [126](126-file-mentions.md) | File mentions in the chat composer: an `@` picker, and what each agent CLI does with a mention | 🔄 in progress (12/13) |
| [127](127-reason-catalogue.md) | A plain-language catalogue of task and step reasons: a title, a meaning, the actions and a docs anchor for each | ✅ done (1/1) |
| [128](128-keymap-upgrade-tolerance.md) | Keep the daemon starting when an upgrade retires a key operation or adds a default key a user already bound | ✅ done (1/1) |
| [129](129-tui-monitoring-redesign.md) | The TUI answers what is happening, why it failed and what it delivered, one step from the board | 🔄 in progress (18/19) |
| [130](130-issues-pillar.md) | The issues pillar: vincent-owned issues per project, tasks created from them, GitHub import and state sync | ✅ done (18/18) |
| [131](131-versioned-pages-site.md) | A versioned documentation site: latest release by default, older releases and `dev` selectable | ⚠ verification blocked (5/6) |
| [132](132-project-as-root.md) | Project as root: the TUI scoped to one selected project, with a project overview as the only multi-project view | 🔄 in progress (17/18) |
| [133](133-background-work-across-a-result.md) | Background work across a result: keep the claude run open until the work it started finishes | ✅ done (2/2) |
| [134](134-issues-ux.md) | Issues UX: a four-lane issues board and one main worktree per issue, with manual or agentic merge-back | ✅ done (19/19) |
| [135](135-tui-wrap-and-scroll.md) | TUI wrap and scroll: one wrap helper, one scrolling pane, and the wrap-or-truncate convention, screen by screen | 🔄 in progress (8/10) |
| [136](136-tui-main-tabs.md) | Main tabs in the TUI: Issues, Tasks and Chats behind one `tab` key, set by `tui.tabs` | ✅ done (4/4) |
| [137](137-handoff-pillar.md) | The handoff pillar: deliveries, handoffs that claim `hand_off` issues and record each outcome, and human-given grants for automated forge writes | ✅ done (15/15) |
| [138](138-copilot-adapter.md) | GitHub Copilot CLI as a fourth agent adapter, pinned to captured fixtures of one build | ✅ done (17/17) |
| [139](139-privacy-policy.md) | A published privacy policy, and `PrivacyUrl` in the WinGet manifest | 🔄 in progress (3/4) |
| [140](140-chat-on-an-issue.md) | A chat on an issue: it holds the issue's main worktree, moves it to in progress, and hands off into a main task | ✅ done (11/11) |
| [141](141-copilot-acp.md) | Investigating `copilot --acp` for mid-run input and skill listing: listing no, input not yet | ✅ done (6/6) |
| [142](142-jira-issue-sync.md) | Jira issue sync: Jira Cloud issues in a project's issue set, at parity with GitHub issue sync | 🔄 in progress (21/22) |
| [143](143-auto-archive-on-issue-close.md) | Auto-archive a closed issue's tasks | ✅ done (6/6) |
| [144](144-issue-work-tab.md) | An `Issue \| Work` tab strip on the issue detail, listing every task and chat of the issue | ✅ done (1/1) |
| [145](145-issue-lane-move.md) | Moving an issue between lanes from the TUI: `m` runs the action the picked lane is derived from | ✅ done (1/1) |
| [146](146-jira-several-projects.md) | Several Jira projects in one binding, each with its own optional JQL | ✅ done (1/1) |
| [147](147-update-to-master.md) | `vincent update --master`: install the newest master build, which CI builds and publishes on every push to master | ✅ done (1/1) |
| [148](148-board-group-by-issue.md) | The board grouped by vincent issue: an `issue` level for `tui.board.group_by`, `[issue]` the default | ✅ done (3/3) |
| [149](149-global-pause.md) | A global pause: `vincent daemon pause` / `continue`, the `Z` key, and the pause shown on every TUI screen | ✅ done (4/4) |
| [150](150-tui-redesign.md) | A ground-up redesign of the TUI: top tabs, an issues board of cards, and a chats workspace | ✅ done (11/11) |
| [151](151-nerd-font-install.md) | Installing the Nerd Font behind `tui.icons: nerd`: `vincent fonts` and `U` on the Daemon screen | ✅ done (3/3) |
| [152](152-settings-screen.md) | A Settings screen for everything in `config.yaml` | ✅ done (3/3) |
| [153](153-force-delete.md) | Force delete for tasks, chats and issues whose archive or delete fails on something vincent cannot resolve | ✅ done (5/5) |
| [154](154-chat-hides-unparsed-lines.md) | A chat hides the lines vincent cannot parse below verbose, instead of counting them between messages | ✅ done (1/1) |
| [155](155-archive-finished-tasks-after.md) | Archive a task that has sat finished for `archive_finished_tasks_after` (12h by default) | ✅ done (2/2) |
| [156](156-chat-message-queue.md) | Queue chat messages sent while a turn runs; steering gated on a claude capture | 🔄 in progress (3/5) |
| [157](157-chat-turn-usage-and-context-gauge.md) | Per-turn usage in a chat's turn headings, a context gauge, and `/compact` on claude | 🔄 in progress (3/4) |
| [158](158-chat-search.md) | Search every chat's title, prompts and answers, live and archived, and open a result on its turn | ✅ done (5/5) |
| [159](159-chat-export.md) | Export a chat as Markdown, HTML or JSON: `GET /v1/chats/{id}/export`, `vincent chat export`, the TUI's export form | ✅ done (4/4) |
| [160](160-chat-search-and-navigation.md) | Search inside a chat, jump between prompts, expand one tool call | 🔄 in progress (2/3) |
| [161](161-chat-first-message-and-rename.md) | Start a chat from its first message, rename chats, and choose the agent for a chat on a task or issue | ✅ done (6/6) |
| [162](162-chat-run-settings-between-turns.md) | Change a chat's model, effort and permission mode between turns: `PATCH /v1/chats/{id}`, per-turn overrides, `vincent chat set`, `alt+p` and `shift+tab` | ✅ done (6/6) |
| [163](163-chat-editor-and-markdown.md) | Write a chat message in `$EDITOR`, and open the conversation as Markdown | 🔄 in progress (2/3) |
| [164](164-chat-drafts-and-prompt-history.md) | Keep chat drafts and a stash in the daemon, recall earlier prompts with `↑`, and pick any prompt of the project with `alt+h` | 🔄 in progress (5/6) |
| [165](165-chat-attention.md) | Notify on chats (`notify.chat_on`), mark unread chats, count waiting chats as attention, and switch chats with `alt+n`/`alt+shift+n`/`alt+1`…`alt+9` | 🔄 in progress (5/6) |
| [166](166-chat-object-mentions.md) | Mention issues, tasks and pull requests in a chat, and file line ranges | 🔄 in progress (3/6) |
| [167](167-chat-checkpoint-rewind-fork.md) | Checkpoint a chat's worktree every turn, with rewind and fork | 🔄 in progress (9/10) |
| [168](168-task-workspace-redesign.md) | Task workspace redesign: steps rail, plain tabs, Output feed, Diff and Overview | ✅ done (9/9) |
| [169](169-chat-diff-and-hunk-review.md) | A diff pane in the chat with per-hunk accept and reject | 🔄 in progress (9/11) |
| [170](170-chat-polish.md) | Chat polish: question-card digits, `tui.chat.status_line`, shell passthrough (`alt+x`), image paste and a vim composer | 🔄 in progress (6/8) |
| [171](171-chat-ask-another-agent-and-compare.md) | Ask another agent: fork a chat onto a different agent with an editable turn-0 context, and compare two answers | ✅ done (7/7) |
| [172](172-independent-imported-issues.md) | Imported issues live their own lifecycle: no write-back, a snapshot with re-pull, upstream notes | ✅ done (7/7) |
| [173](173-chat-quick-copy-and-selection.md) | Quick copy in the chat and task output: block labels, `alt+y`, code to the shell prompt; drag selection that stays in its pane | ✅ done (5/5) |
| [174](174-mac-option-shortcuts.md) | Option shortcuts on a Mac without terminal setup: the kitty full keyboard mode, `tui.option_shortcuts`, `⌥` key names, a note naming the terminal in use | ✅ done (5/5) |
| [175](175-chat-running-work.md) | What a chat is running: subagents and commands above the composer (`alt+j`), their details, stopping one background task | ✅ done (6/6) |
| [176](176-unlimited-chat-timeouts.md) | No time limits on a chat by default: the `chat:` block, apart from `defaults:` | ✅ done (3/3) |
| [177](177-unlimited-step-timeouts.md) | No time limits on a workflow step by default: `defaults:` takes `unlimited` | ✅ done (3/3) |

## How to add and update a task document

- **Filename:** `NNN-kebab-case-title.md`, taking the next free number. The
  number is the citable identity: a PR says "closes 001.4", which is unambiguous
  in a way "closes T4" is not.
- **Task IDs** inside a document are `NNN.n` — `001.1`, `001.2` — numbered in
  dependency order. A task with a non-obvious dependency carries an explicit
  `Depends:` tag.
- **Statuses:** `- [ ]` not started · `- [~]` in progress · `- [x]` done (append
  `✓ YYYY-MM-DD`) · `- [!]` blocked (append a one-line reason).
- Mark a task `[~]` **before** starting it. Mark it `[x]` only when every
  done-criterion is verified — tests actually run, not assumed.
- **Update the index row in the same edit** as any status change.
- **Never delete a task.** Descoped: strike it through (`~~001.4~~`) with a dated
  note. Newly discovered work: append with the next free ID.
- **Decisions go in the document, dated, with the alternative they beat.** This
  is the part that earns its keep later. A recorded decision remains binding
  until it is explicitly superseded with the new reasoning.
- **Finished documents stay put.** Status lives in the markers and the index, so
  there is no "done" folder to move things to and no link to break.
- No time estimates are tracked — only status.

## What belongs here, and what does not

A task document is for work big enough that the *reasoning* needs to outlive the
pull request — a feature, a migration, a design change with trade-offs someone
will question in six months. A one-line fix does not need one; its commit
message is the record.

Behaviour changes land in [the spec](../spec.md) as dated in-place amendments, in
the same pull request as the code that makes them true — never ahead of it, or
the spec describes a system that does not exist yet.
