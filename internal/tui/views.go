package tui

import (
	"context"

	tea "charm.land/bubbletea/v2"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

// viewID indexes the root's routed screens: the board-only home screen, the
// full-screen task workspace, the management takeovers, the chat screens and
// the issue screens (§15).
type viewID int

const (
	viewHome viewID = iota
	viewTask
	viewNewTask
	viewProjects
	viewWorkflows
	viewDaemon
	viewPullRequests
	// The two chat screens (§15, task 067). They are routed exactly as
	// viewHome/viewTask are — a board and the workspace one row opens —
	// because that is the shape of the thing, not because chats are tasks.
	viewChats
	viewChat
	// The two archived boards (§15 view 10, task 092). Each routes to the
	// board model it mirrors, constructed in archived mode: the archive needs
	// grouping, folding, `/` and the bulk selection, and a second copy of all
	// four would drift on the first change to any of them (decision 5).
	viewArchived
	viewArchivedChats
	// viewTriggers is §15 view 11 (task 096.6): a takeover of its own rather
	// than a section of projects or a tab of workflows (decision 14).
	viewTriggers
	// The issues list and one issue's detail (§15 views 12 and 13, task
	// 130.9), routed as a board and the workspace a row opens, the shape
	// chats have.
	viewIssues
	viewIssue
	// viewSettings is every key of config.yaml on a screen of its own (task
	// 152). It is reached from the palette and the Daemon screen, never a tab.
	viewSettings
	// viewChatSearch searches every chat (task 158). Reached from the palette
	// and the chats board's S, never a tab.
	viewChatSearch
	// viewCompare is the two sides of a chat compare side by side (task
	// 171 decision 9), opened from either side's workspace.
	viewCompare
	viewCount
)

// viewLastTab is not a screen: it is a back target meaning "the tab the
// human was last on" (#789), resolved by the root through backToTabMsg and
// never routed as an index.
const viewLastTab viewID = -1

// panel is one routed screen (T3.10: renamed from view). Screens are
// sub-models: the root delegates non-global messages to the active one only.
type panel interface {
	title() string
	update(msg tea.Msg) (panel, tea.Cmd)
	render(width, height int) string
}

// selectViewMsg asks the shell to switch views. A view uses it rather than
// reaching into the view table itself — routing stays the root's job.
type selectViewMsg struct{ id viewID }

// inputCapturing is implemented by views that consume raw keystrokes while
// a text field is focused. The root checks it before applying the global
// single-key bindings, so typing "q" into the board's filter does not quit.
type inputCapturing interface {
	capturesInput() bool
}

// pasteReceiving is implemented by views that hold text fields. The root
// hands pasted text to the *active* view only — a paste belongs to the one
// field that has the keyboard, and the broadcast path every other background
// message takes would type the same text into every view at once. A view
// with no field taking input returns nil, and the paste is dropped.
//
// The sub-models below speak tea.KeyPressMsg, not tea.Msg, so a paste has no
// key to ride in on; each view walks to its focused field and feeds it a
// tea.PasteMsg, which bubbles' textinput/textarea insert verbatim.
type pasteReceiving interface {
	paste(text string) tea.Cmd
}

// contextual is implemented by views whose binding context depends on which
// of their own layers has the keyboard. The workflows takeover is the one:
// its graph sub-layer has a different set of keys from the list behind it,
// and the footer and the ? overlay have to name the live one.
type contextual interface {
	bindingContext() bindingContext
}

// dataDirAware is implemented by views that read files under the data dir:
// the daemon view's log tail, for the reason §15 records — an endpoint cannot
// serve the log when the daemon is what died — and the board, whose collapsed
// groups live in {data_dir}/tui.json (task 054). That file is view state the
// TUI owns, not configuration it reads: `tui.board.group_by` still arrives
// over GET /v1/config (009 decision 1).
type dataDirAware interface {
	setDataDir(string)
}

// connectionAware is implemented by views that render while the daemon is
// unreachable and therefore have to say which of their contents are still
// true: the daemon view, the board, and an already-loaded task workspace
// marked stale (§15 Disconnected).
type connectionAware interface {
	setConnected(bool)
}

// clientAware is implemented by views that talk to the daemon themselves.
// The root hands each one the client as the connection comes up (and again
// after a reconnect) rather than widening the panel interface, which every
// stub would then have to implement meaninglessly.
type clientAware interface {
	setClient(*apiclient.Client) tea.Cmd
}

// projectSel is the TUI's one selected project (task 132, spec §15): owned
// by the root, client-side, and never a daemon fact. id 0 is "no project".
// name rides along so the header and a view's title need no lookup.
type projectSel struct {
	id   int64
	name string
}

// projectScoped is implemented by every project-bearing view. The root calls
// setProject on each one directly — never through broadcast, which would make
// the selection depend on which view happened to be listening — whenever the
// selection changes, and again right after setClient, so a view connected
// late still learns it. It is an optional interface, for clientAware's
// reason: the projects overview and the daemon view are not project-bearing
// and would only implement it meaninglessly (task 132.2).
type projectScoped interface {
	setProject(projectSel) tea.Cmd
}

// projectListAware is implemented by the views that keep state per project
// id and so need the root's cached project list: the task boards, whose fold
// sets are keyed by project and migrated from a name-keyed list (task 132
// decision 35). The root hands the list over every time it adopts one.
type projectListAware interface {
	setProjects([]apiclient.Project)
}

// currentProjectAware is a view that shows which project is selected without
// being scoped to it: the overview lists them all.
type currentProjectAware interface {
	setCurrentProject(id int64)
}

// projectScope is the projectScoped implementation every project-bearing
// view embeds. It stores the selection and, when the embedding view has
// supplied one, runs its list load: a switch reloads (task 132 decision 25),
// so whenever a view's load stamp drops a response issued for the previous
// project (loadstamp.go), a fresh one is already on its way. What a view
// fetches for a project, rather than merely when, is each view's own later
// item (task 132.8, 132.10–132.12).
type projectScope struct {
	project projectSel
	// reload is the embedding view's list load, set by its constructor; nil
	// for views that have none to repeat (the detail screens and forms,
	// which task 132.6 re-targets).
	reload func() tea.Cmd
	// loadFailed is whether the view's last applied list load failed, so a
	// reconnect knows which views to reload (task 132.7). A switch made while
	// offline issues a load that fails, so it is covered too.
	loadFailed bool
}

// setProject stores p and reloads when the project itself changed. The
// root also calls it on every connect, right after setClient has loaded, and
// on a rename; neither changes what the view stands for, so neither refetches.
func (s *projectScope) setProject(p projectSel) tea.Cmd {
	switched := p.id != s.project.id
	s.project = p
	if !switched || s.reload == nil {
		return nil
	}
	return s.reload()
}

// noteLoad records the outcome of a list load the view has accepted.
func (s *projectScope) noteLoad(err error) { s.loadFailed = err != nil }

// reloadIfFailed repeats the list load when the last one failed, and does
// nothing otherwise (failedReloader).
func (s *projectScope) reloadIfFailed() tea.Cmd {
	if !s.loadFailed || s.reload == nil {
		return nil
	}
	return s.reload()
}

// reloadNow repeats the list load unconditionally (failedReloader): the
// reconnect that found a restored event history (issue #1001).
func (s *projectScope) reloadNow() tea.Cmd {
	if s.reload == nil {
		return nil
	}
	return s.reload()
}

// failedReloader is implemented by every projectScoped view through
// projectScope. On a reconnect the root walks the views directly, as it does
// for setProject, and reloads only the ones whose last load failed (task 132
// decision 48): a clean reconnect costs no fetch of its own. A reconnect that
// reports a reset — the daemon was restored onto another event history, so no
// event since the drop will ever arrive (§13.3, issue #1001) — reloads every
// one through reloadNow instead.
type failedReloader interface {
	reloadIfFailed() tea.Cmd
	reloadNow() tea.Cmd
}

// noProjectsEmpty is the one empty state every project-scoped view draws once
// a listing has said no project is registered (task 132.7). The keys come from
// the keymap, so a rebind shows. Nothing force-navigates: the view stays.
func noProjectsEmpty() string {
	return "No projects registered — press " + opName(keymap.Project) + " to add one."
}

// openProjectAddMsg opens the projects overview with its add form up: what
// @ does while no project is registered (#1082), so the empty state's key is
// the one that adds.
type openProjectAddMsg struct{}

// newViews returns the initial view set. ctx bounds background work a view
// owns — the detail sub-model's per-task subscription. links is the session's
// `tui.hyperlinks`, which the root fills from the daemon's config (task 111).
// level is the one verbosity level for the session, handed to both panes that
// render transcript records (task 071 decision 3); the root owns it because
// it applies `tui.output.level` to it (task 129.11).
func newViews(ctx context.Context, links *hyperlinkHolder, level *levelHolder) [viewCount]panel {
	// And one rendered/raw choice, held the same way and for the same reason
	// (task 076 decision 2): toggling raw in a chat is visible in the task
	// workspace, and neither one resets it.
	raw := newRawHolder()
	home := newShell(ctx, level, raw, links)
	// Keep the board and detail sub-models independently testable while routing
	// them as separate screens. The task view owns detail updates; the home shell
	// retains the pointer only so both screens share the established action state.
	home.boardOnly = true
	home.board.cards = true
	home.detail.active = false
	chats := newChatsView()
	chat := newChatView(level, raw, links)
	chat.side = chats
	return [viewCount]panel{
		viewHome:      home,
		viewTask:      newTaskView(home.detail),
		viewNewTask:   newNewTask(),
		viewProjects:  newProjectsView(),
		viewWorkflows: newWorkflowsView(),
		viewDaemon:    newDaemonView(),
		// The pull-requests takeover is constructed unconditionally and
		// reached only when the selected project's §13.2 probe says yes (task
		// 132.11): it is the *nav row* that is withheld, not the screen, so
		// nothing here has to know the answer before the probes land, and a
		// switch to a project without one leaves the screen up with its
		// reason.
		viewPullRequests:  newPullRequestsView(),
		viewChats:         chats,
		viewChat:          chat,
		viewArchived:      newArchivedBoard(),
		viewArchivedChats: newArchivedChatsView(),
		viewTriggers:      newTriggersView(),
		viewIssues:        newIssuesView(),
		viewIssue:         newIssueView(raw, links),
		viewSettings:      newSettingsView(),
		viewChatSearch:    newChatSearchView(),
		viewCompare:       newCompareView(),
	}
}
