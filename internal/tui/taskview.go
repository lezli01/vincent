package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

// taskViewTab names the full-screen task surfaces. Overview is the landing
// tab (task 129 decision 1, which supersedes only the "(default)" clause of
// task 049 decision 2): a fresh open lands on the screen that answers the
// question the task's state raises, and `0` reaches it from anywhere. The
// timeline — now labelled Steps — keeps `1`, and every other digit keeps its
// tab: digits bind to tabs and never to positions, so the enum's integer
// order is free to change and nothing persists it. Workflow was appended
// (task 051) so 1-4 stayed on the tabs task 049 built the muscle memory on,
// and Pull Request after it for the same reason (task 068).
//
// The strip is drawn in two groups (taskTabPrimary): Overview, Output and
// Diff first, then the rest dimmed. tabs() returns that drawn order, and the
// cycle and the mouse walk it, so tab/⇧tab move across the screen the way the
// eye does rather than in digit order.
//
// Step Details (issue #323) is inserted **before** Pull Request rather than
// after it, which supersedes 068.3's placement decision. What 068.3 was
// protecting survives whole: digits bind to tabs and not to positions, and
// Step Details is unconditional, so no tab's number moves when the
// pull-request tab is absent — `6` is Step Details either way, and `7` does
// nothing when nothing is linked, exactly as `6` did before it. What is
// genuinely paid is that `6` changes meaning once, for a reader who has a
// linked pull request and had learned the old number; that cost was accepted
// deliberately.
//
// Pull Request is still the only **conditional** tab: it exists only for a
// task with a live pull-request link and a usable integration, and it stays
// last on the strip, so its absence shortens the cycle and moves nothing. Its
// absence is not free for the *cycle*, which used to be modulo taskTabCount
// and would otherwise land on a tab that is not on the strip. taskView.tabs is
// the strip as it currently stands, and tab/⇧tab walk that instead.
type taskViewTab int

const (
	taskTabOverview taskViewTab = iota
	taskTabSteps
	taskTabDetails
	taskTabOutput
	taskTabDiff
	taskTabWorkflow
	taskTabStepDetails
	taskTabPull
	taskTabCount
)

type taskTabHit struct {
	tab    taskViewTab
	x0, x1 int
}

// taskView is the routed workspace for one task. It keeps detail as one
// sub-model because the attempt cursor owns the transcript and diff state, but
// gives each way of reading that state the entire viewport.
type taskView struct {
	// handoff is the Overview's read of the task's handoff (task 137.11).
	handoff handoffFetch
	// projectScope is the root's selected project (task 132.2), stored for
	// the item that scopes this view to it.
	projectScope

	detail *detail
	tab    taskViewTab
	// linkedSel is the Overview's Linked-card row under the cursor, 1-based,
	// and 0 while ↑/↓ have not moved onto the card (task 168.7): then enter
	// is the frame's link, and on a row it opens that row.
	linkedSel int
	popup     bool
	// evidence is the Overview failure card's one transcript fetch (task
	// 129.13), keyed by the failing attempt so an event never refetches it.
	evidence failureEvidence
	// diagnosis is the failure card's read of the chat that last diagnosed
	// this stop (#1087), keyed by that chat.
	diagnosis taskDiagnosis
	// outcome is the Overview outcome card's diff and commits fetches (task
	// 129.14), one each per open of the task, never refetched on an event.
	outcome outcomeFetch
	// workflow is the §15 workflow-graph tab (task 051). It is a sub-model
	// rather than more fields here because it owns a viewport and a
	// selection, and because the graph component is shared with the
	// workflows screen.
	workflow *workflowTab

	// pull is this task's pull-request row (task 052.6), refetched rather
	// than snapshotted: draft, state and merged status are live by nature.
	// thenOp is a task operation the board asked for with the open
	// (selectTaskMsg.then), run once the task has loaded; thenID is the
	// task it is for.
	thenOp keymap.Op
	thenID int64
	// pullFormPending is a create-a-pull-request intent that arrived before
	// the section it needs (task 069). The Pull Requests takeover picks a
	// task and navigates here, and the form needs the daemon's prefill, so
	// the intent waits for the fetch rather than opening an empty form.
	pullFormPending bool
	// pullKept is a step that kept the Pull request tab before the next
	// task's pull row said whether it has one (#1157): if it has none, the
	// tab falls back to where a fresh open lands, pullFallback.
	pullKept     bool
	pullFallback taskViewTab
	// createPR is the pull-request form, open only while a human has it up.
	pull       apiclient.GitHubTaskPull
	pullLoaded bool
	pullErr    string
	createPR   *createPRForm
	// pullTab is the §15 Pull Request tab (task 068). Its checks are fetched
	// and never stored, so it holds a rollup and a cursor and nothing else —
	// everything about the pull request itself is read off `pull` above, so
	// the tab and the Task Details section cannot disagree about what is
	// linked.
	pullTab taskPullTab
	// pullMerge and pullComment are the Pull Request tab's two popups (task
	// 068.4), open only while a human has one up. Close, reopen and re-run
	// confirm inline instead, on pullTab.confirm.
	pullMerge   *pullMergeForm
	pullComment *pullCommentForm

	// chats is every chat opened on this task, closed ones included (task
	// 119), for the Task Details tab's Chats section. Fetched rather than
	// derived from the task: the task carries only the open one's id.
	chats    []apiclient.Chat
	chatsErr string

	connected bool
	width     int
	height    int
	// termW is the terminal's width, railTop and railW where the wide layout
	// drew the steps (taskworkspace.go).
	termW, railTop, railW int

	// details is the Task Details tab's inspector. popupDetails is the
	// second instance of the same pane, owned by whichever answer, repair or
	// follow-up popup is open (task 059): a popup's reading position is its
	// own, and switching to Task details inside the popup must not move the
	// workspace tab behind it.
	details      detailsPane
	popupDetails detailsPane
	popupTab     popupTab

	// stepDetails is the Step Details tab's pane (issue #323). It holds a
	// scroll offset and the strip's geometry and no selection of its own:
	// which attempt is being read is detail.selectedRun, shared with Output,
	// Diff and the timeline (task 049 decision 4).
	stepDetails stepDetailsPane

	tabHits []taskTabHit
	// tabY is the body row the tab strip is drawn on, under the task's title
	// rows (task 129.9); bodyY is where the tab's own body starts.
	tabY  int
	bodyY int

	// stack is the chain of tasks this workspace was opened *through* — the
	// parents and lanes a reader drilled down from (#316). `esc` pops one
	// before it falls through to the board, so three lanes deep is three
	// presses. A task opened from the board arrives with an empty stack,
	// because there is nothing behind it but the board.
	stack []int64
	// stackPush is the task the next selectTaskMsg should push, and stackKeep
	// says that message is a pop and must leave the stack alone. Both are
	// fields rather than fields on the message because selectTaskMsg is the
	// board's, shared with every other way of opening a task.
	stackPush int64
	stackKeep bool
	// back is where esc lands once the stack is empty: the screen a fresh
	// open named (selectTaskMsg.back), the board for the board's own open,
	// and otherwise the human's tab (viewLastTab, #789).
	// Pushes and pops keep it, so drilling into a lane and back out still
	// ends there.
	back viewID
	// pendingFailure is the lane `N` opened, still loading: when it has, the
	// workspace lands on its first failure (landPendingFailure). Set by the
	// root alongside pushTask, for the same reason stackPush is a field.
	pendingFailure int64
	// leftTab is the tab each task on the stack was left on, so a pop puts
	// the reader back where they were rather than on the Overview a fresh
	// open lands on (task 129.12).
	leftTab map[int64]taskViewTab
	// crumb is the breadcrumb label each task on the stack was left with —
	// `#id`, or `lane #id name` for a fan-out lane — recorded at push time
	// because the stack holds only ids (task 129.9).
	crumb map[int64]string
	// alive reports whether a task on the stack can still be opened, so an
	// archived or vanished one is dropped from the stack rather than popped
	// to. Injected so the walk is testable without a daemon; nil asks one.
	alive func(id int64) (state string, ok bool)

	// lanes are this task's fan-out lanes in merge order (§7.6), from the
	// existing GET /v1/tasks?parent_id= listing. It is the workspace's own
	// copy: the Workflow tab keeps a map keyed by lane id for its captions,
	// and this is a list because everything here — the Output pane's
	// selector, the Pull Request tab's rows, the `l` jump — walks merge order.
	lanes       []apiclient.Task
	lanesTaskID int64
	// laneAts is where each unsettled lane of a parent waiting on its lanes
	// is — step, attempt, a repeated failure (#1067) — keyed by lane and
	// read once per change of its row; laneAtsParent is the parent it is for.
	laneAts       map[int64]laneAt
	laneAtsParent int64
	// laneSel indexes lanes for the Output pane's lane selector. -1 is the
	// task's own output, which is where the pane starts and returns to.
	laneSel int
	// laneFromTimeline says laneSel was set by the Steps cursor standing on
	// a lane row (followTimelineLane), and so is the timeline's to clear.
	laneFromTimeline bool
	// laneDetail is the selected lane's own sub-model, and therefore the one
	// extra live subscription the Output pane is allowed to hold. Exactly one
	// at a time, torn down when the selection moves and when the workspace
	// leaves the fan-out: interleaving every lane would open 64 streams at
	// task 051 decision 1's expense and render lossy besides, because the
	// daemon drops live chunks for a slow subscriber (§13.3). The transcript
	// file stays the durable copy; this is a view, not a second store.
	laneDetail *detail
	// lanePulls is each lane task's pull request, keyed by lane task id. It
	// is one project listing rather than one call per lane — the same rule
	// the check rollup follows, one call for one screen.
	lanePulls map[int64]apiclient.GitHubPullRequest
	// overview is the Overview tab's scroll pane (#799 W1): a frame taller
	// than the screen scrolls, with the cue, rather than losing its last
	// rows. overviewTask is the task its offset belongs to, so another
	// task's Overview opens at its top.
	overview     scrollPane
	overviewTask int64
}

// popupTab names the two tabs the three §6/§7.4 form popups carry (task 059).
// The form is first: the popup opened to ask something, and Task details is
// the reference you reach for while answering it.
type popupTab int

const (
	popupTabForm popupTab = iota
	popupTabDetails
	popupTabCount
)

func newTaskView(detail *detail) *taskView {
	return &taskView{
		detail: detail, connected: true, workflow: newWorkflowTab(), laneSel: -1,
		overview: newScrollPane(1, 1, true),
	}
}

func (t *taskView) title() string {
	if t.detail.taskID == 0 {
		return "Task"
	}
	return fmt.Sprintf("Task #%d", t.detail.taskID)
}

func (t *taskView) setClient(c *apiclient.Client) tea.Cmd {
	return t.detail.setClient(c)
}

func (t *taskView) setConnected(ok bool) { t.connected = ok }

func (t *taskView) capturesInput() bool {
	return t.popup || t.pullTab.confirm != nil || t.detail.capturesInput() ||
		t.laneDetail != nil && t.laneDetail.find.typing // a lane's search (#1154)
}

func (t *taskView) paste(text string) tea.Cmd {
	if !t.popup {
		return nil
	}
	if f := t.createPR; f != nil {
		return f.paste(text)
	}
	if f := t.pullComment; f != nil {
		return f.paste(text)
	}
	if t.pullMerge != nil {
		return nil
	}
	if f := t.detail.followUp; f != nil {
		return f.paste(text)
	}
	if f := t.detail.repair; f != nil {
		return f.paste(text)
	}
	if f := t.detail.form; f != nil {
		return f.paste(text)
	}
	return nil
}

