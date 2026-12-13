package workflow

import (
	"fmt"
	"strings"
	"sync"

	"github.com/lezli01/vincent/skills"
)

// AdhocName is the workflow used when a task is created without naming one
// (spec §13.2: the `workflow` parameter is optional).
const AdhocName = "adhoc"

// AdhocIntro opens the ad-hoc prompt. It lives here so the built-in
// definition below and the M1 runner's prompt cannot drift apart.
const AdhocIntro = `You are running unattended in a dedicated git worktree created for this task; the current working directory is that worktree. Complete the task described below. Everything you change in the working tree (committed or not) will be reviewed by an engineer as a diff afterwards.`

// StatusInstruction is the standing request that an agent step narrate itself
// through `vincent status` (§5.6, task 036). The daemon deliberately appends
// no such instruction to a prompt, so an agent reports only because the
// workflow asked — which means every built-in that runs long enough for
// someone to wonder has to ask, and asks in one wording rather than three.
//
// It is spliced into a YAML block scalar, so it is indented by the consumer
// rather than carrying its own column.
const StatusInstruction = `Say what you are doing as you go. Before each significant phase of the work, run:

  vincent status "<one short line about what you are doing now>"

Keep it under ten words. If something fails or you get stuck, set it to what is
actually wrong — "3 tests red in internal/store", not "working on it". It is
free, it is what someone watching the board sees, and the last line you set
stays on the finished attempt.`

// AdhocSource is the built-in ad-hoc workflow: one agent step whose prompt
// embeds the task title and description. It is a real registry entry at the
// lowest precedence (phase 2 decision), so a file named `adhoc.yaml` in the
// global or project scope shadows it. max_retries is pinned to 0 — an
// ad-hoc run fails fast rather than paying for a second agent attempt.
//
// It is a var rather than a const because StatusInstruction is re-indented
// into it at init. Nothing may reassign it.
var AdhocSource = `# Built into vincent: the workflow used for tasks created without one
# (spec §5.3). Shadowed by a global or project workflow named "adhoc".
name: adhoc
description: Ad-hoc single-step agent task
defaults:
  agent: claude
steps:
  - id: run
    type: agent
    max_retries: 0
    prompt: |
      ` + AdhocIntro + `

      Task: {{.Task.Title}}

      {{.Task.Description}}

` + indentBlock(StatusInstruction) + `
`

// CreateWorkflowName is the built-in workflow that writes another workflow
// (task 024). Its deliverable is a registry file, not a change to the task's
// own worktree.
const CreateWorkflowName = "create-workflow"

// promptIndent is the column the `prompt: |` block scalar below sits at.
// Every line spliced into it carries this prefix.
const promptIndent = "      "

// createWorkflowHeader is everything before the embedded skill: the task
// framing, the destination the `global` field selects, and the standing
// corrections the skill cannot make for itself — it does not know which
// registry this run writes to, that its own references/ are absent, or what
// asking costs under a daemon (§7.4).
//
// The `global` field picks the destination registry (task 024 decision 1).
// False — its zero value, and what an omitted field renders as — resolves to
// `{{.Project.Path}}/.vincent/workflows`, which the template knows exactly
// because the destination is always the task's *own* project (decision 2).
// Only the global branch needs a lookup, and `vincent doctor` is the one
// command that prints the config dir without a running daemon.
//
// Both destinations are live registry directories rather than the task's
// worktree: the registry watches project repo roots, so a file written into a
// worktree would not be a workflow until the branch merged. max_retries is 0
// for the reason §8.4 gives for any step whose replay is not provably safe —
// a second attempt starts a fresh session that would find the first attempt's
// file already on disk.
//
// It is a var rather than a const for the same reason AdhocSource is:
// StatusInstruction is re-indented into it at init.
var createWorkflowHeader = `# Built into vincent: authors a new workflow and installs it in the global or
# project registry (task 024). Shadowed by a global or project workflow named
# "create-workflow".
#
# The design rules below the "How to design it" heading are
# skills/vincent-workflows/SKILL.md, embedded at build time (decision 7) —
# edit the skill, not this file.
name: create-workflow
description: Author a new workflow and install it in the global or project registry
defaults:
  agent: claude
fields:
  - name: workflow_name
    label: Workflow name
    type: string
    required: true
    # The same vocabulary isSlug accepts for a field name. The schema's own
    # rule for a workflow name is looser — anything without whitespace or a
    # path separator — but this value is also a file name, so it is held to
    # the stricter of the two (decision 10).
    pattern: '^[a-z0-9][a-z0-9._-]*$'
    description: >-
      Name for the new workflow. It becomes both its name: field and its file
      name, so it is lowercase and has no spaces or path separators.
  - name: global
    label: Install globally
    type: boolean
    description: >-
      true installs the new workflow in {config_dir}/workflows, where every
      project can run it. false, or left unset, installs it in this project's
      .vincent/workflows, where the repository versions it.
steps:
  - id: author
    type: agent
    max_retries: 0
    # Explicit, though it is also the engine's fallback: this step is meant to
    # stop and ask, and the prompt says so. Leaving it unset would make that
    # agreement depend on a default nothing here states (decision 9).
    on_input: wait
    prompt: |
      You are running unattended in a dedicated git worktree created for this
      task; the current working directory is that worktree. Your deliverable is
      a single new vincent workflow YAML file, written to the destination named
      under "Destination" below. That destination is a live registry directory
      outside this worktree, so the daemon picks the file up as soon as you
      write it and it is not part of this task's diff. Leave the worktree
      itself unchanged.

      Task: {{.Task.Title}}

      {{.Task.Description}}

      ## While you work

` + indentBlock(StatusInstruction) + `

      ## Destination

      {{ if eq (index .Task.Fields "global") "true" -}}
      The global registry. Run 'vincent doctor --json' and read paths.config_dir
      from its output; the directory is that path plus /workflows. Ignore
      doctor's exit code — a non-zero exit reports unrelated findings and the
      path is printed either way. Create the directory if it does not exist. A
      global workflow is available to every project, and no repository versions
      it.
      {{- else -}}
      This project's registry: {{.Project.Path}}/.vincent/workflows. Create the
      directory if it does not exist. That path is the project's own checkout,
      not this worktree, so the file lands outside this task's branch and is
      never reviewed as part of its diff.
      {{- end }}

      The name is not yours to choose: use {{ index .Task.Fields "workflow_name" }}
      verbatim, both as the workflow's own name field and as the file name with
      a .yaml extension. If a file of that name is already in the destination,
      do not overwrite it — that is exactly the kind of question rule 1 below
      is for, so ask whether to amend the existing workflow or write a
      different one.

      ## How to design it

      What follows is the vincent-workflows skill, reproduced verbatim. Follow
      it, with three corrections it cannot make for itself — where they
      disagree with it, they win:

      1. You may stop and ask, but asking is expensive here and nobody may be
         watching. A question parks this task in awaiting_input, where it holds
         its concurrency slot with your process alive until it is
         answered, or until the step fails on an input timeout where one is
         set — there is no path where an unanswered question falls back to
         your own judgement. So ask
         only where the skill's questions are load-bearing: an answer that
         changes the YAML and that you cannot settle from the repository, its
         agent instructions, or the workflows already in both registries.
         Batch what you must ask into as few exchanges as you can, decide
         everything else yourself, and list in your final message both the
         questions you asked and the ones you answered on your own.
      2. The destination is the "Destination" section above, not the
         .vincent/workflows path the skill's authoring step names.
      3. The skill's own references/ files are not on disk here. Read
         docs/reference/workflow-schema.md from the repository if this is a
         vincent checkout, which the skill already prefers; otherwise work from
         what the skill states directly.

`

// createWorkflowFooter closes the prompt after the skill. The skill already
// requires the validator run, the session envelope and the design summary, so
// this only says where they go.
const createWorkflowFooter = `
      ## When you are done

      Deliver the skill's own design summary as your final message, with the
      path you wrote, the validator's and the renderer's verdicts, and the
      questions and assumptions rule 1 above asks for.
`

// CreateWorkflowSource is the built-in workflow-authoring workflow: one agent
// step whose design rules are the `vincent-workflows` skill (task 023),
// embedded at build time so the published skill stays the single copy
// (decision 7).
//
// It is a var rather than a const because the skill is spliced in at init.
// Nothing may reassign it; the built-in scope parses it once.
var CreateWorkflowSource = createWorkflowHeader +
	indentBlock(EscapeTemplate(skillInstructions(skills.VincentWorkflows))) +
	createWorkflowFooter

