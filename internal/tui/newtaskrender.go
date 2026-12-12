package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

// ntLabels are the row captions, in row order.
var ntLabels = [ntRowCount]string{
	ntProject:     "project",
	ntWorkflow:    "workflow",
	ntSource:      "source",
	ntTitle:       "title",
	ntDescription: "description",
	ntFields:      "fields",
	ntWorktree:    "worktree",
	ntMergeBack:   "merge back",
	ntBranch:      "base branch",
	ntBranchName:  "branch",
	ntPriority:    "priority",
	ntPaused:      "start",
	ntAgent:       "agent",
	ntModel:       "model",
	ntEffort:      "effort",
	ntCreate:      "",
}

type ntStage int

const (
	ntStageProject ntStage = iota
	ntStageWorkflow
	ntStageDetails
	ntStageGit
	ntStageExecution
	ntStageReview
	ntStageCount
)

var ntStageLabels = [ntStageCount]string{
	ntStageProject:   "Project",
	ntStageWorkflow:  "Workflow",
	ntStageDetails:   "Task details",
	ntStageGit:       "Git & priority",
	ntStageExecution: "Execution",
	ntStageReview:    "Review",
}

// ntStageHints has no Project entry: that stage is never the active one. The
// project is the selection, decided before the form opens, so the cursor
// never rests on its row (task 132.13); the rail shows the stage as decided,
// and the read-only row heads the Workflow stage instead.
var ntStageHints = [ntStageCount]string{
	ntStageWorkflow:  "Choose what vincent should run and inspect its steps.",
	ntStageDetails:   "Describe the outcome and add any workflow fields.",
	ntStageGit:       "Choose the base, task branch, and queue priority.",
	ntStageExecution: "Keep workflow defaults or override the agent selection.",
	ntStageReview:    "Review the complete request before vincent creates it.",
}

func ntStageForRow(row ntRow) ntStage {
	switch row {
	case ntProject, ntWorkflow:
		return ntStageWorkflow
	case ntSource, ntTitle, ntDescription, ntFields:
		// The source row belongs to Task details, not to a stage of its own:
		// it is what filled the title and description in, and separating it
		// from what it filled would put the guess and its review on
		// different screens (task 035).
		return ntStageDetails
	case ntWorktree, ntMergeBack, ntBranch, ntBranchName, ntPriority, ntPaused:
		return ntStageGit
	case ntAgent, ntModel, ntEffort:
		return ntStageExecution
	case ntCreate, ntRowCount:
		return ntStageReview
	}
	return ntStageProject
}

func ntRowsForStage(stage ntStage) []ntRow {
	switch stage {
	case ntStageProject:
		return nil
	case ntStageWorkflow:
		// The project row is display-only and drawn here, above the first
		// stage the cursor can reach, so the guided layout shows where the
		// task will go the way the compact form does (task 132.13).
		return []ntRow{ntProject, ntWorkflow}
	case ntStageDetails:
		return []ntRow{ntSource, ntTitle, ntDescription, ntFields}
	case ntStageGit:
		return []ntRow{ntWorktree, ntMergeBack, ntBranch, ntBranchName, ntPriority, ntPaused}
	case ntStageExecution:
		return []ntRow{ntAgent, ntModel, ntEffort}
	case ntStageReview:
		return []ntRow{ntCreate}
	case ntStageCount:
		return nil
	}
	return nil
}

// render draws a six-stage guided surface when two panes fit, and preserves
// the original all-fields form as the responsive fallback.
func (n *newTask) render(width, height int) string {
	out := n.renderForm(width, height)
	if !n.frameless() || width < mgmtWideMinW {
		// The narrow form as text too, so its create button takes a click
		// (#1144); the wide one records its own panes.
		n.shownText = strings.Split(ansi.Strip(out), "\n")
		n.wideListW, n.wideFormEnd = 0, width
	}
	return out
}

