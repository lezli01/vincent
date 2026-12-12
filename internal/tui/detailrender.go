package tui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

var (
	styleStepHeader = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	styleSelected   = lipgloss.NewStyle().Background(lipgloss.Color("237")).Bold(true)
	styleTool       = lipgloss.NewStyle().Foreground(lipgloss.Color("4"))
	styleStderr     = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Faint(true)
	styleAsk        = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	styleFocus      = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	// styleStatus renders a step's own status message (task 036). Cyan and
	// unbold: near the running state's colour, because that is what it is
	// usually reporting on, and nowhere near styleBad — the failure reason
	// beside it is the daemon's verdict and this is not.
	styleStatus = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
)

// editedBadge marks an attempt whose prompt or command a human rewrote
// before retrying it (§6). A glyph, so it survives a monochrome terminal.
const editedBadge = "✎"

// timelinePanel renders the timeline pane's content for the shell: the task
// header, a stale-refresh note when there is one, and the attempt timeline.
// At one line — the collapsed band — it shows the selected attempt, which is
// the line the cursor would land on (§15: title bar plus the selected line).
func (d *detail) timelinePanel(height int) string {
	return d.timelineWith(height, d.headerLines())
}

// timelineBody is the workspace's Steps tab: the timeline panel without the
// task's title rows, which the workspace draws once above every tab (task
// 129.9).
func (d *detail) timelineBody(height int) string {
	header := d.headerLines()
	if d.loaded && d.width > 0 {
		header = header[len(d.titleLines()):]
	}
	return d.timelineWith(height, header)
}

func (d *detail) timelineWith(height int, header []string) string {
	if d.taskID == 0 {
		return styleDim.Render("  no task selected")
	}
	if height <= 1 {
		if run := d.runByID(d.selectedRun); run.ID != 0 {
			// The collapsed band has no header above it to indent under.
			return d.attemptLine(run, false)
		}
		if len(header) == 0 {
			return ""
		}
		return header[0]
	}
	// Even a very short task view keeps one physical row for the timeline.
	// The richer header yields its least important lower rows first.
	header = header[:min(len(header), max(height-1, 1))]
	lines := append([]string(nil), header...)
	for _, line := range d.errorLines() {
		if len(lines) >= height-1 {
			break
		}
		lines = append(lines, line)
	}
	// A quiet row separates the task summary from the execution history when
	// the viewport can afford it. Tiny panes still keep one line for a run.
	if len(lines) < height-1 {
		lines = append(lines, "")
	}
	d.timelineTop = len(lines)
	lines = append(lines, d.renderTimeline(max(height-len(lines), 1)))
	return strings.Join(lines, "\n")
}

// clickTimeline selects the attempt rendered at the given content line —
// the mouse half of "selecting an attempt is how scrollback is navigated".
// Step headers and chrome lines fall through to a plain focus click.
func (d *detail) clickTimeline(line int) tea.Cmd {
	idx := line - d.timelineTop
	if idx < 0 || idx >= len(d.visibleRuns) {
		return nil
	}
	id := d.visibleRuns[idx]
	if id < 0 {
		// A lane row: it is anchored to the attempt drawn above it, which is
		// the nearest positive id going up.
		for i := idx - 1; i >= 0; i-- {
			if anchor := d.visibleRuns[i]; anchor > 0 {
				d.selectLaneRow(-id, anchor)
				return d.syncOutput()
			}
		}
		d.selectLaneRow(-id, d.selectedRun)
		return d.syncOutput()
	}
	if id == 0 || (id == d.selectedRun && d.cursorLane() == 0) {
		return nil
	}
	d.selectedRun, d.selectedLane = id, 0
	return d.syncOutput()
}

// clickOutput is a click anywhere on the output panel: the title row switches
// the tab, and a row of the diff tab folds the file it names (task 012). x,y
// are box-relative, so the panel's border is row 0 and the content starts at
// row 1. The output tab's body has nothing to click — an attempt is selected
// in the timeline, not in its own scrollback.
func (d *detail) clickOutput(x, y int, focused bool) tea.Cmd {
	if y == 0 {
		return d.clickOutputTitle(x, y, focused)
	}
	if d.tab == tabDiff {
		d.diff.clickRow(y - 1)
	}
	return nil
}

// clickOutputTitle switches the output|diff tab when the click lands on its
// span in the panel title (§15: click a tab). x,y are box-relative; the
// focus glyph shifts the spans by two cells.
func (d *detail) clickOutputTitle(x, y int, focused bool) tea.Cmd {
	if y != 0 {
		return nil
	}
	start := 3 // after "╭─ "
	if focused {
		start += 2 // the "▸ " glyph
	}
	const outputW, sepW, diffW = 6, 3, 4
	switch {
	case x >= start && x < start+outputW:
		if d.tab == tabDiff {
			return d.toggleTab()
		}
	case x >= start+outputW+sepW && x < start+outputW+sepW+diffW:
		if d.tab == tabOutput {
			return d.toggleTab()
		}
	}
	return nil
}

// outputPanel renders the output|diff pane's content for the shell. The tab
// strip lives in the panel title (outputTitle), so the content is the pane
// alone. At one line it shows the tail's last line — the freshest thing a
// collapsed output pane can say.
func (d *detail) outputPanel(width, height int) string {
	if d.taskID == 0 {
		return styleDim.Render("  no task selected")
	}
	if width > 0 {
		d.width = width
	}
	if height <= 1 {
		return d.collapsedOutputLine()
	}
	if d.tab == tabDiff {
		return d.diff.render(d.width, height)
	}
	return d.renderOutputPane(height)
}

// collapsedOutputLine is the one line a collapsed output pane shows: the
// last rendered line of the tail, or why there is none.
func (d *detail) collapsedOutputLine() string {
	if body, ok := d.outputEmptyState(); ok {
		return styleDim.Render("  " + body)
	}
	line, _ := lastOutputLine(d.outputLines())
	return line
}

// lastOutputLine is the newest non-blank rendered line of an output pane —
// the one derivation of "the last thing it said", shared by the collapsed
// pane and the workspace's now-line (task 129.9).
func lastOutputLine(lines []string) (string, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		plain := ansi.Strip(lines[i])
		if strings.TrimSpace(plain) == "" {
			continue
		}
		// A command's output carries its margin bar in the pane (task
		// 168.4); quoted on its own the line is just what it printed.
		if rest, ok := strings.CutPrefix(plain, gutterOutput); ok {
			return styleDim.Render(rest), true
		}
		return lines[i], true
	}
	return "", false
}

// liveOutputLine is the last rendered output line of the attempt running
// now, at the pane's shared level: the displayed records when that attempt
// is the one on screen, else the side buffer the stream feeds (task 129.9).
func (d *detail) liveOutputLine(runID int64) (string, bool) {
	if runID == d.displayRun {
		return lastOutputLine(d.outputLines())
	}
	if runID != d.liveRun || len(d.liveTail) == 0 {
		return "", false
	}
	lines, _ := outputLinesAt(d.liveTail, nil, d.level.get(), max(d.width, 1),
		lineOpts{raw: d.raw.get()})
	return lastOutputLine(lines)
}

// outputTitle is the output panel's border title: the §15 tab strip plus
// the follow state, so which tab is live and whether the tail follows stay
// visible even collapsed.
func (d *detail) outputTitle() string {
	strip := tabLabel("output", d.tab == tabOutput) +
		styleDim.Render(" │ ") + tabLabel("diff", d.tab == tabDiff)
	if d.tab == tabDiff {
		if d.diff.truncated {
			return strip + styleDim.Render(" · truncated")
		}
		return strip
	}
	return strip + d.modeClauses() + d.followIndicator()
}

// outputStatus is the workspace Output tab's live state (#597): the clauses
// outputTitle carries, drawn on the attempt strip because the routed
// workspace never draws that title. Follow state rides only on a live
// attempt — "a 'following' badge on a finished run is a lie" (T3.3), and so
// is a paused one.
func (d *detail) outputStatus() string {
	status := d.modeClauses()
	if d.runByID(d.displayRun).Live() {
		status += d.followIndicator()
	}
	return status
}

// modeClauses are the level, raw and in-progress clauses of the output
// pane's live state, each led by " · ", shared by the shell's border title
// and the workspace's attempt strip.
func (d *detail) modeClauses() string {
	// The level rides in the title rather than only in the footer: `v` is
	// the one key here whose effect can be invisible — pressing it on a run
	// with no reasoning and no unrecognized lines changes nothing on screen,
	// and a reader needs to see that the key did something.
	level := ""
	if l := d.level.get(); l != levelNormal {
		level = styleDim.Render(" · " + l.String())
	}
	// Raw rides there too, and for a stronger version of the same reason: a
	// conversation with no Markdown in it looks identical either way, so the
	// title is the only thing that says which mode the pane is in.
	if d.raw.get() {
		level += styleDim.Render(" · raw")
	}
	// The in-progress indicator (task 089). The border title is where this
	// view already keeps its live state — the tab strip, the level, the follow
	// state — and it is the only spot in the workspace visible at every scroll
	// position, which is the same argument that put the chat's indicator above
	// the composer. It draws on the output tab only: the diff tab is not
	// showing the attempt's output, so nothing there is waiting on it.
	if run := d.runByID(d.displayRun); run.Live() {
		level += styleDim.Render(" · " + ProgressLabel(d.frame, d.now().Sub(run.StartedAt)))
	}
	return level
}