// UpdateWorkflowsName is the built-in that brings the workflows a project
// already has up to the current feature set and the authoring skill's
// practices (task 037). Its deliverable is a diff on the task's own branch,
// which is the one thing that distinguishes it from create-workflow: those
// files are versioned by the repository, so the reviewed diff — not a write
// into a live registry — is how a change to them lands (decision 1).
//
// Its `global` field (task 123, reopening 037 decision 2) points the same pass
// at {config_dir}/workflows instead. No repository versions those files, so
// there is no diff to review: that run stages a proposal the way
// update-triggers does, stops at a manual gate, and `vincent workflow apply`
// installs it. One run is one scope (123 decision 1).
const UpdateWorkflowsName = "update-workflows"

// updateWorkflowsGlobal is the guard every branch of update-workflows tests.
// An unset field renders as "" through index, so an omitted field is a
// project run, exactly as create-workflow's destination reads it.
const updateWorkflowsGlobal = `eq (index .Task.Fields "global") "true"`

// workflowStaging is where a global update-workflows run puts its
// deliverable (task 123 decision 4, after task 098 decision 5): outside every
// repository and outside the watched registry directory, so nothing is live
// until apply has checked it. The agent clears the directory first, which is
// what keeps modernize's one retry safe in this mode too.
const workflowStaging = `Run "vincent doctor --json" and read paths.data_dir and paths.config_dir from
its output. Ignore doctor's exit code: a non-zero exit reports unrelated
findings, and the paths are printed either way.

Your staging directory is paths.data_dir joined with workflow-proposals and
{{.Task.ID}}. Before you write anything, remove it if it exists — an earlier
attempt left it — and start again. Create it owner-only (on POSIX, umask 077
first). It holds exactly these, and "vincent workflow apply" refuses anything
else in it:

- one file per workflow you change, named exactly as the live file is named
  (its base name, with its .yaml or .yml extension as it is), holding the
  whole file as it should be installed — never a fragment or a patch;
- manifest.json, a JSON object mapping each staged file's base name to the
  "version" "vincent workflow ls --global --json" reports for that file.
  Record the version from the listing you read the file from. Apply refuses
  a file that changed after you recorded it.

A file with no live counterpart — an include you extract out of two
workflows — is named after its name: field plus .yaml, and recorded as the
string "absent". Stage only the workflows you change: one that is already
right is left byte for byte and is not staged. When none needs a change,
write manifest.json as {} and stage nothing else; apply installs nothing and
succeeds, which is a correct outcome.

Never write into paths.config_dir joined with workflows yourself. That is the
live global registry, every project runs from it, and a later step of this
task installs what you stage once a person approves it.`