func (t *taskView) bindingContext() bindingContext {
	if t.createPR != nil {
		return ctxCreatePR
	}
	// The pull-request writes' popups and prompt own the footer and the ?
	// sheet while they own the keyboard (task 068.4).
	if t.popup && t.pullMerge != nil {
		return ctxPullMerge
	}
	if t.popup && t.pullComment != nil {
		return ctxPullComment
	}
	if t.pullTab.confirm != nil {
		return ctxPullConfirm
	}
	// While a form popup owns the keyboard it owns the footer and the ? sheet
	// too. Without these three arms both described the tab underneath, which
	// is what kept the rows tasks 025 and 027 registered unreachable from the
	// footer on the shipped surface (task 059).
	if t.popup {
		switch {
		case t.detail.followUp != nil:
			return ctxFollowUpForm
		case t.detail.repair != nil:
			return ctxRepairForm
		case t.detail.form != nil:
			return ctxForm
		}
	}
	if t.tab == taskTabOutput && t.outputPane().find.active() || t.tab == taskTabDiff && t.detail.diff.find.active() {
		return ctxPaneFind
	}
	switch t.tab {
	case taskTabOverview:
		return ctxTaskOverview
	case taskTabDetails:
		return ctxTaskDetails
	case taskTabOutput:
		return ctxOutput
	case taskTabDiff:
		return ctxDiff
	case taskTabWorkflow:
		return ctxTaskWorkflow
	case taskTabStepDetails:
		return ctxTaskStepDetails
	case taskTabPull:
		return ctxTaskPull
	default:
		return ctxTimeline
	}
}

func (t *taskView) target() taskActions { return t.detail.target() }

func (t *taskView) update(msg tea.Msg) (panel, tea.Cmd) {
	switch m := msg.(type) {
	case failureEvidenceMsg:
		t.applyFailureEvidence(m)
		return t, nil
	case taskDiagnosisMsg:
		t.applyDiagnosis(m)
		return t, nil
	case outcomeDiffMsg:
		t.applyOutcomeDiff(m)
		return t, nil
	case outcomeCommitsMsg:
		t.applyOutcomeCommits(m)
		return t, nil
	case handoffItemsMsg:
		t.applyHandoffItems(m)
		return t, nil
	}
	p, cmd := t.route(msg)
	// After every message: the one that loaded a blocked or finished task,
	// or moved the reader onto the Overview, is the one that fetches the
	// failure card's evidence and the outcome card's diff and commits.
	return p, tea.Batch(cmd, t.syncFailureEvidence(), t.syncDiagnosis(), t.syncOutcome(), t.landPendingFailure(), t.syncHandoff(),
		t.syncDiffScope())
}

func (t *taskView) route(msg tea.Msg) (panel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		t.width, t.height, t.termW = msg.Width, msg.Height, msg.Width
		return t, t.detail.update(msg)
	case gotoTaskTabMsg:
		return t, t.setTab(msg.tab)
	case selectTaskMsg:
		t.linkedSel = 0
		// Which of the three ways this task was opened decides what happens
		// to the back stack: a jump pushes what it left, a pop keeps what it
		// already truncated, and every other route — the board, the palette,
		// the pull-request takeover — starts fresh.
		restore, restoreTab := false, taskTabOverview
		switch {
		case t.stackKeep:
			t.stackKeep = false
			restoreTab, restore = t.leftTab[msg.id]
		case t.stackPush != 0:
			t.stack = append(t.stack, t.stackPush)
			t.stackPush = 0
		default:
			t.stack, t.leftTab, t.crumb = nil, nil, nil
			t.back = msg.back
			if t.back == viewHome && !msg.fromBoard {
				t.back = viewLastTab
			}
		}
		if msg.id != t.pendingFailure {
			t.pendingFailure = 0
		}
		// Only a fresh open lands on the Overview (task 129.12). A pop
		// restores the tab the reader left that task on, and the pull
		// requests takeover's create route lands where its form belongs.
		landing := taskTabOverview
		if t.wide() {
			// The steps and the details are already beside the tabs, so the
			// wide layout opens on what the task is saying.
			landing = taskTabOutput
		}
		switch {
		case msg.openPR:
			landing = taskTabPull
		case restore:
			landing = restoreTab
		}
		t.tab = taskTabOverview
		t.workflow = newWorkflowTab()
		t.details.reset()
		t.popupDetails.reset()
		t.stepDetails.reset()
		t.popup = false
		t.createPR = nil
		t.pullMerge, t.pullComment = nil, nil
		t.pull, t.pullLoaded, t.pullErr = apiclient.GitHubTaskPull{}, false, ""
		t.detail.pullRecord = nil
		t.pullTab = taskPullTab{}
		t.pullFormPending = msg.openPR
		t.thenOp, t.thenID = msg.then, msg.id
		t.chats, t.chatsErr = nil, ""
		t.outcome = outcomeFetch{}
		t.detail.active = true
		laneCmd := t.resetLanes()
		openCmd := t.detail.open(msg.id, msg.state)
		// After the open, so a tab that fetches on activation — Diff, the
		// Workflow graph, the checks — fetches for this task.
		// A step to the neighbouring task keeps the tab it was pressed on
		// (#1157): stepping through the cards to read each one's diff should
		// not need tab pressed after every step. Settled here, after the
		// reset, so the strip is the next task's. The Pull request tab is not
		// on it until the pull row lands; leaveAbsentPullTab falls back then.
		t.pullKept = false
		if msg.keep && !msg.openPR {
			switch {
			case msg.keepTab == taskTabPull:
				t.pullKept, t.pullFallback = true, landing
				landing = taskTabPull
			case msg.keepTab == taskTabDetails, slices.Contains(t.tabs(), msg.keepTab):
				landing = msg.keepTab
			}
		}
		var tabCmd tea.Cmd
		if landing == taskTabPull {
			// Set rather than setTab: the tab is not on the strip until the
			// pull row lands, and leaveAbsentPullTab moves off it then if the
			// task turns out to have none.
			t.tab = taskTabPull
		} else {
			tabCmd = t.setTab(landing)
		}
		// A task already loaded (reopened) runs the board's operation now;
		// otherwise the fetch that loads it does.
		return t, tea.Batch(openCmd, tabCmd, t.pullCmd(), laneCmd, t.lanesCmd(), t.chatsCmd(), t.runThen())
	case viewActivatedMsg:
		if msg.id != viewTask {
			return t, nil
		}
		t.detail.active = true
		return t, tea.Batch(t.detail.loadCmd(), t.detail.syncStream(), t.pullCmd(),
			t.lanesCmd(), t.syncLaneDetail(), t.chatsCmd())
	case viewDeactivatedMsg:
		if msg.id != viewTask {
			return t, nil
		}
		t.detail.active = false
		t.popup = false
		t.clearSelection()
		// The outcome card's fetches are per open; leaving the workspace
		// ends the open.
		t.outcome = outcomeFetch{}
		// The lane subscription belongs to a screen nobody is looking at.
		return t, tea.Batch(t.detail.syncStream(), t.syncLaneDetail())
	case tea.KeyPressMsg:
		t.clearSelection()
		if msg.String() != opKey(keymap.QuickCopy) {
			t.outputPane().quick.reset()
		}
		return t, t.updateKey(msg)
	case tea.MouseClickMsg:
		t.clearSelection()
		return t, t.updateClick(msg)
	case tea.MouseWheelMsg:
		return t, t.updateWheel(msg)
	case tea.MouseMotionMsg:
		row, col := t.outputCell(msg.X, msg.Y)
		pane := t.outputPane()
		return t, pane.sel.motion(pane.selPane(), row, col)
	case tea.MouseReleaseMsg:
		return t, t.updateRelease()
	case selScrollMsg:
		pane := t.outputPane()
		if msg.sel != &pane.sel {
			return t, nil
		}
		cmd := pane.sel.scroll(pane.selPane())
		pane.syncFollowToViewport()
		return t, cmd
	case taskWorkflowMsg:
		t.applyWorkflow(msg)
		return t, nil
	case taskLanesMsg:
		t.applyLanes(msg)
		return t, nil
	case taskLaneListMsg:
		return t, tea.Batch(t.applyLaneList(msg), t.syncLaneAts())
	case laneAtMsg:
		t.applyLaneAt(msg)
		return t, nil
	case taskLanePullsMsg:
		t.applyLanePulls(msg)
		return t, nil
	case navPopMsg:
		return t, t.applyPop(msg)
	case taskPullMsg:
		t.applyPull(msg)
		return t, nil
	case taskChatsMsg:
		t.applyChats(msg)
		return t, nil
	case taskChecksMsg:
		t.applyChecks(msg)
		return t, nil
	case taskChecksTickMsg:
		// The tick is dropped unless the tab is still open on the same task:
		// a human who has moved on is not asking GitHub anything.
		if msg.taskID != t.detail.taskID || t.tab != taskTabPull || !t.detail.active {
			return t, nil
		}
		return t, tea.Batch(t.checksCmd(), t.checksTickCmd())
	case taskPullCreatedMsg:
		return t, t.applyCreatedPull(msg)
	case pullWriteMsg:
		return t, t.applyPullWrite(msg)
	case pullCommentEditMsg:
		if t.pullComment != nil {
			t.pullComment.applyEdit(msg)
		}
		return t, nil
	case createPREditMsg:
		if t.createPR != nil {
			t.createPR.applyEdit(msg)
		}
		return t, nil
	case openedURLMsg:
		// Every view sees this; only the one a human is looking at should
		// speak for it.
		if !t.detail.active {
			return t, nil
		}
		if msg.err != nil {
			t.status().result(openFailure(msg), true)
		}
		return t, nil
	case noteMsg:
		// A reconciler tick that linked or unlinked this task's pull request
		// re-reads the section; the detail sub-model still sees the note.
		cmd := tea.Batch(t.detail.update(msg), t.laneUpdate(msg))
		if ev, ok := msg.note.(apiclient.EventNote); ok {
			cmd = tea.Batch(cmd, t.chatNoteCmd(ev.Event), t.handoffNoteCmd(ev.Event),
				t.laneNoteCmd(ev.Event))
		}
		if ev, ok := msg.note.(apiclient.EventNote); ok &&
			ev.Event.Type == eventTaskGitHubPullChanged {
			cmds := []tea.Cmd{cmd, t.pullCmd()}
			if t.tab == taskTabPull {
				// The reconciler moved the link; the checks under it are
				// about a different pull request now.
				cmds = append(cmds, t.checksCmd())
			}
			return t, tea.Batch(cmds...)
		}
		return t, cmd
	}
	// Everything that is not a key press, a click or one of the arms above
	// reaches both sub-models. Each one guards on its own task, attempt and
	// stream id, so a message for the parent is ignored by the lane and the
	// other way round — which is what lets the lane pane be an ordinary
	// detail rather than a second, thinner copy of one.
	cmd := tea.Batch(t.detail.update(msg), t.laneUpdate(msg))
	t.dropEmptyPopup()
	return t, tea.Batch(cmd, t.runThen())
}

// runThen runs the operation the board's open asked for, once the task it
// is for has loaded — exactly once, and never for a task opened since.
func (t *taskView) runThen() tea.Cmd {
	if t.thenOp == "" || !t.detail.loaded || t.detail.taskID != t.thenID {
		return nil
	}
	op := t.thenOp
	t.thenOp, t.thenID = "", 0
	// The task may have moved on between the key and the load: say so
	// rather than open nothing.
	for _, w := range workspaceOps {
		if w.op == op && !t.detail.target().has(w.action) {
			t.detail.actions.setNote(unavailableText(w.name, t.detail.target()))
			return nil
		}
	}
	switch op {
	case keymap.Repair:
		cmd := t.detail.openRepair()
		if t.detail.repair != nil {
			t.openPopup()
		}
		return cmd
	case keymap.FollowUp:
		cmd := t.detail.openFollowUp()
		if t.detail.followUp != nil {
			t.openPopup()
		}
		return cmd
	case keymap.EditRetry:
		return t.detail.editRetryKey()
	}
	return nil
}

