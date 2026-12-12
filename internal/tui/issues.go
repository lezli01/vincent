package tui

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

// The issues list (§15 view 12, task 130.9).
//
// It lists the selected project's issues, local and imported alike (task
// 132.11, superseding 130.9 decision 1's cross-project, grouped-by-project
// screen): the project is the root (task 132 decision 1), and a switch swaps
// the list rather than scrolling to another group. Within the project the
// list is a board of the daemon's four derived lanes (task 134.8,
// superseding 132.11's flat list) — issuesections.go.
//
// Issues are local rows, so one GET /v1/issues?project_id= fills the whole
// screen, and a load error is screen-wide.
//
// `R` re-reads and nothing more (decision 2). Whether an imported issue is
// current is the reconciler's business and `vincent issue sync`'s, never a
// keypress on a list.

// issueEventPrefix is every issue.* event (§13.3): created, updated,
// state_changed, labels_changed, comment_added and comment_updated (task 130
// decision 24), and lane_changed (task 134.6). Each carries the issue id in its payload, and any of them can
// change a row — or, on the detail, the thread.
const issueEventPrefix = "issue."

func isIssueEvent(t string) bool { return strings.HasPrefix(t, issueEventPrefix) }

// issueEventID reads the issue id an issue.* event's payload names, 0 when it
// names none.
func issueEventID(ev apiclient.Event) int64 {
	var body struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal(ev.Payload, &body) != nil {
		return 0
	}
	return body.ID
}

// taskEventIssueID reads the issue_id a task.* event's payload carries — set
// on task.created, task.state_changed, task.deleted and task.restored for a
// task that has an issue (task 134.6) — 0 when it carries none.
func taskEventIssueID(ev apiclient.Event) int64 {
	var body struct {
		IssueID int64 `json:"issue_id"`
	}
	if json.Unmarshal(ev.Payload, &body) != nil {
		return 0
	}
	return body.IssueID
}

// issueSyncKey is the list's "sync now": what `vincent issue sync` asks for.
// `R` stays a re-read (task 130 decision 2); this is the separate, explicit
// request to the project's issue source — GitHub or Jira — so neither key
// does the other's work by surprise. It is offered only while the list's
// loaded sync status says there is a pass to wake (task 142.14).
const issueSyncKey = "S"

// Issues-list messages.
type (
	issuesRefreshMsg struct{}
	// issuesSyncedMsg is the daemon's answer to `S`: the status as it stood
	// when the request was recorded, never the sync's outcome. What the sync
	// changes arrives as issue events, which re-list on their own.
	issuesSyncedMsg struct {
		projectID int64
		status    apiclient.IssueSyncStatus
		err       error
	}
	issuesLoadedMsg struct {
		// showDone is the scope the listing was asked for. `s` pressed
		// twice in quick succession has two listings in flight, and only
		// the one for the scope on screen may land.
		showDone bool
		stamp    loadStamp
		issues   []apiclient.Issue
		err      error
		// sync is the project's sync status, read beside the listing so
		// `S` is offered only where it can wake a pass (task 142.14
		// decision 3); nil when that read failed, which keeps the one
		// already held.
		sync *apiclient.IssueSyncStatus
	}
	// openIssueMsg asks the root to open one issue's detail screen. The
	// root points the detail at it before switching, the order every
	// takeover that carries an argument uses (task 049 decision 1). back is
	// where esc on the detail lands; zero means the issue list.
	openIssueMsg struct {
		id   int64
		back viewID
		// projectID is the issue's project, for selectTaskMsg's reason.
		projectID int64
		// keepTab is the tab a step to the neighbouring issue was pressed
		// on, with keep set (#1157): both of the strip's tabs are on every
		// issue, so the next one always opens on it.
		keepTab issueTab
		keep    bool
	}
)