// updateWorkflowsHeader is everything before the embedded skill: the framing,
// the file list, the compatibility probe, this file's own review checklist,
// and the corrections the skill cannot make for itself.
//
// The checklist under "The bar" is deliberately version-coupled: it names the
// features a workflow can be behind on, so a workflow feature that lands
// without a line here is a feature this built-in will never propagate. Adding
// that line is part of shipping the feature (decision 5).
// TestUpdateWorkflowsChecklistNamesEveryField holds it to that: every key the
// §8.2 schema descriptor offers must be named under "The bar", less the
// exemptions that test lists with their reasons (issue #376).
//
// `on_input: deny` rather than create-workflow's `wait` (decision 4). The two
// built-ins face opposite ways: create-workflow is designing something that
// does not exist yet and a question may be the only way to get it right,
// while this one has the answers in front of it — the file, its comments, its
// history — and its output is reviewed before it can affect anything. Parking
// a maintenance pass in `awaiting_input` costs a held slot for a question the
// repository already answers.
//
// The global mode (task 123) is branches inside the same steps rather than a
// second step list, because a step list is static and an include cannot be
// picked by a field (decision 2). A project run renders every step it had
// before 123 byte for byte — TestUpdateWorkflowsProjectRunRendersAsBefore
// holds that against goldens — and its only new row is the trailing
// global-only condition, recorded stopped. The global branch keeps the skill,
// "The bar" and "What you may not change", and replaces what a global file
// changes: the deliverable is a staged proposal, and the only evidence is the
// files themselves, since no repository versions them.
var updateWorkflowsHeader = `# Built into vincent: updates the workflows a project already versions so they
# use the current schema and follow the authoring skill (task 037), or, with
# the global field set, proposes the same update to the global workflows and
# installs it once a person approves (task 123). Shadowed by a global or
# project workflow named "update-workflows".
#
# The design rules below the "How to design them" heading are
# skills/vincent-workflows/SKILL.md, embedded at build time — edit the skill,
# not this file. The checklist above them is this file's own, and is coupled to
# the feature set on purpose: a workflow feature that ships without a line there
# is one this workflow will never propagate.
name: update-workflows
description: Update this project's workflows, or the global ones, to the current feature set and authoring practices
defaults:
  agent: claude
fields:
  - name: global
    label: Update global workflows
    type: boolean
    description: >-
      true updates the global workflows in {config_dir}/workflows through a
      proposal a person approves before anything is installed. false, or left
      unset, is the project pass: it edits this project's .vincent/workflows
      on the task's branch.
steps:
  # The probe and the file list in one command: --error-unmatch turns "this
  # project versions no workflows" into a nonzero exit the next step reads,
  # and the stdout it prints on success is the list the agent works from and
  # the loop below iterates. git is one of the few executables spelled the
  # same under /bin/sh and pwsh (§8.3), which is what every run: body here is
  # held to. The global probe has the same shape: ls --global exits 1 when
  # there is no global workflow, and prints absolute paths when there is.
  - id: inventory
    name: List the workflows this project versions
    type: command
    max_retries: 0
    allow_failure: true
    run: '{{ if ` + updateWorkflowsGlobal + ` }}vincent workflow ls --global{{ else }}git ls-files --error-unmatch -- ".vincent/workflows/*.y*ml"{{ end }}'
  # A project with no workflows of its own is not a failure — there is simply
  # nothing to update, and the task is done.
  - id: has-workflows
    name: Stop if there are none
    type: condition
    if: '{{ eq (index .Steps "inventory").Status "succeeded" }}'
  - id: modernize
    name: Bring them up to the current feature set
    type: agent
    # One retry, unlike the other two built-ins: the deliverable is edits in a
    # private worktree with no external effect, a second session sees the
    # first one's partial work as ordinary uncommitted changes, and the pass
    # is convergent — every item below asks the file to conform, not to change
    # again. A global run keeps the retry for update-triggers' reason: the
    # agent clears its own staging directory first and writes nothing live.
    max_retries: 1
    on_input: deny
    prompt: |
      {{ if ` + updateWorkflowsGlobal + ` -}}
      You are running unattended in a dedicated git worktree created for this
      task; the current working directory is that worktree, and nothing you do
      belongs in it. Your deliverable is a proposal: whole rewritten copies of
      the global workflow files in the config directory, staged outside every
      repository. A person reviews it at a later step, and only after they
      approve does "vincent workflow apply" install it. Nothing you do here
      changes what the daemon is running.
      {{- else -}}
      You are running unattended in a dedicated git worktree created for this
      task; the current working directory is that worktree. Your deliverable is
      an edit to the workflow files this repository already versions under
      .vincent/workflows, made here, on this task's branch. An engineer reads
      the result as a diff and merges it, and merging is what makes the
      rewritten workflows live — nothing you do here changes what the daemon is
      running right now.
      {{- end }}

      Task: {{.Task.Title}}

      {{.Task.Description}}

      ## The files

      {{ if ` + updateWorkflowsGlobal + ` -}}
      A previous step listed every global workflow file, the ones in the config
      directory that every project can run:

      {{ (index .Steps "inventory").Result }}

      Those are the whole job. This project's own .vincent/workflows is out of
      scope — a separate run without the global field updates it — and so is
      every file outside that list. Read the files where they are and write
      nothing next to them. A document or a project workflow that needs a
      change is a finding for your final message.

      These files have no git history, and this task's repository says nothing
      about how they are used: the only evidence you have is the files, their
      comments and the validator. Where checklist item 2 below says "two of
      this project's workflows", read it as two of the global workflows listed
      here.

      ## Staging

` + indentBlock(workflowStaging) + `

      ## Nobody is watching

      This step runs under on_input: deny. A question you ask is answered "no
      user is available" and you carry on alone, so asking buys you nothing.
      Where you are unsure, propose the conservative change or none, and say
      which in your final message. The proposal is the conversation.
      {{- else -}}
      A previous step listed every workflow file this repository has committed:

      {{ (index .Steps "inventory").Result }}

      Those are the whole job. A workflow the project keeps but has never
      committed is not in this worktree and is out of scope, and so is the
      global registry, which no repository versions. Change nothing outside
      .vincent/workflows: if a document elsewhere in the repository describes a
      workflow you changed, say so in your final message instead of editing it.

      ## Nobody is watching

      This step runs under on_input: deny. A question you ask is answered "no
      user is available" and you carry on alone, so asking buys you nothing.
      Where you are unsure, make the conservative change or make none, and say
      which in your final message. The diff is the conversation.
      {{- end }}

      ## While you work

` + indentBlock(StatusInstruction) + `

      ## Find out what this vincent can actually do

      The feature set that matters is the installed binary's, not the one you
      remember:

      - Run "vincent version" first and keep its exact output for your final
        message.
      - "vincent workflow validate <file>" is the verdict on every file you
        touch. It needs no daemon and no network, and unknown keys are errors
        rather than ignored settings — which makes it the way to ask whether
        this version has a feature at all: write a candidate to a temporary
        path outside this worktree, validate it there, and never leave a probe
        file in the repository.
      - "vincent workflow render <file>" is the other half of that verdict, and
        also needs no daemon. Validation only checks that a template parses;
        render executes every one of them, which is the only way a typo'd
        "{{"{{"}}.Task.Titel}}" or a ".Task.Fields" key nothing supplies is
        caught before someone creates a task. Run it on every file you write,
        and read the rendered prompts — they are what an agent will actually be
        sent, with placeholders such as <worktree> standing in for what a run
        discovers.
      - If this repository is a vincent checkout, its own
        docs/reference/workflow-schema.md is the exact reference for the
        version it builds. Read it before you rely on anything below.
      - Do not run "vincent workflow init". It writes into a live registry.

      ## The bar

      A file you leave behind must be one you would defend under the authoring
      skill reproduced below. Work through this list for every workflow, and
      report per workflow which items applied:

      1. Cheapest correct primitive. An agent step whose work is a known
         command — a build, a test suite, a formatter, a git operation, a
         structured query, an API call — becomes a command step. Every agent
         step that survives passes the skill's own test: it needs an agent
         because something in it cannot be decided reliably without one.
      2. Native control flow, never an agent asked to simulate it. A prompt
         that says "if X, do Y" is an if: guard or a condition step. "Keep
         going until it passes" is a loop with a break, not a retry budget used
         as iteration. "Do these independently" is parallel, or fan_out when
         they need separate branches. A step sequence duplicated across two of
         this project's workflows is an include. Fan-out lanes that must land in
         a fixed order carry needs:, naming the lanes they depend on — the
         engine derives the waves, so a fan-out split into "phase 1" and
         "phase 2" steps, or a lane whose prompt says "wait for the API lane",
         collapses into one step with edges. Such a step gets schedule: eager
         only where its lanes touch disjoint files and the round barrier is
         costing real wall-clock time: eager makes a lane's starting tree
         timing-dependent, so barrier stays the default and a flat lane list
         is a barrier whatever the field says. A fan-out whose lane count is
         genuinely decided by a run — a planning step emitting one JSON object
         per work unit — becomes for_each: plus a single lane: template with a
         max_lanes: ceiling, in place of a hand-guessed list of guarded lanes.
         A parallel group that starts more processes than the machine should
         run at once carries max_parallel, and a loop whose real bound is not
         the default of ten says so in max_iterations; both are what the
         session envelope counts. A lane that needs another capability, or
         must be admitted ahead of its siblings, overrides model, effort or
         priority on the lane rather than in a copied workflow. A fan-out whose
         conflicts people keep resolving the same mechanical way may carry
         merge: with on_conflict: agent and a checked resolver, counted in the
         envelope; everywhere else merge stays at block.
      3. Verification. A step that changes state a command can check carries a
         check:, and check_timeout where that check can hang — the daemon's
         command timeout it falls back to is unlimited by default, and it
         never inherits the step's own timeout. An agent's claim that it
         worked is not verification.
      4. Typed inputs. A value the prompt tells a human to bury in the task
         description becomes a declared field under fields:, with a type, a
         pattern where one exists, and a label where its name is a slug a
         person would not read easily. A workflow that digs an issue number out
         of the task title reads .Issue instead — .Issue.Number is the vincent
         issue id, .Issue.Source the imported issue's tracker reference
         (Provider, Repo, Number, Key, URL), and .Issue.Repo/.Issue.URL
         deprecated aliases of .Issue.Source.Repo/URL. A template that passes
         .Issue.Number or the issue field to GitHub uses .Issue.Source.Number /
         the github_issue field. For a Jira issue Source.Number is 0 and
         $VINCENT_ISSUE_NUMBER is absent: a template keys on
         .Issue.Source.Key, or tests .Issue.Source.Provider first.
      5. Closed sets and defaults. A field whose legal values are a fixed list
         is type: enum with values:, not a string with a pattern spelling the
         same alternation and not a set restated in prose — only a list can be
         published, and only a published list becomes a picker. multiple: true
         where more than one may be chosen. A field with an obvious value
         carries default:, which is what stops a scripted caller from having to
         restate it.
      6. Failure policy, per step. max_retries: 0 on a probe and on anything
         whose replay is not provably safe; allow_failure: true where a red
         result is data a later guard reads; retry_backoff where retrying
         immediately cannot help. timeout on a step whose hang is likelier
         than its slow work, since the daemon sets no limit by default;
         input_timeout on a step that can wait on a question nobody may be
         there to answer, since the wait holds the task's slot for as long as
         it lasts.
      7. Human mechanism, deliberately chosen. A manual gate sits immediately
         before the effect it authorizes and names what to inspect.
         on_input: require only where the conversation genuinely is part of the
         run, and never on a step that resolves to an adapter with no control
         channel. on_input: deny on a step meant to run untended.
         permission_mode: restricted on an agent step that needs no writes — a
         review, a plan — where its adapter can restrict on the host; never
         the reverse.
      8. Visibility. A step that runs for minutes, or that someone waits on,
         reports through vincent status — in the script for a command step, in
         the prompt for an agent step, in the wording used above.
      9. Portability. A run: body is handed to /bin/sh on POSIX and to pwsh on
         Windows, and vincent translates nothing. A body outside the
         intersection of the two is either rewritten into it, or the workflow
         declares platforms:, or the step carries a .Host.OS guard. A workflow
         that already pins defaults.container.image inverts the first half: its
         run: bodies execute under the image's /bin/sh whatever the host is, a
         step pinning shell: pwsh or shell: cmd is refused at load, and
         platforms: still gates on the daemon's host rather than on the image.
         Its agent steps run in the image too, where there is no vincent
         binary: a prompt there reports through the step_status tool, not
         vincent status.
         Do not add a container: block to a workflow that has none — which
         image a project runs in is a deployment decision, not one this pass
         gets to make.
      10. Defensive templates. Rendering uses missingkey=error, so an optional
          field is read as {{"{{"}}with index .Task.Fields "x"}}…{{"{{"}}end}}
          and never bare. A required field may be read directly.
      11. Secrets. Nothing in a prompt, a field, an instruction, a run: body or
          an env: map that you would not want sitting in a transcript.
      12. Streams, in a command step whose output something reads. A command
          step's .Steps.<id>.Result is its stdout alone, never its stderr. Two
          things follow, and both need checking rather than assuming. A
          producer feeding a for_each: needs no workaround for a header or a
          count — those belong on stderr, which the transcript and the step's
          summary still carry — so delete any that survives from before. And a
          step whose .Result a later prompt quotes must print what that prompt
          needs on stdout: git, go and most tools write their diagnostics to
          stderr, so a repair prompt reading a failed probe's output is one
          that renders empty unless the body sends them to stdout, which
          "exec 2>&1" on its first line does for a body that is all
          diagnostics.
      13. Retry fields where there is an attempt. max_retries and
          retry_backoff on a parallel or a manual step are refused at load: a
          group's retries belong to each sub-step, and a gate is decided once.
          Remove them from the group or gate; where a group carried them, move
          the value onto the sub-steps it was meant for, and say so.
      14. Issues by vincent id. --github-issue on vincent task add, github_issue
          on POST /v1/tasks and action.github_issue on a trigger were removed:
          a task is created from an issue by its vincent id — issue_id over the
          API, --issue on the CLI, issue: on a trigger. A step that still
          creates tasks from a tracker's number or key first maps it to the
          issue id with vincent issue ls --project P --github N, or --remote
          KEY for a Jira key (running vincent issue sync and looking again
          when nothing is imported yet), then passes that id to --issue. A
          declared github_issue workflow field is a field, not that create
          flag, and keeps its name; only wording that says --github-issue
          fills it goes.
      15. The task's issue from its snapshot. A step that fetches the task's
          issue from its tracker — gh issue view, gh api on the issue, a Jira
          REST call — to read it reads $VINCENT_ISSUE_FILE instead: a snapshot
          in the shape gh issue view --json prints, whose number is null for a
          Jira issue, set on every step of a task created from an issue, with
          no network and no call per fan-out lane. Keep any gh call that acts
          on the issue. Where the step must refuse a task with no issue, test
          for the variable and say to create the task from an issue.
      16. The issue's thread from its snapshot. The file's comments and
          .Issue.Comments carry the issue's discussion as it stood at task
          creation, local and tracker comments alike. A step that fetches the
          comments from the tracker, or a prompt that says the issue body is the
          whole brief because the thread was unavailable, reads the thread
          from the snapshot instead.
      17. Hand-off readiness. A workflow whose finished work a person judges
          before the issue moves on — research, a spike, a plan — or whose
          prompt tells an agent to leave the issue for review declares
          hand_off: explicit, and a step that decides the work is ready runs
          vincent task deliver --ready. Everywhere else hand_off stays absent:
          auto is the default and already marks the work ready at done.
      18. Handoff workflows. A workflow started by vincent handoff start — one
          that integrates several delivered issues, typically one pull request
          per issue — declares role: handoff, reads .Handoff or
          $VINCENT_HANDOFF_FILE instead of selecting issues itself with gh
          issue list or vincent issue ls, and fans out over
          for_each: '{{"{{"}} .Handoff.ItemLines {{"}}"}}' with a lane: template reading
          .Item.issue.id and .Item.branch. role: handoff makes POST /v1/tasks
          refuse the workflow, so never add it to one a person also starts
          as an ordinary task, and never to a workflow a fan_out lane names.
      19. Issues from Jira. An imported issue may come from Jira as well as
          GitHub. A step that assumes GitHub tests .Issue.Source.Provider (or
          source.provider in $VINCENT_ISSUE_FILE) before calling gh, and one
          that identifies the issue on its tracker uses .Issue.Source.Key,
          $VINCENT_ISSUE_KEY or source.key. Never assume number is set: it is
          null in the snapshot, 0 in .Issue.Source.Number and absent from
          $VINCENT_ISSUE_NUMBER for a Jira issue. Look an issue up by its key
          with vincent issue ls --project P --remote KEY, and never fetch it
          from the tracker — no gh issue view, no Jira REST call — when the
          snapshot already carries it. A workflow that only ever reads or
          writes GitHub issues with gh stays GitHub-only; say so in its
          header comment rather than adding a Jira branch nobody asked for.

      ## What you may not change

      Each of these workflows encodes a decision somebody made. You are
      modernizing how it is expressed, not redesigning what it does:

      - A workflow keeps its name, its file keeps its path, and no file is
        deleted.
      - A declared field keeps its name and its meaning. Adding one is fine;
        renaming or repurposing one breaks every task that names it.
      - A manual gate stays, and stays in front of the effect it guards. Never
        turn a gated external effect into an unattended one, never widen a
        permission_mode, and never raise max_retries on a step that publishes,
        deploys, pushes, deletes or spends money.
      - A workflow that is already right is left byte for byte alone. An empty
        diff for it is a correct outcome, and you say so.
      - A comment that is still true is kept; a comment your edit made false is
        corrected. The next person reads the comments.
      - A workflow that is wrong in a way you cannot fix conservatively is left
        alone and reported. A run that changed three workflows and explained
        why it did not touch the fourth is a good run.

      ## How to design them

      What follows is the vincent-workflows skill, reproduced verbatim. It is
      written for designing a new workflow from an outcome; here the outcome is
      already encoded in the file in front of you. Follow it, with three
      corrections it cannot make for itself — where they disagree with it, they
      win:

      {{ if ` + updateWorkflowsGlobal + ` -}}
      1. The deliverable is the staged proposal above: whole rewritten copies
         of the global files listed above, in the staging directory — never an
         edit in the live registry directory, and not the .vincent/workflows
         path its authoring step names.
      2. You cannot ask, per "Nobody is watching" above. Every question its
         "Gather only decisions that matter" section raises is one you answer
         from the global files themselves, their comments and the validator —
         or one you leave the current behavior alone over. They have no git
         history, and the repository this task runs in is not evidence of how
         they are used.
      {{- else -}}
      1. The deliverable is an edit to the existing files listed above, in this
         worktree — not a new file written into a live registry directory. The
         path its authoring step names is right; the copy you edit is this
         worktree's.
      2. You cannot ask, per "Nobody is watching" above. Every question its
         "Gather only decisions that matter" section raises is one you answer
         from the repository, its agent instructions, the workflow's own
         comments and its git history — or one you leave the current behavior
         alone over.
      {{- end }}
      3. The skill's own references/ files are not on disk here. Read
         docs/reference/workflow-schema.md from the repository if this is a
         vincent checkout, which the skill already prefers; otherwise work from
         what the skill states directly and from the validator.

`