func (t *taskView) updateKey(msg tea.KeyPressMsg) tea.Cmd {
	if t.popup {
		return t.updatePopupKey(msg)
	}
	if t.pullTab.confirm != nil {
		// The inline y/n owns the keyboard (#1162): tab, the digits and the
		// §6 letters wait for its answer; n or esc declines it.
		return t.updatePullConfirmKey(msg)
	}
	if t.detail.actions.capturing() {
		// A pending §6 confirmation owns its answers (#1162) ahead of a
		// committed search, whose n, N and esc would otherwise walk or end
		// it and leave the question up (#1163) — and ahead of esc's pop.
		if yes, no := confirmAnswer(msg.String()); yes || no {
			cmd, _ := t.detail.actions.handleKey(msg.String(), t.detail.client, t.detail.target())
			return cmd
		}
	}

	// A search on Output or Diff takes its own keys first (#1074): n and N
	// walk its matches while it runs, and mean what they always mean after.
	switch t.tab {
	case taskTabOutput:
		// The search is the pane's on screen: a selected lane's, not the
		// parent's hidden one (#1154).
		pane := t.outputPane()
		if pane.findKey(msg) {
			return nil
		}
		if msg.String() == opKey(keymap.Filter) {
			pane.find.open()
			return nil
		}
	case taskTabDiff:
		if t.detail.diff.findKey(msg) {
			return nil
		}
		switch msg.String() {
		case opKey(keymap.Filter):
			t.detail.diff.find.open()
			return nil
		case diffReloadKey:
			return t.detail.diff.fetch(t.detail.client)
		}
	}

	// On the Diff tab, and only there, `]` and `[` walk the hunks (task 169
	// decision 4) instead of being tab's aliases: tab and shift+tab still
	// switch tabs from it. Navigation and nothing else — no
	// reject and no accept on a task's diff.
	if t.tab == taskTabDiff {
		switch msg.String() {
		case "]":
			t.detail.diff.moveHunk(1)
			return nil
		case "[":
			t.detail.diff.moveHunk(-1)
			return nil
		}
	}

	switch msg.String() {
	case "tab", "]":
		return t.switchTab(1)
	case "shift+tab", "[":
		return t.switchTab(-1)
	case openIssueKey:
		// The pull request tab keeps `i` for its comment, as it had it first
		// (task 168 decision 2's one exception).
		if t.tab != taskTabPull {
			if cmd := t.openIssueCmd(); cmd != nil {
				return cmd
			}
		}
	case "d":
		if t.tab == taskTabDiff {
			return t.toggleDiffScope()
		}
		return t.setTab(taskTabDiff)
	case "esc":
		// One task at a time. Drilling into a lane and pressing esc used to
		// land on the board however deep the reader had gone (#316).
		return t.popCmd()
	case opKey(keymap.Lane):
		if cmd := t.openLaneCmd(); cmd != nil {
			return cmd
		}
		// No lane under the selection: `l` keeps whatever the tab under it
		// already made of the key — vim-right in the Output pane.
	case "U":
		if cmd := t.openParentCmd(); cmd != nil {
			return cmd
		}
	case copyPickKey:
		// The Output tab adds its messages to these (detail.go); every other
		// tab copies the task's references (#1076).
		if t.tab != taskTabOutput && t.detail.loaded {
			items := taskCopyItems(t.detail.task.Task, t.detail.pullRecord)
			if t.tab == taskTabDiff {
				// The hunk and the file's diff first (#1076): on the Diff tab
				// they are what is being read.
				items = append(t.detail.diff.diffCopyItems(), items...)
			}
			return openCopyItems(items)
		}
	case opKey(keymap.NextItem):
		// The neighbouring task in the board's order (#1077).
		return stepItemCmd(t.detail.taskID, 1, false)
	case opKey(keymap.PrevItem):
		return stepItemCmd(t.detail.taskID, -1, false)
	case opKey(keymap.NextFailure):
		// A pending y/n owns N — it is the popups' no — so the key falls
		// through to the tab, which hands it to the confirmation.
		if !t.detail.actions.capturing() {
			return t.nextFailure()
		}
	case "<":
		if t.tab == taskTabOutput {
			return t.selectLane(-1)
		}
	case ">":
		if t.tab == taskTabOutput {
			return t.selectLane(1)
		}
	case "enter":
		if t.detail.form != nil {
			t.openPopup()
			return nil
		}
		if t.tab == taskTabOverview && !t.detail.actions.capturing() {
			// A Linked row under the cursor opens; otherwise the frame's one
			// link (task 168.7): the output it is about, or the diff of a
			// finished task.
			if cmd, ok := t.openLinked(); ok {
				return cmd
			}
			if links := t.overviewLinks(); len(links) > 0 {
				return t.jumpTab(links[0].tab)
			}
		}
		if t.tab == taskTabOutput {
			// Unfold or fold the newest tool call in view (task 168.4): its
			// output, at verbose, under its one-line form.
			pane := t.outputPane()
			pane.toggleCall(pane.newestCallInView())
			return nil
		}
		if t.tab == taskTabSteps && t.detail.cursorLane() != 0 {
			// A lane row: enter opens the lane's own workspace, and esc
			// comes back here (#316).
			return t.openLaneCmd()
		}
		if t.tab == taskTabSteps && t.detail.timelineFolded() {
			// `enter` means both things, chosen by the row under the cursor:
			// on a folded tier it opens the fold, and there is nothing else
			// it could usefully mean there — the attempt it would carry the
			// reader to is one they cannot see yet (issue #317).
			return t.detail.setTimelineFold(true)
		}
		if t.tab == taskTabSteps && t.detail.selectedRun != 0 {
			return t.setTab(taskTabOutput)
		}
	case opKey(keymap.Repair):
		cmd := t.detail.update(msg)
		if t.detail.repair != nil {
			t.openPopup()
		}
		return cmd
	case opKey(keymap.FollowUp):
		cmd := t.detail.update(msg)
		if t.detail.followUp != nil {
			t.openPopup()
		}
		return cmd
	case opKey(keymap.Chat), opKey(keymap.ChatWith), opKey(keymap.Diagnose):
		// Ahead of the tabs' own handlers, as R and F are: the key acts on
		// the task, so it means the same thing on every tab.
		return t.detail.update(msg)
	}

	if t.tab == taskTabOverview {
		return t.updateOverviewKey(msg)
	}
	if t.tab == taskTabDetails {
		return t.updateDetailsKey(msg)
	}
	if t.tab == taskTabWorkflow {
		return t.updateWorkflowKey(msg)
	}
	if t.tab == taskTabStepDetails {
		return t.updateStepDetailsKey(msg)
	}
	if t.tab == taskTabPull {
		return t.updatePullTabKey(msg)
	}
	if t.tab == taskTabSteps {
		// Gated on the tab, not handled in the switch above: ←/→ already walk
		// the Output tab's attempt selection just below, and O/C are the Diff
		// tab's fold-all. Each pair means the fold only while Steps &
		// Attempts has the screen.
		// On a lane that fanned out itself the same keys fold its own lanes
		// in place; everywhere else they fold rounds and iterations.
		switch msg.String() {
		case " ", "space":
			if cmd, ok := t.detail.toggleLaneOpen(); ok {
				return cmd
			}
		case "right":
			if cmd, ok := t.detail.setLaneOpen(true); ok {
				return cmd
			}
		case "left":
			if cmd, ok := t.detail.setLaneOpen(false); ok {
				return cmd
			}
		}
		switch msg.String() {
		case " ", "space":
			return t.detail.toggleTimelineFold()
		case "right":
			return t.detail.setTimelineFold(true)
		case "left":
			return t.detail.setTimelineFold(false)
		case "O":
			return t.detail.setAllTimelineFolds(true)
		case "C":
			return t.detail.setAllTimelineFolds(false)
		}
	}
	if t.tab == taskTabOutput {
		switch msg.String() {
		case "left", "h":
			return t.detail.moveSelection(-1)
		case "right", "l":
			return t.detail.moveSelection(1)
		}
	}
	if t.tab == taskTabSteps {
		t.detail.focus = focusTimeline
		t.detail.tab = tabOutput
		cmd := t.detail.update(msg)
		return tea.Batch(cmd, t.followTimelineLane())
	}
	t.detail.focus = focusOutput
	if t.tab == taskTabOutput {
		t.detail.tab = tabOutput
	} else {
		t.detail.tab = tabDiff
	}
	return t.detail.update(msg)
}

// openPopup raises one of the three form popups on its own Question/Repair/
// Follow-up tab, with a fresh reading position for its Task details tab.
func (t *taskView) openPopup() {
	t.popup = true
	t.popupTab = popupTabForm
	t.popupDetails.reset()
}

// hasFormPopup reports whether the open popup is one of the three that carry
// the task-details tab. The compare-URL editor (task 052.6) does not.
func (t *taskView) hasFormPopup() bool {
	return t.createPR == nil && t.pullMerge == nil && t.pullComment == nil &&
		(t.detail.followUp != nil || t.detail.repair != nil || t.detail.form != nil)
}

func (t *taskView) updatePopupKey(msg tea.KeyPressMsg) tea.Cmd {
	if f := t.createPR; f != nil {
		cmd, exit := f.update(msg)
		if exit {
			t.createPR, t.popup = nil, false
		}
		return cmd
	}
	if f := t.pullMerge; f != nil {
		cmd, exit := f.update(msg)
		if exit {
			t.pullMerge = nil
			t.dropEmptyPopup()
		}
		return cmd
	}
	if f := t.pullComment; f != nil {
		cmd, exit := f.update(msg)
		if exit {
			t.pullComment = nil
			t.dropEmptyPopup()
		}
		return cmd
	}
	if t.hasFormPopup() && t.popupTabKey(msg) {
		// Nothing the strip or the read-only pane does posts a command; that
		// is the point of decision 6, not an oversight.
		return nil
	}
	if f := t.detail.followUp; f != nil {
		cmd, exit := f.update(msg, t.detail.client)
		if exit {
			t.detail.followUp, t.popup = nil, false
		}
		return cmd
	}
	if f := t.detail.repair; f != nil {
		cmd, exit := f.update(msg, t.detail.client)
		if exit {
			t.detail.repair, t.popup = nil, false
		}
		return cmd
	}
	if f := t.detail.form; f != nil {
		cmd, exit := f.update(msg, t.detail.client, t.detail.taskID)
		if exit {
			t.popup = false
		}
		return cmd
	}
	t.popup = false
	return nil
}

// popupTabKey is the seam that makes the popup's tab strip survive a focused
// editor (task 059 decision 4): ctrl+t is taken here, before the form sees the
// press, so it works while the answer form's free-text textarea, the repair or
// follow-up prompt, or an agent/model/effort picker is open. The forms
// themselves stay unaware that they have tabs.
//
// While the Task details tab shows, the pane is a strictly read-only
// reference: unhandled keys stop here rather than reaching the task actions,
// and neither `o` nor `P` is offered — a popup that can raise a second popup
// is not a reference surface (decision 6).
func (t *taskView) popupTabKey(msg tea.KeyPressMsg) bool {
	if msg.String() == "ctrl+t" {
		t.popupTab = (t.popupTab + 1) % popupTabCount
		return true
	}
	if t.popupTab != popupTabDetails {
		return false
	}
	// esc closes one layer, which here is the tab and not the popup: the
	// draft underneath is exactly what the tab exists to protect (§15, 017
	// decision 13).
	if msg.String() == "esc" {
		t.popupTab = popupTabForm
		return true
	}
	t.popupDetails.updateKey(msg)
	return true
}

// switchTab walks the strip as it currently stands rather than the whole enum
// (task 068). The modulo is over len(tabs), which is what makes the cycle skip
// a Pull Request tab that is not there — the arithmetic was the first thing a
// conditional tab was going to get wrong.
func (t *taskView) switchTab(delta int) tea.Cmd {
	tabs := t.tabs()
	if len(tabs) == 0 {
		return nil
	}
	next := tabs[(t.tabIndex(t.tab)+delta+len(tabs))%len(tabs)]
	return t.setTab(next)
}

func (t *taskView) setTab(tab taskViewTab) tea.Cmd {
	if tab < 0 || tab >= taskTabCount || tab == t.tab {
		return nil
	}
	t.tab = tab
	if tab == taskTabDiff {
		t.detail.tab = tabDiff
		t.detail.diff.openTask(t.detail.taskID)
		t.detail.diff.base = t.detail.task.BaseDisplay()
		return t.detail.diff.fetch(t.detail.client)
	}
	if tab == taskTabOutput || tab == taskTabSteps {
		t.detail.tab = tabOutput
	}
	if tab == taskTabWorkflow {
		return t.openWorkflowTab()
	}
	if tab == taskTabPull {
		// Fetched on open, never per render: a stored check result reads
		// exactly like a current one while being wrong.
		return tea.Batch(t.checksCmd(), t.checksTickCmd(), t.lanePullsCmd())
	}
	return nil
}

func (t *taskView) updateDetailsKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case opKey(keymap.Browser):
		// The pull-request section's two keys (task 052.6 decision 2). Both
		// only reach a browser, which is what keeps the tab a read-only
		// inspector. Neither is offered inside a popup (task 059 decision 6).
		return t.openPullCmd()
	case "P":
		return t.openCreatePR()
	}
	if t.details.updateKey(msg) {
		return nil
	}
	// Task actions remain available from the read-only details tab.
	return t.detail.update(msg)
}