// issuesView is §15's view 12.
type issuesView struct {
	// tabRoot is set by the root while this view is one of tui.tabs (task
	// 136.2): esc then stops at the view's own layers instead of leaving.
	tabRoot bool
	// projectScope is the root's selected project (task 132.2). A switch
	// reloads, and stamps drops a load issued for the previous project or
	// overtaken by a newer one (task 132.5).
	projectScope
	stamps loadStamps
	// noProjects is a listing that came back empty. A selection of 0 means
	// "no project registered" only then; before the first listing it is a
	// selection not resolved yet (review F9 on the chats board).
	noProjects bool

	client *apiclient.Client
	now    func() time.Time
	// sortOrder is the order `z` chose (#1075), "" for the daemon's.
	sortOrder string
	// syncAsked is when `S` asked for a sync, zero when nothing is awaited:
	// the listings after it say how the pass ended (#1069).
	syncAsked time.Time

	issues []apiclient.Issue
	// sync is the selected project's sync status as the last listing read
	// it, and syncFor the project it is for: `S`'s gate (syncable). nil
	// until one has loaded.
	sync    *apiclient.IssueSyncStatus
	syncFor int64

	loaded   bool
	loading  bool
	loadErr  error
	lastLoad time.Time

	// cursor indexes lines(). selected is the issue under it, so a re-list
	// that reorders the rows — every update moves an issue to the top, and a
	// task can move it to another lane — keeps the selection on the thing
	// rather than on the index (remember).
	cursor   int
	selected int64
	// cardHits is where the last render drew each card, for a click (§15
	// Mouse).
	cardHits []issueCardHit
	// page is how many cards the selection's column showed in the last
	// render, at least one: the step pgup and pgdown move the selection by
	// (#796).
	page int

	filter    textField
	filtering bool

	// showDone is `s`'s toggle (task 134 decision 5): hidden, the default,
	// lists `state=open` and draws three columns; shown lists every state and
	// draws `done` fourth (task 150 decision 10 as amended 2026-12-12).
	// Session-only, and kept across a project switch.
	showDone    bool
	refreshWait bool
	// statusPoster is where the board's results and notes go (#1164).
	statusPoster

	// w is the form and the close/reopen/delete prompt (task 130.12).
	w issueWrites

	// picked is the handoff selection (task 137.11 decision 1): pending
	// hand-off cards only, by id. A project switch clears it.
	picked map[int64]bool
	// handoff is the open handoff form, nil when none is.
	handoff *handoffForm

	// previewOn is whether the terminal is wide enough for the preview pane.
	// previews holds the descriptions read for it, by issue; previewArmed is
	// the read waiting for the selection to rest, and previewReading the one
	// under way (issuepreview.go).
	previewOn      bool
	previews       map[int64]issuePreview
	previewArmed   issuePreviewKey
	previewReading issuePreviewKey
}

func newIssuesView() *issuesView {
	fi := newTextField()
	fi.SetPlaceholder("filter by id, title, label, kind, priority, author or source")
	fi.SetPrompt("/")
	v := &issuesView{now: time.Now, filter: fi, page: 1, w: newIssueWrites()}
	v.reload = v.loadCmd
	return v
}

func (v *issuesView) title() string { return "Issues" }

func (v *issuesView) setClient(c *apiclient.Client) tea.Cmd {
	v.client = c
	return v.loadCmd()
}

// setProjects records whether any project is registered (projectListAware).
// The root hands it only a listing that succeeded.
func (v *issuesView) setProjects(ps []apiclient.Project) { v.noProjects = len(ps) == 0 }

// setProject wraps projectScope's: a switch empties the list before the
// reload goes out (task 132.11), so the issues of the project just left are
// never shown under the name of the one just chosen, and the header reads
// "loading ‹name›…" until the stamped load lands. The filter text, the
// `done` toggle stay: they say what the human wants to see,
// not where.
func (v *issuesView) setProject(p projectSel) tea.Cmd {
	if p.id != v.project.id {
		v.issues, v.loaded, v.loadErr = nil, false, nil
		v.lastLoad = time.Time{}
		v.cursor, v.selected = 0, 0
		v.w.act = nil
		v.picked, v.handoff = nil, nil
		v.forgetPreviews()
		// A sync `S` asked for is the project just left's: kept, the next
		// project's first listing would report its pass as one asked for
		// there (#1148).
		v.syncAsked = time.Time{}
	}
	return v.projectScope.setProject(p)
}

// capturesInput holds the global keys back while the filter types and while
// the form or the prompt is up: both own the keyboard, and `n` answers the
// prompt's question rather than opening the new-task form.
func (v *issuesView) capturesInput() bool { return v.filtering || v.w.open() || v.handoff != nil }

func (v *issuesView) bindingContext() bindingContext {
	if v.handoff != nil {
		return ctxHandoffForm
	}
	return v.w.context(ctxIssues)
}

func (v *issuesView) paste(text string) tea.Cmd {
	if v.handoff != nil {
		return v.handoff.paste(text)
	}
	if v.w.open() {
		return v.w.paste(text)
	}
	if !v.filtering {
		return nil
	}
	var cmd tea.Cmd
	v.filter, cmd = v.filter.Update(tea.PasteMsg{Content: text})
	return cmd
}

// update routes msg, then arms the preview's read for wherever the selection
// has come to rest.
func (v *issuesView) update(msg tea.Msg) (panel, tea.Cmd) {
	switch msg := msg.(type) {
	case issuePreviewDueMsg:
		return v, v.previewDue(msg.key)
	case issuePreviewMsg:
		v.applyPreview(msg)
		return v, nil
	case tea.WindowSizeMsg:
		v.previewOn = msg.Width >= issuePreviewMinW
	}
	p, cmd := v.route(msg)
	return p, tea.Batch(cmd, v.previewCmd())
}