func (n *newTask) renderForm(width, height int) string {
	if n.loadErr != nil {
		return fmt.Sprintf("\n  %s\n\n  press "+opName(keymap.Refresh)+" to retry\n",
			styleBad.Render("could not load the form: "+errString(n.loadErr)))
	}
	if !n.loaded {
		return "\n  loading projects, workflows and adapters…\n"
	}
	if len(n.projects) == 0 {
		return "\n  " + noProjectsEmpty() + "\n"
	}
	if n.frameless() && width >= mgmtWideMinW {
		return n.renderWide(width, height)
	}
	if guidedTakeover(width, height) {
		return n.renderGuided(width, height)
	}
	n.desc.SetWidth(max(20, width-8))
	n.detailWidth = width
	return n.renderCompact(height)
}

func (n *newTask) renderCompact(height int) string {
	lines := make([]string, 0, int(ntRowCount)+12)
	cursorLine := 0
	for _, row := range n.visibleRows() {
		if row == n.cursor {
			cursorLine = len(lines)
		}
		lines = append(lines, strings.Split(n.renderRow(row), "\n")...)
		lines = append(lines, n.renderExpansion(row)...)
	}
	lines = append(lines, "")
	lines = append(lines, n.statusLines()...)
	return strings.Join(window(lines, cursorLine, height), "\n")
}

func (n *newTask) renderGuided(width, height int) string {
	_, mainWidth := guidedPaneWidths(width)
	n.desc.SetWidth(max(20, mainWidth-8))
	n.detailWidth = mainWidth - 2
	stage := ntStageForRow(n.cursor)
	rail := n.renderStageRail(stage, height-2)
	main, cursorLine := n.renderStage(stage)
	main = window(main, cursorLine, height-2)
	title := fmt.Sprintf("%d of %d · %s", stage+1, ntStageCount, ntStageLabels[stage])
	return guidedSurface(width, height,
		"Plan", strings.Join(rail, "\n"), title, strings.Join(main, "\n"))
}

func (n *newTask) renderStageRail(active ntStage, height int) []string {
	lines := []string{styleDim.Render("  One decision at a time"), ""}
	from, to := 0, 1
	for stage := ntStageProject; stage < ntStageCount; stage++ {
		from = len(lines)
		marker := "  "
		label := ntStageLabels[stage]
		if stage == active && n.mode != ntConfirming {
			marker = styleFocus.Render("› ")
			label = styleTitle.Render(label)
		} else if stage > active {
			label = styleDim.Render(label)
		}
		lines = append(lines, fmt.Sprintf("%s%d  %s", marker, stage+1, label))
		if summary := n.stageSummary(stage); summary != "" {
			lines = append(lines, styleDim.Render("     "+summary))
		}
		lines = append(lines, "")
		if stage == active {
			to = len(lines)
			break
		}
	}
	for stage := active + 1; stage < ntStageCount; stage++ {
		lines = append(lines,
			fmt.Sprintf("  %d  %s", stage+1, styleDim.Render(ntStageLabels[stage])), "")
	}
	return windowRange(lines, from, to, height)
}

func (n *newTask) stageSummary(stage ntStage) string {
	switch stage {
	case ntStageProject:
		if p, ok := n.project(); ok {
			return p.Name
		}
		return "Not selected"
	case ntStageWorkflow:
		return firstNonEmpty(n.workflow, "Not selected")
	case ntStageDetails:
		if n.issueID != 0 && n.handoff == nil {
			return "#" + strconv.FormatInt(n.issueID, 10) + " · " +
				firstNonEmpty(n.titleText(), "Title required")
		}
		return firstNonEmpty(n.titleText(), "Title required")
	case ntStageGit:
		return "Base " + firstNonEmpty(strings.TrimSpace(n.branch.Value()), "project default")
	case ntStageExecution:
		return firstNonEmpty(n.agent, "Workflow defaults")
	case ntStageReview:
		return "Create task"
	case ntStageCount:
		return ""
	}
	return ""
}