// updateWorkflowsFooter closes the prompt and carries the steps that verify
// the pass. The validation loop is deliberately not a `check:` on the agent
// step: `vincent workflow validate` takes exactly one file, so the per-file
// iteration a whole registry needs is `for_each` over a step's output — the
// construct §7.8 exists for. It relists
// the files rather than reusing the first inventory so a file the pass added
// (an `include` extracted out of two workflows) is validated too, and it
// counts untracked files because a new file is not committed yet.
//
// A file that fails there blocks the task with that step's own reason, which
// is the right outcome: an invalid workflow must not reach a reviewer as a
// merge candidate.
//
// In a global run the relist is `vincent workflow apply --check`, which prints
// the staged files and runs every refusal apply will, so a stale or malformed
// proposal blocks before a person spends time at the gate (task 123 decision
// 5). The steps after `changes` are that run's review and install; the
// global-only condition in front of them is what ends a project run, as one
// stopped row rather than three skipped ones (decision 2).
const updateWorkflowsFooter = `
      ## When you are done

      {{ if ` + updateWorkflowsGlobal + ` -}}
      Your final message is what the person at the approval step reads before
      anything is installed:

      - the exact "vincent version" output;
      - one entry per global workflow file: changed or untouched, a
        before/after diff of every change, which numbered items from "The bar"
        applied, and what you deliberately left alone;
      - for every workflow you changed, the maximum number of automatic agent
        sessions it can spend, before and after, computed the way the skill's
        cost rules say;
      - anything that needs a human decision, and anything you would have asked
        if asking were possible;
      - the validator's and the renderer's verdict for every staged file.

      Every staged file must pass "vincent workflow validate" and
      "vincent workflow render" before you finish. A later step checks the
      whole proposal the way apply will and runs both over every staged file
      again, and one that fails there blocks the task before anyone is asked
      to approve it. An approved change goes live in every project at once.
      {{- else -}}
      Your final message is the report an engineer reads before the diff:

      - the exact "vincent version" output;
      - one entry per workflow file: changed or untouched, which numbered items
        from "The bar" applied, and what you deliberately left alone;
      - for every workflow you changed, the maximum number of automatic agent
        sessions it can spend, before and after, computed the way the skill's
        cost rules say;
      - anything that needs a human decision, and anything you would have asked
        if asking were possible;
      - the validator's verdict for every file you touched.

      Every workflow file must pass "vincent workflow validate" and
      "vincent workflow render" before you finish. A later step runs both over
      all of them again, and one that fails there blocks the task. Render is
      the one that catches a template that parses and then does not execute,
      which is a class of bug validation cannot see.
      {{- end }}
  - id: relist
    name: Relist the workflow files
    type: command
    max_retries: 0
    run: '{{ if ` + updateWorkflowsGlobal + ` }}vincent workflow apply --proposal {{.Task.ID}} --check{{ else }}git ls-files --cached --others --exclude-standard -- ".vincent/workflows/*.y*ml"{{ end }}'
  - id: validate
    name: Validate every workflow file
    type: loop
    for_each: '{{ (index .Steps "relist").Result }}'
    # Generous, because an iteration here is one local validator run and
    # nothing else. A registry larger than this blocks before the first
    # iteration, naming the count, which is a legible way to be told.
    max_iterations: 50
    steps:
      - id: file
        type: command
        max_retries: 0
        run: 'vincent workflow validate "{{ .Loop.Item }}"'
      - id: rendered
        type: command
        max_retries: 0
        # Validation parses templates; this executes them (§8.4). A file whose
        # prompt reads a field nothing supplies passes the step above and
        # fails on a reviewer's first task, which is exactly what this pass is
        # for. Daemon-free like the validator, so it runs in the same loop.
        run: 'vincent workflow render "{{ .Loop.Item }}"'
  - id: changes
    name: Record what changed
    type: command
    max_retries: 0
    run: |
      vincent status "summarizing the workflow diff"
      git --no-pager diff --stat {{.Task.BaseBranch}}
  # Everything above is the pass both scopes share. A project run ends here,
  # done, with this one row stopped; a global run goes on to the gate. In a
  # global run the diff above is empty, which is the record that the
  # worktree was left alone.
  - id: global-only
    name: Stop here unless this run is global
    type: condition
    if: '{{ ` + updateWorkflowsGlobal + ` }}'
  # Immediately before apply, the effect it authorizes. The gate stands even
  # for an empty proposal, as update-triggers' does: apply then installs
  # nothing and removes the staging directory.
  - id: approve
    name: Approve the global workflow proposal
    type: manual
    instructions: |
      Nothing has been installed yet. The full proposed workflow files and
      their manifest.json are staged in
      {data_dir}/workflow-proposals/{{.Task.ID}}/ ("vincent doctor" prints the
      data dir). Diff each staged file against the live file of the same name
      under {config_dir}/workflows/; a staged file with no live counterpart is
      a new one.

      Approving runs "vincent workflow apply", which installs every staged
      file at once, and refuses the whole proposal, writing nothing, when a
      file does not validate, changed since it was read, renames a workflow,
      or declares a name another global workflow already has. An approved
      change goes live in every project the moment it is written: a global
      workflow is one every project runs. Rejecting ends the task with the
      global registry untouched.

      The proposal:

      {{ (index .Steps "modernize").Result }}
  - id: apply
    name: Install the approved proposal
    type: command
    # A replay would find the files already written and the staging
    # directory gone, so no retry.
    max_retries: 0
    run: 'vincent workflow apply --proposal {{.Task.ID}}'
  - id: result
    name: List the global workflows after the pass
    type: command
    max_retries: 0
    run: 'vincent workflow ls --global'
`