func (v *issuesView) route(msg tea.Msg) (panel, tea.Cmd) {
	if v.handoff != nil {
		if key, ok := msg.(tea.KeyPressMsg); ok {
			cmd, closed := v.handoff.updateKey(key)
			if closed {
				v.handoff = nil
			}
			return v, cmd
		}
	}
	if cmd, ok := v.w.update(msg); ok {
		return v, cmd
	}
	switch msg := msg.(type) {
	case handoffWorkflowsMsg:
		v.openHandoff(msg)
		return v, nil
	case handoffCreatedMsg:
		return v, v.handoffCreated(msg)
	case issueFormClosedMsg:
		v.w.form = nil
		switch {
		case msg.saved == nil:
			return v, nil
		case msg.created:
			// A new issue opens on its own screen, the way a new task opens
			// its workspace.
			id, pid := msg.saved.ID, msg.saved.ProjectID
			return v, func() tea.Msg { return openIssueMsg{id: id, projectID: pid} }
		}
		v.status().result("saved issue #"+strconv.FormatInt(msg.saved.ID, 10), false)
		return v, v.loadCmd()
	case issueEditTargetMsg:
		if msg.err != nil {
			v.status().result("could not read the issue: "+errString(msg.err), true)
			return v, nil
		}
		iss := msg.issue
		return v, v.w.openForm(v.client, &iss, iss.ProjectID)
	case issueActionTargetMsg:
		if msg.err != nil {
			v.status().result("could not read the issue: "+errString(msg.err), true)
			return v, nil
		}
		act, cmd, note := newIssueStateAction(v.client, msg.issue)
		if note != "" {
			v.status().note(note, true)
		}
		v.w.act = act
		return v, cmd
	case issueMoveTargetMsg:
		if msg.err != nil {
			v.status().result("could not read the issue: "+errString(msg.err), true)
			return v, nil
		}
		v.w.form, v.w.act = nil, newIssueMove(v.client, msg.issue)
		return v, nil
	case issueActedMsg:
		prev := v.w.act
		v.w.act = nil
		if offer := issueForceOffer(v.client, prev, msg); offer != nil {
			v.w.act = offer
			return v, nil
		}
		v.status().result(actedNote(msg), msg.err != nil)
		return v, v.loadCmd()
	case issueChatOpenedMsg:
		// The bar said "opening a chat…"; a refusal stays on it, and a clean
		// open clears it — the chat workspace is on screen by now.
		if msg.projectID == v.project.id {
			text, bad := issueChatNote(msg)
			v.status().result(text, bad)
			if msg.err == nil {
				return v, v.loadCmd()
			}
		}
		return v, nil
	case viewActivatedMsg:
		if msg.id == viewIssues {
			return v, v.loadCmd()
		}
		return v, nil
	case issuesRefreshMsg:
		v.refreshWait = false
		return v, v.loadCmd()
	case issuesLoadedMsg:
		v.applyLoaded(msg)
		return v, nil
	case issuesSyncedMsg:
		if msg.projectID == v.project.id {
			// A switch the human set is a state, not a failure (#1148).
			v.status().result(syncedNote(msg), msg.err != nil ||
				(!msg.status.Enabled && !syncSwitchedOff(msg.status.Reason)))
			if msg.err == nil {
				st := msg.status
				v.sync, v.syncFor = &st, msg.projectID
				if st.Enabled && !noSyncPass(st) {
					// Watch the next listings for how the pass ended (#1069).
					v.syncAsked = v.now()
				}
			}
		}
		return v, nil
	case openedURLMsg:
		if msg.err != nil {
			v.status().result(openFailure(msg), true)
		} else {
			v.status().clear()
		}
		return v, nil
	case noteMsg:
		return v, v.updateNote(msg.note)
	case tea.KeyPressMsg:
		return v.updateKey(msg)
	case tea.MouseWheelMsg:
		// The handoff form owns the pointer as it owns the keyboard (#1065):
		// the board behind it does not move under a form about its selection.
		if v.handoff == nil {
			v.updateWheel(msg)
		}
		return v, nil
	case tea.MouseClickMsg:
		if v.handoff == nil {
			v.updateClick(msg)
		}
		return v, nil
	}
	return v, nil
}

// updateWheel is one wheel notch on the board (task 114 decision 5, #792):
// the selection moves one card, as a notch moves one task on the home board.
// The form and the prompt own the wheel as they own the keyboard (task 078
// decision 3) — the prompt names the issue under the cursor.
func (v *issuesView) updateWheel(msg tea.MouseWheelMsg) {
	if v.w.open() {
		return
	}
	switch msg.Button {
	case tea.MouseWheelUp:
		v.moveCursor(-1)
	case tea.MouseWheelDown:
		v.moveCursor(1)
	}
}

// updateClick selects the card under the pointer (§15 Mouse: "click a row to
// select it").
func (v *issuesView) updateClick(msg tea.MouseClickMsg) {
	if v.w.open() || msg.Button != tea.MouseLeft {
		return
	}
	for _, h := range v.cardHits {
		if msg.X >= h.x0 && msg.X < h.x1 && msg.Y >= h.y0 && msg.Y < h.y1 {
			v.selectIssue(h.id)
			return
		}
	}
}