func (n *newTask) renderStage(stage ntStage) ([]string, int) {
	lines := []string{
		"  " + styleTitle.Render(ntStageLabels[stage]),
		"  " + styleDim.Render(ntStageHints[stage]),
		"",
	}
	if stage == ntStageReview {
		return n.renderReview(lines)
	}
	cursorLine := len(lines)
	for _, row := range ntRowsForStage(stage) {
		if !n.rowVisible(row) {
			continue
		}
		if row == n.cursor {
			cursorLine = len(lines)
		}
		lines = append(lines, strings.Split(n.renderRow(row), "\n")...)
		lines = append(lines, n.renderExpansion(row)...)
	}
	lines = append(lines, "", styleDim.Render("  ↑/↓ or tab moves · enter changes the focused field"))
	lines = append(lines, n.statusLines()...)
	return lines, cursorLine
}

func (n *newTask) renderReview(lines []string) ([]string, int) {
	lines = append(lines,
		section("Project & workflow"),
		n.reviewLine("project", n.rowValue(ntProject)),
		n.reviewLine("workflow", n.rowValue(ntWorkflow)),
		section("Task"),
	)
	if n.rowVisible(ntSource) {
		// The source's first line only: the review is one line per row.
		first, _, _ := strings.Cut(n.rowValue(ntSource), "\n")
		lines = append(lines, n.reviewLine("source", first))
	}
	lines = append(lines,
		n.reviewLine("title", n.rowValue(ntTitle)),
		n.reviewLine("description", n.rowValue(ntDescription)),
		n.reviewLine("fields", n.rowValue(ntFields)),
		section("Git & execution"),
	)
	for _, row := range []ntRow{ntWorktree, ntMergeBack, ntBranch, ntBranchName} {
		if n.rowVisible(row) {
			first, _, _ := strings.Cut(n.rowValue(row), "\n")
			lines = append(lines, n.reviewLine(ntLabels[row], first))
		}
	}
	if note := n.mainCheckoutConsequence(); note != "" {
		lines = append(lines, n.reviewLine("", styleWarn.Render(note)))
	}
	lines = append(lines,
		n.reviewLine("priority", n.rowValue(ntPriority)),
		n.reviewLine("start", n.rowValue(ntPaused)),
		n.reviewLine("execution", strings.Join([]string{
			n.rowValue(ntAgent), n.rowValue(ntModel), n.rowValue(ntEffort),
		}, styleDim.Render(" · "))),
	)
	cursorLine := len(lines)
	lines = append(lines, strings.Split(n.renderRow(ntCreate), "\n")...)
	lines = append(lines, n.statusLines()...)
	return lines, cursorLine
}

func (n *newTask) reviewLine(label, value string) string {
	return "  " + styleDim.Render(fmt.Sprintf("%-13s", label)) + " " + value
}

// ntRowIndent is the cursor plus the padded label every row carries, and so
// what a text row has left of the pane (issue #299).
const ntRowIndent = 2 + 12 + 1

// paneWidth is the width the form is drawn in: the one the last render was
// handed, not the terminal's, which is two columns wider than the compact
// pane inside the root's frame and far wider than the guided main pane
// (#797 N2). The terminal width stands in only before the first render.
func (n *newTask) paneWidth() int {
	if n.detailWidth > 0 {
		return n.detailWidth
	}
	return n.width
}

// sizeFields hands the four text rows the width they wrap at.
func (n *newTask) sizeFields() {
	w := max(n.paneWidth()-ntRowIndent, 10)
	n.titleIn.SetWidth(w)
	n.branch.SetWidth(w)
	n.branchName.SetWidth(w)
	n.priority.SetWidth(w)
}