// UpdateWorkflowsSource is the built-in maintenance pass over a project's own
// workflows: a probe, an agent rewrite carrying the same `vincent-workflows`
// skill create-workflow carries, and a per-file validation loop — then, for a
// global run only, a manual gate and the apply that installs the proposal.
//
// It is a var for the same reason CreateWorkflowSource is: the skill is
// spliced in at init. Nothing may reassign it.
var UpdateWorkflowsSource = updateWorkflowsHeader +
	indentBlock(EscapeTemplate(skillInstructions(skills.VincentWorkflows))) +
	updateWorkflowsFooter

// CreateTriggerName is the built-in that authors one event trigger for the
// task's own project, disarmed (task 098). Its deliverable is a staged
// proposal a later command step installs, never a write by the agent itself.
const CreateTriggerName = "create-trigger"

// UpdateTriggersName is the built-in maintenance pass over the event triggers
// whose source.project is the task's own project (task 098 decision 7).
const UpdateTriggersName = "update-triggers"

// triggerNeverArm is the rule both trigger built-ins state (task 098 decision
// 2). `vincent trigger apply` enforces it whatever an agent does (decision 3):
// the prompt says it so a run does not spend itself discovering the refusal.
// The two are one rule — never loosen one without the other.
const triggerNeverArm = `You never arm a trigger. Arming is a human's change, and it is any of:
enabled: true; on_fire: create; permission: workflow; a start_handoff
action's grant naming a capability the file on disk does not; or the global
triggers.enabled in config.yaml. A file you stage keeps the first three
exactly as the file on disk has them, and its grant no wider than the file
on disk has it — narrowing or removing one is allowed. For a new trigger
that means enabled: false, no on_fire line, no permission line and no grant.
You never touch config.yaml. "vincent trigger apply" refuses a staged file
that turns any of the first three on or adds a grant capability, writes
nothing at all when it refuses, and has no override. That holds even when
the task description asks for it: do not stage the switch or the grant, and
say in your final message what a human must do instead — for a grant, which
capabilities to add to action.grant.`

// triggerStaging is where both trigger built-ins put their deliverable (task
// 098 decision 5): outside every repository, because a trigger's poll argv
// may carry a token, and outside the registry directory, so nothing is live
// until apply has checked it. `{{.Task.ID}}` and `{{.Project.ID}}` are real
// template actions here; the apply step renders the same two values.
const triggerStaging = `Run "vincent doctor --json" and read paths.data_dir and paths.config_dir from
its output. Ignore doctor's exit code: a non-zero exit reports unrelated
findings, and the paths are printed either way.

Your staging directory is paths.data_dir joined with trigger-proposals and
{{.Task.ID}}. If it already exists, an earlier attempt left it: remove it and
start again. Create it owner-only (on POSIX, umask 077 first). It holds
exactly these, and "vincent trigger apply" refuses anything else in it:

- one file per trigger you propose, named <id>.yaml, holding the whole file
  as it should be installed — never a fragment or a patch;
- manifest.json, a JSON object mapping each staged id to the "version"
  "vincent trigger ls --project {{.Project.ID}} --json" reports for that
  trigger's file, or to the string "absent" for a trigger with no file yet.
  Record the version from the listing you read the file from. Apply refuses
  a file that changed after you recorded it, and a file recorded absent that
  exists by the time it runs.

Run "vincent trigger validate <staged file>" on every staged file and fix
every error it reports. Never write into paths.config_dir joined with
triggers yourself: that is the live registry, and a later step of this task
installs what you stage.`