// loadCmd lists the selected project's issues in one call. With no project
// selected it fetches nothing (task 132.11): GET /v1/issues without
// project_id is every project's list, which a scoped view must never show.
func (v *issuesView) loadCmd() tea.Cmd {
	client := v.client
	if client == nil {
		return nil
	}
	if v.project.id == 0 {
		// A load issued for the project just left must not land here.
		v.stamps.drop(0)
		v.issues, v.loading = nil, false
		v.cursor = 0
		return nil
	}
	v.loading = true
	showDone := v.showDone
	stamp := v.stamps.next(v.project.id)
	opts := v.listOptions()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		issues, err := client.ListIssues(ctx, opts)
		issues = cleanIssues(issues)
		msg := issuesLoadedMsg{showDone: showDone, stamp: stamp, issues: issues, err: err}
		if err == nil {
			if st, serr := client.IssueSyncStatus(ctx, opts.ProjectID); serr == nil {
				msg.sync = &st
			}
		}
		return msg
	}
}

// listOptions is the listing's query. `done` is exactly `closed` (task 134
// decision 4), so hiding it is the open listing — the daemon sends nothing
// the list would not draw — and showing it lists every state.
func (v *issuesView) listOptions() apiclient.IssueListOptions {
	opts := apiclient.IssueListOptions{ProjectID: v.project.id}
	if !v.showDone {
		opts.States = []string{"open"}
	}
	return opts
}

func (v *issuesView) applyLoaded(msg issuesLoadedMsg) {
	if msg.showDone != v.showDone || !v.stamps.accepts(msg.stamp) {
		return
	}
	v.stamps.apply(msg.stamp)
	v.noteLoad(msg.err)
	v.loading = false
	if msg.err != nil {
		v.loadErr = msg.err
		return
	}
	v.loaded, v.loadErr = true, nil
	v.lastLoad = v.now()
	v.issues = msg.issues
	if msg.sync != nil {
		v.sync, v.syncFor = msg.sync, v.project.id
		if note, bad, done := syncOutcome(*msg.sync, v.syncAsked); done {
			v.syncAsked = time.Time{}
			v.status().result(note, bad)
		}
	}
	v.prunePicked()
	v.reselect()
}

func (v *issuesView) scheduleRefresh() tea.Cmd {
	if v.refreshWait || v.client == nil {
		return nil
	}
	v.refreshWait = true
	return tea.Tick(refreshDebounce, func(time.Time) tea.Msg { return issuesRefreshMsg{} })
}

// updateNote re-lists on any issue event — issue.lane_changed among them —
// on project events, and on a task event only when its payload's issue_id
// names a row this list shows (task 134.6 decision 6): such an event moves
// that row's task count or active marker. A step advancing, a status line,
// or a task with no shown issue changes no row, so it no longer costs a
// re-list. A state change of a task a row's handoff marker names re-lists
// too: pausing or resuming a handoff's task moves its cards' `· paused`
// (task 137.11), and names no issue in its payload.
func (v *issuesView) updateNote(n apiclient.Note) tea.Cmd {
	ev, ok := n.(apiclient.EventNote)
	if !ok {
		return nil
	}
	if !forProject(ev.Event, v.project.id) {
		return nil
	}
	switch t := ev.Event.Type; {
	case isIssueEvent(t), strings.HasPrefix(t, "project."), strings.HasPrefix(t, "handoff."):
		// A handoff event moves a card's marker (task 137.11).
		return v.scheduleRefresh()
	case strings.HasPrefix(t, "chat."):
		// A chat opened on a shown issue moves its row — the occupant, and
		// the attention badge while it waits on a person (task 140.9). A
		// free chat names no issue and changes no row.
		if id := chatEventIssueID(ev.Event); id != 0 && v.shows(id) {
			return v.scheduleRefresh()
		}
	case strings.HasPrefix(t, "task."):
		if id := taskEventIssueID(ev.Event); id != 0 && v.shows(id) {
			return v.scheduleRefresh()
		}
		if t == "task.state_changed" && ev.Event.TaskID != nil && v.showsHandoffTask(*ev.Event.TaskID) {
			return v.scheduleRefresh()
		}
	}
	return nil
}

// showsHandoffTask reports whether task id is the handoff task a loaded
// row's marker names.
func (v *issuesView) showsHandoffTask(id int64) bool {
	return slices.ContainsFunc(v.issues, func(is apiclient.Issue) bool { return markerTask(is) == id })
}

// shows reports whether issue id is one of the loaded rows.
func (v *issuesView) shows(id int64) bool {
	return slices.ContainsFunc(v.issues, func(is apiclient.Issue) bool { return is.ID == id })
}