func (n *newTask) renderRow(row ntRow) string {
	n.sizeFields()
	cursor := "  "
	if row == n.cursor && n.mode != ntConfirming {
		cursor = styleFocus.Render("› ")
	}
	if row == ntCreate {
		label := "create task"
		if n.handoff != nil {
			label = "hand off to task"
		}
		if n.submitting {
			label = "creating…"
		}
		hint := "enter · ctrl+s from anywhere"
		if n.handoff != nil {
			// The hand-off deletes the chat's queue (task 156 decision 6).
			hint += queueDiscardNote(n.handoff)
		}
		return cursor + styleKey.Render("[ "+label+" ]") + "  " + styleDim.Render(hint)
	}
	// indentRows, not a plain concatenation: an edited text row wraps, and its
	// further rows line up under the first rather than under the label.
	line := strings.Join(indentRows(
		fmt.Sprintf("%s%-12s ", cursor, ntLabels[row]),
		strings.Split(n.rowValue(row), "\n")), "\n")
	// An inherited row is drawn like any other and marked as what it is: the
	// worktree it names exists, so this is a fact being confirmed rather than
	// a choice being offered (task 074).
	switch {
	case n.inherited(row):
		line += "  " + styleDim.Render("(from the chat)")
	case row == ntProject:
		// Display-only like an inherited row, for a different reason: the
		// project is the selection, which only a switch changes (task 132.13).
		line += "  " + styleDim.Render("(the selected project)")
	}
	if msg, bad := n.rowErr[row]; bad {
		line += "  " + styleBad.Render("⚠ "+msg)
	}
	if row == ntBranchName {
		if note := n.mainCheckoutConsequence(); note != "" {
			line += "\n" + strings.Repeat(" ", ntRowIndent) + styleWarn.Render(note)
		}
	}
	return line
}

// rowValue is the one-line summary a collapsed row shows.
func (n *newTask) rowValue(row ntRow) string {
	switch row {
	case ntProject:
		p, ok := n.project()
		if !ok {
			return styleDim.Render("(no project selected)")
		}
		return p.Name + "  " + styleDim.Render(p.Path)
	case ntWorkflow:
		return n.workflowSummary()
	case ntSource:
		// Read-only: what the draft was seeded from. The two seeds are
		// mutually exclusive on the create call, and a pull request's says
		// whose head branch the task is about to run on.
		if summary := n.pullSummary(); summary != "" {
			return summary
		}
		return n.issueSummary()
	case ntTitle:
		if n.mode == ntEditing && n.cursor == ntTitle {
			return n.titleIn.View()
		}
		if n.titleText() == "" {
			return styleDim.Render("(required)")
		}
		return n.titleText()
	case ntDescription:
		return n.descriptionSummary()
	case ntFields:
		if len(n.fields) == 0 {
			return styleDim.Render("none · enter to add")
		}
		parts := make([]string, 0, len(n.fields))
		for _, f := range n.fields {
			value := f.value
			if value == "" && f.declared {
				if f.definition.Required {
					value = styleBad.Render("(required)")
				} else {
					value = styleDim.Render("(optional)")
				}
			}
			parts = append(parts, f.key+"="+value)
		}
		return strings.Join(parts, "  ")
	case ntWorktree:
		return n.worktreeValue()
	case ntMergeBack:
		return n.mergeBackValue()
	case ntBranch:
		return firstNonEmpty(strings.TrimSpace(n.branch.Value()), styleDim.Render("(project default)"))
	case ntBranchName:
		return n.branchNameValue()
	case ntPriority:
		if n.mode == ntEditing && n.cursor == ntPriority {
			return n.priority.View()
		}
		return firstNonEmpty(strings.TrimSpace(n.priority.Value()), "0") + "  " +
			styleDim.Render("higher runs first · +/-")
	case ntPaused:
		if n.paused {
			return "paused  " + styleDim.Render("waits on the board until you resume it · enter to toggle")
		}
		return "when a slot is free  " + styleDim.Render("enter to create it paused instead")
	case ntAgent:
		return n.agentSummary()
	case ntModel:
		return n.overrideSummary(n.model, apiclient.ModelOf)
	case ntEffort:
		return n.overrideSummary(n.effort, apiclient.EffortOf)
	case ntCreate, ntRowCount:
	}
	return ""
}

func (n *newTask) workflowSummary() string {
	e := n.workflowEntry(n.workflow)
	if e == nil {
		if n.workflow == "" {
			return styleDim.Render("(pick one)")
		}
		return n.workflow
	}
	out := e.Name + "  " + styleDim.Render(e.Scope)
	if !e.Valid() {
		return out + "  " + styleBad.Render("✗ invalid")
	}
	if !e.RunsHere() {
		return out + "  " + styleBad.Render("✗ "+e.PlatformNote())
	}
	if bad := n.unavailableSteps(*e); len(bad) > 0 {
		out += "  " + styleWarn.Render(fmt.Sprintf("⚠ %d unavailable", len(bad)))
	}
	if e.RequiresInput {
		// Said on the workflow row because it is a fact about the workflow;
		// the agent row is where it becomes an error (§7.4, task 013).
		out += "  " + styleDim.Render("· needs an interactive agent")
	}
	return out
}