func (t *taskView) updateClick(msg tea.MouseClickMsg) tea.Cmd {
	if t.popup {
		return nil
	}
	if t.wide() && msg.X < t.railW {
		return t.detail.clickTimeline(msg.Y - t.railTop)
	}
	// The root's outer frame and the title rows put the tab strip on tabY.
	if msg.Y == t.tabY {
		for _, hit := range t.tabHits {
			if msg.X >= hit.x0 && msg.X < hit.x1 {
				return t.setTab(hit.tab)
			}
		}
		return nil
	}
	switch t.tab {
	case taskTabOutput:
		return t.pressOutput(msg)
	case taskTabSteps:
		cmd := t.detail.clickTimeline(msg.Y - t.bodyY)
		return tea.Batch(cmd, t.followTimelineLane())
	case taskTabDetails:
		t.details.clickSidebar(msg.X, msg.Y-t.bodyY)
	case taskTabStepDetails:
		return t.clickStepDetailsSidebar(msg.X, msg.Y-t.bodyY)
	case taskTabDiff:
		t.detail.diff.clickRow(msg.Y - t.bodyY)
	case taskTabWorkflow:
		if t.workflow != nil {
			t.workflow.graph.ClickAt(msg.X-1-tabBodyIndent, msg.Y-t.bodyY)
		}
	}
	return nil
}

// outputCell is a screen position relative to the output pane's first cell.
func (t *taskView) outputCell(x, y int) (row, col int) {
	row, col = y-t.bodyY, x-1 // the root's frame
	if len(t.lanes) > 0 {
		row-- // the lane strip
	}
	if t.wide() {
		col = x - t.railW - 2 // the middle pane's border and padding
	}
	return row, col
}

// pressOutput is a press on the Output tab: a code block's label copies it,
// and anywhere else in the pane starts a selection (task 173). What a click
// on a tool call's line does waits for the release.
func (t *taskView) pressOutput(msg tea.MouseClickMsg) tea.Cmd {
	pane := t.outputPane()
	row, col := t.outputCell(msg.X, msg.Y)
	if msg.Button != tea.MouseLeft || row < 0 || row >= pane.vp.Height() || col < 0 || col >= pane.vp.Width() {
		return nil
	}
	y := pane.vp.YOffset() + row
	a := anchorAt(pane.anchors, y)
	if y < len(pane.feedLines) && codeLabelAt(pane.feedLines[y], a.sel, col) != "" {
		text, ok := resolveDocs(pane.records, pane.recordSeqs(), a.rec)
		if !ok {
			return nil
		}
		return copyCodeCmd(text, a.block)
	}
	pane.sel.press(pane.selPane(), row, col, pane.now(), a.call != "")
	return nil
}

// updateRelease is the button coming up over the output pane: a selection is
// copied, and a press that never moved folds or unfolds the tool call it is
// on (task 168.4).
func (t *taskView) updateRelease() tea.Cmd {
	pane := t.outputPane()
	text, click := pane.sel.release(pane.selPane())
	if text != "" {
		return writeClipboardCmd("selection", text)
	}
	if click && t.tab == taskTabOutput {
		pane.toggleCall(anchorAt(pane.anchors, pane.sel.from.line).call)
	}
	return nil
}

func (t *taskView) clearSelection() {
	t.detail.sel.clear()
	if t.laneDetail != nil {
		t.laneDetail.sel.clear()
	}
}

func (t *taskView) updateWheel(msg tea.MouseWheelMsg) tea.Cmd {
	// A popup owns the surface: PR S gave the palette and the answer popup
	// clicks, and updateClick honours it. The wheel is the same rule — a tick
	// behind an open popup must not scroll the pane under it.
	if t.popup {
		return nil
	}
	delta := 1
	if msg.Button == tea.MouseWheelUp {
		delta = -1
	}
	switch t.tab {
	case taskTabOverview:
		t.overview.Update(msg)
	case taskTabSteps:
		cmd := t.detail.moveTimelineSelection(delta)
		return tea.Batch(cmd, t.followTimelineLane())
	case taskTabDetails:
		t.details.scrollAt(msg.X, delta)
	case taskTabStepDetails:
		return t.scrollStepDetailsAt(msg.X, delta)
	case taskTabOutput:
		if delta > 0 {
			t.detail.vp.ScrollDown(1)
		} else {
			t.detail.vp.ScrollUp(1)
		}
		t.detail.syncFollowToViewport()
	case taskTabDiff:
		t.detail.diff.scroll(delta)
	case taskTabWorkflow:
		if t.workflow != nil {
			t.workflow.graph.Scroll(delta)
		}
	case taskTabPull:
		t.movePullCursor(delta)
	}
	return nil
}

func (t *taskView) render(width, height int) string {
	if width > 0 {
		t.width = width
	}
	if height > 0 {
		t.height = height
	}
	var out string
	if t.wide() {
		out = t.renderWide(t.width, t.height)
	} else {
		out = t.renderTabbed()
	}
	if t.popup && (t.detail.form != nil || t.detail.repair != nil ||
		t.detail.followUp != nil || t.createPR != nil || t.pullMerge != nil || t.pullComment != nil) {
		// overlay clips to the background it is given. The root adds visual
		// padding only after this render returns, so give the popup the full
		// content height here or a short timeline would clip it away.
		padded := strings.Split(out, "\n")
		for len(padded) < t.height {
			padded = append(padded, "")
		}
		out = strings.Join(padded, "\n")
		switch {
		case t.createPR != nil:
			out = t.overlayCreatePR(out)
		case t.pullMerge != nil:
			out = t.overlayPullPopup(out, "Merge "+t.pullSubject(), t.pullMerge.height, t.pullMerge.render)
		case t.pullComment != nil:
			out = t.overlayPullPopup(out, "Comment on "+t.pullSubject(), t.pullComment.height, t.pullComment.render)
		default:
			p := popupOverlayFor(t.detail)
			p.tab, p.details = t.popupTab, t.renderPopupDetails
			out = overlayPopup(out, t.width, t.height, p)
		}
	}
	return out
}

// renderTabbed is the workspace on a terminal too narrow for its side panes.
func (t *taskView) renderTabbed() string {
	lines := t.titleLines(t.width)
	t.tabY = 1 + len(lines) // root border + title rows
	lines = append(lines, t.renderTabs(), "")
	t.bodyY = t.tabY + 2 // tab strip + blank separator
	bodyH := max(t.height-len(lines), 1)
	if !t.connected {
		// Indented and set off by a blank line like every other banner in the
		// workspace (#800 W15).
		lines = append(lines, styleWarn.Render("  ⚠ daemon unreachable — task data is stale"), "")
		t.bodyY += 2
		bodyH -= 2
	}
	body := t.renderTabBody(t.width, max(bodyH, 1))
	lines = append(lines, body)
	return strings.Join(lines, "\n")
}

// taskTabNames are the strip's labels, indexed by taskViewTab.
var taskTabNames = [taskTabCount]string{
	taskTabOverview:    "Overview",
	taskTabSteps:       "Steps",
	taskTabDetails:     "Task Details",
	taskTabOutput:      "Output",
	taskTabDiff:        "Diff",
	taskTabWorkflow:    "Workflow",
	taskTabStepDetails: "Step details",
	taskTabPull:        "Pull request",
}

// taskTabPurpose is what each tab is for, one clause each: the help sheet's
// orientation header prints it beside the tab's digit and name (task
// 129.17). A tab added without one fails TestEveryTabHasAPurpose.
var taskTabPurpose = [taskTabCount]string{
	taskTabOverview:    "where the task stands, why, and what to do next",
	taskTabSteps:       "every step and attempt, in order",
	taskTabDetails:     "the task's prompt, fields, branch and worktree",
	taskTabOutput:      "the selected attempt's transcript, live while it runs",
	taskTabDiff:        "what the task's branch changed",
	taskTabWorkflow:    "the workflow as a graph, with the task's place in it",
	taskTabStepDetails: "what one attempt was handed, and where each input came from",
	taskTabPull:        "the linked pull request: its checks, reviews and writes",
}

// String is the tab's strip label, so tests pin a tab by its enum rather than
// by a literal that every rename would churn (issue #592).
func (tab taskViewTab) String() string {
	if tab < 0 || tab >= taskTabCount {
		return fmt.Sprintf("taskViewTab(%d)", int(tab))
	}
	return taskTabNames[tab]
}

// taskTabShort are the labels when the full strip does not fit. Each is its
// tab's own name cut short, never a second name (#800 W14).
var taskTabShort = [taskTabCount]string{
	taskTabOverview:    "Overview",
	taskTabSteps:       "Steps",
	taskTabDetails:     "Details",
	taskTabOutput:      "Output",
	taskTabDiff:        "Diff",
	taskTabWorkflow:    "Flow",
	taskTabStepDetails: "Step",
	taskTabPull:        "PR",
}

// renderTabs draws the strip at the widest label set that fits: names, markers
// and the hint; names and markers; then short names. The strip carries no
// digits (task 168 decision 3): tab and ⇧tab are how a reader moves.
func (t *taskView) renderTabs() string {
	tabs := t.tabs()
	width := t.width
	if width <= 0 {
		width = 1 << 16
	}
	hint := styleDim.Render("  " + taskTabHint)
	var line string
	var hits []taskTabHit
	for _, step := range []struct {
		short, hint bool
	}{{false, true}, {false, false}, {true, false}} {
		line, hits = t.tabStrip(tabs, step.short)
		if step.hint {
			if ansi.StringWidth(line+hint) <= width {
				line += hint
				break
			}
			continue
		}
		if ansi.StringWidth(line) <= width {
			break
		}
	}
	t.tabHits = hits
	return line
}

// tabSepPrimary is the bar between two tabs of equal weight, which the issue
// workspace's two-tab strip still draws.
const tabSepPrimary = " │ "

// taskTabHint is the strip's movement hint.
const taskTabHint = "tab ⇧tab"

// tabStrip draws the strip and records where each tab landed, in screen
// columns, for the mouse. The tab on screen is bold with an underline; the
// rest are dim. A tab may carry a marker after its name: the diff's size,
// or a red `!` on an Overview whose task needs a human.
func (t *taskView) tabStrip(tabs []taskViewTab, short bool) (string, []taskTabHit) {
	var b strings.Builder
	var hits []taskTabHit
	b.WriteString("  ")
	x := 3 // root frame border plus the two-cell indent above
	for i, tab := range tabs {
		if i > 0 {
			b.WriteString("   ")
			x += 3
		}
		name := tab.String()
		if short {
			name = taskTabShort[tab]
		}
		marker := t.tabMarker(tab)
		w := ansi.StringWidth(name)
		if marker != "" {
			w += 1 + ansi.StringWidth(marker)
		}
		if t.tab == tab {
			b.WriteString(styleTitle.Underline(true).Render(name))
		} else {
			b.WriteString(styleDim.Render(name))
		}
		if marker != "" {
			b.WriteString(" " + marker)
		}
		hits = append(hits, taskTabHit{tab: tab, x0: x, x1: x + w})
		x += w
	}
	return b.String(), hits
}

// tabMarker is what a tab says about itself on the strip, or "".
func (t *taskView) tabMarker(tab taskViewTab) string {
	d := t.detail
	if !d.loaded {
		return ""
	}
	switch tab {
	case taskTabOverview:
		if overviewFrameFor(d.task.State) == frameAttention {
			return styleBad.Bold(true).Render(attentionBadge)
		}
	case taskTabDiff:
		// The whole task's size, whichever scope the tab is on.
		if add, del, ok := d.diff.wholeTotals(); ok && add+del > 0 {
			return styleWarn.Render(fmt.Sprintf("+%d −%d", add, del))
		}
	}
	return ""
}