func (v *issuesView) updateKey(msg tea.KeyPressMsg) (panel, tea.Cmd) {
	if v.filtering {
		switch msg.String() {
		case "esc":
			v.filtering = false
			v.filter.SetValue("")
			v.filter.Blur()
			v.reselect() // by id, not by index (#1058)
			return v, nil
		case "enter":
			v.filtering = false
			v.filter.Blur()
			return v, nil
		}
		var cmd tea.Cmd
		v.filter, cmd = v.filter.Update(msg)
		v.reselectKeep()
		return v, cmd
	}

	switch msg.String() {
	case "up", "k":
		v.moveCursor(-1)
		return v, nil
	case "down", "j":
		v.moveCursor(1)
		return v, nil
	case "pgdown":
		v.pageCursor(v.page)
		return v, nil
	case "pgup":
		v.pageCursor(-v.page)
		return v, nil
	case opKey(keymap.Filter):
		v.filtering = true
		v.filter.Focus()
		return v, nil
	case "esc":
		// One layer per press (§15): a committed filter first. A note is
		// gone already — the root drops it on any key (#1164).
		if v.filter.Value() != "" {
			v.filter.SetValue("")
			v.reselect() // the issue that was selected, wherever it now is (#1058)
			return v, nil
		}
		if v.tabRoot {
			// A main tab is not left by esc (task 136.2): there is nowhere
			// it came from, and tab is the way to the next one.
			return v, nil
		}
		return v, backToTab
	case opKey(keymap.Refresh):
		v.forgetPreviews()
		return v, v.loadCmd()
	case issueSyncKey:
		if !v.syncable() {
			// Not offered, so not refused either: the key does nothing.
			return v, nil
		}
		return v, v.syncCmd()
	case opKey(keymap.Scope):
		v.toggleDone()
		return v, v.loadCmd()
	case boardSortKey:
		// Cycles the order within the lanes (#1075); the selection is kept
		// by id.
		v.sortOrder = nextSort(issueSorts, v.sortOrder)
		v.reselect()
		v.status().result("sorted "+issueSortLabel(v.sortOrder), false)
		return v, nil
	case copyPickKey:
		// The selected issue's id, reference and page (#1076).
		if row, ok := v.current(); ok {
			return v, openCopyItems(issueCopyItems(row.issue))
		}
		return v, nil
	case "left":
		v.moveLane(-1)
		return v, nil
	case "right":
		v.moveLane(1)
		return v, nil
	case opKey(keymap.OpenRow):
		row, ok := v.current()
		if !ok {
			v.status().note(noIssueNote("open"), false)
			return v, nil
		}
		id, pid := row.issue.ID, row.issue.ProjectID
		return v, func() tea.Msg { return openIssueMsg{id: id, projectID: pid} }
	case opKey(keymap.Browser):
		return v, v.openSelected()
	case opKey(keymap.New):
		return v, v.w.openForm(v.client, nil, v.project.id)
	case opKey(keymap.Add):
		// A task from the selected issue (task 130.13): the form opens
		// seeded with it, editable before anything is created. A claimed
		// issue refuses first (task 137.11): its handoff owns it.
		if row, ok := v.current(); ok {
			if handoffClaimed(row.issue) {
				v.status().note(inHandoffNote(row.issue), true)
				return v, nil
			}
			return v, newTaskFromIssueCmd(row.issue)
		}
		v.status().note(noIssueNote("new task"), false)
	case issueEditKey:
		if row, ok := v.current(); ok {
			return v, issueEditFor(v.client, row.issue.ID)
		}
	case issueStateKey:
		if row, ok := v.current(); ok {
			return v, issueActionFor(v.client, row.issue.ID)
		}
	case issueMoveKey:
		if row, ok := v.current(); ok {
			return v, issueMoveFor(v.client, row.issue.ID)
		}
	case opKey(keymap.Delete):
		if row, ok := v.current(); ok {
			v.w.act = newIssueDelete(v.client, row.issue)
		}
	case opKey(keymap.Ready):
		if row, ok := v.current(); ok {
			act, cmd, note := newIssueReady(v.client, row.issue)
			if note != "" {
				v.status().note(note, true)
			}
			v.w.act = act
			return v, cmd
		}
	case opKey(keymap.Return):
		if row, ok := v.current(); ok {
			act, note := newIssueReturn(v.client, row.issue)
			if note != "" {
				v.status().note(note, true)
			}
			v.w.act = act
		}
	case opKey(keymap.Handoff):
		return v, v.startHandoff()
	case opKey(keymap.Chat):
		// A chat on the selected issue's main worktree, or the one already
		// holding it (task 140.9).
		if row, ok := v.current(); ok {
			return v, issueChatCmd(v.client, row.issue, v.status().result, viewIssues)
		}
	case opKey(keymap.ChatWith):
		// The same, with the agent chosen first (task 161).
		if row, ok := v.current(); ok {
			return v, issueChatWithCmd(v.client, row.issue, v.status().result, viewIssues)
		}
	case issueSelectKey:
		v.togglePick()
	case issueSelectAllKey:
		v.pickAll()
	// The jumps come after every operation's case: `g` and `G` are fixed
	// letters a tui.keys binding can take on a lenient load (task 128), and
	// the user's binding is the one that wins (review F13).
	case "home", "g":
		v.edgeCursor(false)
	case "end", "G":
		v.edgeCursor(true)
	}
	return v, nil
}