func (n *newTask) descriptionSummary() string {
	text := strings.TrimSpace(n.desc.Value())
	if n.mode == ntEditing && n.cursor == ntDescription {
		return ""
	}
	if text == "" {
		return styleDim.Render("(none) · enter to type, " + opName(keymap.Editor) + " for $EDITOR")
	}
	first, _, more := strings.Cut(text, "\n")
	if more {
		return first + styleDim.Render(fmt.Sprintf(" … (%d lines)", strings.Count(text, "\n")+1))
	}
	return first
}

// overrideSummary states plainly that an unset override means the workflow
// decides — the one thing §8.6 confusion turns into a wrong agent — and then
// names what it decides. The names come from POST /v1/resolve, so the form
// reports the daemon's own resolution instead of re-deriving §8.6 (T4.7).
//
// Until the resolution arrives (or when it failed) the suffix is simply
// absent: "(workflow default)" alone is incomplete, never wrong.
func (n *newTask) overrideSummary(v string, field func(apiclient.ResolvedStep) *apiclient.ResolvedField) string {
	if v != "" {
		return v
	}
	return styleDim.Render("(workflow default" + n.resolvedSuffix(field) + ")")
}

// agentSummary is overrideSummary for the agent row. It exists separately
// because an unresolved agent still names a value — §8.6 level 4 is the
// daemon's default adapter, not "nothing".
func (n *newTask) agentSummary() string {
	out := styleDim.Render("(workflow default" + n.resolvedAgents() + ")")
	if n.agent != "" {
		out = n.agent
	}
	if note := n.quotaAdvisory(time.Now()); note != "" {
		out += "  " + styleWarn.Render(note)
	}
	return out
}

// quotaAdvisory warns, at the moment of choice, that the adapter this task
// would run on is out of quota until a stated time (task 026).
//
// It **warns and nothing more**: the form still submits, the daemon still
// admits, and the task meets the same `usage_limit` stop task 003 already
// handles — parking on its hold, or blocking on it where
// `usage_limit_auto_continue` says not to wait (task 091). That is task 003's
// recorded decision 4 (no pre-flight refusal) unchanged — the point here is that the user finds out before
// queueing a batch rather than by watching it park.
//
// A window that has already reset says nothing: this row is a decision aid,
// and "ran out an hour ago, fine now" is not a reason to hesitate.
func (n *newTask) quotaAdvisory(now time.Time) string {
	var names, spent []string
	for _, name := range n.effectiveAgents() {
		ag, ok := n.agents.Find(name)
		if !ok || !ag.QuotaSpent(now) {
			continue
		}
		until := "until " + ag.Quota.ResetsAt.Local().Format("15:04")
		names = append(names, name)
		spent = append(spent, name+" "+until)
	}
	switch len(spent) {
	case 0:
		return ""
	case 1:
		// One adapter reads as a sentence about the row it is on, which is the
		// shape the workflow row's `· needs an interactive agent` already
		// uses; the row already names the adapter, so this does not repeat it.
		return "· usage limit " + strings.TrimPrefix(spent[0], names[0]+" ")
	default:
		return "· usage limit: " + strings.Join(spent, ", ")
	}
}

// effectiveAgents names the adapters this draft would actually run on: the
// override when one is set, and otherwise whatever the daemon's own §8.6
// resolution says the workflow's agent steps resolve to. Before that
// resolution lands there is nothing to warn about — guessing at level 4 here
// is exactly what T4.7 moved to the daemon.
func (n *newTask) effectiveAgents() []string {
	if n.agent != "" {
		return []string{n.agent}
	}
	res, ok := n.resolved()
	if !ok {
		return nil
	}
	return res.Agents()
}