func (t *taskView) renderTabBody(width, height int) string {
	// A task that never loaded is the same failure on every tab, so every tab
	// says it the same way rather than as its own empty state — `no
	// attempts`, `press d`, or `loading task…` beside `⚠ refresh failed`
	// (#800 W15).
	if line, ok := taskLoadFailure(t.detail); ok {
		return line
	}
	switch t.tab {
	case taskTabOverview:
		return t.renderOverview(width, height)
	case taskTabDetails:
		return t.renderDetails(width, height)
	case taskTabOutput:
		t.detail.focus = focusOutput
		t.detail.tab = tabOutput
		return t.renderOutput(width, height)
	case taskTabDiff:
		t.detail.focus = focusOutput
		t.detail.tab = tabDiff
		return indentBody(t.detail.diff.render(max(width-tabBodyIndent, 1), height))
	case taskTabWorkflow:
		body := t.renderWorkflow(max(width-tabBodyIndent, 1), height)
		// The tab's notes indent their own lines, and the inspector's rule
		// spans the pane above its indented fields; only the graph canvas
		// draws from column 0, so it alone is shifted.
		if w := t.workflow; w != nil && w.err == "" && len(w.findings) == 0 && w.loaded && !w.graph.TooNarrow() {
			graph := w.graph.View()
			body = indentBody(graph) + "\n" + w.renderInspector(width)
		}
		return body
	case taskTabStepDetails:
		return t.renderStepDetails(width, height)
	case taskTabPull:
		return t.renderPullTab(width, height)
	default:
		t.detail.focus = focusTimeline
		t.detail.width = width
		return t.detail.timelineBody(height)
	}
}

// taskLoadFailure is the one message for a task whose first load failed: it
// has nothing on screen to be stale against, so the error is the whole body.
func taskLoadFailure(d *detail) (string, bool) {
	if d.taskID == 0 || d.loaded || d.loadErr == nil {
		return "", false
	}
	return styleBad.Render("  task unavailable: " + errString(d.loadErr)), true
}

// tabBodyIndent is the left margin every tab's body starts at. Diff and
// Workflow draw from column 0 of what they are handed — a viewport and a
// graph canvas — so they are handed a narrower body and shifted, which is
// what puts them in line with the tabs that indent their own lines (#800
// W19).
const tabBodyIndent = 2

func indentBody(body string) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = "  " + line
		}
	}
	return strings.Join(lines, "\n")
}

func (t *taskView) renderOutput(width, height int) string {
	t.detail.width = width
	head := make([]string, 0, 2)
	if len(t.lanes) > 0 {
		head = append(head, t.renderLaneSelector(width))
	}
	pane := t.detail
	if lane := t.laneDetail; lane != nil {
		lane.width = width
		lane.tab = tabOutput
		pane = lane
	}
	// The feed names the open attempt in its own divider (task 168.4); the
	// line under it says what is happening and how to move.
	foot := pane.feedStatus(width)
	room := height - len(head)
	if foot != "" {
		room -= 2
	}
	if room < 1 {
		return strings.Join(append(head, foot)[:max(min(height, len(head)+1), 1)], "\n")
	}
	head = append(head, pane.renderOutputPane(room))
	if foot != "" {
		head = append(head, styleDim.Render(strings.Repeat("─", max(width, 1))), foot)
	}
	return strings.Join(head, "\n")
}

// renderLaneSelector is the Output pane's lane strip (#316). It names the
// lane whose output is on screen, which is the task's own until `>` moves
// off it, and it is drawn only for a task that has lanes at all.
func (t *taskView) renderLaneSelector(width int) string {
	hint := styleDim.Render("   </> select lane · l open it")
	lane, ok := t.selectedLane()
	if !ok {
		return ansi.Truncate("  Lane  "+styleSelected.Render("this task's own output")+hint, max(width, 1), "…")
	}
	// The lane's name is the long part; its number, task and state are what
	// tell the lanes apart, so the hint goes first and the name next (#800 W4).
	prefix := "  Lane  " + styleSelected.Render(fmt.Sprintf("%d/%d · ", t.laneSel+1, len(t.lanes)))
	name := styleSelected.Render(laneName(lane))
	suffix := styleSelected.Render(fmt.Sprintf(" (task %d) · %s", lane.ID, stateWords(lane.State)))
	if lane.BlockReason != nil && *lane.BlockReason != "" {
		suffix += styleSelected.Render(" · ") + renderReason(*lane.BlockReason, styleSelected)
	}
	if line := prefix + name + suffix + hint; cols(line) <= max(width, 1) {
		return line
	}
	return truncateKeep(prefix, name, suffix, width)
}

// attemptNameFloor is the fewest cells of step name the attempt strip keeps
// before it sheds the pane's mode clauses to make room.
const attemptNameFloor = 12

// renderAttemptSelector is the Output pane's attempt strip. It takes the
// sub-model rather than reading t.detail because the pane below it is the
// selected lane's when one is selected, and a strip describing a different
// task's attempts than the pane under it is worse than no strip at all.
func renderAttemptSelector(d *detail, width int) string {
	runs := d.attempts()
	if len(runs) == 0 {
		return ansi.Truncate("  Attempt  —  no attempts", max(width, 1), "…")
	}
	i := d.runIndex(d.selectedRun)
	if i < 0 {
		return ansi.Truncate("  Attempt  —  no attempt selected", max(width, 1), "…")
	}
	run := runs[i]
	// The attempt is told apart by its number, its attempt and its state,
	// never by the step name, so the name is what gives way (#800 W4).
	head := fmt.Sprintf("%d/%d · step %d ", i+1, len(runs), run.StepIndex+1)
	tail := fmt.Sprintf(" · attempt %d · %s", run.Attempt, run.State)
	if run.Iteration > 0 {
		tail = fmt.Sprintf(" · iteration %d · attempt %d · %s", run.Iteration, run.Attempt, run.State)
	}
	prefix := "  Attempt  " + styleSelected.Render(head)
	name := styleSelected.Render(stepLabel(run))
	// The pane's live state rides between the identity and the hint, so a
	// narrow width loses the hint before it loses the state (#597), and the
	// state before the attempt's number.
	suffix := styleSelected.Render(tail) + d.outputStatus()
	if cols(prefix)+cols(suffix)+attemptNameFloor > max(width, 1) {
		// Too narrow for the level, raw and in-progress clauses as well: the
		// follow marker is the one the reader acts on, so it alone stays.
		suffix = styleSelected.Render(tail)
		if run.Live() {
			suffix += d.followIndicator()
		}
	}
	hint := styleDim.Render("   ←/→ select")
	whole := "  Attempt  " + styleSelected.Render(head+stepLabel(run)+tail) + d.outputStatus()
	if cols(whole+hint) <= max(width, 1) {
		return whole + hint
	}
	return truncateKeep(prefix, name, suffix, width)
}

// renderDetails is the workspace's Task Details tab. Both it and the popup's
// own tab (task 059) draw the same pane against the same document; only the
// instance holding the scroll and the selection differs.
func (t *taskView) renderDetails(width, height int) string {
	return t.details.render(width, height, t.detailsReady(), t.detailLines)
}

// renderPopupDetails is the Task details tab inside an open form popup.
func (t *taskView) renderPopupDetails(width, height int) string {
	return t.popupDetails.render(width, height, t.detailsReady(), t.detailLines)
}

// detailsReady says the document is the task rather than a placeholder, which
// is what decides whether the pane draws a sidebar at all.
func (t *taskView) detailsReady() bool {
	return t.detail.loaded && t.detail.taskID != 0
}

type taskDetailSection struct {
	title string
	lines []string
}

type taskDetailDocument struct {
	header   []string
	sections []taskDetailSection
}

var taskDetailSectionOrder = []string{
	"Description",
	"Overview",
	"Execution",
	"Relationships",
	"Chats",
	"Fields",
	"Lifecycle",
	"Warnings",
	"Pending input",
	"Issue",
	"GitHub pull request",
	"Workflow snapshot",
}

func splitTaskDetailDocument(lines []string) taskDetailDocument {
	var document taskDetailDocument
	current := -1
	for _, line := range lines {
		if title := taskDetailSectionTitle(line); title != "" {
			document.sections = append(document.sections, taskDetailSection{title: title})
			current = len(document.sections) - 1
		}
		if current < 0 {
			document.header = append(document.header, line)
		} else {
			document.sections[current].lines = append(document.sections[current].lines, line)
		}
	}
	return document
}

func taskDetailSectionTitle(line string) string {
	plain := strings.TrimSpace(ansi.Strip(line))
	for _, title := range taskDetailSectionOrder {
		if plain == title || strings.HasPrefix(plain, title+"  ") {
			return title
		}
	}
	return ""
}