// detailHints are the view's own keys, shown beside the task's actions so the
// bar is the one place that answers "what can I do here".
func (d *detail) detailHints() []string {
	hints := []string{styleKey.Render("d") + " diff"}
	if d.tab == tabDiff {
		hints = []string{styleKey.Render("d") + " output"}
	}
	if d.form != nil {
		hints = append(hints, styleAsk.Render("enter answer"))
	}
	if d.target().has(apiclient.ActionRetry) && d.stepEditable() {
		hints = append(hints, styleKey.Render(opName(keymap.EditRetry))+" edit+retry")
	}
	// `repair` has no row in actionOrder — it is a form, not a key that acts
	// (task 025) — so its hint is the view's, the way `answer`'s is.
	if d.target().has(apiclient.ActionRepair) {
		hints = append(hints, styleKey.Render(opName(keymap.Repair))+" repair")
	}
	// `follow_up` has no row in actionOrder either, and for the same reason:
	// three run forms need a chooser, so it is a form rather than a key that
	// acts (task 027).
	if d.target().has(apiclient.ActionFollowUp) {
		hints = append(hints, styleKey.Render(opName(keymap.FollowUp))+" follow-up")
	}
	return hints
}

// stepEditable reports whether the current step carries text E could edit —
// the same gate the action bar's hint and the palette share.
func (d *detail) stepEditable() bool {
	step, ok := d.task.Step(d.task.CurrentStep)
	if !ok {
		return false
	}
	_, _, editable := step.EditableText()
	return editable
}

func (d *detail) headerLine() string {
	if !d.loaded {
		return styleDim.Render(" loading task…")
	}
	t := d.task
	parts := []string{styleTitle.Render(fmt.Sprintf(" #%d %s", t.ID, t.Title))}
	parts = append(parts, d.headerOverviewParts()...)
	if t.BranchName != "" {
		parts = append(parts, styleDim.Render(t.BranchName))
	}
	if t.Workflow != "" {
		parts = append(parts, styleDim.Render(t.Workflow+" ("+t.WorkflowOrigin.Source()+")"))
	}
	return strings.Join(parts, styleDim.Render(" · "))
}

// headerLines turns the task's one-line identity into a small readable block:
// title first, scan-friendly state next, and the two potentially long
// provenance values on labeled rows of their own. Task 78 has both a long
// title and branch, and is the case that exposed the old overflow.
func (d *detail) headerLines() []string {
	if !d.loaded || d.width <= 0 {
		return []string{d.headerLine()}
	}
	t := d.task
	lines := d.titleLines()

	overview := d.headerOverviewParts()
	if len(overview) > 0 {
		lines = append(lines, wrapHeaderOverview(overview, d.width)...)
	}
	if t.BranchName != "" {
		lines = append(lines, styled(wrapText(t.BranchName, d.width, hanging("  branch  ")), styleDim)...)
	}
	if t.Workflow != "" {
		workflow := t.Workflow + " (" + t.WorkflowOrigin.Source() + ")"
		lines = append(lines, styled(wrapText(workflow, d.width, hanging("  workflow  ")), styleDim)...)
	}
	return append(lines, d.laneBlameLines()...)
}

// titleLines are the task's `#id title` rows, wrapped to the pane. The
// workspace draws them once above its tabs (task 129.9); the timeline's own
// header leads with them wherever the timeline is drawn outside it.
func (d *detail) titleLines() []string {
	return styled(wrapText(valueOr(d.task.Title, "untitled task"), max(d.width, 1), hanging(fmt.Sprintf(" #%d ", d.task.ID))), styleTitle)
}

func (d *detail) headerOverviewParts() []string {
	t := d.task
	parts := []string{renderDetailState(t.Task)}
	if k, n, ok := t.StepDisplay(); ok {
		step := styleDim.Render("step") + " " + fmt.Sprintf("%d/%d", k, n)
		// One pip per top-level step (task 129.10): the k/n says where the
		// cursor is, the pips what happened on the way there.
		if pips := renderStepPips(t.Task, t.Steps); pips != "" {
			step += " " + pips
		}
		parts = append(parts, step)
	}
	if loop := t.Loop.Display(); loop != "" {
		// The loop's newest iterations beside its counter (task 129.10), so
		// `loop 4/5` also says how the three before this one went.
		if strip := renderLoopStrip(t.Steps, t.CurrentStep); strip != "" {
			loop += " " + strip
		}
		parts = append(parts, loop)
	}
	if t.ProjectName != "" {
		parts = append(parts, styleDim.Render(t.ProjectName))
	}
	parts = append(parts, styleDim.Render("cost")+" "+formatCost(t.CostUSD))
	return parts
}

func wrapHeaderOverview(fields []string, width int) []string {
	if len(fields) == 0 {
		return nil
	}
	const indent = "  "
	separator := styleDim.Render(" · ")
	line := indent + fields[0]
	lines := make([]string, 0, 2)
	for _, field := range fields[1:] {
		candidate := line + separator + field
		if ansi.StringWidth(candidate) <= width {
			line = candidate
			continue
		}
		lines = append(lines, ansi.Truncate(line, width, "…"))
		line = indent + field
	}
	return append(lines, ansi.Truncate(line, width, "…"))
}

// errorLine surfaces a stale view without tearing it down: a failed refresh
// keeps the last good timeline on screen and says so.
func (d *detail) errorLine() string {
	switch {
	case d.loadErr != nil:
		return styleBad.Render(" ⚠ refresh failed: " + errString(d.loadErr))
	case d.fetchErr != nil:
		return styleBad.Render(" ⚠ transcript: " + errString(d.fetchErr))
	default:
		return ""
	}
}

func (d *detail) errorLines() []string {
	line := d.errorLine()
	if line == "" {
		return nil
	}
	if d.width <= 0 || ansi.StringWidth(line) <= d.width {
		return []string{line}
	}
	plain := ansi.Strip(line)
	wrapped := wrapText(plain, d.width, wrapOpts{})
	lines := make([]string, len(wrapped))
	for i, part := range wrapped {
		lines[i] = styleBad.Render(part)
	}
	return lines
}