// resolvedAgents renders the distinct agents the draft's agent steps resolve
// to, in step order: " → claude", " → claude, codex" when they differ, and
// nothing at all before the resolution lands or when the workflow has no
// agent steps to run.
func (n *newTask) resolvedAgents() string {
	res, ok := n.resolved()
	if !ok {
		return ""
	}
	names := res.Agents()
	if len(names) == 0 {
		return "" // a workflow with no agent steps: the override is moot
	}
	return " → " + strings.Join(names, ", ")
}

// resolvedSuffix is resolvedAgents for model and effort, where §8.6 level 4
// may genuinely name nothing: an adapter that reports no default of its own
// leaves the choice to the CLI at run time, and that is what gets rendered
// rather than a guessed model name.
func (n *newTask) resolvedSuffix(field func(apiclient.ResolvedStep) *apiclient.ResolvedField) string {
	res, ok := n.resolved()
	if !ok {
		return ""
	}
	values, unnamed := res.Values(field)
	if unnamed {
		values = append(values, "CLI default")
	}
	if len(values) == 0 {
		return ""
	}
	return " → " + strings.Join(values, ", ")
}

// renderExpansion draws whatever the focused row opened underneath it.
func (n *newTask) renderExpansion(row ntRow) []string {
	if row != n.cursor {
		return nil
	}
	switch {
	case n.mode == ntPicking && n.pick != nil && ntRow(n.pick.row) == row:
		n.pick.setWidth(n.paneWidth())
		return n.renderPicker()
	case (n.mode == ntFieldsOpen || n.mode == ntFieldPicking) && row == ntFields:
		return n.renderFields()
	case n.mode == ntEditing && row == ntDescription:
		return append(strings.Split(n.desc.View(), "\n"),
			styleDim.Render("    esc leaves the field · "+opName(keymap.Editor)+" (from the row) opens $EDITOR"))
	}
	if row == ntWorkflow && n.mode == ntNavigating {
		return n.renderWorkflowDetail(n.workflow)
	}
	return nil
}

func (n *newTask) renderPicker() []string {
	p := n.pick
	out := p.renderBody()
	if ntRow(p.row) == ntWorkflow {
		if opt, ok := p.current(); ok {
			out = append(out, n.renderWorkflowDetail(opt.value)...)
		}
	}
	switch ntRow(p.row) {
	case ntAgent, ntModel, ntEffort:
		out = append(out, styleDim.Render(
			"    replaces the workflow's defaults; steps that pin their own keep them"))
	case ntBranchName:
		out = append(out, styleDim.Render(
			"    a listed branch is run on as it stands; the free-text row cuts a new one under that name"))
	case ntProject, ntWorkflow, ntTitle, ntDescription, ntFields, ntWorktree, ntMergeBack, ntBranch, ntPriority, ntPaused, ntCreate, ntRowCount:
	}
	hint := "    enter select · esc cancel"
	if len(p.options) > pickerWindow {
		hint = "    enter select · / filter · esc cancel"
	}
	out = append(out, styleDim.Render(hint))
	return out
}

// renderWorkflowDetail is §15's "description + step list, flagging steps
// whose agent is unavailable".
func (n *newTask) renderWorkflowDetail(name string) []string {
	e := n.workflowEntry(name)
	if e == nil {
		return nil
	}
	out := []string{}
	if e.Description != "" {
		out = append(out, hangingWrap("    ", "    ", e.Description, n.detailWidth, styleDim)...)
	}
	// The resolution describes the *committed* workflow; the picker previews
	// other entries, and those keep the registry's own text rather than a
	// resolution fetched for a different draft.
	res, resolved := n.resolved()
	resolved = resolved && name == n.workflow
	for i, s := range e.Steps {
		agent := s.Agent
		suffix := ""
		if resolved && i < len(res.Steps) && res.Steps[i].Agent != nil {
			agent = res.Steps[i].Agent.Value
		}
		switch {
		case s.Type != "agent":
			agent = ""
		case agent == "":
			// §8.6 level 4 with no resolution to hand: reported, never accused.
			agent = "adapter default"
		case n.agents.Unavailable(agent):
			suffix = "  " + styleWarn.Render("⚠ unavailable")
		}
		// The name column is 24 wide; a longer name keeps two spaces before
		// its type rather than running into it (#791).
		stepName := firstNonEmpty(s.Name, s.ID)
		gap := strings.Repeat(" ", max(24-cols(stepName), 1)+1)
		line := fmt.Sprintf("    %d. %s%s%s", i+1, stepName, gap, styleDim.Render(s.Type))
		if agent != "" {
			line += "  " + styleDim.Render(agent)
		}
		out = append(out, line+suffix)
	}
	for _, f := range e.Errors {
		out = append(out, hangingWrap("    ✗ ", "      ", f.Message, n.detailWidth, styleBad)...)
	}
	return out
}