func (t *taskView) detailLines(width int) []string {
	d := t.detail
	if d.taskID == 0 {
		return []string{styleDim.Render("  no task selected")}
	}
	if !d.loaded {
		if line, ok := taskLoadFailure(d); ok {
			return []string{line}
		}
		return []string{styleDim.Render("  loading task…")}
	}

	task := d.task
	// The `#id title` line is the workspace's, drawn once above every tab
	// (task 129.9); the document opens on the state.
	var out []string
	meta := []string{renderDetailState(task.Task)}
	if task.ProjectName != "" {
		meta = append(meta, styleDim.Render(task.ProjectName))
	}
	if task.Workflow != "" {
		meta = append(meta, styleDim.Render(task.Workflow))
	}
	out = append(out, "  "+strings.Join(meta, styleDim.Render("  ·  ")))

	description := wrappedOrNone(task.Description, width)
	out = appendTaskDetailSection(out, "Description", description)

	overview := []taskDetailFact{
		{"state", task.State},
		{"project", fmt.Sprintf("%s (#%d)", valueOr(task.ProjectName, "unknown"), task.ProjectID)},
		{"workflow", task.Workflow},
		{"priority", strconv.Itoa(task.Priority)},
	}
	paths := []taskDetailFact{
		{"workflow origin", task.WorkflowOrigin.Display()},
		{"branch", valueOr(task.BranchName, "not created")},
		{"base", valueOr(task.BaseDisplay(), "unknown")},
	}
	if task.WorktreePath != nil {
		paths = append(paths, taskDetailFact{"worktree", *task.WorktreePath})
	}
	overviewLines := renderTaskDetailFacts(width, overview)
	overviewLines = append(overviewLines, "")
	overviewLines = append(overviewLines, renderTaskDetailFactList(width, paths)...)
	// Only a degraded refresh earns a row (issue #430): a base that was
	// fetched and fast-forwarded, or already current, is the expected case
	// and says nothing.
	if warning := task.BaseRefresh.Warning(); warning != "" {
		for _, line := range styledTaskDetailFactLines(
			taskDetailFact{"base refresh", warning}, max(width-4, 12),
			func(s string) string { return styleWarn.Render(s) }) {
			overviewLines = append(overviewLines, "  "+line)
		}
	}
	out = appendTaskDetailSection(out, "Overview", overviewLines)

	execution := []taskDetailFact{
		{"current step", taskStep(task.Task)},
		{"cost", formatCost(taskOwnCost(task))},
		{"tokens", fmt.Sprintf("%d input · %d output", task.InputTokens, task.OutputTokens)},
		{"pause requested", strconv.FormatBool(task.PauseRequested)},
	}
	if task.BlockReason != nil {
		execution = append(execution, taskDetailFact{"block reason", reasonText(*task.BlockReason)})
	}
	if task.StatusMessage != nil {
		execution = append(execution, taskDetailFact{"status message", *task.StatusMessage})
	}
	if reason, until, ok := task.Hold(); ok {
		value := reasonText(reason)
		if until != nil {
			value += " until " + until.Format(time.RFC3339)
		}
		execution = append(execution, taskDetailFact{"queue hold", value})
	}
	actions := append([]string(nil), task.AvailableActions...)
	sort.Strings(actions)
	execution = append(execution, taskDetailFact{"available actions", valueOr(strings.Join(actions, ", "), "none")})
	out = appendTaskDetailSection(out, "Execution", renderTaskDetailFacts(width, execution))

	relationships := make([]taskDetailFact, 0, 8)
	if task.ParentTaskID != nil {
		// An action, not a fact: a lane's parent is the one place a reader
		// standing in a lane wants to go, and a bare number was every route
		// they had (#316).
		relationships = append(relationships, taskDetailFact{
			"parent task",
			strconv.FormatInt(*task.ParentTaskID, 10) + "   " + styleDim.Render("U open it"),
		})
	}
	if task.LaneID != nil {
		relationships = append(relationships, taskDetailFact{"fan-out lane", *task.LaneID})
	}
	if task.LaneOrder != nil {
		relationships = append(relationships, taskDetailFact{"lane order", strconv.Itoa(*task.LaneOrder)})
	}
	if task.Loop != nil {
		relationships = append(relationships, taskDetailFact{"loop", task.Loop.Display()})
	}
	if task.Children != nil {
		relationships = append(relationships,
			taskDetailFact{"child progress", fmt.Sprintf("%d/%d settled", task.Children.Settled, task.Children.Total)},
			taskDetailFact{"tree cost", formatCost(treeCost(taskOwnCost(task), task.Children.CostUSD))},
			taskDetailFact{"children blocked", joinInt64(task.Children.Blocked)},
			taskDetailFact{"children at gate", joinInt64(task.Children.AwaitingGate)},
		)
		states := sortedStringKeys(task.Children.ByState)
		for _, state := range states {
			relationships = append(relationships, taskDetailFact{"children " + state, strconv.Itoa(task.Children.ByState[state])})
		}
	}
	if len(relationships) > 0 {
		out = appendTaskDetailSection(out, "Relationships", renderTaskDetailFacts(width, relationships))
	}
	// Only for a task that has had a chat, the way Relationships appears
	// only for one that has relations: most tasks never do, and a section
	// saying so would move every section under it one press further away.
	if len(t.chats) > 0 || t.chatsErr != "" {
		out = appendTaskDetailSection(out, "Chats", t.chatsSectionLines())
	}

	fieldFacts := make([]taskDetailFact, 0, len(task.Fields))
	for _, key := range sortedStringKeys(task.Fields) {
		fieldFacts = append(fieldFacts, taskDetailFact{key, task.Fields[key]})
	}
	fieldLines := renderTaskDetailFacts(width, fieldFacts)
	if len(fieldLines) == 0 {
		fieldLines = []string{styleDim.Render("  none")}
	}
	out = appendTaskDetailSection(out, "Fields", fieldLines)

	lifecycle := []taskDetailFact{
		{"created", formatTaskTime(task.CreatedAt)},
		{"updated", formatTaskTime(task.UpdatedAt)},
		{"started", formatOptionalTaskTime(task.StartedAt)},
		{"finished", formatOptionalTaskTime(task.FinishedAt)},
		{"archived", formatOptionalTaskTime(task.ArchivedAt)},
	}
	out = appendTaskDetailSection(out, "Lifecycle", renderTaskDetailFacts(width, lifecycle))

	if len(task.Warnings) > 0 {
		warnings := make([]string, 0, len(task.Warnings))
		for _, warning := range task.Warnings {
			warnings = append(warnings, styleWarn.Render("  ⚠  "+warning))
		}
		out = appendTaskDetailSection(out, "Warnings", warnings)
	}
	if len(task.PendingInput) > 0 && string(task.PendingInput) != "null" {
		out = appendTaskDetailSection(out, "Pending input", wrappedOrNone(prettyJSON(task.PendingInput), width))
	}
	if task.Issue != nil {
		out = appendTaskDetailSection(out, "Issue", taskIssueLines(width, task))
	} else if issue := task.GitHubIssue; issue != nil {
		// A legacy row (task 035): the GitHub issue captured at creation,
		// rendered as the history it is.
		issueLines := renderTaskDetailFacts(width, []taskDetailFact{
			{"issue", fmt.Sprintf("%s#%d · %s", issue.Repo, issue.Number, oneLine(issue.Title))},
			{"state", issue.State},
			{"url", issue.URL},
			{"labels", valueOr(issue.LabelList(), "none")},
			{"author", valueOr(issue.Author, "unknown")},
			{"assignee", valueOr(issue.Assignee, "none")},
			{"milestone", valueOr(issue.Milestone, "none")},
			{"captured", formatTaskTime(issue.FetchedAt)},
		})
		if issue.Body != "" {
			issueLines = append(issueLines, "", styleDim.Render("  Body"), "")
			issueLines = append(issueLines, wrappedOrNone(issue.Body, width)...)
		}
		out = appendTaskDetailSection(out, "Issue", issueLines)
	}
	out = appendTaskDetailSection(out, "GitHub pull request", t.pullSectionLines(width))

	workflow := make([]string, 0, len(task.WorkflowSteps)*4)
	if len(task.WorkflowSteps) == 0 {
		workflow = append(workflow, styleDim.Render("  no steps recorded"))
	} else {
		for i, step := range task.WorkflowSteps {
			if i > 0 {
				workflow = append(workflow, "")
			}
			workflow = append(workflow,
				styleTitle.Render(fmt.Sprintf("  %02d  %s", step.Index+1, step.ID))+
					styleDim.Render("  ·  "+step.Type),
			)
			if len(step.ResolvedFrom) > 0 {
				workflow = append(workflow,
					renderTaskDetailFacts(width, []taskDetailFact{{"resolved from", strings.Join(step.ResolvedFrom, " → ")}})...,
				)
			}
			for _, body := range []struct{ label, value string }{
				{"prompt", step.Prompt}, {"run", step.Run}, {"instructions", step.Instructions},
			} {
				if body.value == "" {
					continue
				}
				workflow = append(workflow, "", styleDim.Render("      "+body.label))
				workflow = append(workflow, wrapText(body.value, width, hanging("        "))...)
			}
		}
	}
	out = appendTaskDetailSection(out, "Workflow snapshot", workflow)
	return out
}

// taskIssueLines is the Issue section for a task started from a vincent issue
// (task 130.13). The daemon serves the issue as it is now while the link
// holds and the task's snapshot once the issue is deleted, so this renders
// whichever it was given; the palette's "open this task's issue" reaches the
// rest of it.
func taskIssueLines(width int, task apiclient.TaskDetail) []string {
	iss := task.Issue
	facts := []taskDetailFact{
		{"issue", fmt.Sprintf("#%d · %s", iss.ID, oneLine(iss.Title))},
		{"state", valueOr(iss.State, "unknown")},
	}
	if src := iss.Source; src != nil && src.Ref != "" {
		// The daemon renders the reference (task 142.8); the label is
		// "source" because the provider need not be GitHub.
		facts = append(facts, taskDetailFact{"source", src.Ref})
		if src.URL != "" {
			facts = append(facts, taskDetailFact{"url", src.URL})
		}
	}
	return renderTaskDetailFacts(width, facts)
}

type taskDetailFact struct {
	label string
	value string
}

func appendTaskDetailSection(lines []string, title string, body []string) []string {
	if len(lines) > 0 && lines[len(lines)-1] != "" {
		lines = append(lines, "")
	}
	lines = append(lines, section(title), "")
	return append(lines, body...)
}

func renderTaskDetailFacts(width int, facts []taskDetailFact) []string {
	if len(facts) == 0 {
		return nil
	}
	if width < 88 {
		return renderTaskDetailFactList(width, facts)
	}

	const gutter = 4
	columnWidth := max((width-4-gutter)/2, 12)
	labelCol := factLabelColumn(facts)
	out := make([]string, 0, len(facts))
	for i := 0; i < len(facts); i += 2 {
		left := taskFactLines(facts[i], columnWidth, labelCol, dimReasonCode)
		var right []string
		if i+1 < len(facts) {
			right = taskFactLines(facts[i+1], columnWidth, labelCol, dimReasonCode)
		}
		rows := max(len(left), len(right))
		for row := range rows {
			leftLine := ""
			if row < len(left) {
				leftLine = left[row]
			}
			line := "  " + leftLine
			if len(right) > 0 {
				rightLine := ""
				if row < len(right) {
					rightLine = right[row]
				}
				line = "  " + padDisplayWidth(leftLine, columnWidth) + strings.Repeat(" ", gutter) + rightLine
			}
			out = append(out, line)
		}
	}
	return out
}

func renderTaskDetailFactList(width int, facts []taskDetailFact) []string {
	out := make([]string, 0, len(facts))
	labelCol := factLabelColumn(facts)
	for _, fact := range facts {
		for _, line := range taskFactLines(fact, max(width-4, 12), labelCol, dimReasonCode) {
			out = append(out, "  "+line)
		}
	}
	return out
}

// dimReasonCode dims the raw code a reasonText value ends with, so a fact
// reads `check failed · check_failed` with the code faint (task 129.7
// decision 3) even though the fact table wraps plain text before it styles.
// A line that does not end in a catalogued code is returned unchanged; a
// code is one word, so the wrap never splits it from its separator unless it
// is wider than the column.
func dimReasonCode(line string) string {
	i := strings.LastIndex(line, reasonSeparator)
	if i < 0 {
		return line
	}
	code := line[i+len(reasonSeparator):]
	if reasonTitle(code) == code {
		return line
	}
	return line[:i] + styleDim.Render(line[i:])
}

// factLabelWidth is the fact table's narrowest label column, which every
// list whose labels fit it keeps.
const factLabelWidth = 18

// factLabelColumn is the label column one list of facts lays out at: wide
// enough for its longest label and a two-cell gap, so every value in the list
// starts at the same column. A fixed eighteen let `waiting on a human` butt
// against its value and wrapped the nineteen-cell `edited before retry` off
// its own (#800 W18).
func factLabelColumn(facts []taskDetailFact) int {
	col := factLabelWidth
	for _, f := range facts {
		col = max(col, ansi.StringWidth(f.label)+1)
	}
	return col
}

// styledTaskDetailFactLines is one fact at the default label column, with
// every wrapped value line passed through style, which is how a warning row
// keeps its colour across a wrap without the label taking it too.
func styledTaskDetailFactLines(fact taskDetailFact, width int, style func(string) string) []string {
	return taskFactLines(fact, width, factLabelWidth, style)
}

// taskFactLines lays one fact out with its label in a column of labelCol cells.
func taskFactLines(fact taskDetailFact, width, labelCol int, style func(string) string) []string {
	labelWidth := min(labelCol, max(width-9, 8))
	valueWidth := max(width-labelWidth-1, 8)
	value := valueOr(fact.value, "none")
	if ansi.StringWidth(fact.label) > labelWidth {
		out := make([]string, 0, 3)
		for _, labelLine := range wrapText(fact.label, width, wrapOpts{}) {
			out = append(out, styleDim.Render(labelLine))
		}
		for _, paragraph := range strings.Split(value, "\n") {
			if paragraph == "" {
				out = append(out, "")
				continue
			}
			for _, valueLine := range wrapText(paragraph, width-2, wrapOpts{}) {
				out = append(out, "  "+style(valueLine))
			}
		}
		return out
	}
	var values []string
	for _, paragraph := range strings.Split(value, "\n") {
		if paragraph == "" {
			values = append(values, "")
			continue
		}
		values = append(values, wrapText(paragraph, valueWidth, wrapOpts{})...)
	}
	if len(values) == 0 {
		values = []string{"none"}
	}

	label := ansi.Truncate(fact.label, labelWidth, "…")
	label += strings.Repeat(" ", max(labelWidth-ansi.StringWidth(label), 0))
	indent := strings.Repeat(" ", labelWidth+1)
	out := make([]string, len(values))
	for i, valueLine := range values {
		if i == 0 {
			out[i] = styleDim.Render(label) + " " + style(valueLine)
		} else {
			out[i] = indent + style(valueLine)
		}
	}
	return out
}

func padDisplayWidth(line string, width int) string {
	return line + strings.Repeat(" ", max(width-ansi.StringWidth(line), 0))
}

// wrappedOrNone is a task detail's free text, wrapped two cells in, or a dim
// "none" when there is no text to wrap.
func wrappedOrNone(text string, width int) []string {
	if strings.TrimSpace(text) == "" {
		return []string{styleDim.Render("  none")}
	}
	return wrapText(text, width, hanging("  "))
}

func taskStep(task apiclient.Task) string {
	if k, n, ok := task.StepDisplay(); ok {
		name := task.StepName
		if name != "" {
			name = " · " + name
		}
		return fmt.Sprintf("%d/%d%s", k, n, name)
	}
	return "none"
}

func sortedStringKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func formatTaskTime(value time.Time) string {
	if value.IsZero() {
		return "not recorded"
	}
	return value.Format(time.RFC3339)
}

func formatOptionalTaskTime(value *time.Time) string {
	if value == nil {
		return "not yet"
	}
	return formatTaskTime(*value)
}

func prettyJSON(raw json.RawMessage) string {
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return string(raw)
	}
	return out.String()
}

func joinInt64(values []int64) string {
	if len(values) == 0 {
		return "none"
	}
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = strconv.FormatInt(value, 10)
	}
	return strings.Join(out, ", ")
}