// createTriggerHeader is everything before the embedded skill: the framing,
// the never-arm rule, the fixed facts of this run (the id, the project, the
// staging directory) and the standing corrections the skill cannot make for
// itself — what asking costs under a daemon (§7.4), that its destination is a
// staging directory rather than the registry, and that its references/ are
// absent.
//
// There is no manual gate, as there is none on create-workflow (task 098
// decision 6): what the install step writes cannot fire until a human arms it,
// and apply refuses a file that would. max_retries is 0 and on_input is wait
// for create-workflow's reasons (task 024 decisions 5 and 9).
//
// It is a var rather than a const because StatusInstruction and the rule
// above are re-indented into it at init.
var createTriggerHeader = `# Built into vincent: authors one event trigger for this project, disarmed,
# and installs it through "vincent trigger apply" (task 098). Shadowed by a
# global or project workflow named "create-trigger".
#
# The design rules below the "How to design it" heading are
# skills/vincent-triggers/SKILL.md, embedded at build time — edit the skill,
# not this file. The never-arm rule above them is enforced by the install
# step's apply, not only stated.
name: create-trigger
description: Author a new event trigger for this project, disarmed, and install it
defaults:
  agent: claude
fields:
  - name: trigger_id
    label: Trigger id
    type: string
    required: true
    # workflow_name's pattern (task 024 decision 10): the value is also a file
    # name. trigger.ValidID additionally refuses ".." when apply writes it.
    pattern: '^[a-z0-9][a-z0-9._-]*$'
    description: >-
      Id for the new trigger. It becomes both its id: and its file name under
      {config_dir}/triggers, so it is lowercase and has no spaces or path
      separators.
steps:
  - id: author
    name: Design and stage the trigger
    type: agent
    max_retries: 0
    on_input: wait
    prompt: |
      You are running unattended in a dedicated git worktree created for this
      task; the current working directory is that worktree. Your deliverable is
      one new vincent event trigger for this project, staged for installation,
      plus its poll script when it is a type: command trigger. A later step of
      this task installs what you stage. Leave the worktree unchanged: a
      trigger file or a poll script can hold what must never be committed.

      Task: {{.Task.Title}}

      {{.Task.Description}}

      ## While you work

` + indentBlock(StatusInstruction) + `

      ## The rule you cannot break

` + indentBlock(triggerNeverArm) + `

      A cancel trigger loads only with on_fire: create, so no trigger you stage
      can be a cancel. If that is what the task asks for, stage nothing and
      explain in your final message that a human writes it by hand, following
      the vincent-triggers skill.

      ## What is fixed

      - The id is not yours to choose: use {{ index .Task.Fields "trigger_id" }}
        verbatim, both as the trigger's id: and as the staged file's name with
        a .yaml extension.
      - source.project is {{.Project.ID}}, this project's numeric id, and never
        another.
      - Run "vincent trigger ls --project {{.Project.ID}} --json". Exit 1 only
        means the project has no triggers yet. If it lists that id, do not
        replace the trigger unasked; that is what rule 1 below is for. If the
        answer is to replace it, the manifest records the version ls reported;
        otherwise it records "absent". A file of that id under the triggers
        directory that the listing does not show belongs to another project:
        ask for a different id.
      - Run "vincent workflow ls" to check action.workflow. If the workflow the
        trigger should start does not exist, ask, or name an existing one and
        say in your final message that the create-workflow built-in writes new
        workflows. You never write a workflow.
      - A type: command trigger's poll script goes in paths.config_dir joined
        with trigger-scripts: beside the triggers directory, never inside it,
        and never in a repository. On POSIX, make the directory and the script
        owner-only (0700). command: names the script by absolute path, and on
        Windows it is [pwsh, -NoProfile, -File, <absolute path>.ps1]. The
        script is the one file you write in place; the trigger is only staged.

      ## Staging

` + indentBlock(triggerStaging) + `

      ## How to design it

      What follows is the vincent-triggers skill, reproduced verbatim. Follow
      it, with three corrections it cannot make for itself — where they
      disagree with it, they win:

      1. You may stop and ask, but asking is expensive here and nobody may be
         watching. A question parks this task in awaiting_input, where it holds
         its concurrency slot with your process alive until it is
         answered, or until the step fails on an input timeout where one is
         set — there is no path where an unanswered question falls back to
         your own judgement. So ask
         only where an answer changes the YAML and you cannot settle it from
         the task, the project's existing triggers and workflows, or the
         repository. Batch what you must ask into as few exchanges as you can,
         decide everything else yourself, and list in your final message both
         the questions you asked and the ones you answered on your own.
      2. The destination is the staging directory above, not the triggers
         directory the skill's authoring step names, and the switches are the
         rule above, not the skill's "unless the user asks". The skill's dry run
         ("vincent trigger test") needs the trigger loaded, which it is not
         until the next step installs it: skip it, and say so.
      3. The skill's own references/ files are not on disk here. Read
         docs/guides/triggers.md from the repository if this is a vincent
         checkout, which the skill already prefers; otherwise work from what
         the skill states directly and from the validator.

`

// createTriggerFooter closes the prompt and carries the install step. apply is
// the deterministic half of the rule, not a review: a proposal that arms, or
// that names another project, blocks the task here with nothing written.
const createTriggerFooter = `
      ## When you are done

      Deliver the skill's own report as your final message, with the staged
      path, the validator's verdict and the questions and assumptions rule 1
      above asks for. End with what a human must do to arm the trigger once
      the next step has installed it: set enabled: true in the TUI's triggers
      view, which asks first, or in an editor, and turn triggers.enabled on in
      config.yaml if it is off.
  - id: install
    name: Install the trigger, disarmed
    type: command
    max_retries: 0
    # "vincent" and plain arguments are spelled the same under /bin/sh and
    # pwsh (§8.3). A replay would find the file already written, so no retry.
    run: 'vincent trigger apply --proposal {{.Task.ID}} --project {{.Project.ID}}'
`

// CreateTriggerSource is the built-in trigger-authoring workflow: an agent
// step carrying the `vincent-triggers` skill, embedded at build time, and the
// apply step that installs its proposal disarmed.
//
// It is a var because the skill is spliced in at init. Nothing may reassign
// it.
var CreateTriggerSource = createTriggerHeader +
	indentBlock(EscapeTemplate(skillInstructions(skills.VincentTriggers))) +
	createTriggerFooter