// syncable reports whether `S` is on offer (task 142.14 decision 3): the
// selected project's sync status has loaded and names a pass to wake. A
// project with no source, or github pinned on an origin off github.com,
// reads not_github or source_not_github, and a request there records
// nothing (review F2/F3 of #903). A switch that is off still offers it: the
// answer then says import is off, and why.
func (v *issuesView) syncable() bool {
	if v.sync == nil || v.syncFor != v.project.id || v.project.id == 0 {
		return false
	}
	return !noSyncPass(*v.sync)
}

// noSyncPass is a status whose project has no provider pass to wake.
func noSyncPass(s apiclient.IssueSyncStatus) bool {
	return !s.OK && (s.Reason == "not_github" || s.Reason == "source_not_github")
}

// syncCmd asks the daemon to sync the selected project's issues now
// (POST /v1/projects/{id}/issues/sync). The daemon answers at once and runs
// the sync — the sweep included, so issues deleted at the source go — on
// the importer's goroutine for the project's provider.
func (v *issuesView) syncCmd() tea.Cmd {
	client, pid := v.client, v.project.id
	if client == nil || pid == 0 {
		return nil
	}
	v.status().result("asking for a sync…", false)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		status, err := client.SyncIssues(ctx, pid)
		return issuesSyncedMsg{projectID: pid, status: status, err: err}
	}
}

// syncedNote words `S`'s answer the way `vincent issue sync` does: nothing
// to sync for a project with no provider pass (none, or github pinned off
// github.com — nothing was recorded, review F3), a sync requested, or
// requested but held back by a switch that is off.
func syncedNote(msg issuesSyncedMsg) string {
	switch s := msg.status; {
	case msg.err != nil:
		return "could not ask for a sync: " + errString(msg.err)
	case noSyncPass(s):
		return "nothing to sync: " + syncReason(s.Reason)
	case !s.Enabled:
		return "sync requested, but import is off: " + syncReason(s.Reason)
	case s.Source != "":
		return "sync requested from " + s.Source + " — the list updates as it lands"
	case s.Repo != "":
		return "sync requested from " + s.Repo + " — the list updates as it lands"
	default:
		return "sync requested — the list updates as it lands"
	}
}

// toggleDone shows or hides the `done` section (task 134 decision 5). It
// replaces the open → closed → all cycle: a closed issue is `done`, so the
// one question left is whether to see them.
func (v *issuesView) toggleDone() {
	v.showDone = !v.showDone
	if v.showDone {
		v.status().result("showing the done lane…", false)
		return
	}
	v.status().result("hiding the done lane…", false)
}

// openSelected hands an imported issue's URL to a browser. A local issue has
// no page anywhere, and says so rather than doing nothing silently.
func (v *issuesView) openSelected() tea.Cmd {
	row, ok := v.current()
	if !ok {
		return nil
	}
	url := issueURL(row.issue)
	if url == "" {
		v.status().note("issue #"+strconv.FormatInt(row.issue.ID, 10)+" is local — there is no page to open", true)
		return nil
	}
	v.status().result("opening "+url+"…", false)
	return openURLCmd(url)
}

// footerBindings withholds the remoteOnly rows — `o browser` — from the
// footer while the selected row has no page to open (#796): a local issue,
// a header, or an empty section. The row is dropped before the footer counts
// its `+N`, so the count never stands for it.
func (v *issuesView) footerBindings(rows []binding) []binding {
	if row, ok := v.current(); ok && issueURL(row.issue) != "" {
		return rows
	}
	out := make([]binding, 0, len(rows))
	for _, b := range rows {
		if !b.remoteOnly {
			out = append(out, b)
		}
	}
	return out
}

// issueURL is an imported issue's page, "" for a local one.
func issueURL(iss apiclient.Issue) string {
	if iss.Source == nil {
		return ""
	}
	return strings.TrimSpace(iss.Source.URL)
}

// noIssueNote is why a key that acts on the selected issue did nothing on
// a board with no issue to select (#1138), in #1059's "<op>: …" form.
func noIssueNote(op string) string {
	text := op + ": no issue selected"
	if k := opKey(keymap.New); k != "" {
		text += " — " + k + " files one"
	}
	return text
}

// issueMatches is `/`'s client-side match: id, title, labels, kind, and —
// since #1075 — the source reference (`MOB-7`, `octo/web#142`), the author
// and the priority's word. The project's name is not a term (task 132.11):
// every row is in it.
func issueMatches(iss apiclient.Issue, q string) bool {
	id := strconv.FormatInt(iss.ID, 10)
	fields := []string{"#" + id, id, iss.Title, iss.Kind, iss.Author}
	if iss.Priority != 0 {
		fields = append(fields, issuePriorityLabel(iss.Priority))
	}
	if s := iss.Source; s != nil {
		fields = append(fields, s.Ref, s.ShortRef, s.Key)
	}
	hay := strings.ToLower(strings.Join(append(fields, iss.Labels...), " "))
	if strings.HasPrefix(q, "#") {
		// `#4` is an id: a whole token, so it does not also find `web#41`.
		return strings.Contains(" "+hay+" ", " "+q+" ")
	}
	return strings.Contains(hay, q)
}

// --- rendering ---