// overlayCreatePR draws the compare-URL editor over the workspace, on the
// same geometry overlayPopup gives the form popups — the popup is the same
// kind of thing and should not sit somewhere else on the screen.
func (t *taskView) overlayCreatePR(bg string) string {
	return t.overlayPullPopup(bg, "Open a pull request — #"+strconv.FormatInt(t.detail.taskID, 10),
		t.createPR.height, t.createPR.render)
}

// overlayPullPopup draws a pull-request popup — the create form, or one of
// the Pull Request tab's two confirmations — on that geometry.
func (t *taskView) overlayPullPopup(bg, title string, height func(int) int, render func(int, int) string) string {
	pw := min(t.width-6, 120)
	if pw < 20 {
		pw = t.width
	}
	inner := pw - 2
	ph := min(height(inner)+2, max(t.height-4, 6))
	popup := frame(title, render(inner, ph-2), pw, ph, true)
	return overlay(bg, popup, max((t.width-pw)/2, 0), max((t.height-ph)/3, 1))
}

// ---------------------------------------------------------------------------
// Fan-out reach (#316): the back stack, the two jumps, and the Output pane's
// lane selector.
//
// A fan_out's lanes are child tasks (§7.6) and were reachable only by
// knowing their ids: the workspace rendered `parent task 41` as a number and
// `esc` always meant "the board". Everything below is one idea — a lane is a
// task, so opening one is opening a task, and coming back is popping the
// chain you came through rather than throwing it away.
// ---------------------------------------------------------------------------

// openTaskMsg is a jump made from inside the workspace: open `id`, and
// remember `from` so `esc` comes back to it. The root turns it into the
// board's own selectTaskMsg after pushing, so a lane opens by exactly the
// path every other task opens by.
type openTaskMsg struct {
	id    int64
	state string
	from  int64
	// projectID is the project the task belongs to, filled from the row the
	// sender holds: an open of another project's task moves the selection
	// first (task 132.6). Zero makes the root fetch the task to learn it.
	projectID int64
	// failure is `N` opening a blocked lane (task 129.18): once the lane has
	// loaded, the workspace lands on its first failure.
	failure bool
}

// navPopMsg is the answer to `esc`: the stack with the popped entries already
// removed, and the task to land on. ok=false means nothing on the stack could
// be opened, and the board is the honest destination.
type navPopMsg struct {
	rest  []int64
	id    int64
	state string
	ok    bool
}

// taskLaneListMsg carries the workspace's own copy of GET /v1/tasks?parent_id=.
type taskLaneListMsg struct {
	taskID   int64
	children []apiclient.Task
	err      error
}

// taskLanePullsMsg carries one project pull-request listing, which is where
// the Pull Request tab's lane rows get their numbers and states.
type taskLanePullsMsg struct {
	taskID int64
	pulls  []apiclient.GitHubPullRequest
	err    error
}

// pushTask records the task a jump is leaving, to be pushed when the
// selectTaskMsg the jump turns into arrives. The root calls it.
func (t *taskView) pushTask(id int64) {
	if id != 0 {
		t.stackPush = id
		if t.leftTab == nil {
			t.leftTab = map[int64]taskViewTab{}
		}
		t.leftTab[id] = t.tab
		if t.crumb == nil {
			t.crumb = map[int64]string{}
		}
		t.crumb[id] = t.currentCrumb()
	}
}

// currentCrumb is the breadcrumb label of the task on screen: `#id`, or
// `lane #id name` for a fan-out lane, named the way the Output lane selector
// names it. Crumbs are ids rather than titles — the title is on the line
// under them.
func (t *taskView) currentCrumb() string {
	d := t.detail
	if d.loaded && d.task.ID == d.taskID && d.task.ParentTaskID != nil {
		return fmt.Sprintf("lane #%d %s", d.taskID, laneName(d.task.Task))
	}
	return fmt.Sprintf("#%d", d.taskID)
}

// crumbs is the workspace's breadcrumb (task 129.9): the board, every task
// on the back stack in push order, the task on screen, and the tab. Tasks —
// the board's main-tab name (task 136.3) — is always first because `esc` falls through to it however the task was
// opened; the breadcrumb's job is to name what `esc` goes back to.
func (t *taskView) crumbs() []string {
	if t.detail.taskID == 0 {
		return []string{"Tasks", "Task"}
	}
	out := make([]string, 0, len(t.stack)+3)
	out = append(out, "Tasks")
	for _, id := range t.stack {
		label, ok := t.crumb[id]
		if !ok {
			label = fmt.Sprintf("#%d", id)
		}
		out = append(out, label)
	}
	return append(out, t.currentCrumb(), t.tab.String())
}

// crumbSep separates breadcrumb crumbs. A glyph rather than a colour, so the
// path reads the same under the no-colour profile.
const crumbSep = " › "

// headerTag is the app header's tag for the workspace: the breadcrumb, fitted
// to width by dropping crumbs from the left behind an ellipsis. The task on
// screen and its tab are always kept.
func (t *taskView) headerTag(width int) string {
	return fitCrumbs(t.crumbs(), width)
}

func fitCrumbs(crumbs []string, width int) string {
	line := strings.Join(crumbs, crumbSep)
	keep := max(len(crumbs)-2, 0)
	for drop := 1; ansi.StringWidth(line) > width && drop <= keep; drop++ {
		line = strings.Join(append([]string{"…"}, crumbs[drop:]...), crumbSep)
	}
	return ansi.Truncate(line, max(width, 1), "…")
}

// titleLines are the task's `#id title` rows, drawn once as the first lines
// inside the workspace's frame on every tab (task 129.9). A very long title
// is held to three rows so it cannot eat the tab's body.
func (t *taskView) titleLines(width int) []string {
	d := t.detail
	if d.taskID == 0 {
		return nil
	}
	if !d.loaded {
		return []string{styleTitle.Render(fmt.Sprintf(" #%d", d.taskID))}
	}
	saved := d.width
	d.width = width
	lines := d.titleLines()
	d.width = saved
	const maxTitleLines = 3
	if len(lines) > maxTitleLines {
		lines = lines[:maxTitleLines]
		last := lines[maxTitleLines-1]
		lines[maxTitleLines-1] = ansi.Truncate(last, max(ansi.StringWidth(last)-1, 1), "") + styleTitle.Render("…")
	}
	return lines
}

// nowLine is the one line under the app header that says what the running
// task is doing this moment (task 129.9), drawn only while the task on screen
// is running. The live attempt's status message wins — styled as the Steps
// timeline styles it, neutral and never as a failure (task 036 decision 6);
// then the last line that attempt printed; then only its name. Nothing is
// invented: an attempt that has said nothing is named, not narrated.
//
// The current level is the workspace's own task. Inside a lane it is the
// lane's live attempt, never a descendant's.
func (t *taskView) nowLine(width int) (string, bool) {
	d := t.detail
	if !d.loaded || d.task.ID != d.taskID || d.task.State != stateRunning {
		return "", false
	}
	var run apiclient.StepRun
	for _, r := range d.task.Steps {
		if r.Live() && r.ID > run.ID {
			run = r
		}
	}
	if run.ID == 0 {
		return "", false
	}
	var line string
	if status := statusOf(run); status != "" {
		line = styleStatus.Render(" " + statusGlyph + " " + status)
	} else if out, ok := d.liveOutputLine(run.ID); ok {
		line = styleDim.Render(" " + strings.TrimSpace(ansi.Strip(out)))
	} else {
		line = styleDim.Render(" " + attemptName(run))
	}
	return ansi.Truncate(line, max(width, 1), "…"), true
}

// popCmd is `esc`. It walks the stack from the top, dropping tasks that
// cannot be opened any more — archived, or gone — rather than popping to
// one, and falls through to the board when nothing is left.
//
// The walk is a command rather than a field read because "can this still be
// opened" is a question only the daemon can answer, and answering it wrongly
// strands a reader on a blank workspace.
func (t *taskView) popCmd() tea.Cmd {
	if len(t.stack) == 0 {
		return t.backCmd()
	}
	stack := append([]int64(nil), t.stack...)
	alive := t.aliveFunc()
	return func() tea.Msg {
		for i := len(stack) - 1; i >= 0; i-- {
			if state, ok := alive(stack[i]); ok {
				return navPopMsg{rest: stack[:i], id: stack[i], state: state, ok: true}
			}
		}
		return navPopMsg{}
	}
}

// backCmd leaves the workspace for back: the screen the task was opened
// from, or the human's tab when that screen is gone (#789).
func (t *taskView) backCmd() tea.Cmd {
	if t.back == viewLastTab {
		return backToTab
	}
	back := t.back
	return func() tea.Msg { return selectViewMsg{id: back} }
}

func (t *taskView) applyPop(msg navPopMsg) tea.Cmd {
	if !msg.ok {
		t.stack = nil
		return t.backCmd()
	}
	t.stack = msg.rest
	// The selectTaskMsg below is a pop, not a fresh open: the stack it lands
	// on is already the truncated one.
	t.stackKeep = true
	id, state, pid := msg.id, msg.state, t.detail.task.ProjectID
	return func() tea.Msg { return selectTaskMsg{id: id, state: state, projectID: pid} }
}

// aliveFunc answers "can this task still be opened". Disconnected, the
// stack is all this view knows and is taken at its word — refusing to go
// back because the daemon is down would be the wrong kind of correct.
func (t *taskView) aliveFunc() func(int64) (string, bool) {
	if t.alive != nil {
		return t.alive
	}
	client := t.detail.client
	if client == nil {
		return func(int64) (string, bool) { return "", true }
	}
	return func(id int64) (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		task, err := client.GetTask(ctx, id)
		if err != nil || task.ArchivedAt != nil {
			return "", false
		}
		return task.State, true
	}
}

// openLaneCmd is `l`: open the lane the current tab's selection resolves to,
// remembering this task so `esc` comes back to it.
func (t *taskView) openLaneCmd() tea.Cmd {
	id, ok := t.laneJump()
	if !ok {
		return nil
	}
	state := ""
	if lane, ok := t.laneByID(id); ok {
		state = lane.State
	}
	from, pid := t.detail.taskID, t.detail.task.ProjectID
	return func() tea.Msg { return openTaskMsg{id: id, state: state, from: from, projectID: pid} }
}

// openParentCmd is `U`: the reciprocal of `l`. It works from any state the
// parent is in — a `blocked` or `done` parent's lanes are exactly the ones
// worth walking, which is the gap #316 opens on.
func (t *taskView) openParentCmd() tea.Cmd {
	id, ok := t.parentJump()
	if !ok {
		return nil
	}
	from, pid := t.detail.taskID, t.detail.task.ProjectID
	return func() tea.Msg { return openTaskMsg{id: id, from: from, projectID: pid} }
}

// laneJump is the lane `l` opens from where the reader is standing. A tab that
// carries an explicit lane selection — the Workflow tab's graph cursor, the
// Output pane's selector, the Diff tab's lane sections — is taken at its word;
// every other tab means "the lane this task's failure is about", and the first
// lane in merge order when nothing is blamed.
func (t *taskView) laneJump() (int64, bool) {
	switch t.tab {
	case taskTabWorkflow:
		return t.graphLane()
	case taskTabOutput:
		if id, ok := t.outputLane(); ok {
			return id, true
		}
	case taskTabDiff:
		// The diff is grouped lane > file once the parent has merged
		// anything, so the row under the cursor names a lane on its own.
		// Falling through to the blamed lane here would open a different
		// lane than the one whose hunks the reader is reading.
		if id, ok := t.detail.diff.selectedLane(); ok {
			return id, true
		}
	case taskTabSteps:
		// The timeline's own answer is the row under the cursor: a lane row
		// names its lane, and of the attempts only a fan_out row has lanes
		// to open.
		if id := t.detail.cursorLane(); id != 0 {
			return id, true
		}
		if !t.selectedFanOutRun() {
			return 0, false
		}
	case taskTabOverview:
		// A parent waiting on its lanes names the ones that need a human
		// (#799 W12); `l` opens the first of them, the one the frame offers
		// it for. The failure card's blamed lane still wins on a stopped
		// parent.
		if blame, ok := t.detail.laneBlame(); !ok || blame.taskID == 0 {
			if lanes := t.lanesNeedingYou(); len(lanes) > 0 {
				return lanes[0].ID, true
			}
		}
	}
	return t.blamedLane()
}