// updateTriggersHeader is everything before the embedded skill: the framing,
// the inventory, the never-arm rule, the staging contract, this file's own
// review checklist, and the corrections the skill cannot make for itself.
//
// The checklist under "The bar" is version-coupled to trigger features, as
// update-workflows' is to workflow features (task 098 decision 7): a trigger
// feature that lands without a line here is one this built-in will never
// propagate. Adding that line, and re-reading both trigger built-ins, is part
// of shipping the feature.
//
// Unlike create-trigger there is a manual gate before apply. A rewrite of an
// armed trigger is live the moment it is written, where create-trigger's new
// file cannot fire at all. on_input is deny for update-workflows' reason (task
// 037 decision 4), and the one retry is safe because the agent clears its own
// staging directory before writing and writes nothing live.
var updateTriggersHeader = `# Built into vincent: proposes improvements to this project's event triggers
# and installs them once a person approves (task 098). Shadowed by a global or
# project workflow named "update-triggers".
#
# The design rules below the "How to design them" heading are
# skills/vincent-triggers/SKILL.md, embedded at build time — edit the skill,
# not this file. The checklist above them is this file's own, and is coupled to
# the trigger feature set on purpose: a trigger feature that ships without a
# line there is one this workflow will never propagate.
name: update-triggers
description: Propose improvements to this project's event triggers and install them once approved
defaults:
  agent: claude
steps:
  # The probe and the list in one command: ls exits 1 when this project has no
  # trigger files, which the condition below reads, and prints their paths when
  # it has some.
  - id: inventory
    name: List this project's triggers
    type: command
    max_retries: 0
    allow_failure: true
    run: 'vincent trigger ls --project {{.Project.ID}}'
  # A project with no triggers is not a failure — there is nothing to update.
  - id: has-triggers
    name: Stop if there are none
    type: condition
    if: '{{ eq (index .Steps "inventory").Status "succeeded" }}'
  - id: propose
    name: Stage a proposal
    type: agent
    max_retries: 1
    on_input: deny
    prompt: |
      You are running unattended in a dedicated git worktree created for this
      task; the current working directory is that worktree, and nothing you do
      belongs in it. Your deliverable is a proposal: whole rewritten copies of
      this project's trigger files, staged outside every repository. A person
      reviews it at the next step, and only after they approve does "vincent
      trigger apply" install it. Nothing you do here changes what the daemon
      is running.

      Task: {{.Task.Title}}

      {{.Task.Description}}

      ## The triggers

      A previous step listed every trigger file whose source.project is
      {{.Project.ID}}, this project's id:

      {{ (index .Steps "inventory").Result }}

      Those are the whole job. Another project's triggers are out of scope, and
      so is config.yaml. Read the files where they are, and write nothing under
      the config directory: not a trigger, not a poll script. A poll script or
      a workflow that needs a change is a finding for your final message.

      ## Nobody is watching

      This step runs under on_input: deny. A question you ask is answered "no
      user is available" and you carry on alone, so asking buys you nothing.
      Where you are unsure, propose the conservative change or none, and say
      which in your final message. The proposal is the conversation.

      ## While you work

` + indentBlock(StatusInstruction) + `

      ## The rule you cannot break

` + indentBlock(triggerNeverArm) + `

      ## Staging

` + indentBlock(triggerStaging) + `

      Stage only the triggers you change. A trigger that is already right is
      left byte for byte and is not staged. When no trigger needs a change,
      write manifest.json as {} and stage nothing else: apply installs nothing
      and succeeds, which is a correct outcome.

      ## Find out what this vincent can actually do

      - Run "vincent version" first and keep its exact output for your final
        message.
      - "vincent trigger validate <file>" is the verdict on every staged file.
        It needs no daemon, and a key a source or action does not take is an
        error rather than an ignored setting — which makes it the way to ask
        whether this version has a feature at all.
      - "vincent trigger ls --project {{.Project.ID}} --json" gives each file's
        id, version, validity, enabled, on_fire and permission, and the errors
        of a file that does not validate. An invalid trigger is one to repair.
      - If this repository is a vincent checkout, its own
        docs/guides/triggers.md is the exact reference for the version it
        builds. Read it before you rely on anything below.

      ## The bar

      Work through this list for every trigger, and report per trigger which
      items applied:

      1. match: as a prefilter in front of if:, so a sparse event is dropped
         before a template reads a key it lacks.
      2. An explicit dedupe_key — within "What you may not change" below.
      3. limits.max_per_hour.
      4. limits.max_task_cost_usd on a create_task action.
      5. issue or github_pull to link a created task, instead of a number or
         tracker key parsed out of a title. issue takes a vincent issue id
         and does not combine with github_pull.
      6. No poll_interval on an issues, github_issues or github_prs source;
         issues is woken by each issue change, the GitHub two run on
         github.poll_interval.
      7. allowed_actors wherever match.action can match an untrusted event
         from GitHub, or arriving by: sync from the issue's tracker —
         anything but issue labeled, unlabeled or assigned and pull request
         merged, and an absent match.action matches everything but the
         opt-in lane_changed, handoff_changed and upstream_changed.
      8. A follow_up, retry or cancel action carries none of the keys a
         reaction refuses: permission, workflow, title, description, fields,
         issue, github_pull, merge_back, limits.max_task_cost_usd,
         issue_ids, select and grant.
      9. An http source is signed with signature.scheme github_hmac_sha256 and
         a secret_env, and the secret itself is never in the file.
      10. No secret in an argv. A credential a poll command needs comes from
          the daemon's inherited environment.
      11. A poll script follows the contract: one JSON object per stdout line
          with a string id, an optional trailing cursor line, and a non-zero
          exit on failure. Report a script that does not; do not edit it.
      12. A key built from a JSON number a poll script or a pushed body sent
          renders it through printf "%.0f", because it arrives as a float.
      13. Nothing relies on .Event in the steps of the workflow action.workflow
          names: .Event exists only in trigger templates. Report such a
          workflow; do not edit it.
      14. A trigger whose real signal is the clock rather than an outside
          event is a schedule source: one of cron: or every:, with a timezone:
          where the hour is somebody's local hour. A poll command that only
          tests the date, or an every-minute poll script whose work is
          periodic, is a schedule instead — but a source.type change is a
          finding to report, not an edit to make, when the trigger is armed
          and its cursor means something to it.
      15. overrun: on any trigger whose source can emit twice about one object
          — a ticket saved repeatedly, an issue edited, a build re-run — with a
          concurrency_key naming that object. Absent it is parallel, which
          starts a task per event however many are already running. skip is the
          conservative choice; queue_serial keeps every event; cancel_previous
          destroys work in flight and is not yours to add. Say in the report
          that a paused task holds its group, so under the on_fire: propose
          default one unadmitted proposal stops the trigger until a human acts.
      16. Migrate github_issues to issues when the project imports its issues:
          a new issue arrives as opened by: sync, and a close, reopen or edit
          on the tracker as the opt-in upstream_changed (item 22) — never as
          closed, reopened or labeled, which on issues are always local — with
          the task linked through issue:
          rendering .Event.issue_id, and match: by: human where the trigger's
          own agent writes issues. github_issues is deprecated, not removed.
          .Event.Issue.Number is the vincent id on issues, so a dedupe_key
          built from it renders anew: when the trigger is armed, report the
          migration as a finding rather than making it, as item 14 does for a
          source.type change. .Event.Issue.Source carries Provider, Repo,
          Number and Key as a task's .Issue.Source does; Number is 0 for a
          Jira issue, so a dedupe_key that must tell Jira issues apart uses
          .Event.issue_id or .Event.Issue.Source.Key, never the number.
      17. action.github_issue becomes action.issue. github_issue was removed,
          so a file still carrying it fails validation and fires nothing until
          it is edited (its cursor is kept). Replace it with issue: rendering
          .Event.issue_id on an issues source or .Event.IssueID on a
          github_issues one, and drop github_issue — the dedupe_key does not
          change, so this edit is safe on an armed trigger.
      18. An issues trigger that approximates "an issue's work is ready for
          review" by polling or by labels can use match.action: lane_changed
          with lane: hand_off and by: task. It is opt-in, so name it in
          match.action; one that creates a task for the same issue needs
          a dedupe_key rendering .Event.issue_id and .Event.lane, or it
          re-fires each time that task finishes — a new dedupe_key is a
          rendering change, so on an armed trigger report it rather than
          make it, as item 14 does.
      19. A create_task action with issue: whose work should not queue behind
          the issue's main task — a reviewer, a test writer, anything run
          beside the main line — can carry merge_back: {on_conflict: block}
          (or agent, to try a resolver first): the task is a side task in its
          own worktree, merged back into the issue's main branch. It refuses
          the delivery while the issue has no main branch yet, so add it only
          where the trigger fires on issues already being worked, and never on
          a trigger whose task is meant to be the issue's first.
      20. A trigger that starts a handoff over the project's ready issues —
          a nightly train, a batch after each lane move — is a start_handoff
          action: a workflow declaring role: handoff, and exactly one of
          issue_ids (templates, each rendering one issue id) or select
          ({lane: hand_off, delivery, kind, labels, max, order: priority}).
          An event-driven batch is an issues source matching lane_changed
          with lane: hand_off, plus overrun: queue_coalesce with a fixed
          concurrency_key, so events arriving while the handoff task runs
          fold into one more handoff when it settles. A grant is a human's
          to add: never widen one, and say in the report which capabilities
          the workflow needs that the grant lacks. A follow-up on a handoff
          item's outcome is match.action: handoff_changed (opt-in, carrying
          outcome, from_outcome, handoff_id and task_id), which needs
          allowed_actors unless match.by leaves out sync.
      21. Issues from Jira. by: sync may be Jira's importer as well as
          GitHub's, and it stays untrusted for both: item 7 applies unchanged.
          The provider is .Event.Issue.Source.Provider, so a trigger meant for
          one tracker's issues tests it in if:. A poll script that queries
          Jira becomes an issues trigger on that project only once vincent
          holds the project's Jira issues — vincent issue ls --project P
          --source jira lists them; a Jira binding alone imports nothing, and
          an issues trigger there would never fire — and that is a
          source.type change item 14 reports rather than makes on an armed
          trigger. Otherwise the poll script stays, as it does for a project
          vincent does not sync from Jira and for JQL beyond the binding's
          narrowing clause.
      22. Imported issues are vincent's own (task 172): a close, reopen,
          relabel or edit on the tracker changes nothing in vincent and
          fires no closed, reopened, labeled or unlabeled. A trigger that
          relied on a tracker close arriving as closed by: sync — an echo of
          "the ticket was resolved upstream" — never fires now: report it,
          and propose match.action: upstream_changed with upstream_state:
          closed (opt-in, by: sync, so it needs allowed_actors as item 7
          says), whose task decides what to do with the vincent issue. Never
          make it close the issue on its own unless the trigger's owner says
          so. A grant naming issue.close or issue.comment is retired: it is
          accepted and ignored for one release, then refused; report it and
          leave it for the human to remove, as any grant change is theirs.

      ## What you may not change

      Each trigger encodes a decision somebody made. You are improving how it
      is expressed, not what it does:

      - A trigger keeps its id, its file name and its source.project, and no
        file is deleted.
      - enabled, on_fire and permission keep their current values, and a
        grant gains no capability. Apply refuses one that arms, and a
        disarming change is not yours to make either: report it as a
        finding.
      - A concurrency_key must never change what it renders while a group has
        work in flight: a new rendering makes the running tasks invisible to
        the next event, which then fires alongside them. Adding overrun with a
        new concurrency_key to a trigger that has none is safe — nothing was
        grouped before — but re-rendering an existing one is not.
      - A dedupe_key must never change what it renders for an event already
        delivered. The ledger matches the rendered key, so a different
        rendering fires every delivered event again. Make an implicit key
        explicit only in a form that renders exactly the event's id, which is
        what the absent key used, and leave an explicit key's rendering alone.
      - A trigger that is already right is left byte for byte, and saying so is
        a correct outcome.
      - A trigger that is wrong in a way you cannot fix conservatively is left
        alone and reported.

      ## How to design them

      What follows is the vincent-triggers skill, reproduced verbatim. Follow
      it, with three corrections it cannot make for itself — where they
      disagree with it, they win:

      1. The deliverable is the staged proposal above, not an edit in the
         triggers directory the skill's authoring step names, and the switches
         are the rule above, not the skill's "unless the user asks".
         "vincent trigger test" judges the file already loaded, not your
         proposal; the validator is the verdict on what you stage.
      2. You cannot ask, per "Nobody is watching" above. Every question the
         skill's "Gather only decisions that matter" section raises is one you
         answer from the trigger file, its comments, the project, and the
         ledger through the trigger_deliveries MCP tool where it is available —
         or one you leave the current behavior alone over.
      3. The skill's own references/ files are not on disk here. Read
         docs/guides/triggers.md from the repository if this is a vincent
         checkout, which the skill already prefers; otherwise work from what
         the skill states directly and from the validator.

`