// renderTimeline draws every attempt grouped under its step, windowed around
// the cursor so a long history still shows the selection.
func (d *detail) renderTimeline(height int) string {
	runs := d.attempts()
	if len(runs) == 0 {
		d.visibleRuns = nil
		if !d.loaded {
			return styleDim.Render("  loading…")
		}
		return styleDim.Render("  queued — no attempts yet")
	}

	// A `parallel` group's sub-steps all carry the group's step index (task
	// 014), and so do a `loop` body's steps across every iteration (task
	// 016), so the header for such an index names the structure step and its
	// members get a tier of their own beneath it. Outside both the shape is
	// unchanged: one header, then its attempts.
	//
	// A loop's iterations — and a multi-round `fan_out`'s rounds, which ride
	// the same column (task 080 decision 3) — are folded shut with the latest
	// open. Ten passes of a four-step body is forty rows, and a reader
	// arriving at a blocked task wants the pass it stopped on, not the nine
	// that worked — the same judgement task 012 made about a twenty-file
	// diff. Folded is not unreachable, though: the tiers open (§15, issue
	// #317), and d.timelineFolds carries what a reader chose.
	groups := groupedIndexes(runs)
	loops := loopIndexes(runs)
	latest := latestIterations(runs)
	// The tier the cursor sits in, when that tier is folded shut: its rows
	// are not drawn, so its header stands in for them and takes the
	// highlight. Without this the selection is invisible and the window jumps
	// to the top of the timeline, which is the fault issue #317 names.
	selTier, selFolded := d.foldedSelection(loops, latest)
	lines := make([]string, 0, len(runs)*2)
	ids := make([]int64, 0, len(runs)*2)
	cursorLine, cursorEnd := 0, 1
	// foldedHeaders are the folded tiers' header lines: each is one cursor
	// stop, which is what a page counts.
	var foldedHeaders []int
	lastStep := -1
	// -1 rather than 0, because a `fan_out`'s rounds are 0-based (task 080
	// decision 3) and round 0 deserves a header like every other tier. A
	// header is only emitted on a change, so starting at the first legal
	// value would swallow it.
	lastIteration := -1
	lastSub := ""
	// A fan_out step's lanes close its block, after its last attempt and
	// before the spacer to the next step (timelinelanes.go).
	lanes := d.laneSlots(runs)
	cursorLane := d.cursorLane()
	emitLanes := func(slot laneSlot, indent string) {
		laneLines, laneIDs, sel := d.laneTimelineLines(lanes[slot], cursorLane, indent)
		if sel >= 0 {
			cursorLine, cursorEnd = len(lines)+sel, len(lines)+sel+1
		}
		lines = append(lines, laneLines...)
		ids = append(ids, laneIDs...)
	}
	for i, r := range runs {
		looped := loops[r.StepIndex]
		// A follow-up round sits past the workflow's last index and is not a
		// step of it (task 027). Its steps share the round's index, so they
		// get the sub-tier a `parallel` group's members get — which is why it
		// counts as grouped whatever groupedIndexes made of it.
		round := d.followUpRound(r.StepIndex)
		grouped := (groups[r.StepIndex] || round > 0) && !looped
		if r.StepIndex != lastStep {
			if lastStep >= 0 {
				emitLanes(laneSlot{lastStep, endOfStep}, "")
			}
			if len(lines) > 0 {
				lines = append(lines, "")
				ids = append(ids, 0)
			}
			lastStep = r.StepIndex
			lastSub, lastIteration = "", -1
			lines = append(lines, d.timelineHeader(r, round, looped, grouped))
			ids = append(ids, 0)
			if strip := d.loopStripLine(runs, r.StepIndex, looped); strip != "" {
				lines = append(lines, strip)
				ids = append(ids, 0)
			}
		}
		open := looped && d.tierOpen(r.StepIndex, r.Iteration, latest[r.StepIndex])
		if looped && r.Iteration != lastIteration {
			lastIteration = r.Iteration
			lastSub = ""
			header := "    " + iterationHeader(r, open, d.tierNoun(r.StepIndex))
			if !open {
				foldedHeaders = append(foldedHeaders, len(lines))
			}
			if selFolded && selTier == (tierKey{r.StepIndex, r.Iteration}) {
				cursorLine, cursorEnd = len(lines), len(lines)+1
				header = styleSelected.Render(header)
			} else {
				header = styleDim.Render(header)
			}
			lines = append(lines, header)
			ids = append(ids, 0)
		}
		if looped && !open {
			// Folded: the header above stands for the whole tier, and its
			// attempts are not rendered. A run inside one can still be
			// *selected* — ↑/↓ treat a folded tier as one cursor stop, its
			// first row (issue #317) — which is why the header above carries
			// the cursor and no row here enters ids. A click cannot land on
			// one: it is not on screen.
			continue
		}
		// A repair is not an attempt of the blocked step and must never read
		// as one (task 025): it gets a tier of its own under the step header,
		// whatever shape that index otherwise has.
		repair := isRepairRun(r)
		if repair && lastSub != r.StepID {
			lastSub = r.StepID
			indent := "    · "
			if looped {
				indent = "      · "
			}
			lines = append(lines, styleDim.Render(indent+"repair (ad-hoc agent)"))
			ids = append(ids, 0)
		}
		if !repair && (grouped || looped) && r.StepID != lastSub {
			lastSub = r.StepID
			indent := "    · "
			if looped {
				indent = "      · "
			}
			lines = append(lines, styleDim.Render(indent+subStepLabel(r)))
			ids = append(ids, 0)
		}
		attemptLines := d.attemptLines(r, grouped || looped || repair)
		onRun := r.ID == d.selectedRun && cursorLane == 0
		if onRun {
			cursorLine = len(lines)
			for i := range attemptLines {
				attemptLines[i] = styleSelected.Render(attemptLines[i])
			}
		}
		for _, line := range attemptLines {
			lines = append(lines, line)
			ids = append(ids, r.ID)
		}
		for _, summary := range summaryLines(r, grouped || looped || repair, d.width) {
			// The same run id, so clicking the continuation selects the
			// attempt it belongs to rather than falling through to a focus
			// click on nothing.
			lines = append(lines, summary)
			ids = append(ids, r.ID)
		}
		if onRun {
			cursorEnd = len(lines)
		}
		// A round's lanes close its tier (task 080): after the tier's last
		// row, at its depth.
		if looped && (i+1 == len(runs) || runs[i+1].StepIndex != r.StepIndex ||
			runs[i+1].Iteration != r.Iteration) {
			emitLanes(laneSlot{r.StepIndex, r.Iteration}, "  ")
		}
	}
	if lastStep >= 0 {
		emitLanes(laneSlot{lastStep, endOfStep}, "")
	}
	return d.windowTimeline(lines, ids, foldedHeaders, cursorLine, cursorEnd, height)
}

// windowTimeline cuts the drawn timeline down to height rows and records the
// geometry a click and a page move need (#799 W11).
//
// The window is not re-centred on every move: it stays where the last render
// left it (d.timelineOffset) and moves only when the selection would leave it,
// so ↑/↓ inside the window move the highlight and nothing else. Its top edge
// snaps to a whole entry — an attempt and its continuation rows are never cut
// in half there — and rows it hides are said, never silent (task 070
// decision 2): a `↑ N more` row above, a `↓ N more` row below.
func (d *detail) windowTimeline(
	lines []string, ids []int64, foldedHeaders []int, selFrom, selTo, height int,
) string {
	// An entry begins on every structural line and on an attempt's first
	// line; an attempt's later lines and summaries share its run id.
	entryStart := func(i int) bool { return i == 0 || ids[i] == 0 || ids[i] != ids[i-1] }
	// A heading is a structural line with words on it — a step, iteration
	// or sub-step header — which a selection scrolled into from below
	// brings with it.
	heading := func(i int) bool { return ids[i] == 0 && nonBlank(lines[i:i+1]) > 0 }
	start, end := timelineWindow(len(lines), entryStart, heading, selFrom, selTo, d.timelineOffset, height)
	d.timelineOffset = start

	stops := 0
	for i := start; i < end; i++ {
		if ids[i] != 0 && entryStart(i) {
			stops++
		}
	}
	for _, h := range foldedHeaders {
		if h >= start && h < end {
			stops++
		}
	}
	d.timelinePage = max(stops, 1)

	out := make([]string, 0, end-start+2)
	visible := make([]int64, 0, end-start+2)
	if start > 0 {
		out = append(out, styleDim.Render(fmt.Sprintf("  ↑ %d more", nonBlank(lines[:start]))))
		visible = append(visible, 0)
	}
	out = append(out, lines[start:end]...)
	// The windowed ids are kept for hit-testing clicks on the same lines; a
	// cue row is not an attempt, so it carries none.
	visible = append(visible, ids[start:end]...)
	if end < len(lines) {
		out = append(out, styleDim.Render(fmt.Sprintf("  ↓ %d more", nonBlank(lines[end:]))))
		visible = append(visible, 0)
	}
	d.visibleRuns = visible
	return strings.Join(out, "\n")
}

// nonBlank counts the lines a cue stands for: the spacer between two steps is
// not a row anyone would miss.
func nonBlank(lines []string) int {
	n := 0
	for _, l := range lines {
		if strings.TrimSpace(ansi.Strip(l)) != "" {
			n++
		}
	}
	return n
}

// timelineWindow is the visible range [start,end) of an n-line timeline in a
// height-row pane, given the previous top (offset) and the selection's lines
// [selFrom,selTo). A top cue takes a row whenever start > 0 and a bottom cue
// whenever end < n; below three rows there is no room for both and a line of
// content, so the cues are dropped there rather than the selection.
//
// The result starts at the previous offset (snapped back to an entry) when
// the selection is still wholly inside it, at the selection when it ran off
// the top, and at the earliest entry that shows the selection's last line
// when it ran off the bottom — a selection taller than the window is anchored
// at its first line. Reached from below, the selection brings the headings
// directly above it while they fit, so an attempt arrives under the
// iteration and sub-step that name it rather than as a bare row. A window with spare rows at the bottom is pulled back up
// so a fold that shrank the list never leaves the pane half empty.
func timelineWindow(
	n int, entryStart, heading func(int) bool, selFrom, selTo, offset, height int,
) (start, end int) {
	if height <= 0 || n <= height {
		return 0, n
	}
	cues := height >= 3
	endAt := func(off int) int {
		avail := height
		if cues && off > 0 {
			avail--
		}
		if cues && off+avail < n {
			avail--
		}
		return min(off+avail, n)
	}
	snap := func(i int) int {
		i = min(max(i, 0), n-1)
		for i > 0 && !entryStart(i) {
			i--
		}
		return i
	}
	selFrom = min(max(selFrom, 0), n-1)
	selTo = min(max(selTo, selFrom+1), n)
	anchor := snap(selFrom)

	start = snap(offset)
	switch {
	case selFrom < start:
		start = anchor
		for start > 0 && heading(start-1) && selTo <= endAt(start-1) {
			start--
		}
	case selTo > endAt(start):
		next := anchor
		for b := start + 1; b < anchor; b++ {
			if entryStart(b) && selTo <= endAt(b) {
				next = b
				break
			}
		}
		start = next
	}
	for start > 0 && endAt(start) == n {
		prev := snap(start - 1)
		if endAt(prev) != n {
			break
		}
		start = prev
	}
	return start, endAt(start)
}