func (n *newTask) renderFields() []string {
	f := n.fieldsEd
	// The field being typed into is sized per row below, to what its row's
	// own prefix leaves of the pane (review F13).
	out := []string{styleDim.Render("    task fields — available to templates as .Task.Fields:")}
	for i, r := range f.rows {
		marker := "  "
		if i == f.cursor {
			marker = styleFocus.Render("▸ ")
		}
		key, value := r.key, r.value
		editingKey := i == f.cursor && f.editing == 1
		editingValue := i == f.cursor && f.editing == 2
		name := firstNonEmpty(key, styleDim.Render("(key)"))
		meta := ""
		if r.declared {
			name = r.definition.DisplayLabel()
			if name != r.key {
				name += " (" + r.key + ")"
			}
			tags := []string{r.definition.Type}
			if r.definition.Multiple {
				tags = append(tags, "multiple")
			}
			if r.definition.Required {
				tags = append(tags, "required")
			}
			meta = " " + styleDim.Render("["+strings.Join(tags, " · ")+"]")
		}
		placeholder := styleDim.Render("(empty)")
		if r.declared {
			switch r.definition.Type {
			case apiclient.WorkflowFieldBoolean:
				placeholder = styleDim.Render("(choose true/false)")
			case apiclient.WorkflowFieldEnum:
				placeholder = styleDim.Render("(choose a value)")
				if r.definition.Multiple {
					placeholder = styleDim.Render("(choose one or more)")
				}
			}
		}
		// The field being typed into wraps under its own column, its first
		// row after everything drawn in front of it, so no row of it is wider
		// than the pane (review F13).
		switch {
		case editingKey:
			lead := "    " + marker
			rest := meta + " = " + firstNonEmpty(value, placeholder)
			f.input.SetWidth(max(n.paneWidth()-cols(lead), 10))
			rows := indentRows(lead, f.input.rows())
			rows[len(rows)-1] = truncateRows([]string{rows[len(rows)-1] + rest}, n.paneWidth())[0]
			out = append(out, rows...)
		case editingValue:
			lead := "    " + marker + name + meta + " = "
			f.input.SetWidth(max(n.paneWidth()-cols(lead), 10))
			out = append(out, indentRows(lead, f.input.rows())...)
		default:
			out = append(out, strings.Split("    "+marker+name+meta+" = "+firstNonEmpty(value, placeholder), "\n")...)
		}
		if i == f.cursor && r.declared {
			if r.definition.Description != "" {
				out = append(out, styleDim.Render("        "+r.definition.Description))
			}
			if r.definition.Pattern != "" {
				out = append(out, styleDim.Render("        pattern: "+r.definition.Pattern))
			}
			// The members sit beside the pattern line, because they are the
			// same thing said in the one form a client can build a control
			// from: a list. A long list is truncated — the picker is where
			// the whole of it is browsable.
			if len(r.definition.Values) > 0 {
				out = append(out, styleDim.Render("        values: "+summarizeValues(r.definition.Values)))
			}
		}
		if i == f.cursor && n.mode == ntFieldPicking && n.pick != nil {
			n.pick.setWidth(n.paneWidth())
			out = append(out, n.pick.renderBody()...)
			hint := "    enter select · esc cancel"
			if r.definition.Multiple {
				hint = "    enter toggles · esc closes the list"
			}
			out = append(out, styleDim.Render(hint))
		}
	}
	if len(f.rows) == 0 {
		out = append(out, styleDim.Render("      none yet"))
	}
	if f.err != "" {
		out = append(out, styleWarn.Render("    ⚠ "+f.err))
	}
	// No inline key line: the editor is a registered context since task 093,
	// so the footer and the ? overlay name its keys from the registry — which
	// is what a second hand-maintained list was always going to drift from.
	return out
}