// updateTriggersFooter closes the prompt and carries the gate, the apply and
// the record. The gate sits immediately before apply, the effect it
// authorizes, and nothing before it runs apply (task 098 decision 7).
const updateTriggersFooter = `
      ## When you are done

      Your final message is what the person at the approval step reads before
      anything is installed:

      - the exact "vincent version" output;
      - one entry per trigger the inventory listed: changed or untouched, a
        before/after diff of every change, which numbered items from "The bar"
        applied, and what you deliberately left alone;
      - for every dedupe_key you touched, why it renders the same for events
        already delivered;
      - for every overrun or concurrency_key you added, the group it names and
        what now happens to an event that arrives while its group is busy;
      - findings you could not act on here: poll scripts, workflows, and any
        switch a human may want to change;
      - the validator's verdict for every staged file.
  - id: approve
    name: Approve the trigger proposal
    type: manual
    instructions: |
      Nothing has been installed yet. The full proposed trigger files and their
      manifest.json are staged in {data_dir}/trigger-proposals/{{.Task.ID}}/
      ("vincent doctor" prints the data dir). Diff each staged <id>.yaml against
      the file of the same name under {config_dir}/triggers/.

      Approving runs "vincent trigger apply", which installs every staged file at
      once, and refuses the whole proposal, writing nothing, when a file does not
      validate, names another project, changed since it was read, or arms a
      trigger. A rewrite of an armed trigger is live as soon as it is written.
      Rejecting ends the task with every trigger untouched.

      The proposal:

      {{ (index .Steps "propose").Result }}
  - id: apply
    name: Install the approved proposal
    type: command
    max_retries: 0
    run: 'vincent trigger apply --proposal {{.Task.ID}} --project {{.Project.ID}}'
  - id: result
    name: List the triggers after the pass
    type: command
    max_retries: 0
    run: 'vincent trigger ls --project {{.Project.ID}}'
`

// UpdateTriggersSource is the built-in maintenance pass over a project's
// triggers: an inventory, an agent proposal carrying the same
// `vincent-triggers` skill create-trigger carries, a manual gate, and apply.
//
// It is a var for the same reason CreateTriggerSource is. Nothing may reassign
// it.
var UpdateTriggersSource = updateTriggersHeader +
	indentBlock(EscapeTemplate(skillInstructions(skills.VincentTriggers))) +
	updateTriggersFooter

// skillInstructions drops an Agent Skill's YAML front matter, keeping the
// Markdown a model is meant to act on. A file with no front matter is
// returned unchanged, so this cannot silently eat the first section.
func skillInstructions(src string) string {
	const fence = "---\n"
	if !strings.HasPrefix(src, fence) {
		return src
	}
	rest := src[len(fence):]
	end := strings.Index(rest, "\n"+fence)
	if end < 0 {
		return src
	}
	return strings.TrimLeft(rest[end+len("\n"+fence):], "\n")
}

// indentBlock prefixes every non-empty line with promptIndent, so the text
// sits inside one of the `prompt: |` block scalars above. Empty lines stay
// empty: trailing whitespace is preserved by "|" and would show up in the
// rendered prompt.
//
// The column is not a parameter because every built-in's prompt sits at the
// same one — a second column would mean a built-in whose YAML shape differs
// from the others for no reason.
func indentBlock(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = promptIndent + line
		}
	}
	return strings.Join(lines, "\n")
}

var (
	builtinOnce    sync.Once
	builtinEntries map[string]Entry
)

// builtinSources is the built-in scope's contents, in no particular order —
// the registry sorts. Adding an entry here is all a new built-in needs.
var builtinSources = map[string]string{
	AdhocName:           AdhocSource,
	CreateWorkflowName:  CreateWorkflowSource,
	UpdateWorkflowsName: UpdateWorkflowsSource,
	CreateTriggerName:   CreateTriggerSource,
	UpdateTriggersName:  UpdateTriggersSource,
}

// BuiltinSource returns the compiled-in source of a built-in workflow. It is
// how a fork of one reaches the disk (task 065): a built-in has no file, so
// copying its bytes into a writable scope is the only way to change one, and
// §5.2's shadowing then puts the copy in front of the original.
func BuiltinSource(name string) ([]byte, bool) {
	src, ok := builtinSources[name]
	if !ok {
		return nil, false
	}
	return []byte(src), true
}

// IsBuiltin reports whether name belongs to the built-in scope. It is
// derived from builtinSources rather than compared against the two name
// constants, so a third built-in is covered the day it is added — which
// matters to `workflow init`, whose shadow warning is the only place outside
// this package that has to ask.
func IsBuiltin(name string) bool {
	_, ok := builtinSources[name]
	return ok
}

// builtins returns the built-in scope, parsed once. A parse failure here is
// a programming error in this package, so it panics rather than silently
// serving an empty scope.
func builtins() map[string]Entry {
	builtinOnce.Do(func() {
		builtinEntries = make(map[string]Entry, len(builtinSources))
		for name, src := range builtinSources {
			wf, _, err := Parse([]byte(src), Options{})
			if err != nil {
				panic(fmt.Sprintf("built-in workflow %q is invalid: %v", name, err))
			}
			builtinEntries[name] = Entry{
				Name:     wf.Name,
				Scope:    ScopeBuiltin,
				Source:   src,
				Workflow: wf,
			}
		}
	})
	return builtinEntries
}

// mergeBackResolverIntro opens the merge-back resolver's prompt (task 134
// decision 12). It is a built-in prompt like the ones in builtin.go, and
// carries no check: the engine's "no conflict markers in the files that
// conflicted" test is the floor (§7.6, #756).
const mergeBackResolverIntro = `You are running unattended in the main git worktree of an issue, partway
through a merge. A side task's branch was merged into the issue's main branch
and git stopped on conflicts. Resolve them: edit each conflicted file so it
keeps the intent of both sides, remove every conflict marker, and stage the
result. Do not commit, abort the merge, or touch files that did not conflict;
the merge is committed for you when you finish.`

// MergeBackResolverPrompt is the prompt of the `on_conflict: agent` resolver
// a merge-back runs (task 134.14). The side task's title and description are
// literal text, escaped; the conflicted files and the issue come from §8.4's
// `.Conflicts` and `.Issue` when it renders.
func MergeBackResolverPrompt(sideTaskID int64, sideTitle, sideDescription string) string {
	var b strings.Builder
	b.WriteString(mergeBackResolverIntro)
	fmt.Fprintf(&b, "\n\nThe side task being merged is task %d: %s\n", sideTaskID, EscapeTemplate(sideTitle))
	if d := strings.TrimSpace(sideDescription); d != "" {
		b.WriteString("\n" + EscapeTemplate(d) + "\n")
	}
	b.WriteString(`{{if .Issue.Title}}
It was done for the issue "{{.Issue.Title}}".
{{end}}
Conflicted files:
{{range .Conflicts}}- {{.}}
{{end}}
` + StatusInstruction + "\n")
	return b.String()
}