func (v *issuesView) render(width, height int) string {
	if width < 4 || height < 2 {
		return ""
	}
	if v.handoff != nil {
		return v.handoff.render(width, height)
	}
	if v.w.form != nil {
		return v.w.form.render(width, height)
	}
	v.previewOn = width >= issuePreviewMinW
	lines := make([]string, 0, height)
	lines = append(lines, v.filterBox(width)...)
	lines = append(lines, v.bodyNotice(width)...)

	var footer []string
	tail := 0
	if v.w.act != nil {
		footer, tail = v.w.act.lines(width)
	}
	// The prompt wins over the board (#795, review F11): the columns shrink
	// to nothing before the prompt loses a line.
	footer = fitFooter(footer, max(height-len(lines), 0), tail)
	v.cardHits = nil
	if room := height - len(lines) - len(footer); room >= 3 && v.boardShown() {
		if v.previewOn {
			pane := issuePreviewWidth(width)
			lines = append(lines, joinColumns(v.boardLines(width-pane, room, len(lines)), v.previewPane(pane, room))...)
		} else {
			lines = append(lines, v.boardLines(width, room, len(lines))...)
		}
	}
	lines = append(lines, footer...)
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "…")
	}
	return strings.Join(lines, "\n")
}

// cuedSpan is the arithmetic of a window with overflow cues: for an n-line body
// in height rows focused on line focus, the body line the shown rows start
// at and how many are shown.
func cuedSpan(n, focus, height int) (start, rows int) {
	if height <= 0 {
		return 0, 0
	}
	if n <= height || height < 3 {
		start = windowStart(n, focus, height)
		return start, min(n, height)
	}
	// One cue first; both only when the window sits away from either end.
	h := height - 1
	start = windowStart(n, focus, h)
	if start > 0 && start+h < n {
		h = height - 2
		start = windowStart(n, focus, h)
	}
	return start, h
}

// boardShown reports whether there is a listing to draw columns for: a failed
// reload keeps the last one on screen under its error.
func (v *issuesView) boardShown() bool { return v.project.id != 0 && v.loaded }

// bodyNotice is the prose above the board, or in place of it. It wraps to the
// pane (#796) rather than meeting render's cut: an error or a hint is read
// whole.
func (v *issuesView) bodyNotice(width int) []string {
	prose := func(text string, style lipgloss.Style) []string {
		return styled(wrapText(text, width, hanging("  ")), style)
	}
	switch {
	case v.project.id == 0:
		// Never an unfiltered list in its place (task 132.11). No selection
		// means no project is registered only once a listing has said so;
		// until then it is still resolving.
		if v.noProjects {
			return prose(noProjectsEmpty(), styleDim)
		}
		return prose("Resolving the project…", styleDim)
	case v.loadErr != nil:
		// Screen-wide, because the list is one request.
		out := prose("⚠ could not list issues: "+errString(v.loadErr), styleBad)
		if v.loaded {
			out = append(out, prose("showing what was listed at "+v.lastLoad.Format("15:04:05"), styleDim)...)
		}
		return out
	case !v.loaded:
		return prose("listing "+v.project.name+"'s issues…", styleDim)
	case len(v.issues) == 0:
		// The keys first (#1082): the CLI is not the way out from here.
		line := "No issues yet — " + opName(keymap.New) + " files one"
		if !v.showDone {
			// The listing held open issues only, so closed ones may exist.
			line = "No open issues — " + opName(keymap.New) + " files one, " + opName(keymap.Scope) + " shows the done lane"
		}
		if v.syncable() {
			line += ", " + issueSyncKey + " syncs from the project's issue source"
		}
		return prose(line+".", styleDim)
	case v.filterHidesAll():
		// Said once, here, rather than in every column (#1161), with the way
		// out: esc clears a committed filter (§15).
		return prose("none match "+strconv.Quote(strings.TrimSpace(v.filter.Value()))+" — esc clears the filter.", styleDim)
	}
	return nil
}

// issueStateBadge is the state word, with the close reason when closed.
func issueStateBadge(iss apiclient.Issue) string {
	if iss.State != "closed" || iss.CloseReason == "" {
		return iss.State
	}
	reason := strings.ReplaceAll(iss.CloseReason, "_", " ")
	if iss.CloseReason == "duplicate" && iss.DuplicateOf != nil {
		reason = "duplicate of #" + strconv.FormatInt(*iss.DuplicateOf, 10)
	}
	return "closed · " + reason
}

func issueStateStyle(iss apiclient.Issue) lipgloss.Style {
	if iss.State == "open" {
		return styleOK
	}
	return styleDim
}

// issuesShareRepo reports whether every imported issue in the list comes
// from one provider and repository, so a row may name its source by the
// daemon's short_ref (`gh#N`, #796): the row starts with vincent's own
// `#ID`, and a bare `#N` beside it would be a second, unrelated number. A
// remote's repository can change, so this is read from the list rather than
// assumed of a project — and only the client sees the list, which is why
// the daemon renders both references and the choice stays here (task 142
// decision 11.1).
func issuesShareRepo(issues []apiclient.Issue) bool {
	type origin struct{ provider, repo string }
	var first *origin
	for _, iss := range issues {
		if iss.Source == nil || iss.Source.Ref == "" {
			continue
		}
		o := origin{iss.Source.Provider, iss.Source.Repo}
		if first != nil && o != *first {
			return false
		}
		first = &o
	}
	return true
}