// lanesNeedingYou are the lanes that wait on a human — the blocked ones
// first, then those at a gate or asking a question, each in merge order —
// which is what a parent waiting on its lanes is really waiting for.
func (t *taskView) lanesNeedingYou() []apiclient.Task {
	var blocked, waiting []apiclient.Task
	for _, lane := range t.lanes {
		switch lane.State {
		case stateBlocked:
			blocked = append(blocked, lane)
		case stateAwaitingGate, stateAwaitingInput:
			waiting = append(waiting, lane)
		}
	}
	return append(blocked, waiting...)
}

// parentJump is the task `U` opens: this lane's parent, or nothing at all for
// a task that is not a lane.
func (t *taskView) parentJump() (int64, bool) {
	if !t.detail.loaded || t.detail.task.ParentTaskID == nil {
		return 0, false
	}
	return *t.detail.task.ParentTaskID, true
}

// outputLane is the lane whose output the Output pane is showing, and false
// while it is showing the task's own.
func (t *taskView) outputLane() (childTaskID int64, ok bool) {
	lane, ok := t.selectedLane()
	if !ok {
		return 0, false
	}
	return lane.ID, true
}

func (t *taskView) selectedLane() (apiclient.Task, bool) {
	if t.laneSel < 0 || t.laneSel >= len(t.lanes) {
		return apiclient.Task{}, false
	}
	return t.lanes[t.laneSel], true
}

// followTimelineLane points the Output tab's lane selector at the lane the
// Steps cursor stands on, so `3` from a lane row shows that lane's output.
// Leaving the lane rows hands the selector back to the task's own output —
// but only a selection the timeline made: one chosen with `<`/`>` on the
// Output tab is the reader's, and walking the attempts must not undo it.
func (t *taskView) followTimelineLane() tea.Cmd {
	want := -1
	if id := t.detail.cursorLane(); id != 0 {
		for i, lane := range t.lanes {
			if lane.ID == id {
				want = i
			}
		}
	}
	switch {
	case want >= 0:
		t.laneFromTimeline = true
	case t.laneFromTimeline:
		t.laneFromTimeline = false
	default:
		return nil
	}
	if want == t.laneSel {
		return nil
	}
	t.laneSel = want
	return t.syncLaneDetail()
}

// selectLane is `<` and `>`. The cycle includes the task's own output, so a
// reader who walked into the lanes can walk back out of them the same way.
func (t *taskView) selectLane(delta int) tea.Cmd {
	if len(t.lanes) == 0 || delta == 0 {
		return nil
	}
	n := len(t.lanes) + 1
	t.laneSel = ((t.laneSel+1+delta)%n+n)%n - 1
	t.laneFromTimeline = false
	return t.syncLaneDetail()
}

// graphLane resolves the Workflow tab's selection to a lane.
//
// The join is against the lane columns the component already publishes —
// Column.Nodes is exactly the inline steps drawn inside one lane, and
// Column.Key is the lane's own key (workflowgraph.LaneKey). Node.Group is
// deliberately *not* it: a lane's inline node carries the enclosing fan_out
// group there, not the lane, so grouping on it would answer "some lane of
// this fan_out" rather than the one under the cursor.
func (t *taskView) graphLane() (int64, bool) {
	w := t.workflow
	if w == nil {
		return 0, false
	}
	node, ok := w.graph.SelectedNode()
	if !ok {
		return 0, false
	}
	for _, col := range w.graph.Lanes() {
		if col.Key != node.ID && !slices.Contains(col.Nodes, node.ID) {
			continue
		}
		if child, ok := t.laneByLaneID(col.ID); ok {
			return child.ID, true
		}
		return 0, false
	}
	return 0, false
}

// selectedFanOutRun reports whether the timeline's cursor is on a fan_out
// attempt — the row whose lanes `l` opens.
func (t *taskView) selectedFanOutRun() bool {
	return t.detail.runByID(t.detail.selectedRun).StepType == stepTypeFanOut
}

// blamedLane is the lane a tab with no selection of its own means: the one
// the join blamed, then whatever the Output pane is pointed at, then the
// first in merge order.
func (t *taskView) blamedLane() (int64, bool) {
	if len(t.lanes) == 0 {
		return 0, false
	}
	if blame, ok := t.detail.laneBlame(); ok && blame.taskID != 0 {
		return blame.taskID, true
	}
	if lane, ok := t.selectedLane(); ok {
		return lane.ID, true
	}
	return t.lanes[0].ID, true
}

func (t *taskView) laneByID(id int64) (apiclient.Task, bool) {
	for _, lane := range t.lanes {
		if lane.ID == id {
			return lane, true
		}
	}
	return apiclient.Task{}, false
}

func (t *taskView) laneByLaneID(id string) (apiclient.Task, bool) {
	for _, lane := range t.lanes {
		if lane.LaneID != nil && *lane.LaneID == id {
			return lane, true
		}
	}
	return apiclient.Task{}, false
}

// laneName is what a lane is called on screen: its lane id, and its title
// when the daemon recorded no lane id for it.
func laneName(lane apiclient.Task) string {
	if lane.LaneID != nil && *lane.LaneID != "" {
		return *lane.LaneID
	}
	return valueOr(lane.Title, "lane")
}

// lanesCmd fetches this task's lanes. It is the existing subtree listing —
// the rows already carry lane_id, lane_order, state, block_reason and
// branch_name, which is the whole of what the selector, the failure
// attribution and the Pull Request tab's rows need. No endpoint is added.
func (t *taskView) lanesCmd() tea.Cmd {
	client, id := t.detail.client, t.detail.taskID
	if client == nil || id == 0 {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		kids, err := client.ListTasks(ctx, apiclient.ListTasksOptions{ParentID: id})
		return taskLaneListMsg{taskID: id, children: cleanTasks(kids), err: err}
	}
}

// laneNoteCmd re-reads the lanes when an event touches this task or one of
// them. The Steps timeline draws every lane's state, and a lane moves on its
// own events, which the parent's refresh never sees; the parent's own events
// are where a fan_out spawning lanes shows up.
func (t *taskView) laneNoteCmd(ev apiclient.Event) tea.Cmd {
	if ev.TaskID == nil || t.detail.taskID == 0 {
		return nil
	}
	id := *ev.TaskID
	if id != t.detail.taskID {
		if _, ok := t.laneByID(id); !ok {
			return t.detail.nestedLaneNoteCmd(id)
		}
	}
	if id == t.detail.taskID && len(t.lanes) == 0 && !t.detail.hasFanOut() {
		return nil
	}
	return t.lanesCmd()
}

func (t *taskView) applyLaneList(msg taskLaneListMsg) tea.Cmd {
	if msg.taskID != t.detail.taskID || msg.err != nil {
		return nil
	}
	t.lanes, t.lanesTaskID = msg.children, msg.taskID
	// The timeline and the header render the lane's own block reason, which
	// the engine's message does not carry, so the sub-model needs the rows.
	t.detail.laneRows = msg.children
	if t.laneSel >= len(t.lanes) {
		t.laneSel = len(t.lanes) - 1
	}
	return t.syncLaneDetail()
}

// resetLanes drops everything about the task being left, tearing the lane
// subscription down with it.
func (t *taskView) resetLanes() tea.Cmd {
	t.lanes, t.lanesTaskID, t.laneSel, t.laneFromTimeline = nil, 0, -1, false
	t.detail.resetLaneTree()
	t.lanePulls = nil
	t.detail.laneRows = nil
	return t.syncLaneDetail()
}

// syncLaneDetail opens or closes the lane's sub-model so exactly one exists,
// for exactly the selected lane, while the workspace is on screen. It is the
// same shape detail.syncStream has and for the same reason: the subscription
// is derived from what is being looked at, never opened by hand.
func (t *taskView) syncLaneDetail() tea.Cmd {
	want := int64(0)
	if id, ok := t.outputLane(); ok && t.detail.active {
		want = id
	}
	if t.laneDetail != nil && t.laneDetail.taskID == want {
		return nil
	}
	if t.laneDetail != nil {
		t.laneDetail.active = false
		t.laneDetail.syncStream()
		t.laneDetail = nil
	}
	if want == 0 {
		return nil
	}
	lane := newDetail(t.detail.ctx, t.detail.level, t.detail.raw, t.detail.links)
	lane.client = t.detail.client
	// The parent's opener, not the client's, so a test counting streams
	// counts this one too.
	lane.openStream = t.detail.openStream
	lane.active = true
	lane.width = t.width
	state := ""
	if row, ok := t.laneByID(want); ok {
		state = row.State
	}
	t.laneDetail = lane
	return lane.open(want, state)
}

// laneUpdate feeds the lane sub-model the same background messages the
// parent gets. Key presses and clicks never reach here — they are answered
// above, by the tab that has the keyboard.
func (t *taskView) laneUpdate(msg tea.Msg) tea.Cmd {
	if t.laneDetail == nil {
		return nil
	}
	return t.laneDetail.update(msg)
}

// taskOwnCost is the task's own §17 cost rollup. `GET /v1/tasks/{id}`
// serves no top-level `cost_usd` — only list rows carry one — so a detail
// fetched on its own sums the attempts it does carry, every one of them, the
// way the list's rollup does. Nil when no attempt reported a cost (task 033
// decision 5); a `cost_usd` the task already carries wins.
func taskOwnCost(task apiclient.TaskDetail) *float64 {
	if task.CostUSD != nil {
		return task.CostUSD
	}
	var (
		sum      float64
		reported bool
	)
	for _, run := range task.Steps {
		if run.CostUSD != nil {
			sum += *run.CostUSD
			reported = true
		}
	}
	if !reported {
		return nil
	}
	return &sum
}

// treeCost is the spend of a fan-out tree as seen from its parent: the task's
// own rollup plus its descendants' (task 116 decision 5), which is the figure
// `max_tree_cost_usd` is compared against when the task is the root. Nil when
// neither side reported a cost, so formatCost renders "—" rather than $0.00
// (task 033 decision 5); a side that reported nothing adds nothing.
func treeCost(own, children *float64) *float64 {
	if own == nil && children == nil {
		return nil
	}
	var sum float64
	if own != nil {
		sum += *own
	}
	if children != nil {
		sum += *children
	}
	return &sum
}

// syncDiffScope keeps a Diff scoped to one attempt on the attempt selected
// (task 168.6): moving the selection — the rail, ←/→ — while the Diff is on
// one attempt moves it to the new one.
func (t *taskView) syncDiffScope() tea.Cmd {
	p := &t.detail.diff
	sel := t.detail.selectedRun
	if p.stepRun == 0 || sel == 0 || sel == p.stepRun {
		return nil
	}
	r := t.detail.runByID(sel)
	if r.ID == 0 || !p.setScope(r.ID, attemptScopeLabel(r)) {
		return nil
	}
	if t.tab != taskTabDiff {
		return nil // fetched when the tab opens
	}
	return p.fetch(t.detail.client)
}

// attemptScopeLabel names one attempt on the Diff's summary line.
func attemptScopeLabel(r apiclient.StepRun) string {
	return fmt.Sprintf("%s · attempt %d", feedLabel(r), r.Attempt)
}

// toggleDiffScope is `d` on the Diff tab (task 168.6): it switches between
// the whole task's diff and what the attempt selected on the rail changed.
func (t *taskView) toggleDiffScope() tea.Cmd {
	p := &t.detail.diff
	run, label := int64(0), ""
	if p.stepRun == 0 {
		r := t.detail.runByID(t.detail.selectedRun)
		if r.ID == 0 {
			return nil
		}
		run, label = r.ID, attemptScopeLabel(r)
	}
	if !p.setScope(run, label) {
		return nil
	}
	return p.fetch(t.detail.client)
}

// outputPane is the sub-model the Output tab draws: the selected lane's, or
// the task's own.
func (t *taskView) outputPane() *detail {
	if t.laneDetail != nil {
		return t.laneDetail
	}
	return t.detail
}

// setStatusHolder hands the root's status line to the workspace's action
// bar (#1164) — the shell's own, when the root built both.
func (t *taskView) setStatusHolder(h *statusHolder) { t.detail.actions.setStatusHolder(h) }

// status is the line the workspace posts to.
func (t *taskView) status() *statusHolder { return t.detail.actions.status() }