// loopStripLine is the dim summary line under a `loop` step's header, where
// its iteration tiers begin (task 129.10): the newest iterations' outcomes as
// glyphs, so a reader sees which passes failed without opening a folded
// tier. It is a line and not a row — the loop owns no row of its own (task
// 016 decision 7). A multi-round `fan_out` rides the same column but its
// tiers are rounds, not passes of a body, and gets none.
func (d *detail) loopStripLine(runs []apiclient.StepRun, index int, looped bool) string {
	if !looped || d.tierNoun(index) != "iteration" {
		return ""
	}
	// Before the snapshot arrives tierNoun cannot tell a round from a pass;
	// the fan_out's own row can.
	for _, r := range runs {
		if r.StepIndex == index && r.StepType == stepTypeFanOut {
			return ""
		}
	}
	strip := renderLoopStrip(runs, index)
	if strip == "" {
		return ""
	}
	return styleDim.Render("    iterations ") + strip
}

// timelineHeader is the line that opens one step index: its number and name
// for a workflow step, and a tier of its own for a follow-up round.
//
// A round is numbered as a round, not as step `step_total+n`: numbering it
// "5" on a four-step workflow would say the workflow grew, which is the one
// thing task 027 decision 1 refused to do.
func (d *detail) timelineHeader(r apiclient.StepRun, round int, looped, grouped bool) string {
	if round > 0 {
		return styleStepHeader.Render(fmt.Sprintf("  ↳ follow-up %d", round)) +
			styleDim.Render("  ──────────")
	}
	label := stepLabel(r)
	switch {
	case looped:
		label = d.structureLabel(r.StepIndex, "loop")
	case grouped:
		label = d.structureLabel(r.StepIndex, "parallel")
	}
	header := styleStepHeader.Render(fmt.Sprintf("  Step %d  %s", r.StepIndex+1, label))
	if from := d.includedFrom(r.StepIndex); from != "" {
		// A spliced step is an ordinary step in every other respect, so the
		// only thing worth saying is where it was written (§7.9). The full
		// chain is in the workflow graph's inspector.
		header += styleDim.Render("  from " + from)
	}
	return header + styleDim.Render("  ──────────")
}

// isRepairRun reports whether a row is an ad-hoc repair rather than an
// attempt of the step at its index (§5.4, task 025).
func isRepairRun(r apiclient.StepRun) bool { return r.StepID == apiclient.RepairStepID }

// followUpRound is the 1-based follow-up round a step index belongs to, and 0
// when the index is one of the workflow's own steps (§5.4, task 027).
//
// Where a repair is told apart by a reserved step id, a follow-up is told
// apart by *position*: its rows sit at `step_total + round - 1`, and its step
// ids are the ones its author wrote. A client with no step_total — a task
// whose snapshot never arrived — reports 0 and renders the rows as ordinary
// steps, which is the safe way to be wrong.
func (d *detail) followUpRound(index int) int {
	total := d.task.StepTotal
	if total <= 0 || index < total {
		return 0
	}
	return index - total + 1
}

// groupedIndexes reports which step indexes hold more than one distinct step
// id — which is exactly the `parallel` groups, since every other step type
// owns its index alone.
//
// Derived from the rows rather than read from the snapshot so the timeline
// renders correctly even before workflow_steps arrives, and for a task whose
// snapshot no longer parses.
func groupedIndexes(runs []apiclient.StepRun) map[int]bool {
	seen := map[int]map[string]bool{}
	for _, r := range runs {
		if isRepairRun(r) {
			// A repair sits at the blocked step's index under a reserved id
			// (task 025), so counting it would make every repaired step read
			// as a `parallel` group of itself.
			continue
		}
		if seen[r.StepIndex] == nil {
			seen[r.StepIndex] = map[string]bool{}
		}
		seen[r.StepIndex][r.StepID] = true
	}
	out := make(map[int]bool, len(seen))
	for index, ids := range seen {
		out[index] = len(ids) > 1
	}
	return out
}

// loopIndexes reports which step indexes hold rows from more than one
// iteration, or any row carrying an iteration at all — the `loop` steps and
// the multi-round `fan_out`s, since every other step type writes iteration 0.
// What the two share is the tier: which *noun* titles it is tierNoun's job.
//
// Derived from the rows rather than the snapshot for the reason groupedIndexes
// is: the timeline has to render before workflow_steps arrives, and for a task
// whose snapshot no longer parses.
func loopIndexes(runs []apiclient.StepRun) map[int]bool {
	out := map[int]bool{}
	for _, r := range runs {
		if r.Iteration > 0 {
			out[r.StepIndex] = true
		}
	}
	return out
}

// latestIterations is the highest iteration each index has a row for — the
// one tier that renders open until a reader says otherwise (task 016
// decision 14: whoever arrives at a blocked task wants the pass it stopped
// on).
func latestIterations(runs []apiclient.StepRun) map[int]int {
	out := map[int]int{}
	for _, r := range runs {
		if r.Iteration > out[r.StepIndex] {
			out[r.StepIndex] = r.Iteration
		}
	}
	return out
}

// iterationHeader is one tier's line, carrying the fold glyph, the noun that
// names the tier and — for a `for_each` loop — the item that pass ran on,
// which is the whole reason a reader wants tier headers rather than a flat
// list.
func iterationHeader(r apiclient.StepRun, open bool, noun string) string {
	glyph := diffFoldClosed
	if open {
		glyph = diffFoldOpen
	}
	out := fmt.Sprintf("%s %s %d", glyph, noun, r.Iteration)
	if r.LoopItem != nil && *r.LoopItem != "" {
		out += " · " + *r.LoopItem
	}
	return out
}

// structureLabel names a `parallel` group, a `loop` or a `fan_out` from the
// task's snapshot, since none of them writes a step_runs row to take a name
// from (task 014 decision 17, task 016 decision 7).
//
// The kind is the snapshot step's own type rather than the caller's guess, so
// a multi-round `fan_out` reads as one instead of as the loop its rows look
// like. `fallback` is what the rows imply and is used only for a task whose
// snapshot has not arrived, or no longer parses — the row-only derivation is
// all such a task can honestly be labelled from.
func (d *detail) structureLabel(index int, fallback string) string {
	for _, s := range d.task.WorkflowSteps {
		if s.Index != index {
			continue
		}
		kind := s.Type
		if kind == "" {
			kind = fallback
		}
		return fmt.Sprintf("%s (%s)", s.ID, kind)
	}
	return "(" + fallback + ")"
}

// tierNoun names the fold tiers at one step index. A multi-round `fan_out`
// writes its round on the very column a `loop` writes its pass on (task 080
// decision 3), so the rows alone cannot tell the two apart; only the
// snapshot's step type can, and a task without one keeps the loop's word.
//
// The number is the column's value either way, so the screen, the log line
// and the transcript name (`{step_index}-i{iteration}-{step_id}-{attempt}`)
// all say the same one — which is why a round is labelled 0-based.
func (d *detail) tierNoun(index int) string {
	for _, s := range d.task.WorkflowSteps {
		if s.Index == index && s.Type == stepTypeFanOut {
			return "round"
		}
	}
	return "iteration"
}

// stepTypeFanOut is the §7.6 step type as the task snapshot spells it: the
// step whose lanes are child tasks, and the one step type the workspace
// treats as a place to go rather than a row to read.
const stepTypeFanOut = "fan_out"

// foldedSelection is the tier the timeline cursor sits in when that tier is
// folded shut, so renderTimeline can move the highlight onto its header.
func (d *detail) foldedSelection(loops map[int]bool, latest map[int]int) (tierKey, bool) {
	sel := d.runByID(d.selectedRun)
	if sel.ID == 0 || !loops[sel.StepIndex] || d.cursorLane() != 0 {
		return tierKey{}, false
	}
	if d.tierOpen(sel.StepIndex, sel.Iteration, latest[sel.StepIndex]) {
		return tierKey{}, false
	}
	return tierKey{sel.StepIndex, sel.Iteration}, true
}

// includedFrom names the workflow step `index` was spliced in from (§7.9,
// task 019), or "" for a step the task's own workflow wrote.
//
// The *innermost* name, where the snapshot carries the whole chain: at the
// width of a step header, "from go-checks" is the answer to the question the
// reader is asking, and the chain that reached it is the graph inspector's
// job.
func (d *detail) includedFrom(index int) string {
	for _, s := range d.task.WorkflowSteps {
		if s.Index != index {
			continue
		}
		if n := len(s.ResolvedFrom); n > 0 {
			return s.ResolvedFrom[n-1]
		}
		return ""
	}
	return ""
}