// issueProvider is the display name of an imported issue's provider, as
// the daemon renders it (`GitHub`, task 142 decision 11.3), so a note that
// says where a write goes names it rather than spelling one provider. A
// local issue — or one read before the name was known — says "its remote".
func issueProvider(iss *apiclient.Issue) string {
	if iss != nil && iss.Source != nil && iss.Source.ProviderName != "" {
		return iss.Source.ProviderName
	}
	return "its remote"
}

// issueSourceBadge is the daemon-rendered reference of an imported issue
// (`owner/repo#N`, `PROJ-12`), "" for a local one.
func issueSourceBadge(iss apiclient.Issue) string {
	if iss.Source == nil {
		return ""
	}
	return iss.Source.Ref
}

// fitLeft cuts s to w cells from its start, behind a `…`, so the end of a
// reference — its number — survives. It never cuts below keep cells, the
// part that identifies the issue on its own.
func fitLeft(s string, w, keep int) string {
	sw := ansi.StringWidth(s)
	w = max(w, keep+1)
	if sw <= w {
		return s
	}
	return "…" + ansi.TruncateLeft(s, sw-(w-1), "")
}

// sourceKeep is how much of the badge's end identifies the issue alone:
// `#41` of `owner/repo#41`, or the whole of a key such as `PROJ-12`.
func sourceKeep(iss apiclient.Issue) int {
	ref := issueSourceBadge(iss)
	if i := strings.LastIndex(ref, "#"); i >= 0 {
		return ansi.StringWidth(ref[i:])
	}
	return ansi.StringWidth(ref)
}

// issueTaskSummary is the row's linked-task column, worded for the issue's
// lane (task 134.16 decision 3). Every value comes from the list DTO; a row
// makes no task fetch of its own (task 130 decision 16.4). The close reason
// is never repeated here: the state badge carries it.
func issueTaskSummary(iss apiclient.Issue) string {
	return issueTaskCell(iss)
}

// fitWidth cuts s to at most w columns with an ellipsis, or to nothing when
// there is no room for more than the ellipsis.
func fitWidth(s string, w int) string {
	if w <= 1 {
		return ""
	}
	return ansi.Truncate(s, w, "…")
}

func issueTaskCell(iss apiclient.Issue) string {
	tasks := plural(iss.TaskCount, "task", "tasks")
	switch iss.Lane {
	case "open":
		// An open-lane issue's tasks are aborted (task 134 decision 2) —
		// unless a handoff delivered its done task and left it open
		// (#1042), which the delivered marker says.
		if iss.TaskCount == 0 {
			return "no tasks"
		}
		if issueMarker(iss) == markerDelivered {
			return tasks + " · delivered in part"
		}
		return tasks + " · cancelled"
	case "in_progress":
		mw := iss.MainWorktree
		var s string
		switch {
		case mw != nil && mw.OccupantChatID != nil:
			// A chat opened on the issue holds the worktree (task 140.9).
			s = "● chat #" + strconv.FormatInt(*mw.OccupantChatID, 10)
		case mw != nil && mw.OccupantTaskID != nil:
			s = "● #" + strconv.FormatInt(*mw.OccupantTaskID, 10)
		default:
			// Queued, side-only, or from before roles: no occupant to name.
			return "● " + tasks
		}
		if mw.OccupantState != nil {
			s += " " + *mw.OccupantState
		}
		if iss.SideActive > 0 {
			s += " · +" + strconv.Itoa(iss.SideActive) + " side"
		}
		if iss.MergeBacksPending > 0 {
			s += " · " + strconv.Itoa(iss.MergeBacksPending) + " merging"
		}
		return s
	case "hand_off":
		// Nothing waits here: the lane has no unsettled root task.
		return "✓ " + strconv.Itoa(iss.TaskCount) + " done"
	case issueLaneDone:
		if iss.TaskCount == 0 {
			return "no tasks"
		}
		if iss.Active {
			return tasks + " · ● live"
		}
		return tasks
	}
	// A daemon too old to send a lane: the count and the activity marker.
	if iss.TaskCount == 0 {
		return "no tasks"
	}
	if iss.Active {
		return "● " + tasks
	}
	return tasks
}

// issuePriorityLabel names an issue's priority. The scale is Linear's and
// inverted against a task's (task 130 decision 4): 1 is the most urgent, and
// 0 is no priority at all rather than the lowest.
func issuePriorityLabel(p int) string {
	switch p {
	case 1:
		return "urgent"
	case 2:
		return "high"
	case 3:
		return "medium"
	case 4:
		return "low"
	case 0:
		return "none"
	}
	return strconv.Itoa(p)
}

func (v *issuesView) setTabRoot(on bool) { v.tabRoot = on }