// summarizeValues renders a declared value set on one line, cut off before it
// wraps: an enum with 40 members is browsed in the picker, not read here.
func summarizeValues(values []string) string {
	const most = 6
	if len(values) <= most {
		return strings.Join(values, ", ")
	}
	return strings.Join(values[:most], ", ") +
		fmt.Sprintf(", … (%d more)", len(values)-most)
}

func (n *newTask) statusLines() []string {
	switch {
	case n.mode == ntConfirming:
		return []string{styleWarn.Render("  discard this draft? y/n")}
	case n.err != "":
		return []string{styleBad.Render("  ⚠ " + n.err)}
	case n.submitting:
		return []string{styleDim.Render("  creating…")}
	}
	// The key hints live in the registry footer (T3.12); only form *state*
	// earns a line here.
	return nil
}

// priorityValue is the integer the form would send, for tests and for the
// nudge keys.
func (n *newTask) priorityValue() int {
	v, err := strconv.Atoi(strings.TrimSpace(n.priority.Value()))
	if err != nil {
		return 0
	}
	return v
}

// branchNameValue renders the branch row when it is not being edited: the name
// the daemon says this draft would get, and which level of the chain decided it.
//
// The preview comes from POST /v1/resolve rather than from rendering the template
// here. Branch naming is precedence resolution, and the PR L decision keeps
// resolution server-side — a form that rendered its own would be a second
// implementation to keep in step with the daemon's forever.
func (n *newTask) branchNameValue() string {
	typed := strings.TrimSpace(n.branchName.Value())
	if n.handoff != nil {
		// The chat's branch: a worktree that already exists, so neither shape
		// below describes it. renderRow marks where it came from.
		return typed
	}
	if n.branchAdopt && typed != "" {
		// The shape the row holds, said on the row: the picker that decided
		// it has closed by the time anyone reads this, and "adopts" and
		// "cuts" are two different things to do to the same name (task 125.9
		// decision 1).
		return typed + "  " + styleDim.Render("(adopts this existing branch)")
	}
	res, ok := n.resolved()
	if !ok || res.Branch == nil {
		// No resolution yet. Show what was typed, or say nothing rather than
		// guess a name.
		return firstNonEmpty(typed, styleDim.Render("(from the project template)"))
	}
	b := res.Branch
	return b.Value + "  " + styleDim.Render("(a new branch · "+b.Explain()+")")
}

// adoptedBranch is the listed branch the branch row holds, when it holds one.
// A name the listing does not carry is free text and cuts a branch, so it is
// not one.
func (n *newTask) adoptedBranch() (apiclient.Branch, bool) {
	if !n.branchAdopt || n.pull != nil || n.handoff != nil {
		return apiclient.Branch{}, false
	}
	name := strings.TrimSpace(n.branchName.Value())
	for _, b := range n.branches {
		if b.Name == name {
			return b, true
		}
	}
	return apiclient.Branch{}, false
}

// mainCheckoutConsequence is what adopting a branch the project's own checkout
// has out would mean, said before submit rather than arriving afterwards as an
// `adopt_branch_checked_out` block reason (§18): the task runs in that
// directory instead of a worktree, so whatever is uncommitted there is part of
// its diff (task 125 decision 4), and archiving it removes nothing.
func (n *newTask) mainCheckoutConsequence() string {
	b, ok := n.adoptedBranch()
	if !ok || !b.MainCheckout {
		return ""
	}
	return "⚠ runs in " + firstNonEmpty(b.CheckedOutIn, "the project's own checkout") +
		", not a worktree — uncommitted work there is part of this task's diff, " +
		"and archiving removes nothing"
}