// stepStateStopped is the §7.7 state a `condition` step records when its
// guard is false: the run ended here, on purpose and successfully.
const stepStateStopped = "stopped"

func stepLabel(r apiclient.StepRun) string {
	name := r.StepName
	if name == "" {
		name = r.StepID
	}
	if name == "" {
		name = r.StepType
	}
	return name
}

// subStepLabel names a loop body step or a `parallel` group member on its
// own tier. It cannot be stepLabel: the daemon serves `step_name` by step
// index, and every row inside a loop or a group carries the index of the step
// enclosing it, so its StepName is the loop's or the group's — the tier would
// print that one name above every member. The member's id is on the row, and
// its own `name:` is not.
func subStepLabel(r apiclient.StepRun) string {
	if r.StepID != "" {
		return r.StepID
	}
	return stepLabel(r)
}

// attemptLine is one attempt: what it did, how long it actually worked, and
// what it cost.
// indented is true for an attempt inside a `parallel` group, which sits one
// tier deeper because its sub-step header is already at the attempt's usual
// indent.
func (d *detail) attemptLine(r apiclient.StepRun, indented bool) string {
	fields := d.attemptFields(r, indented)
	if r.StatusMessage != nil && *r.StatusMessage != "" {
		fields = append(fields, styleStatus.Render(statusGlyph+" "+*r.StatusMessage))
	}
	return strings.Join(fields, " ")
}

// attemptLines keeps compact metrics together where they fit, then gives the
// step-authored status its own continuation. Besides being easier to scan,
// that prevents an unbounded status from being the last field on an already
// full row and relying on the frame to discard it.
func (d *detail) attemptLines(r apiclient.StepRun, indented bool) []string {
	fields := d.attemptFields(r, indented)
	if d.width <= 0 {
		return []string{d.attemptLine(r, indented)}
	}

	indent := timelineContinuationIndent(indented)
	lines := wrapTimelineFields(fields, d.width, indent)
	if r.StatusMessage != nil && strings.TrimSpace(*r.StatusMessage) != "" {
		lines = append(lines, timelineContinuationLines(
			*r.StatusMessage, statusGlyph, indent, d.width, 0, styleStatus,
		)...)
	}
	return append(lines, d.laneBlameStepLines(r, indent)...)
}

func (d *detail) attemptFields(r apiclient.StepRun, indented bool) []string {
	mark := ""
	if r.PromptOverride || r.RunOverride {
		mark = " " + editedBadge
	}
	indent := "    "
	if indented {
		indent = "      "
	}
	fields := []string{
		fmt.Sprintf("%s%s  Attempt %-2d%s", indent, attemptStateGlyph(r.State), r.Attempt, mark),
		renderAttemptState(r.State),
	}
	if dur, ok := r.Duration(d.now()); ok {
		fields = append(fields, formatElapsed(dur))
	}
	if rollup := d.fanOutRollupField(r); rollup != "" {
		fields = append(fields, rollup)
	}
	if r.InputWaitMS > 0 {
		// The wait is excluded from the duration (§17), so it is shown rather
		// than silently subtracted.
		fields = append(fields,
			styleDim.Render("+"+formatElapsed(time.Duration(r.InputWaitMS)*time.Millisecond)+" waiting"))
	}
	if tokens := formatTokens(r); tokens != "" {
		fields = append(fields, tokens)
	}
	if r.CostUSD != nil {
		fields = append(fields, formatCost(r.CostUSD))
	}
	reasoned := false
	if r.FailureReason != nil && *r.FailureReason != "" {
		fields = append(fields, renderReason(*r.FailureReason, styleBad))
		reasoned = true
	}
	// A `skipped` row is either a human pressing skip (§6) or a false `if:`
	// guard (§7.7). The state cannot tell them apart, so the reason is shown
	// whenever there is one — a bare "skipped" means the human.
	if r.SkipReason != nil && *r.SkipReason != "" {
		fields = append(fields, renderReason(*r.SkipReason, styleDim))
		reasoned = true
	}
	if r.State == stepStateStopped {
		fields = append(fields, styleDim.Render("workflow ended here"))
		reasoned = false
	}
	if r.Agent != nil && *r.Agent != "" {
		// A reason ends on its raw code, and a bare space after it read the
		// agent as part of the code (`check_failed claude`, #800 W19).
		agent := agentTriple(r)
		if reasoned {
			agent = "· " + agent
		}
		fields = append(fields, styleDim.Render(agent))
	}
	return fields
}

// fanOutRollupField annotates the `fan_out` step's own running row with what
// its subtree is doing (§15): the round, and the lane breakdown — `×1 !1 ●1
// ✓2`, the same clauses in the same order as the board (childrenBreakdown). A bare `running` on a fan-out tells a reader nothing
// they can act on — the step itself executes none of the work — which is the
// same judgement the board makes when it renders `awaiting_children
// (×1 ✓2)` rather than a bare state (boardStateLabel).
//
// The text is derived from the task's children rollup (§13.2,
// `apiclient.Task.Children`), never from the row. The row is written once,
// when the lanes are spawned, and nothing rewrites it as they settle, so a
// count frozen into `result_summary` would be stale by the time it is read.
//
// The round is printed only when no tier header above the row already names
// it. A fan-out's rounds ride the `iteration` column and are drawn as
// foldable `round N` tiers once any row is past round 0 (task 080 decision 3,
// loopIndexes); saying it twice on the same screen buys nothing.
//
// A field of its own rather than a parenthetical on the state cell, which is
// padded to a fixed width. The timeline styles whole fields and wraps between
// them (wrapTimelineFields), so — unlike the board, which wraps first and
// styles after — this needs no wrap-aware styling: the round is dim like the
// row's other qualifiers, each clause takes its lane state's colour (task 097
// decision 2), and a lane that actually blocked the parent gets the styleBad
// line laneBlameStepLines puts underneath.
func (d *detail) fanOutRollupField(r apiclient.StepRun) string {
	if r.StepType != stepTypeFanOut || r.State != "running" {
		return ""
	}
	// Nil children, or a rollup with nothing to report: the row renders
	// exactly as it would have, with no separator or bracket left dangling.
	clauses := childrenBreakdown(d.task.Children)
	if len(clauses) == 0 {
		return ""
	}
	summary := renderBreakdown(clauses)
	if !d.roundTiered(r.StepIndex) {
		summary = styleDim.Render(fmt.Sprintf("round %d · ", r.Iteration)) + summary
	}
	return summary
}

// roundTiered reports whether renderTimeline draws round tiers at this step
// index — true once any row there is past round 0, which is the rule
// loopIndexes keys on and so the condition for a `round N` header standing
// above the row. Read straight off the rows for the reason loopIndexes is:
// the timeline renders before the snapshot arrives, and for a task whose
// snapshot no longer parses.
func (d *detail) roundTiered(index int) bool {
	for _, s := range d.task.Steps {
		if s.StepIndex == index && s.Iteration > 0 {
			return true
		}
	}
	return false
}

func wrapTimelineFields(fields []string, width int, continuationIndent string) []string {
	if len(fields) == 0 {
		return nil
	}
	if width <= 0 {
		return []string{strings.Join(fields, " ")}
	}

	lines := make([]string, 0, 2)
	line := fields[0]
	for _, field := range fields[1:] {
		candidate := line + " " + field
		if ansi.StringWidth(candidate) <= width {
			line = candidate
			continue
		}
		lines = append(lines, line)
		line = continuationIndent + field
	}
	return append(lines, line)
}

// attemptStateGlyph is the one step-state glyph set (task 097 decisions 2 and
// 3), which the board's lane breakdown, the loop strip and the step pips
// reuse (glyphs.go, task 129.10). A human `approve` or `reject` takes the
// glyph of the outcome it is paired with in stepStateStyle.
func attemptStateGlyph(state string) string {
	switch state {
	case "succeeded", "approved":
		return ic("✓")
	case "running":
		return ic("●")
	case "failed", "rejected":
		return ic("×")
	case "interrupted":
		return "!"
	case "skipped":
		return "–"
	case stepStateStopped:
		return ic("■")
	default:
		return ic("○")
	}
}

func renderAttemptState(state string) string {
	label := fmt.Sprintf("%-11s", state)
	if style, ok := stepStateStyle(state); ok {
		return style.Render(label)
	}
	return label
}

// stepStateStyle is the one palette for a §5.4 step-run state. The Steps tab
// and the Workflow tab's graph both read it (task 097 decision 2), so a step
// cannot be green in one and some other color in the other. A human `approve`
// ends a manual step as well as a `succeeded` does, and a `reject` as badly as
// a `failed`, so each pair shares a color.
func stepStateStyle(state string) (lipgloss.Style, bool) {
	switch state {
	case "succeeded", "approved":
		return styleOK, true
	case "running":
		return styleFocus, true
	case "failed", "rejected":
		return styleBad, true
	case "interrupted":
		return styleWarn, true
	case "skipped", stepStateStopped:
		return styleDim, true
	default:
		return lipgloss.Style{}, false
	}
}

// statusGlyph marks a step-authored status message, so it reads as a quote
// rather than as another of the daemon's own fields — and so the distinction
// survives a monochrome terminal, where the colour does not.
const statusGlyph = "»"

// summaryLine renders an attempt's result_summary as a dim continuation line
// under it: the agent's final result text, or the tail of a command's stdout
// (§5.4). It has been stored, served and read by `.Steps.<id>.Result` and the
// repair prompt since the first release and shown on no screen at all.
//
// Only for an attempt that did **not** succeed. That is where it earns a
// line: a blocked task's reader is asking "what went wrong", and
// `failure_reason` answers only which category. Under every attempt it would
// roughly double the height of a healthy timeline to restate what the output
// pane is already showing for the one attempt the reader selected.
//
// The full text is in the output pane and transcript, so the timeline keeps a
// short wrapped preview. Three physical rows are enough to make a failure
// legible without letting a multi-thousand-character result consume the whole
// task view (Task 78 is a real example of both extremes).
const timelineSummaryMaxLines = 3

func summaryLines(r apiclient.StepRun, indented bool, width int) []string {
	if r.State == "succeeded" || strings.TrimSpace(r.ResultSummary) == "" {
		return nil
	}
	return timelineContinuationLines(
		r.ResultSummary, "↳", timelineContinuationIndent(indented), width,
		timelineSummaryMaxLines, styleDim,
	)
}

func timelineContinuationIndent(indented bool) string {
	if indented {
		return "         "
	}
	return "       "
}

// timelineContinuationLines flattens embedded whitespace, wraps words to the
// available display width, and hard-wraps unbroken paths or hashes. limit == 0
// means the full value is shown (used for the short live status message).
func timelineContinuationLines(
	text, glyph, indent string,
	width, limit int,
	style lipgloss.Style,
) []string {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return nil
	}
	if width <= 0 {
		return []string{style.Render(indent + glyph + " " + text)}
	}

	prefix := glyph + " "
	prefixWidth := ansi.StringWidth(prefix)
	bodyWidth := max(width-ansi.StringWidth(indent)-prefixWidth, 1)
	wrapped := wrapText(text, bodyWidth, wrapOpts{})
	truncated := limit > 0 && len(wrapped) > limit
	if truncated {
		wrapped = wrapped[:limit]
		if bodyWidth == 1 {
			wrapped[len(wrapped)-1] = "…"
		} else {
			wrapped[len(wrapped)-1] = ansi.Truncate(wrapped[len(wrapped)-1], bodyWidth-1, "") + "…"
		}
	}

	lines := make([]string, len(wrapped))
	for i, line := range wrapped {
		linePrefix := prefix
		if i > 0 {
			linePrefix = strings.Repeat(" ", prefixWidth)
		}
		lines[i] = indent + style.Render(linePrefix+line)
	}
	return lines
}

// formatTokens is a step run's tokens, input then output, with the arrows
// the chat turn heading uses: ↑ what was sent to the model, ↓ what it sent
// back (review F4) — one convention across the TUI.
func formatTokens(r apiclient.StepRun) string {
	if r.InputTokens == nil && r.OutputTokens == nil {
		return ""
	}
	var in, out int64
	if r.InputTokens != nil {
		in = *r.InputTokens
	}
	if r.OutputTokens != nil {
		out = *r.OutputTokens
	}
	return fmt.Sprintf("%s↑/%s↓", compactCount(in), compactCount(out))
}

func compactCount(n int64) string { return chatTokens(n) }

// agentTriple renders the §8.6 resolution that actually ran, which is what a
// reader compares against when an attempt behaves differently from the last.
func agentTriple(r apiclient.StepRun) string {
	parts := []string{*r.Agent}
	if r.Model != nil && *r.Model != "" {
		parts = append(parts, *r.Model)
	}
	if r.Effort != nil && *r.Effort != "" {
		parts = append(parts, *r.Effort)
	}
	return strings.Join(parts, "/")
}

// window returns at most height lines around the focused one.
func window(lines []string, focus, height int) []string {
	if height <= 0 || len(lines) <= height {
		return lines
	}
	start := windowStart(len(lines), focus, height)
	return lines[start : start+height]
}

// windowRange returns at most height lines, keeping the whole of the focused
// [from,to) range on screen — a row that wraps is one thing to read, and half
// of it is not readable. A range taller than the window is anchored at its
// first line: what a wrapped option starts with is what identifies it.
func windowRange(lines []string, from, to, height int) []string {
	if height <= 0 || len(lines) <= height {
		return lines
	}
	start := windowRangeStart(len(lines), from, to, height)
	return lines[start : start+height]
}

// windowRangeStart is the first of n lines windowRange shows.
func windowRangeStart(n, from, to, height int) int {
	if height <= 0 || n <= height {
		return 0
	}
	start := windowStart(n, from, height)
	if to > start+height {
		start = min(to-height, from)
	}
	return max(min(start, n-height), 0)
}

// windowStart is where a height-line window over n lines begins so the
// focused line stays visible.
func windowStart(n, focus, height int) int {
	if height <= 0 || n <= height {
		return 0
	}
	return min(max(focus-height/2, 0), n-height)
}

func tabLabel(name string, active bool) string {
	if active {
		return styleTitle.Render(name)
	}
	return styleDim.Render(name)
}

// followIndicator says whether the tail is live, because dropping follow
// silently while output keeps arriving reads as a stalled run.
func (d *detail) followIndicator() string {
	switch {
	case d.noTranscript || d.displayRun == 0:
		return ""
	case d.following:
		return styleDim.Render(" · ") + styleOK.Render("▼ following")
	case d.newLines > 0:
		return styleDim.Render(" · ") +
			styleWarn.Render(fmt.Sprintf("⏸ paused · %d new", d.newLines))
	default:
		return styleDim.Render(" · ⏸ paused")
	}
}

func (d *detail) renderOutputPane(height int) string {
	d.vp.SetWidth(max(d.width, 1))
	if d.find.active() && height > 2 {
		// The search's line sits under the pane (#1074).
		height--
	}
	d.vp.SetHeight(height)
	if d.sel.dragging && d.builtWidth != d.width {
		d.sel.clear()
	}
	stale := d.outputDirty || d.builtWidth != d.width || d.builtLinks != d.links.get() || d.builtLevel != d.level.get()
	// A drag holds the lines its ends name (task 173).
	if stale && !d.sel.dragging {
		// A paused reader keeps their place across the rebuild (#291): the
		// topmost visible block is captured before the rebuild and restored
		// after it, which is what a resize, a maxRecords prune and the level
		// and raw toggles used to take away. Following is untouched — the
		// bottom is its anchor.
		keep := anchorAt(d.anchors, d.vp.YOffset())
		lines, anchors := d.feedLinesAt()
		d.feedLines, d.findShown = lines, ""
		d.find.scan(searchableLines(lines, anchors))
		d.sel.rebuilt(lines)
		d.vp.SetContent(strings.Join(lines, "\n"))
		d.anchors = anchors
		d.outputDirty = false
		d.builtWidth = d.width
		d.builtLinks = d.links.get()
		d.builtLevel = d.level.get()
		switch y, ok := anchorIndex(anchors, keep); {
		case d.following:
			d.vp.GotoBottom()
		case d.land:
			d.landAtFailure()
		case ok:
			d.vp.SetYOffset(y)
		}
		d.land = false
	}
	if !d.find.active() {
		if d.findShown != "" {
			d.findShown = ""
			d.vp.SetContent(strings.Join(d.feedLines, "\n"))
		}
		return d.sel.render(d.selPane(), d.vp.View())
	}
	if at, ok := d.find.line(); ok {
		if key := fmt.Sprintf("%s\x00%d\x00%d", d.find.query, at, len(d.feedLines)); key != d.findShown {
			d.findShown = key
			y := d.vp.YOffset()
			d.vp.SetContent(strings.Join(d.find.highlight(d.feedLines), "\n"))
			d.vp.SetYOffset(y)
		}
		if d.findJump {
			d.findJump = false
			d.vp.SetYOffset(max(at-d.vp.Height()/3, 0))
		}
	}
	return d.sel.render(d.selPane(), d.vp.View()) + "\n" + d.find.bar(d.width, "")
}

// selPane is the output pane as a selection reads it.
func (d *detail) selPane() selPane {
	return selPane{lines: d.feedLines, anchors: d.anchors, vp: &d.vp}
}

// landAtFailure opens a finished, failed attempt where it failed (#597)
// rather than at the top of its tail: a check_failed attempt at the first
// line its check produced, since the step's own output succeeded and the
// check's is the only record of why, and any other failure at its end. It
// moves the viewport without setting following — T3.3's lie again.
func (d *detail) landAtFailure() {
	if reason := d.runByID(d.displayRun).FailureReason; reason != nil && *reason == "check_failed" {
		check := make(map[int64]bool)
		for i, seq := range d.recordSeqs() {
			if d.records[i].Phase == "check" {
				check[seq] = true
			}
		}
		for y, a := range d.anchors {
			if a.rec != 0 && check[a.rec] {
				d.vp.SetYOffset(y)
				return
			}
		}
	}
	// The end of the attempt, which the feed may follow with later
	// attempts' folds: its last anchored line sits at the pane's bottom.
	for y := len(d.anchors) - 1; y >= 0; y-- {
		if d.anchors[y].rec != 0 {
			d.vp.SetYOffset(max(y+2-d.vp.Height(), 0))
			return
		}
	}
	d.vp.GotoBottom()
}

// outputEmptyState distinguishes the reasons a pane can have no output: they
// are different problems and only one of them is worth waiting on.
func (d *detail) outputEmptyState() (string, bool) {
	switch {
	case d.selectedRun == 0:
		return "no attempt selected", true
	case d.noTranscript:
		return "this step wrote no transcript (a gate, a skipped step, or a condition)", true
	case d.fetching && len(d.records) == 0:
		return "loading transcript…", true
	case d.fetchErr != nil && len(d.records) == 0:
		return "transcript unavailable — it may have been pruned", true
	case len(d.records) == 0:
		return "no output yet", true
	default:
		return "", false
	}
}

// outputLines renders the pane's records at the pane's level. The rendering
// itself is outputlines.go's, shared with the chat workspace (task 071).
func (d *detail) outputLines() []string {
	lines, _ := d.outputLinesAt(codeLabels{})
	return lines
}

// outputLinesAt is outputLines with the per-line provenance the paused anchor
// needs, and is where the pane's render pass opens and closes.
// feedLinesAt is what the pane draws: the displayed attempt's lines — or
// what it says when it has none — placed among the task's other attempts
// (task 168.4).
func (d *detail) feedLinesAt() ([]string, []lineAnchor) {
	width := max(d.width, 1)
	if body, ok := d.outputEmptyState(); ok {
		return d.feedWrap([]string{styleDim.Render("  " + body)}, []lineAnchor{{}}, width)
	}
	lines, anchors := d.outputLinesAt(codeLabels{copy: true})
	return d.feedWrap(lines, anchors, width)
}

func (d *detail) outputLinesAt(labels codeLabels) ([]string, []lineAnchor) {
	note := ""
	if d.truncated {
		// Naming the key here is the whole point of T4.11: this line is the
		// one moment a reader is looking straight at the missing output, so
		// it is where the way to the rest of it belongs.
		note = "… earlier output truncated — press " + opName(keymap.Editor) + " for the whole transcript"
	}
	d.mdcache.begin()
	defer d.mdcache.sweep()
	return outputLinesAt(d.records, d.recordSeqs(), d.level.get(), max(d.width, 1),
		lineOpts{
			expandKey: "v", truncatedNote: note, raw: d.raw.get(),
			hyperlinks: d.links.get(), cache: &d.mdcache,
			// One line per tool call, its outcome on the same line, folded
			// until enter opens it (task 168.4) — the chat's form of a call.
			toolChecks: true, expanded: d.callExpanded, expandHint: "enter",
			latestPlan: true, labels: labels,
		})
}

// callExpanded is the lineOpts predicate over expandedCalls.
func (d *detail) callExpanded(call string, _ int64) bool {
	return call != "" && d.expandedCalls[call]
}

// toggleCall unfolds or folds one tool call of the displayed attempt.
func (d *detail) toggleCall(call string) {
	if call == "" {
		return
	}
	if d.expandedCalls == nil {
		d.expandedCalls = map[string]bool{}
	}
	if d.expandedCalls[call] {
		delete(d.expandedCalls, call)
	} else {
		d.expandedCalls[call] = true
	}
	d.outputDirty = true
}

// newestCallInView is the tool call nearest the bottom of the pane's window
// — while following, the call the agent made last — or "" when the window
// shows none. It is what enter on the Output tab toggles.
func (d *detail) newestCallInView() string {
	top := d.vp.YOffset()
	for y := min(top+d.vp.Height(), len(d.anchors)) - 1; y >= top; y-- {
		if c := d.anchors[y].call; c != "" {
			return c
		}
	}
	return ""
}

// plain is a record with the blank gutter: assistant prose and command
// output, which sit flush against the pane's edge.
func plain(text string, style lipgloss.Style, isOutput bool) paneLine {
	return paneLine{
		gutter:      gutterNone,
		gutterStyle: style,
		segs:        []segment{{text: text, style: style}},
		isOutput:    isOutput,
	}
}

// marked is a record whose two-column gutter is a glyph in its own style.
func marked(glyph, text string, style lipgloss.Style) paneLine {
	return paneLine{
		gutter:      glyph,
		gutterStyle: style,
		segs:        []segment{{text: text, style: style}},
	}
}

// toolUseLine renders tool invocations as name plus subject. The name is
// what the agent chose to run and stays in the tool color; the subject is
// what it ran it on and is dimmed, so a column of tool calls scans by name
// while still saying what each one touched. A tool whose arguments yielded
// no subject renders exactly as it did before T4.14 — its bare name.
// toolUsePane lays out tool invocations as name plus subject. The name is
// what the agent chose to run and stays in the tool color; the subject is
// what it ran it on and is dimmed, so a column of tool calls scans by name
// while still saying what each one touched. A tool whose arguments yielded no
// subject renders exactly as it did before T4.14 — its bare name.
//
// skills is the window's skillLoadsAtCalls (task 124.12). A tool whose call
// loaded a skill draws as that load — `skill <name> <args>` in place of
// `Skill <name>` — and in a record of several calls only its own part
// changes. A failed load turns the gutter too, so the line reads as a failure
// from its first cell.
func toolUsePane(tools []apiclient.TranscriptTool, skills map[string]apiclient.TranscriptRecord) paneLine {
	segs := make([]segment, 0, len(tools)*3)
	gutterStyle := styleTool
	for i, t := range tools {
		if i > 0 {
			segs = append(segs, segment{text: ", ", style: styleDim})
		}
		if load, ok := skillAtCall(t, skills); ok {
			segs = append(segs, skillSegs(load)...)
			if load.Error != "" {
				gutterStyle = styleBad
			}
			continue
		}
		segs = append(segs, segment{text: t.Name, style: styleTool})
		if t.Summary != "" {
			segs = append(segs, segment{text: " " + t.Summary, style: styleDim})
		}
	}
	return paneLine{
		gutter:      gutterTool,
		gutterStyle: gutterStyle,
		segs:        segs,
	}
}

// skillAtCall is the skill load drawn at a tool's call, if one is.
func skillAtCall(t apiclient.TranscriptTool, skills map[string]apiclient.TranscriptRecord) (apiclient.TranscriptRecord, bool) {
	if t.CallID == "" {
		return apiclient.TranscriptRecord{}, false
	}
	load, ok := skills[t.CallID]
	return load, ok
}

// failedSkillCalls is what quiet keeps of a tool_use record: the calls whose
// skill load failed, which are drawn as that failure.
func failedSkillCalls(tools []apiclient.TranscriptTool, skills map[string]apiclient.TranscriptRecord) []apiclient.TranscriptTool {
	var out []apiclient.TranscriptTool
	for _, t := range tools {
		if load, ok := skillAtCall(t, skills); ok && load.Error != "" {
			out = append(out, t)
		}
	}
	return out
}

// renderResult renders the terminal record, reporting whether it produced a
// line at all. On success it shows the outcome and nothing else: every
// dialect's result text repeats assistant messages already on screen —
// cursor's is the entire turn concatenated — so printing it again is the same
// words twice. The text is kept when nothing else rendered, which is what a
// codex turn with no agent_message looks like, and always on error, where it
// is the error and may be the only content there is.
//
// levelQuiet suppresses the outcome branch and only that branch. The other
// two are meanings of the record rather than level rules — §15 states them as
// such — and a display level is not allowed to hide a failure, which in a
// step run has no other line carrying it, nor to reduce a turn that produced
// no prose at all to a bare `── turn N ──` with nothing under it.
//
// sawOutput is unperturbed by what quiet hides: it is set only by the
// assistant-document path, so dropping the tool lines cannot change which
// branch is taken, and the !sawOutput fallback fires at quiet exactly when it
// fires everywhere else.
func renderResult(rec apiclient.TranscriptRecord, sawOutput bool, level outputLevel) (paneLine, bool) {
	if rec.IsError {
		return marked("✗ ", firstNonEmpty(rec.Message, rec.ResultText, "run failed"), styleBad), true
	}
	if !sawOutput {
		return marked("✓ ", firstNonEmpty(rec.ResultText, "run finished"), styleOK), true
	}
	if level == levelQuiet {
		return paneLine{}, false
	}
	return marked("✓ ", resultOutcome(rec, level), styleOK), true
}

// resultOutcome is the one-line summary that replaces a repeated result text.
// Plain token counts are deliberately absent — the attempt's own timeline row
// already carries them, and the point of this line is to stop saying things
// twice. Cost is here because it is reported nowhere else in this view.
//
// Task 066 widened it by level rather than unconditionally. levelCompact is
// byte-for-byte what it always rendered: that level means "what the agent
// said and did, nothing else", and how long a run took is neither. From
// normal up it carries what the run said about itself, and the per-model and
// cache breakdown — the part that is several lines, not several words — is
// verbose only. levelQuiet does not reach here at all: it drops the outcome
// line rather than shortening it further (see renderResult), which is why the
// short form below is `== levelCompact` and not "compact and below".
func resultOutcome(rec apiclient.TranscriptRecord, level outputLevel) string {
	if level == levelCompact {
		if rec.CostUSD != nil {
			return fmt.Sprintf("done · %s", formatCost(rec.CostUSD))
		}
		return "done"
	}
	parts := []string{"done"}
	if rec.DurationMS > 0 {
		elapsed := formatAgentDuration(rec.DurationMS)
		if level == levelVerbose && rec.APIDurationMS > 0 {
			elapsed += fmt.Sprintf(" (%s api)", formatAgentDuration(rec.APIDurationMS))
		}
		parts = append(parts, elapsed)
	}
	if rec.NumTurns > 0 {
		parts = append(parts, plural(rec.NumTurns, "turn", "turns"))
	}
	// The ordinary reasons are not printed: every successful claude run ends
	// `end_turn`/`completed`, so naming them on every line would spend two
	// columns saying nothing. An unusual one is exactly what distinguishes
	// "the model finished" from "it hit a limit".
	if rec.StopReason != "" && rec.StopReason != "end_turn" {
		parts = append(parts, "stop: "+rec.StopReason)
	}
	if rec.TerminalReason != "" && rec.TerminalReason != "completed" {
		parts = append(parts, rec.TerminalReason)
	}
	if n := len(rec.PermissionDenials); n > 0 {
		parts = append(parts, fmt.Sprintf("%d denied", n))
	}
	if rec.CostUSD != nil {
		parts = append(parts, formatCost(rec.CostUSD))
	}
	line := strings.Join(parts, " · ")
	if level != levelVerbose {
		return line
	}
	return line + resultBreakdown(rec)
}

// resultBreakdown is the verbose-only tail of the result line: the cache
// split the two plain token counts do not account for, and the per-model
// share of a run. They ride as newline-separated segments of the same record
// rather than as records of their own, so the pane's own wrapping gives them
// the hanging indent under the ✓ for free.
func resultBreakdown(rec apiclient.TranscriptRecord) string {
	var b strings.Builder
	if rec.CacheReadTokens > 0 || rec.CacheWriteTokens > 0 {
		fmt.Fprintf(&b, "\ncache %d read / %d written",
			rec.CacheReadTokens, rec.CacheWriteTokens)
	}
	for _, u := range rec.ModelUsage {
		fmt.Fprintf(&b, "\n%s · %d in / %d out", u.Model, u.InputTokens, u.OutputTokens)
		if u.CacheReadTokens > 0 {
			fmt.Fprintf(&b, " · %d cached", u.CacheReadTokens)
		}
		if u.CostUSD != nil {
			fmt.Fprintf(&b, " · %s", formatCost(u.CostUSD))
		}
	}
	return b.String()
}

// fieldOf reads one string field out of a record's raw JSON — the annotation
// fields TranscriptRecord does not name individually.
func fieldOf(raw json.RawMessage, key string) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// recordFromChunk converts a live-output chunk into the same record shape the
// normalized transcript delivers, so one renderer serves both.
func recordFromChunk(n apiclient.OutputNote) apiclient.TranscriptRecord {
	rec := apiclient.TranscriptRecord{Type: n.Type, Raw: n.Payload}
	if len(n.Payload) > 0 {
		// Field names match by construction: the chunk payloads and the
		// normalized records are the same vocabulary (§13.3).
		_ = json.Unmarshal(n.Payload, &rec)
		rec.Type = n.Type
	}
	return rec
}

// ---------------------------------------------------------------------------
// Fan-out failure attribution (#316).
//
// A parent blocked on `lane_failed` used to render the reason and nothing
// else: which lane, which task and what *that* lane was stuck on were three
// separate lookups a reader had to do by hand. The engine already names the
// lane — join.go writes it for both `lane_failed` and `merge_conflict`, and
// derive.go names the offending line, id or bound for `fan_out_invalid` and
// `fan_out_limit` — so this is a rendering change and nothing else: the
// message is lifted onto the header and the fan_out step row, and the lane's
// own block reason is added beside it from the lane rows.
// ---------------------------------------------------------------------------

// laneBlameLines are the header's attribution block, empty for every task
// that is not parked on a fan-out failure.
func (d *detail) laneBlameLines() []string {
	b, ok := d.laneBlame()
	if !ok {
		return nil
	}
	width := max(d.width, 1)
	lines := []string{ansi.Truncate(b.headLine(styleBad), width, "…")}
	for _, line := range b.messageLines() {
		lines = append(lines, ansi.Truncate(styleDim.Render("      "+line), width, "…"))
	}
	if tail := b.laneFactLine(styleWarn); tail != "" {
		lines = append(lines, ansi.Truncate(styleWarn.Render("      ")+tail+
			styleDim.Render("   "+opName(keymap.Lane)+" open the lane"), width, "…"))
	}
	return lines
}

// laneBlameStepLines are the same attribution on the `fan_out` step row,
// where a reader walking the timeline meets the failure first.
func (d *detail) laneBlameStepLines(r apiclient.StepRun, indent string) []string {
	if r.StepType != stepTypeFanOut {
		return nil
	}
	b, ok := d.laneBlame()
	if !ok || b.reason == "" {
		return nil
	}
	if newest, found := d.newestFanOutRun(); !found || newest.ID != r.ID {
		// Only the attempt the task is parked on. An earlier fan_out attempt
		// that was retried is history, and its lanes are not the ones the
		// jump would open.
		return nil
	}
	line := styleBad.Render(indent + "↳ ")
	switch {
	case b.laneID != "" && b.taskID != 0:
		line += styleBad.Render(fmt.Sprintf("lane %s (task %d)", strconv.Quote(b.laneID), b.taskID))
	case b.taskID != 0:
		line += styleBad.Render(fmt.Sprintf("lane task %d", b.taskID))
	default:
		line += renderReason(b.reason, styleBad)
	}
	if fact := b.laneFactLine(styleBad); fact != "" {
		line += styleBad.Render("  ·  ") + fact
	}
	out := []string{line}
	if b.taskID != 0 {
		out[0] += styleDim.Render("   " + opName(keymap.Lane) + " open the lane")
	}
	for _, m := range b.messageLines() {
		out = append(out, styleDim.Render(indent+"  "+m))
	}
	if d.width > 0 {
		for i, line := range out {
			out[i] = ansi.Truncate(line, d.width, "…")
		}
	}
	return out
}

// messageLines is the engine's own sentence, minus the lane it opens with
// when that lane is already named on the line above. `merge_conflict` carries
// the conflicted paths after it, which are the point of showing it at all.
func (b laneBlame) messageLines() []string {
	message := strings.TrimSpace(b.message)
	if message == "" {
		return nil
	}
	out := make([]string, 0, 4)
	for _, line := range strings.Split(message, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// headLine is the attribution's first line — `⚠ lane failed · lane_failed ·
// lane "b" · task 12` — the reason in words with its raw code dim beside it
// (task 129.7 decision 3), and the rest in style.
func (b laneBlame) headLine(style lipgloss.Style) string {
	tail := ""
	if b.laneID != "" {
		tail += "  ·  lane " + strconv.Quote(b.laneID)
	}
	if b.taskID != 0 {
		tail += "  ·  task " + strconv.FormatInt(b.taskID, 10)
	}
	return style.Render("  ⚠ ") + renderReason(b.reason, style) + style.Render(tail)
}

// laneFactLine is what the engine's message does not carry: the lane's own
// state and the reason *it* is stuck on, rendered in style with the reason's
// raw code dim.
func (b laneBlame) laneFactLine(style lipgloss.Style) string {
	if b.state == "" {
		return ""
	}
	line := style.Render("the lane is " + stateWords(b.state))
	if b.block == "" {
		return line
	}
	return line + style.Render(" on ") + renderReason(b.block, style)
}
