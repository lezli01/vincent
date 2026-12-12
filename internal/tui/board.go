package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/table"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

const (
	// refreshDebounce coalesces the burst of events a busy daemon emits into
	// one refetch. Loopback SQLite is cheap, but re-rendering per event is
	// visible flicker.
	refreshDebounce = 150 * time.Millisecond
	// elapsedTick re-renders so the elapsed column counts up. It fetches
	// nothing — the board's data comes from events (§13.3, T3.2 done-when:
	// live updates without polling).
	elapsedTick = time.Second
)

// Board messages.
//
// Every one of them carries `archived`, and every board drops the ones that do
// not match its own mode (task 092). Two instances of this model are alive at
// once — the live board and the archived one — and the root broadcasts
// background messages to every view, so an untagged fetch response lands on
// both: the archived listing would paint the live board, and each board's
// `seq` guard would silently discard the other's newer answer. A tick is worse
// than wrong — both boards re-arm on every tick they see, so an untagged one
// doubles the timer population on every beat.
type (
	// boardRefreshMsg fires when the debounce window closes.
	boardRefreshMsg struct{ archived bool }
	// boardLoadedMsg carries a completed task fetch. stamp orders concurrent
	// fetches and pins them to the project they were issued for (loadstamp.go).
	boardLoadedMsg struct {
		archived bool
		stamp    loadStamp
		tasks    []apiclient.Task
		err      error
	}
	// boardInfoMsg carries the daemon info the header renders. thenLoad is
	// set on the fetch a closing debounce window issues, and is what makes
	// the task list follow it rather than race it (boardRefreshMsg).
	//
	// projects is a plain project listing fetched in the same batch (task
	// 132 decision 54): the header's per-project slot clause reads the
	// selected project's slots_used and max_parallel_tasks from it, so the
	// figure refreshes with the daemon's rather than with the root's cached
	// list, which moves only on project.* events. projectsErr is its own:
	// either half can fail without the other.
	boardInfoMsg struct {
		archived    bool
		info        apiclient.Info
		err         error
		projects    []apiclient.Project
		projectsErr error
		thenLoad    bool
	}
	// boardConfigMsg carries the view preferences the daemon relays (§15,
	// task 009). The TUI reads no configuration from disk, so this is where
	// the task table's grouping comes from — and, since issue #316, how deep
	// an expanded fan-out is allowed to nest (§7.6 `fan_out.max_depth`).
	boardConfigMsg struct {
		archived  bool
		board     apiclient.ConfigBoard
		laneDepth int
		// hyperlinks is `tui.hyperlinks` (task 111). The board does not
		// read it; the root does, because this fetch is the one that rides
		// every connect and reconnect.
		hyperlinks bool
		// keys is `tui.keys` (task 118), read by the root for the same
		// reason hyperlinks is.
		keys map[string]string
		// outputLevel is `tui.output.level` (task 129.11), read by the root
		// for the same reason hyperlinks is.
		outputLevel string
		// defaultProject is `tui.default_project` (task 132.3), read by the
		// root's startup chain from the first answer only.
		defaultProject string
		// tabs is `tui.tabs` (task 136.2), read by the root for the same
		// reason hyperlinks is.
		tabs []string
		// icons is `tui.icons` (task 150.8), read by the root for the same
		// reason hyperlinks is.
		icons string
		// optionShortcuts is `tui.option_shortcuts` (task 174), read by the
		// root for the same reason hyperlinks is.
		optionShortcuts bool
		// chat is `tui.chat` (task 170), read by the root for the same
		// reason hyperlinks is.
		chat apiclient.ConfigChat
		err  error
	}
	// boardTickMsg drives the elapsed column.
	boardTickMsg struct {
		archived bool
		at       time.Time
	}
	// selectTaskMsg asks the root to select a task on the board and open its
	// full-screen workspace. State is the board snapshot hint used to subscribe
	// to a running task before the authoritative detail fetch lands.
	selectTaskMsg struct {
		id    int64
		state string
		// openPR asks the workspace to open its pull-request form as soon as
		// the section has loaded (task 069). It is how the Pull Requests
		// takeover reaches the create action: that screen's question is
		// "what is open in this project", so it has no task rows —
		// it picks a task and hands the intent here rather than growing a
		// second implementation of a form the workspace already owns.
		openPR bool
		// attention marks the open a `!` made when it crossed into another
		// project (task 132 decision 52): the board opens whatever fold
		// hides the task once the switch has re-scoped it (task 054
		// decision 3).
		attention bool
		// back is the screen `esc` returns to once the workspace's own back
		// stack is empty. The issue detail sets itself, so a linked task
		// opened from an issue returns to that issue (task 130.9). Zero is
		// the board for the board's own open (fromBoard) and the human's tab
		// for every other — the palette, a takeover, `!`, a new task (#789).
		back viewID
		// fromBoard marks the board's own open: zero back then means the
		// board, which is where the human was.
		fromBoard bool
		// projectID is the project the task belongs to, filled from the row the
		// sender holds: an open of another project's task moves the selection
		// first (task 132.6). Zero makes the root fetch the task to learn it.
		projectID int64
		// then is a task operation the workspace runs once the task has
		// loaded: repair, follow-up or edit+retry pressed on the board,
		// whose forms need the task's steps and belong to the workspace
		// (review finding 6). Empty for a plain open.
		then keymap.Op
		// keepTab is the workspace tab a step to the neighbouring task was
		// pressed on (#1157), with keep set: the next task opens on it when
		// its strip has it, and where a fresh open lands otherwise.
		keepTab taskViewTab
		keep    bool
	}
)

// board is the §15 home view: every task, live.
type board struct {
	// tblHeight is the height last handed the table, so render re-seats the
	// cursor only when it changes (review F21).
	tblHeight int

	// projectScope is the root's selected project (task 132.2). The live
	// board keeps its listing global and filters the rows in memory, so a
	// switch re-derives and fetches nothing; the archived board asks the
	// daemon for the one project and refetches (task 132.8, decision 17).
	projectScope
	// offTab is the live board while `tui.tabs` does not name it (#789):
	// esc at the bottom of its stack then leaves to the human's tab. The
	// zero value is a tab, which is what the board was before tabs could
	// leave it out.
	offTab bool
	// noProjects is a project listing that came back empty, so a selection
	// of 0 is "no project registered" rather than "not resolved yet" (task
	// 132.7): the shared empty state is drawn only then.
	noProjects bool

	client *apiclient.Client
	// now is injected so elapsed rendering is deterministic under test.
	now func() time.Time

	tasks  []apiclient.Task
	info   apiclient.Info
	infoOK bool
	// projects is the latest successful listing from the info fetch, for
	// the per-project slot clause; projectsOK is false until one lands.
	projects   []apiclient.Project
	projectsOK bool
	loaded     bool
	loadErr    error
	// lastLoad stamps the newest successful fetch, so a stale board says how
	// stale it is rather than silently lying.
	lastLoad time.Time

	tbl        table.Model
	selectedID int64
	// selectedPath is the collapsed header the cursor is resting on, empty
	// when it is on a task. A collapsed header stands in for its tasks, so it
	// is a row (task 054 decision 2) — and the render has to be able to put
	// the cursor back on it, which selectedID cannot say.
	selectedPath foldPath
	// lanes is the fan-out tree: which parent rows are expanded and the lanes
	// hanging under them (boardlanes.go, §7.6, issue #316). Lanes are still
	// absent from b.tasks — task 014 decision 13 is kept — so an unexpanded
	// board is the board this field did not exist on. Session-only: nothing
	// here is written to tui.json.
	lanes laneTree

	// marks is the bulk selection (boardmark.go, task 011): the tasks the §6
	// action keys act on instead of the row under the cursor.
	marks markSet

	// foldsBy is the collapsed groups (boardfold.go, task 054), one set per
	// project (task 132 decision 35), persisted in {data_dir}/tui.json —
	// dataDir is where, and foldsLoaded stops a reconnect's second setDataDir
	// from re-reading the file over folds made since. Empty is the board
	// every version before this one rendered.
	foldsBy     projectFolds
	dataDir     string
	foldsLoaded bool
	// legacyFolds is a pre-132.8 `board_folds` list read from tui.json and
	// not yet migrated: migration needs the project list (projectIDs), which
	// arrives after the file is read. foldsMigrated is set once it has run,
	// and only then is the legacy field dropped from the file.
	legacyFolds   foldSet
	foldsMigrated bool
	// projectIDs is the root's cached project list, name to id, handed over
	// by setProjects; nil until the first list arrives.
	projectIDs map[string]int64

	filter    textField
	filtering bool
	// attentionOnly is `H` (task 129.18): the table narrowed to what needs a
	// human. Session state, like the filter — nothing writes it to tui.json —
	// and composed with it: a row is shown when both keep it.
	attentionOnly bool

	// group is the grouping the table is rendering (boardgroup.go);
	// configGroup is what the daemon's config asked for. They differ once `g`
	// has been pressed, and groupPinned is what keeps a reconnect's refetch
	// from undoing that press — the config is the starting point, not a
	// setting the daemon re-imposes while someone is looking at the board.
	group       grouping
	configGroup grouping
	groupPinned bool

	// archived puts the board in its archived mode (§15 view 10, task 092):
	// it lists `archived` rows newest-archived first, in pages and inside a
	// date window, and it offers the one thing only an archive offers — a
	// permanent delete. Everything else about the board is unchanged, which
	// is the point of a mode rather than a second model (decision 5).
	archived bool
	archivedPager
	// cardPerRow is how many cards a row of the wide archive last held, for the
	// arrow keys (archivegrid.go).
	cardPerRow int
	// delPrompt is the delete confirmation: the board's own rather than the
	// action bar's, because delete is not a §6 action (task 092). What the
	// sweep reported goes to the status line (#1164).
	delPrompt *rowDeletePrompt

	// actions drives §15's action keys against the row under the cursor.
	// The shell shares one instance between board and detail — a pending
	// confirmation is the same question wherever the eye lands — and the
	// footer renders it (T3.12).
	actions *actionBar

	refreshPending bool
	ticking        bool

	// stamps is the board's one load sequence, shared by its task list and
	// its lanes (task 132.5). A response older than what is on screen, or
	// issued for a project the board has since left, is dropped.
	stamps loadStamps

	// chats is every project's live chat listing (task 165), held beside
	// the global task listing for the one reason that listing is global:
	// a chat waiting on a human is part of the attention count, the
	// here/elsewhere tally and `!` in whichever project it is. It never
	// becomes a row — chats are not on the task board (spec decision row
	// 29). Only the live board loads it. chatsSeq stamps each fetch so an
	// answer older than the one applied is dropped, and chatsPending is the
	// debounce, the way refreshPending is the task listing's.
	chats        []apiclient.Chat
	chatsSeq     int
	chatsApplied int
	chatsPending bool

	width, height int

	// cards puts the live board in its columns of cards (taskboard.go).
	// cardFolds is which groups were folded or opened by hand, cardHeader the
	// folded group the cursor rests on, cardHits where the last render drew
	// each card, and cardPage how many cards pgup and pgdown move by.
	cards      bool
	cardFolds  map[string]bool
	cardHeader *taskStop
	// sortOrder is the order `z` chose (#1075), "" for the band order.
	sortOrder string
	// cardCol and cardPos are where the card cursor last rested (#1058):
	// a card that vanishes, or that an action moves to another column,
	// leaves the cursor on the nearest card of the column it was in.
	// cardFollow is an explicit selection — an open, a `!` jump — which
	// the cursor follows wherever the task is.
	cardCol, cardPos       int
	cardPlaced, cardFollow bool
	cardHits               []taskCardHit
	cardPage               int
	// previewOn is whether the preview pane is on screen. previews holds the
	// steps read for it; previewArmed is the read waiting for the selection to
	// rest, and previewReading the one under way.
	previewOn      bool
	previews       map[int64]taskPreview
	previewArmed   taskPreviewKey
	previewReading taskPreviewKey
}

func newBoard() *board {
	fi := newTextField()
	fi.SetPlaceholder("filter by id, title, state, issue, workflow, branch or PR")
	fi.SetPrompt("/")
	b := &board{
		now:         time.Now,
		filter:      fi,
		actions:     &actionBar{},
		tbl:         table.New(table.WithFocused(true)),
		group:       defaultGrouping(),
		configGroup: defaultGrouping(),
	}
	// The table's page keys are the ones the registry names (#1165). Its own
	// f/b and d/u paged the narrow archive unannounced, where `f` is the fold
	// key on the wide one; `g` was taken from it the same way (task 009).
	b.tbl.KeyMap.PageDown.SetKeys("pgdown")
	b.tbl.KeyMap.PageUp.SetKeys("pgup")
	b.tbl.KeyMap.HalfPageDown.SetKeys("ctrl+d")
	b.tbl.KeyMap.HalfPageUp.SetKeys("ctrl+u")
	b.applyStyles()
	b.reload = b.rescope
	return b
}

// newArchivedBoard is the same model in archived mode (§15 view 10, task 092).
func newArchivedBoard() *board {
	b := newBoard()
	b.archived = true
	return b
}

// rescope is the board's reaction to a project switch (task 132.8). The live
// board's listing is global (decision 17), so a switch is a re-derive of the
// rows already in memory and fetches nothing; the cursor goes back to the
// first task through the render's restoreSelection. The archived board is
// filtered by the daemon, so it starts again from the first page, clears
// the rows and says it is loading the new project until the stamped answer
// arrives — the stamp drops any answer still in flight for the old one.
func (b *board) rescope() tea.Cmd {
	b.selectedPath = nil
	if !b.archived {
		return nil
	}
	b.page = 0
	b.tasks = nil
	b.loaded = false
	b.loadErr = nil
	return b.loadCmd()
}

// reloadIfFailed repeats a failed load (failedReloader). Not rescope: the
// live board's switch fetches nothing, but its failed listing must.
func (b *board) reloadIfFailed() tea.Cmd {
	if !b.loadFailed {
		return nil
	}
	return b.loadCmd()
}

// reloadNow repeats the load unconditionally (failedReloader), for the
// reconnect that found a restored event history.
func (b *board) reloadNow() tea.Cmd { return tea.Batch(b.loadCmd(), b.chatsCmd()) }

// stampProject is the project a load is pinned to (loadstamp.go). The live
// listing is the same whichever project is selected, so it is pinned to none
// and a switch drops nothing in flight; the archived listing is per project.
func (b *board) stampProject() int64 {
	if b.archived {
		return b.project.id
	}
	return 0
}

// applyStyles sets the table styling. Selection is a background, not a
// foreground: renderRow wraps the whole row in the Selected style and
// lipgloss does not rewrite the per-cell colour sequences nested inside it,
// so a selected foreground would simply lose to the state colour.
func (b *board) applyStyles() {
	s := table.DefaultStyles()
	s.Header = s.Header.Bold(true)
	s.Selected = tableSelectedStyle()
	b.tbl.SetStyles(s)
}

// tableSelectedStyle is shared by every table in the TUI so a cursor looks
// the same wherever it is.
func tableSelectedStyle() lipgloss.Style {
	return lipgloss.NewStyle().
		Background(lipgloss.Color("237")).
		Bold(true)
}

func (b *board) title() string {
	if b.archived {
		return "Archived"
	}
	return "Tasks"
}

// bindingContext names the surface for the registry. The archived board is its
// own context because it has keys the live one does not and lacks the §6
// action keys entirely — an archived task offers no `available_actions`, which
// is what gates them.
func (b *board) bindingContext() bindingContext {
	if b.archived {
		return ctxArchived
	}
	return ctxTasks
}

// setDataDir hands the board the resolved data dir and reads the fold set out
// of it (task 054 decision 1). It is called again on every reconnect, which
// must not re-read the file: the folds on screen are newer than the ones on
// disk whenever a key was pressed since.
func (b *board) setDataDir(dir string) {
	if b.foldsLoaded && b.dataDir == dir {
		return
	}
	b.dataDir, b.foldsLoaded = dir, true
	b.foldsBy, b.legacyFolds = loadFolds(dir)
	b.migrateFolds()
}

// setClient wires the board to a connected daemon and kicks off its initial
// load. Called again on reconnect, which is why the tick is guarded.
func (b *board) setClient(c *apiclient.Client) tea.Cmd {
	b.client = c
	cmds := []tea.Cmd{b.loadCmd(), b.infoCmd(), b.configCmd(), b.chatsCmd()}
	if !b.ticking {
		b.ticking = true
		cmds = append(cmds, tickCmd(b.archived))
	}
	return tea.Batch(cmds...)
}

func tickCmd(archived bool) tea.Cmd {
	return tea.Tick(elapsedTick, func(t time.Time) tea.Msg {
		return boardTickMsg{archived: archived, at: t}
	})
}

// loadCmd refetches the board: its own task list, plus one lane fetch per
// expanded fan-out parent (boardlanes.go). With nothing expanded the batch is
// the single request every earlier version made.
func (b *board) loadCmd() tea.Cmd {
	root := b.tasksCmd()
	if root == nil {
		return nil
	}
	lanes := b.laneCmds()
	if len(lanes) == 0 {
		return root
	}
	return tea.Batch(append([]tea.Cmd{root}, lanes...)...)
}

// tasksCmd is the board's own listing. Lanes are excluded by the daemon by
// default (§13.2, task 014 decision 13), which is what keeps every count on
// the board a count of the work someone asked for.
func (b *board) tasksCmd() tea.Cmd {
	client := b.client
	if client == nil {
		return nil
	}
	stamp := b.stamps.next(b.stampProject())
	archived := b.archived
	opts := b.listOptions()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		tasks, err := client.ListTasks(ctx, opts)
		return boardLoadedMsg{archived: archived, stamp: stamp, tasks: cleanTasks(tasks), err: err}
	}
}

// listOptions is what the board asks GET /v1/tasks for. It is a method rather
// than three lines inside tasksCmd so a test can assert the request the daemon
// would see, which is the only place the two modes actually differ.
//
// The live listing names no project (task 132 decision 17): it is the source
// of the attention count, and a selection must not hide another project's
// question (decision 2), so the rows are scoped in memory instead.
func (b *board) listOptions() apiclient.ListTasksOptions {
	if !b.archived {
		return apiclient.ListTasksOptions{}
	}
	// Archived-only, in the selected project, paged, and inside the date
	// window `d` is on. The daemon orders an archived-only listing
	// newest-archived first, so the pages walk backwards through history in
	// the order it happened.
	return apiclient.ListTasksOptions{
		ProjectID:     b.project.id,
		Archived:      apiclient.ArchivedOnly,
		Limit:         archivedPageSize,
		Offset:        b.page * archivedPageSize,
		ArchivedSince: b.activeWindow().since(b.now()),
	}
}

func (b *board) infoCmd() tea.Cmd { return b.infoFetch(false) }

// infoFetch is the /v1/info request. thenLoad marks the response so the
// update loop follows it with the task fetch (boardRefreshMsg): the header's
// slot count and the rows it is rendered above have to reach the screen in
// that order, and two commands batched together arrive in whichever order
// the two requests finish — /v1/info is the slower of the two, so batching
// paints a count that is a window behind the rows explaining it (issue #324).
func (b *board) infoFetch(thenLoad bool) tea.Cmd {
	client := b.client
	if client == nil {
		return nil
	}
	archived := b.archived
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		info, err := client.Info(ctx)
		projects, projectsErr := client.ListProjects(ctx)
		return boardInfoMsg{
			archived: archived, info: info, err: err,
			projects: projects, projectsErr: projectsErr, thenLoad: thenLoad,
		}
	}
}

// configCmd fetches the view preferences (§12.3 `tui:`). It rides the connect
// and every reconnect, which is also how a config the human edited while the
// TUI was up reaches the board: the daemon hot-reloads the file but publishes
// no event for it (§13.3), so there is nothing to subscribe to.
func (b *board) configCmd() tea.Cmd {
	client := b.client
	archived := b.archived
	if client == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cfg, err := client.Config(ctx)
		return boardConfigMsg{
			archived: archived, board: cfg.TUI.Board,
			laneDepth: cfg.FanOut.MaxDepth, hyperlinks: cfg.TUI.Hyperlinks, keys: cfg.TUI.Keys,
			outputLevel: cfg.TUI.Output.Level, defaultProject: cfg.TUI.DefaultProject, tabs: cfg.TUI.Tabs, icons: cfg.TUI.Icons,
			optionShortcuts: cfg.TUI.OptionShortcutsOn(),
			chat:            cfg.TUI.Chat, err: err,
		}
	}
}

// applyConfig installs the configured grouping. A failed fetch changes
// nothing: the default grouping is a working board, and a config request that
// timed out is not a statement that the human wants a flat table.
func (b *board) applyConfig(msg boardConfigMsg) {
	if msg.err != nil {
		return
	}
	b.configGroup = parseGrouping(msg.board.GroupBy)
	if !b.groupPinned {
		b.group = b.configGroup
	}
	b.lanes.maxDepth = msg.laneDepth
}

// scheduleRefresh opens a debounce window, or does nothing if one is open.
func (b *board) scheduleRefresh() tea.Cmd {
	if b.refreshPending {
		return nil
	}
	b.refreshPending = true
	archived := b.archived
	return tea.Tick(refreshDebounce, func(time.Time) tea.Msg {
		return boardRefreshMsg{archived: archived}
	})
}

func (b *board) update(msg tea.Msg) (panel, tea.Cmd) {
	// A key's "not available" note is dropped by the root on the next key
	// or click (#1164), which is what moves the cursor off its row (#1138).
	p, cmd := b.route(msg)
	if b.archived {
		return p, tea.Batch(cmd, b.previewCmd())
	}
	return p, cmd
}

func (b *board) route(msg tea.Msg) (panel, tea.Cmd) {
	if !b.addressed(msg) {
		return b, nil
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		b.width, b.height = msg.Width, msg.Height
		if b.archived {
			b.cards = msg.Width >= mgmtWideMinW
		}
		return b, nil
	case tea.MouseClickMsg:
		if b.cards && msg.Button == tea.MouseLeft && b.cardClick(msg.X, msg.Y) {
			// A second click on the selected card opens it, as enter does.
			return b.update(tea.KeyPressMsg{Code: tea.KeyEnter})
		}
		return b, nil
	case viewActivatedMsg:
		// The archived board re-lists each time it opens, as the archived
		// chats board does (#804 AR-11/AR-12, review F12). The live board
		// is the shell's, which never forwards this message.
		if b.archived && msg.id == viewArchived {
			return b, b.loadCmd()
		}
		return b, nil
	case boardLoadedMsg:
		b.updateLoaded(msg)
		return b, nil
	case boardLanesMsg:
		if b.stamps.ownProject(msg.stamp) {
			b.lanes.apply(msg)
		}
		return b, nil
	case boardChatsMsg:
		b.applyChats(msg)
		return b, nil
	case boardChatsRefreshMsg:
		b.chatsPending = false
		return b, b.chatsCmd()
	case boardInfoMsg:
		if msg.err == nil {
			b.info, b.infoOK = msg.info, true
		}
		if msg.projectsErr == nil && msg.projects != nil {
			b.projects, b.projectsOK = msg.projects, true
		}
		if msg.thenLoad {
			// A failed info still loads: the rows are what the board is for,
			// and a header one window stale is not a reason to withhold them.
			return b, b.loadCmd()
		}
		return b, nil
	case boardConfigMsg:
		b.applyConfig(msg)
		return b, nil
	case boardRefreshMsg:
		b.refreshPending = false
		// /v1/info rides the debounced refresh because the header's slot
		// count rides /v1/info (issue #324): fetched on connect and on
		// agent.quota_changed alone, it would go stale exactly when a full
		// cap is what the reader is looking at. It leads the task fetch
		// rather than being batched beside it (infoFetch), and stays a fetch
		// of its own rather than being folded into loadCmd — connect issues
		// both already, and folding would make that a double fetch.
		if cmd := b.infoFetch(true); cmd != nil {
			return b, cmd
		}
		return b, b.loadCmd()
	case boardTickMsg:
		// Render-only: the elapsed column advances without asking the daemon
		// anything.
		return b, tickCmd(b.archived)
	case noteMsg:
		return b, b.updateNote(msg.note)
	case taskChatOpenedMsg:
		b.actions.applyChat(msg)
		b.refreshPending = false
		return b, b.loadCmd()
	case actionResultMsg:
		b.actions.applyResult(msg)
		// Refetch immediately rather than through the debounce: a 409 means
		// the row was stale, and leaving it stale invites the same keypress.
		b.refreshPending = false
		return b, b.loadCmd()
	case bulkResultMsg:
		b.actions.applyBulkResult(msg)
		// What the daemon accepted leaves the selection; what it refused stays
		// marked, so a force re-ask or a retry needs no re-selection (task 011).
		b.marks = b.marks.drop(msg.done...)
		b.refreshPending = false
		return b, b.loadCmd()
	case deleteResultMsg:
		b.actions.setStatus(msg.summary(), msg.bad())
		// Refusals a force delete would take are re-asked by force (task
		// 153), the way an archive's dirty worktree is re-asked with it.
		b.delPrompt = msg.forceOffer()
		// What the daemon deleted leaves the selection; what it refused stays
		// marked, so acting on the named holder and retrying needs no
		// re-selection (task 011's shape).
		b.marks = b.marks.drop(msg.done...)
		b.refreshPending = false
		return b, b.loadCmd()
	case taskPreviewDueMsg:
		return b, b.previewDue(msg.key)
	case taskPreviewMsg:
		b.applyPreview(msg)
		return b, nil
	case tea.KeyPressMsg:
		return b.updateKey(msg)
	case tea.MouseWheelMsg:
		// Only the archived board gets here (task 114 decision 5): the home
		// shell answers the wheel itself and never forwards it. The delete
		// confirmation owns the wheel the way it owns the keyboard (task 078
		// decision 3) — it names the rows it would delete.
		if b.delPrompt == nil {
			delta := 1
			if msg.Button == tea.MouseWheelUp {
				delta = -1
			}
			b.wheelMove(delta)
		}
		return b, nil
	}
	return b, nil
}

// addressed reports whether a broadcast message belongs to this board. The
// root hands every background message to every view, and there are two boards
// (task 092): each takes only the messages stamped with its own mode. Anything
// that is not one of the board's own message types is for everyone.
func (b *board) addressed(msg tea.Msg) bool {
	switch m := msg.(type) {
	case boardLoadedMsg:
		return m.archived == b.archived
	case boardInfoMsg:
		return m.archived == b.archived
	case boardConfigMsg:
		return m.archived == b.archived
	case boardRefreshMsg:
		return m.archived == b.archived
	case boardTickMsg:
		return m.archived == b.archived
	case boardLanesMsg:
		return m.archived == b.archived
	case boardChatsMsg, boardChatsRefreshMsg:
		// The chat listing is the live board's alone (task 165).
		return !b.archived
	case deleteResultMsg:
		// A chat sweep's outcome is the archived chats board's (#790): taken
		// here it reported on the wrong board and dropped task marks whose
		// ids happened to match the chats'.
		return !m.chats && m.archived == b.archived
	default:
		return true
	}
}

// target is what the action bar acts on: the row under the cursor, carrying
// the bulk selection when there is one (task 011). The cursor row travels even
// then — it is what the confirmation for a single task would name, and what the
// palette titles its action section with.
func (b *board) target() taskActions {
	marked := b.markedTargets()
	id, ok := b.selected()
	if !ok {
		return taskActions{marked: marked}
	}
	for _, t := range b.visible() {
		if t.ID == id {
			return taskActions{
				id: t.ID, state: t.State, actions: t.AvailableActions, marked: marked,
				openChatID: derefID(t.OpenChatID),
				projectID:  t.ProjectID,
			}
		}
	}
	return taskActions{id: id, marked: marked}
}

func (b *board) updateLoaded(msg boardLoadedMsg) {
	if !b.stamps.accepts(msg.stamp) {
		return // an older fetch landing late, or one for the previous project
	}
	b.noteLoad(msg.err)
	if msg.err != nil {
		// Keep the rows already on screen. A failed refresh is not a lost
		// connection, and blanking a board full of running work because one
		// request failed destroys the view exactly when it matters.
		b.loadErr = msg.err
		return
	}
	b.loadErr = nil
	b.loaded = true
	b.lastLoad = b.now()
	b.tasks = msg.tasks
	b.stamps.apply(msg.stamp)
	// A mark for a task the daemon no longer lists — archived away, or whose
	// project was removed — would be counted in the panel title and dispatched
	// to a 404. Only a *successful* load prunes: a failed refresh is not news
	// about which tasks exist.
	b.marks = b.marks.keep(b.knownTasks())
	// The same argument for the fold sets: a group that left the board would
	// otherwise re-collapse it months later when it comes back (task 054
	// decision 4). Pruning is against the task values rather than the
	// rendered grouping, so `g` and the filter leave it alone. Only the live
	// load prunes, each project's set against that project's tasks: an
	// archived page and date window say nothing about which groups exist
	// (task 132 decision 35).
	if !b.archived {
		if pruned, changed := b.foldsBy.prune(msg.tasks); changed {
			b.foldsBy = pruned
			b.persistFolds()
		}
	}
}

// updateNote reacts to the event stream. Every task event schedules a
// refetch, and every chat event that can move a chat into or out of
// awaiting_input schedules the chat listing's (task 165). The bell is the
// root's (bell.go), shared with chats.
func (b *board) updateNote(n apiclient.Note) tea.Cmd {
	ev, ok := n.(apiclient.EventNote)
	if !ok {
		return nil
	}
	var cmds []tea.Cmd
	if !b.archived && refetchesChats(ev.Event.Type) {
		cmds = append(cmds, b.scheduleChatsRefresh())
	}
	// A collapsed group opens by itself the moment a task inside it enters
	// awaiting_input (task 054 decision 3). This is the safeguard that makes
	// 009 decision 4's named failure — a fold hiding a task waiting on a
	// human — unreachable rather than merely visible, and it hangs off the
	// same event the root's bell reads.
	if id, ok := enteredAwaitingInput(ev.Event); ok && b.expandFor(id) {
		cmds = append(cmds, b.saveFolds())
	}
	// The board is the one project-bearing view outside forProject's
	// filter (task 132 decision 16): its live listing stays global for good
	// (decision 17), and that listing is the source of the attention count,
	// `!` and `H` (decision 2), so a task event from any project must still
	// refetch it. What is drawn for the selection is filtered in memory.
	// A linked chat opening or closing changes a row's `open_chat_id` and
	// available_actions without a task event (task 119).
	//
	// An issue group's header is drawn from the row's live `issue` (task
	// 148.2): its title, its short ref and `closed`. Renaming, closing or
	// deleting the issue — here, from another client or by sync — writes
	// only an issue.* event, so those refetch too, or the header would keep
	// the old title until some unrelated task event happened by.
	if _, lock := lockEventTask(ev.Event); isTaskEvent(ev.Event.Type) || lock || redrawsIssueHeader(ev.Event.Type) {
		cmds = append(cmds, b.scheduleRefresh())
	}
	if ev.Event.Type == eventAgentQuotaChanged {
		// The header's agent badges come from /v1/info, not from the task
		// list, so this refetches that rather than the rows (task 026).
		cmds = append(cmds, b.infoCmd())
	}
	return tea.Batch(cmds...)
}

func isTaskEvent(t string) bool {
	return strings.HasPrefix(t, "task.") || strings.HasPrefix(t, "project.")
}

// redrawsIssueHeader reports whether an issue.* event can change what an
// issue group's header draws — the title, the imported ref or the state.
// Comments, labels and lane moves never reach a header, so they do not
// refetch the board.
func redrawsIssueHeader(t string) bool {
	switch t {
	case "issue.updated", "issue.state_changed", "issue.deleted":
		return true
	}
	return false
}

// eventWorkflowRegistryChanged is the durable event the daemon writes after
// any registry scope reloads (§13.3). Its payload is empty — it names no
// scope — so the only honest reaction is to refetch the whole registry.
const eventWorkflowRegistryChanged = "workflow.registry_changed"

// enteredAwaitingInput reads a state-change event for a transition *into*
// awaiting_input and names the task it happened to.
//
// It is a second read of the event the root's bell (bell.go) looks at,
// because the two answers differ: the bell rings once per event id, only
// while the terminal is unfocused, and is rate-limited into one
// interruption, while a fold hiding a task that just started waiting has to
// open every time.
func enteredAwaitingInput(ev apiclient.Event) (int64, bool) {
	if ev.Type != "task.state_changed" || ev.TaskID == nil {
		return 0, false
	}
	var payload struct {
		To string `json:"to"`
	}
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return 0, false
	}
	if payload.To != stateAwaitingInput {
		return 0, false
	}
	return *ev.TaskID, true
}

func (b *board) updateKey(msg tea.KeyPressMsg) (panel, tea.Cmd) {
	if b.filtering {
		switch msg.String() {
		case "esc":
			b.filtering = false
			b.filter.SetValue("")
			b.filter.Blur()
			return b, nil
		case "enter":
			b.filtering = false
			b.filter.Blur()
			return b, nil
		}
		var cmd tea.Cmd
		b.filter, cmd = b.filter.Update(msg)
		return b, cmd
	}

	// The delete confirmation owns the keyboard until it is answered — it
	// cannot be walked past, and no key but its three answers reaches the
	// board while it is up.
	if b.delPrompt != nil {
		return b, b.answerDelete(msg.String())
	}

	// A confirmation owns the keyboard until it is answered.
	if b.actions.capturing() {
		cmd, _ := b.actions.handleKey(msg.String(), b.client, b.target())
		return b, cmd
	}

	if b.archived {
		switch msg.String() {
		case "tab":
			return b, func() tea.Msg { return selectViewMsg{id: viewArchivedChats} }
		case opKey(keymap.OpenRow):
			if b.cards {
				if s, ok := b.cardStop(); ok && s.header {
					b.toggleCardFold()
					return b, nil
				}
			}
			return b, b.openArchivedTask()
		case opKey(keymap.Delete):
			b.askDelete()
			return b, nil
		case opKey(keymap.Refresh):
			// What the archived chats board's R does (#804 AR-11 parity).
			return b, b.loadCmd()
		case opKey(keymap.Scope):
			// The date window (task 093). `s` cycles what a list is showing
			// everywhere it appears, and on an archived board that is the
			// window; skip is a §6 action and an archived task offers none.
			b.cycleWindow()
			return b, b.loadCmd()
		case ">":
			if b.nextPage(len(b.tasks)) {
				return b, b.loadCmd()
			}
			return b, nil
		case "<":
			if b.prevPage() {
				return b, b.loadCmd()
			}
			return b, nil
		}
	}

	if !b.archived && msg.String() == "L" {
		return b, b.toggleCardLanes()
	}
	if b.cards && b.cardKey(msg.String()) {
		return b, nil
	}

	switch msg.String() {
	case opKey(keymap.Filter):
		b.filtering = true
		b.filter.Focus()
		return b, nil
	case "esc":
		if b.filter.Value() != "" {
			b.filter.SetValue("")
			return b, nil
		}
		if b.archived && b.hasMarks() {
			// The live board's order — filter, then selection, then leave
			// — which the shell gives it and this takeover does not have
			// (review F11): a selection left behind would be what `D`
			// deletes on the way back.
			b.clearMarks()
			return b, nil
		}
		if b.archived || b.offTab {
			// The archived board is a takeover, and the bottom of a
			// takeover's esc stack leaves to the human's tab — what esc
			// does on the archived chats board, which this one had not
			// matched (#804 AR-11). The live board leaves the same way when
			// `tui.tabs` does not name it (#789): reached by `!` or the
			// palette, it is a takeover too. As a main tab it is the bottom
			// of the whole stack, where esc does nothing.
			return b, backToTab
		}
		return b, nil
	case "space":
		// Mark the row for a bulk action (§15, task 011). The cursor does not
		// move: `space` is a statement about this row, and a human marking a
		// run of rows presses down themselves — auto-advancing would make
		// unmarking a mis-press land on the wrong row.
		b.toggleMark()
		return b, nil
	case "V":
		b.markVisible()
		return b, nil
	case boardSortKey:
		// Cycles the order (#1075); the cursor stays on its task, as `g`'s
		// regrouping leaves it.
		b.sortOrder = nextSort(boardSorts, b.sortOrder)
		b.actions.setStatus("sorted "+boardSortLabel(b.sortOrder), false)
		return b, nil
	case copyPickKey:
		// The selected task's id, branch, worktree path and pull request
		// (#1076).
		if t, ok := b.taskByID(b.selectedIDOrCursor()); ok {
			return b, openCopyItems(taskCopyItems(t, nil))
		}
		return b, nil
	case opKey(keymap.AttentionFilter):
		// The cursor is not touched, for `g`'s reason: selectedID names the
		// task under it, and the next render puts the cursor back on it when
		// it is still listed. Not on the archive (#1165): an archived task
		// never needs a human, so the filter could only empty the board.
		if !b.archived {
			b.attentionOnly = !b.attentionOnly
		}
		return b, nil
	case "g":
		// Cycles the grouping for the session (§15, task 009); the config
		// file stays the starting point and is never written from here. This
		// takes `g` from the table's own undocumented go-to-top alias — `home`
		// still does that, and the registry is what the help promises.
		//
		// The cursor is not touched: selectedID already names the task under
		// it, and the next render puts the cursor back on that task wherever
		// the new layout moved it. Re-reading the cursor here would read an
		// index from the old layout against the new one.
		b.group = b.group.next()
		b.groupPinned = true
		return b, nil
	case "left", "right", "C", "O":
		// Folding (boardfold.go, task 054). With `group_by: []` there are no
		// groups, so the four keys are inert rather than doing something
		// arbitrary — and the fold set is *not* cleared, so cycling back to a
		// grouped view restores what was folded (decision 5).
		if len(b.group) == 0 {
			return b, nil
		}
		switch msg.String() {
		case "left":
			return b, b.collapseAtCursor()
		case "right":
			return b, b.expandAtCursor()
		case "C":
			return b, b.collapseAll()
		default:
			return b, b.expandAll()
		}
	}

	// Repair, follow-up and edit+retry are hinted on the board, and their
	// forms live in the task workspace: the key opens the task there with
	// the form up, or says why it cannot (review finding 6, #1059).
	if cmd, handled := b.workspaceOpKey(msg.String()); handled {
		return b, cmd
	}

	// `T` is the one task-action key that is not a §6 call returning the
	// task (task 119); it opens a workspace, so it has no bulk form.
	if msg.String() == opKey(keymap.Chat) {
		if cmd := taskChatCmd(b.client, b.target(), b.actions); cmd != nil {
			return b, cmd
		}
	}
	if msg.String() == opKey(keymap.ChatWith) {
		if cmd := taskChatWithCmd(b.client, b.target(), b.actions); cmd != nil {
			return b, cmd
		}
	}
	if msg.String() == opKey(keymap.Diagnose) {
		if cmd, handled := diagnoseCmd(b.target(), b.actions); handled {
			return b, cmd
		}
	}

	// §15's action keys act on the row under the cursor. A key the daemon
	// does not offer for this task falls through to the table, so j/k keep
	// moving on a row that cannot be skipped.
	if cmd, handled := b.actions.handleKey(msg.String(), b.client, b.target()); handled {
		return b, cmd
	}
	if b.cards {
		return b, nil
	}

	before := b.tbl.Cursor()
	var cmd tea.Cmd
	b.tbl, cmd = b.tbl.Update(msg)
	b.skipHeaders(travelDir(before, b.tbl.Cursor()))
	b.rememberSelection()
	return b, cmd
}

// workspaceOps are the task keys whose forms the workspace owns, with the
// §6 action that has to be on offer and the name the refusal uses.
var workspaceOps = []struct {
	op     keymap.Op
	action string
	name   string
}{
	{keymap.Repair, apiclient.ActionRepair, "repair"},
	{keymap.FollowUp, apiclient.ActionFollowUp, "follow-up"},
	{keymap.EditRetry, apiclient.ActionRetry, "edit+retry"},
}

// workspaceOpKey opens the task under the cursor in its workspace with the
// operation key names, once it has loaded. A task that does not offer the
// action says so on the board rather than opening for nothing. Edit+retry's
// further condition — a step with text to edit — is the workspace's to
// judge, since only it has the steps.
func (b *board) workspaceOpKey(key string) (tea.Cmd, bool) {
	if key == "" || b.archived {
		return nil, false
	}
	for _, w := range workspaceOps {
		if opKey(w.op) != key {
			continue
		}
		t := b.target()
		if t.id == 0 || !t.has(w.action) {
			// One task, never the selection: these forms are written for
			// one task, so the cursor's is what the refusal is about.
			t.marked = nil
			b.actions.setNote(unavailableText(w.name, t))
			return nil, true
		}
		tk, _ := b.taskByID(t.id)
		id, state, pid, op := t.id, tk.State, tk.ProjectID, w.op
		return func() tea.Msg {
			return selectTaskMsg{id: id, state: state, projectID: pid, fromBoard: true, then: op}
		}, true
	}
	return nil, false
}

// openArchivedTask opens the selected task's workspace, and esc comes back here.
func (b *board) openArchivedTask() tea.Cmd {
	id, ok := b.selected()
	if !ok {
		return nil
	}
	t, ok := b.taskByID(id)
	if !ok {
		return nil
	}
	state, pid := t.State, t.ProjectID
	return func() tea.Msg { return selectTaskMsg{id: id, state: state, projectID: pid, back: viewArchived} }
}

// travelDir is the direction a cursor move was going in, which is the
// direction a group header has to be stepped over in. A move that went
// nowhere (already at an end) reads as downward, so the first press on the
// top row still lands on a task.
func travelDir(before, after int) int {
	if after < before {
		return -1
	}
	return 1
}

// skipHeaders steps the cursor off any row it may not rest on — an *expanded*
// group header, or the continuation of a wrapped row above it — carrying on in
// the direction of travel and turning around at either end. An expanded header
// names rows that are present, so it is a label: resting on one would empty
// the detail panels and offer no actions. A continuation is the same task as
// the line above it, so resting there would make j and k take two or three
// presses to move one task. A *collapsed* header stands in for tasks that are
// not on screen, so it is a row and the cursor stops there (task 054
// decision 2) — which is what lets ←/→ address every nesting level without a
// heuristic.
//
// It moves with MoveUp/MoveDown rather than SetCursor for the reason
// clickRow does: the table's scroll offset is private and only those two keep
// its bookkeeping consistent.
func (b *board) skipHeaders(dir int) {
	rows := b.rows()
	// Bounded by the row count: a turn-around at either end must not become a
	// loop between two headers.
	for range rows {
		i := b.tbl.Cursor()
		if i < 0 || i >= len(rows) || rows[i].selectable() {
			return
		}
		if dir > 0 {
			b.tbl.MoveDown(1)
		} else {
			b.tbl.MoveUp(1)
		}
		if b.tbl.Cursor() == i {
			dir = -dir // clamped at an end: the tasks are the other way
		}
	}
}

// clickRow selects the table row rendered at the given body line (0 = the
// first row under the column header). The table's scroll offset is private,
// so the clicked line's distance from the *styled cursor row* drives the
// same MoveUp/MoveDown path the keys use — bubbles keeps its own scroll
// bookkeeping consistent that way.
func (b *board) clickRow(line int) {
	marker, _, _ := strings.Cut(tableSelectedStyle().Render("~"), "~")
	if marker == "" {
		return
	}
	rows := strings.Split(b.tbl.View(), "\n")
	if len(rows) < 2 {
		return
	}
	body := rows[1:] // the column header is line 0
	// A table shorter than its pane is padded with blank lines. Clicking one
	// used to select the last row, because the move clamps — so clicking
	// empty space below the list silently changed the selection (T3.8
	// finding). Nothing is a row unless something is rendered on it.
	if line >= len(body) || strings.TrimSpace(ansi.Strip(body[line])) == "" {
		return
	}
	cursorLine := -1
	for i, row := range body {
		if strings.Contains(row, marker) {
			cursorLine = i
			break
		}
	}
	if cursorLine < 0 {
		return
	}
	delta := line - cursorLine
	// An expanded group header is a label, not a row: clicking one leaves the
	// selection alone rather than jumping to a task the click did not name. A
	// collapsed one is a row and selects like any other. The clicked row is
	// the cursor's plus the delta — a body line cannot be indexed into the row
	// slice directly, because the table may be scrolled.
	target := b.rowAt(b.tbl.Cursor() + delta)
	if target.header && !target.collapsed {
		return
	}
	// A click on the second or third line of a wrapped row names the row it
	// continues (task 050): the cursor only ever rests on a row's first line,
	// so the move is shortened to land there.
	delta -= target.line
	switch {
	case delta > 0:
		b.tbl.MoveDown(delta)
	case delta < 0:
		b.tbl.MoveUp(-delta)
	}
	b.rememberSelection()
}

// paste types into the filter, and only into the filter: a confirmation is
// single-key, and a paste is not an answer to "are you sure?".
func (b *board) paste(text string) tea.Cmd {
	if !b.filtering {
		return nil
	}
	var cmd tea.Cmd
	b.filter, cmd = b.filter.Update(tea.PasteMsg{Content: text})
	return cmd
}

// wheelMove is one wheel notch on the task table: the cursor moves, and the
// panels below follow it through the usual settle window.
func (b *board) wheelMove(delta int) {
	if b.cards {
		b.moveCard(delta)
		return
	}
	if delta > 0 {
		b.tbl.MoveDown(delta)
	} else {
		b.tbl.MoveUp(-delta)
	}
	b.skipHeaders(delta)
	b.rememberSelection()
}

// rows is the table as it is rendered: filtered, sorted, — under a grouping —
// interleaved with group headers (boardgroup.go), with the subtree of every
// collapsed one removed (boardfold.go), and expanded so a task that wraps
// occupies one row per line. Every index into the table means an index into
// this slice, which is the property the whole wrapping design is built to
// keep: the cursor, the click math and bubbles' own paging all count rows.
//
// Folding runs before wrapping, not after: applyFolds counts the marked tasks
// a collapsed header swallowed, and a wrapped task is several rows carrying
// the same task, so folding a wrapped board would count each of them. Wrapping
// last also measures the row height against the rows actually on screen, so a
// long title inside a collapsed group no longer makes every row taller.
func (b *board) rows() []boardRow {
	return b.wrapRows(applyFolds(b.allRows(), b.folds(), b.marks))
}

// allRows is the same table before folds and wrapping are applied — filtered,
// sorted and grouped, one row per task. It is what folding is a view over,
// which is how group order and within-group order stay the band sort's (009
// decision 2), and it is what anything that means "the tasks on this board"
// reads.
func (b *board) allRows() []boardRow {
	tasks := b.shownTasks()
	sorted := make([]apiclient.Task, len(tasks))
	copy(sorted, tasks)
	sortBoardTasks(sorted, b.sortOrder)
	return b.spliceLanes(groupRows(sorted, b.group))
}

// shownGroup is the grouping as it is drawn: the levels that render headers,
// and the values of the ones that do not because every task being shown
// shares one (shownLevels, task 129 decision 4). The fold keys read the first
// half; the panel title names the second.
func (b *board) shownGroup() (grouping, []string) {
	return shownLevels(b.shownTasks(), b.group)
}

// shownTasks is the board's tasks after the selected project and both of its
// own filters: `H` and `/`.
func (b *board) shownTasks() []apiclient.Task {
	tasks := b.projectTasks()
	if b.attentionOnly {
		tasks = attentionTasks(tasks)
	}
	return filterTasks(tasks, b.filter.Value())
}

// projectTasks is the board's tasks in the selected project (task 132.8):
// everything a row is derived from. The live list stays global in b.tasks —
// the attention count and the fold and mark pruning read it whole — and is
// scoped here, in memory. No selection shows nothing rather than everything.
func (b *board) projectTasks() []apiclient.Task {
	return tasksInProject(b.tasks, b.project.id)
}

// tasksInProject keeps the tasks of one project; project 0 keeps none.
func tasksInProject(tasks []apiclient.Task, project int64) []apiclient.Task {
	if project == 0 {
		return nil
	}
	out := make([]apiclient.Task, 0, len(tasks))
	for _, t := range tasks {
		if t.ProjectID == project {
			out = append(out, t)
		}
	}
	return out
}

// wrapRows expands each task row into one row per rendered line, so an index
// into the table is an index into the slice.
func (b *board) wrapRows(rows []boardRow) []boardRow {
	// Before the first render there is no width to wrap against, and a board
	// laid out at a guessed one would place the cursor by rows that are not
	// the rows about to be drawn.
	if b.width <= 0 {
		return rows
	}
	cols, set := b.columns()
	h := b.rowHeight(rows, cols, set)
	if h <= 1 {
		return rows
	}
	out := make([]boardRow, 0, len(rows)*h)
	for _, r := range rows {
		out = append(out, r)
		if r.header {
			// A group header is a label on one line at every height: it has
			// nothing to wrap, and a header padded to three lines would put
			// more air between the groups than the groups have rows.
			continue
		}
		for line := 1; line < h; line++ {
			cont := r
			cont.line = line
			out = append(out, cont)
		}
	}
	return out
}

// rowAt is the row at a table index, or a zero row off either end.
func (b *board) rowAt(i int) boardRow {
	rows := b.rows()
	if i < 0 || i >= len(rows) {
		return boardRow{}
	}
	return rows[i]
}

// visible is the tasks the *filter* is showing, in render order, headers
// dropped: the list for anything that walks tasks rather than lines — the
// attention jump, the action bar's target, `V`.
//
// It is deliberately filter-scoped and not fold-scoped. A fold is a way of
// looking at the board, exactly as a `g` press is; the selection and the
// attention jump are statements about tasks. So `V` marks inside a collapsed
// group (task 011's rule, unchanged) and `!` can reach a task a fold is
// hiding — which is what lets it open the group it lands in.
func (b *board) visible() []apiclient.Task {
	rows := b.allRows()
	out := make([]apiclient.Task, 0, len(rows))
	for _, r := range rows {
		if r.selectable() {
			out = append(out, r.task)
		}
	}
	return out
}

// selected reports the task id under the cursor.
//
// A cursor sitting on a group header resolves to the first task under it,
// rather than to nothing. Key navigation steps over headers (skipHeaders), so
// this is the frame between a load and the render that places the cursor —
// and answering "no task" there would leave a freshly loaded board with its
// detail panels empty until something moved. A header always has rows beneath
// it, so the scan always lands.
func (b *board) selected() (int64, bool) {
	if b.cards {
		return b.cardSelected()
	}
	rows := b.rows()
	i := b.tbl.Cursor()
	if i < 0 {
		return 0, false
	}
	// A collapsed header is a row, but it is not a task: it has no state, no
	// available_actions and nothing for the detail panels to show, so the §6
	// action keys, space, enter and L all do nothing on one and the panels
	// hold their last task (task 054 decision 2). Resolving forward here
	// would make every one of those keys act on a task the cursor is not on.
	if i < len(rows) && rows[i].header && rows[i].collapsed {
		return 0, false
	}
	for ; i < len(rows); i++ {
		if !rows[i].header {
			return rows[i].task.ID, true
		}
	}
	return 0, false
}

// rememberSelection records the id under the cursor so a refresh that
// reorders rows can put the cursor back on the same task. The table clamps
// its cursor index but never remaps it, so tracking the index alone would
// silently select a different task whenever the sort shifted.
func (b *board) rememberSelection() {
	if b.cards {
		return
	}
	if r := b.rowAt(b.tbl.Cursor()); r.header && r.collapsed {
		// The cursor is parked on a fold. selectedID cannot say that — it
		// names a task — so the path is remembered alongside it, and the last
		// task stays remembered for when the group opens again.
		b.selectedPath = slices.Clone(r.path)
		return
	}
	b.selectedPath = nil
	if id, ok := b.selected(); ok {
		b.selectedID = id
	}
}

// restoreSelection moves the cursor back onto the remembered task — after a
// refresh that reordered the rows, and after `g` regrouped them.
func (b *board) restoreSelection(rows []boardRow) {
	if b.cards {
		b.cardHeader = nil
		return
	}
	if len(b.selectedPath) > 0 {
		if i := headerIndex(rows, b.selectedPath); i >= 0 && rows[i].collapsed {
			moveCursorTo(&b.tbl, i)
			return
		}
	}
	if b.selectedID == 0 {
		// Nothing has been selected yet: the first task rather than the first
		// *row*, which under a grouping is a header — a cursor parked on one
		// shows empty panels and no actions.
		moveCursorTo(&b.tbl, firstTaskRow(rows))
		return
	}
	for i := range rows {
		if rows[i].selectable() && rows[i].task.ID == b.selectedID {
			moveCursorTo(&b.tbl, i)
			return
		}
	}
	// The row is gone because a fold swallowed it: the header standing in
	// for the task is where the cursor belongs, not the top of the board.
	if i := b.foldedHome(rows); i >= 0 {
		moveCursorTo(&b.tbl, i)
		return
	}
	// The task is gone (archived, or filtered out): its neighbour at the
	// index it left, not the top of the board, which would throw the user
	// out of the stretch they were working through (#798 B7). The table has
	// already clamped the cursor into the new row set.
	moveCursorTo(&b.tbl, nearestSelectable(rows, b.tbl.Cursor()))
	// Really gone, not hidden by a filter: the neighbour is the selection
	// now (review F16). Keeping the old id made every later refresh miss
	// and fall back to "the row at this index", so a re-sort above it
	// moved the cursor, and the action keys, onto another task. A task a
	// filter hides keeps its id, so clearing the filter brings it back.
	if _, known := b.taskByID(b.selectedID); !known {
		if id, ok := b.selected(); ok {
			b.selectedID = id
		}
	}
}

// nearestSelectable is the first row the cursor may rest on at or after i,
// or failing that the last one before it.
func nearestSelectable(rows []boardRow, i int) int {
	i = max(i, 0)
	if j := landingRow(rows, i); j >= 0 {
		return j
	}
	for j := min(i, len(rows)) - 1; j >= 0; j-- {
		if rows[j].selectable() {
			return j
		}
	}
	return firstTaskRow(rows)
}

// moveCursorTo puts the table's cursor on row i through MoveUp/MoveDown, for
// the reason clickRow and skipHeaders use them: bubbles' SetCursor re-renders
// the row range around the new cursor but never adjusts the viewport's
// scroll offset, which is private, so a long jump left the cursor on a row
// that was not on screen while every action key acted on it (#798 B1).
func moveCursorTo(t *table.Model, i int) {
	i = min(i, len(t.Rows())-1)
	switch d := i - t.Cursor(); {
	case d > 0:
		t.MoveDown(d)
	case d < 0:
		t.MoveUp(-d)
	}
}

func (b *board) render(width, height int) string {
	if b.archived && b.cards {
		return b.renderCards(width, height)
	}
	if width > 0 {
		b.width = width
	}
	if height > 0 {
		b.height = height
	}
	var sb strings.Builder
	sb.WriteString(b.headerLine())
	sb.WriteString("\n")
	for _, line := range b.statusLines() {
		sb.WriteString(line)
		sb.WriteString("\n")
	}

	rows := b.rows()
	if body, ok := b.emptyBody(rows); ok {
		sb.WriteString(body)
		return sb.String()
	}

	cols, set := b.columns()
	// SetColumns re-renders the rows it already holds: when a resize crosses
	// a column breakpoint, yesterday's wider rows meet today's narrower
	// column set and the table indexes out of range. Clear the rows first —
	// the real ones are set right back.
	if len(cols) != len(b.tbl.Columns()) {
		b.tbl.SetRows(nil)
	}
	b.tbl.SetColumns(cols)
	b.tbl.SetRows(b.rowsFor(rows, cols, set))
	b.tbl.SetWidth(b.width)
	// Two lines of chrome above, plus the filter line when it is showing.
	if h := max(3, b.height-b.chromeLines()); h != b.tblHeight {
		b.tblHeight = h
		b.tbl.SetHeight(h)
		// bubbles' SetHeight keeps the table's scroll where it was, so a
		// shrink could leave the cursor's row below the window (review F21).
		// Walking the cursor down from the top again re-derives a window
		// that shows it; the index, and so the selection, is unchanged.
		if c := b.tbl.Cursor(); c > 0 {
			b.tbl.GotoTop()
			b.tbl.MoveDown(c)
		}
	}
	b.restoreSelection(rows)
	// Passing through an empty row set (the breakpoint clear above, or a
	// board that emptied and refilled) parks the cursor at -1; with rows on
	// screen the cursor belongs on one.
	if b.tbl.Cursor() < 0 && len(rows) > 0 {
		moveCursorTo(&b.tbl, firstTaskRow(rows))
	}
	// The first render anchors the selection: until a key recorded one, a
	// live re-sort would leave the cursor index where it was and silently
	// select whichever task moved under it (#798 B15).
	if b.selectedID == 0 && len(b.selectedPath) == 0 {
		b.rememberSelection()
	}
	sb.WriteString(b.tbl.View())
	return sb.String()
}

// chromeLines is the board's height budget above the table's rows. There is
// no action line under the table any more (task 129 decision 5): the footer
// lists the §6 keys, budgeted first (task 094 decision 2), and a second copy
// of them in the panel was a row the table could have had.
func (b *board) chromeLines() int {
	n := 2 // header + a blank the shell leaves
	return n + len(b.statusLines())
}

// firstRowLine is the board-content line the table's first data row lands
// on: the header line, the status line when there is one, then the table's
// own column header. Click math needs *only* what sits above the rows, so it
// cannot borrow chromeLines — that is a height budget, and when it also
// counted the action line once rendered below the table, sharing the two put
// every click two rows high, which read as "rows select from a few lines
// below themselves" (M3 gate finding, macOS).
func (b *board) firstRowLine() int {
	n := 2 // the header line, then the table's column header
	return n + len(b.statusLines())
}

// columns is the column set for this board as it stands: its width, its
// grouping, whether anything is marked, and what the rows it holds have to
// say (task 129.16). The content is read off allRows — every row after the
// filter and the archive view, folded or scrolled away included — never off
// the viewport, so scrolling cannot make a column appear or vanish.
func (b *board) columns() ([]table.Column, columnSet) {
	if b.archived {
		// The archive's own set (#804 AR-10): no STEP or ELAPSED, an
		// ARCHIVED date instead.
		return archivedBoardColumns(b.width, b.group, b.hasMarks(), contentOf(b.allRows()))
	}
	return boardColumns(b.width, b.group, b.hasMarks(), contentOf(b.allRows()))
}

// boardCell is one cell of a task row before it is laid out: the plain text,
// the style each of its lines takes once it has been wrapped, and whether it
// wraps at all (task 050 decisions 6 and 8).
type boardCell struct {
	text  string
	style lipgloss.Style
	// wrap is false for the columns that keep truncating. ID, ELAPSED, COST
	// and PR cannot meaningfully overflow, and neither can a STATUS admitted
	// below maxTitle, which is cut to one line (task 129.16); WORKFLOW is an identifier
	// used for scanning, which a 14-cell wrap makes unreadable — under width
	// pressure they are shed instead, which is the answer the ladder already
	// gives for them.
	wrap bool
	// indent prefixes every line of the cell, continuations included: a
	// grouped board's titles are indented under their headers, and a
	// continuation that lost the indent would hang out to the left of the
	// title it belongs to.
	indent string
	// render, when set, styles each produced line in place of style: a
	// fan-out parent's STATE cell colours each lane clause in its own state
	// (breakdownLineStyler). It runs on a wrapped line, so the plain-first
	// order above holds for it too.
	render func(line string) string
}

// rowIndent is how far a task row's title is inset: one level per grouping
// level, plus one per fan-out level for a lane hanging under an expanded
// parent (boardlanes.go). It is the same groupIndent the headers use, so a
// lane reads as nested under its parent exactly the way a task reads as nested
// under its group.
//
// The grouping depth is the row's own, not the configured level count: a
// level that draws no header (shownLevels) indents nothing, so a board that
// is all one project does not inset every title under a header it lacks.
func (b *board) rowIndent(r boardRow) string {
	return strings.Repeat(groupIndent, r.depth+r.lane)
}

// cellsFor is one task's cells in column order. It and boardColumns share one
// shape — the same optional columns in the same order — and move together; a
// row that disagrees with the column set indexes the table out of range.
//
// cols is passed for the widths, not the shape: the STEP cell chooses how
// much of a loop rollup it can say before it is laid out, because dropping a
// clause is a better answer there than wrapping one (formatStep).
func (b *board) cellsFor(r boardRow, now time.Time, set columnSet, cols []table.Column) []boardCell {
	t := r.task
	indent := b.rowIndent(r)
	cells := make([]boardCell, 0, maxBoardColumns)
	plain := func(text string) boardCell { return boardCell{text: text} }
	if set.mark {
		// The glyph is a single cell that never wraps, so it lands on the
		// row's first line and the continuations below it stay blank — which
		// is the whole of "the marker belongs to the row, not to every line
		// of it".
		cells = append(cells, plain(b.markCell(t.ID)))
	}
	cells = append(cells, plain(strconv.FormatInt(t.ID, 10)))
	if set.workflow {
		cells = append(cells, plain(t.Workflow))
	}
	// The disclosure marker leads the title on a row with lanes, the way it
	// leads a group header's label. It goes in the text rather than the
	// indent so it lands on the row's first line only: a glyph repeated down
	// a wrapped row would read as three expandable rows rather than one.
	title := laneTitle(r)
	if glyph := b.laneGlyph(t); glyph != "" {
		title = glyph + " " + title
	}
	if set.archived {
		// An archived row has no step and no clock (#804 AR-10); its date is
		// when it was archived, in the archived chats board's terminal form.
		archivedAt := "—"
		if t.ArchivedAt != nil {
			archivedAt = t.ArchivedAt.Local().Format("01-02 15:04")
		}
		cells = append(cells,
			boardCell{text: title, wrap: true, indent: indent},
			stateCell(t, columnWidth(cols, "STATE")),
			plain(archivedAt),
		)
	} else {
		elapsed := "—"
		if d, ok := t.Elapsed(now); ok {
			elapsed = formatElapsed(d)
		}
		cells = append(cells,
			boardCell{text: title, wrap: true, indent: indent},
			stateCell(t, columnWidth(cols, "STATE")),
			boardCell{text: formatStep(t, set.stepName, columnWidth(cols, "STEP")), wrap: true},
			plain(elapsed),
		)
	}
	if set.cost {
		cells = append(cells, plain(formatCost(t.CostUSD)))
	}
	if set.pr {
		cells = append(cells, plain(formatPR(t.GitHubPull)))
	}
	if set.status {
		status := boardCell{text: formatStatus(t.StatusMessage), wrap: true}
		if set.statusLine {
			// One line, cut with an ellipsis: wrapCellLines at a height of
			// one is exactly that, and it also folds a newline in the
			// message into the one run of text.
			status.text = strings.Join(wrapCellLines(status.text, columnWidth(cols, "STATUS"), 1), "")
			status.wrap = false
		}
		cells = append(cells, status)
	}
	return cells
}

// stateCell is a row's STATE cell: boardStateLabel in the state's colour,
// with a fan-out parent's lane clauses each in their own (task 129.10). A
// blocked row names its reason when the column is wide enough for the whole
// of it on one line, and otherwise sheds the clause rather than wrapping it
// (task 129.7 decision 2): the reason is the first thing the cell gives up.
func stateCell(t apiclient.Task, width int) boardCell {
	text := boardStateLabel(t)
	if label, ok := blockedStateLabel(t); ok && ansi.StringWidth(label) <= width {
		text = label
	}
	cell := boardCell{text: text, style: stateStyles[t.State], wrap: true}
	if clauses := parentBreakdown(t); len(clauses) > 0 {
		cell.render = breakdownLineStyler(cell.style, clauses)
	}
	return cell
}

// laneTitle is the title a row shows. A lane under an expanded parent reads
// `lane <lane_id>` (task 129.10): its own title restates its parent's, which
// sits one line up, and the lane id is the one thing that tells the lanes
// apart. A lane the daemon served without a lane id keeps its title rather
// than reading `lane ` and nothing.
func laneTitle(r boardRow) string {
	t := r.task
	if r.lane > 0 && t.LaneID != nil && *t.LaneID != "" {
		return "lane " + *t.LaneID
	}
	return t.Title
}

// layoutCells wraps a task's cells to the column widths, returning each
// cell's rendered lines in column order. A cell shorter than the row simply
// has fewer lines; rowsFor blanks the rest.
func layoutCells(cells []boardCell, cols []table.Column) [][]string {
	out := make([][]string, len(cells))
	for i, c := range cells {
		var lines []string
		if !c.wrap {
			lines = []string{c.text}
		} else {
			width := 0
			if i < len(cols) {
				width = cols[i].Width
			}
			lines = wrapCellLines(c.text, width-ansi.StringWidth(c.indent), boardRowLines)
		}
		styled := make([]string, 0, len(lines))
		for _, l := range lines {
			if l == "" {
				styled = append(styled, "")
				continue
			}
			if c.render != nil {
				styled = append(styled, c.indent+c.render(l))
				continue
			}
			styled = append(styled, c.indent+c.style.Render(l))
		}
		out[i] = styled
	}
	return out
}

// rowHeight is how many lines every task row on the board takes: the tallest
// wrapped row currently on screen, clamped to [1, boardRowLines] (task 050
// decision 4).
//
// Uniform rather than per-row, because a fixed multiplier is what keeps the
// row arithmetic — the cursor's, the click's, the viewport's — arithmetic
// rather than a per-row lookup. A board where nothing overflows is 1 and
// renders exactly as it did before rows could wrap.
func (b *board) rowHeight(rows []boardRow, cols []table.Column, set columnSet) int {
	now := b.now()
	h := 1
	for _, r := range rows {
		if r.header {
			continue
		}
		for _, lines := range layoutCells(b.cellsFor(r, now, set, cols), cols) {
			h = max(h, len(lines))
		}
		if h >= boardRowLines {
			return boardRowLines
		}
	}
	return h
}

// rowsFor renders the table's cells, one table.Row per display line. A
// continuation row carries the next line of each wrapping cell and a blank
// for the rest, so it has the same cell count as the row it continues — a row
// that disagrees with the column set indexes the table out of range.
func (b *board) rowsFor(rows []boardRow, cols []table.Column, set columnSet) []table.Row {
	now := b.now()
	out := make([]table.Row, 0, len(rows))
	var lines [][]string
	for _, r := range rows {
		if r.header {
			out = append(out, groupHeaderRow(r, set, cols))
			lines = nil
			continue
		}
		// Continuations follow their first line, so the layout is computed
		// once per task and read down.
		if r.line == 0 || lines == nil {
			lines = layoutCells(b.cellsFor(r, now, set, cols), cols)
		}
		row := make(table.Row, 0, maxBoardColumns)
		for _, cell := range lines {
			if r.line < len(cell) {
				row = append(row, cell[r.line])
			} else {
				row = append(row, "")
			}
		}
		out = append(out, row)
	}
	return out
}

// groupHeaderRow renders a group header as a table row: the label in the
// title column — the widest, and the only one that survives every width — and
// every other cell blank, so the header reads as a break in the list rather
// than as a task with missing figures. The row is built in column order, so
// the title cell's width is cols at the index it lands on.
func groupHeaderRow(r boardRow, set columnSet, cols []table.Column) table.Row {
	row := make(table.Row, 0, maxBoardColumns)
	if set.mark {
		// A group is not something a bulk action can name: the marker column is
		// blank on a header, like every other column but the label.
		row = append(row, "")
	}
	row = append(row, "")
	if set.workflow {
		row = append(row, "")
	}
	// Then STATE and ARCHIVED on the archive (#804 AR-10), STATE, STEP and
	// ELAPSED on the live board.
	width := 0
	if len(row) < len(cols) {
		width = cols[len(row)].Width
	}
	row = append(row, r.headerCell(width), "", "")
	if !set.archived {
		row = append(row, "")
	}
	if set.cost {
		row = append(row, "")
	}
	if set.pr {
		row = append(row, "")
	}
	if set.status {
		row = append(row, "")
	}
	return row
}

// slotsUsed is the header's numerator: §11's slot count — every task in a
// slot-holding state, `running` or `awaiting_input`, lanes included — as the
// daemon computes it on GET /v1/info (`store.CountSlotHolders`). It is the
// number the scheduler admits against, so it is the only one that answers
// "why is nothing starting" (issue #324).
//
// It cannot be computed here. The board lists roots only (§13.2, task 014
// decision 13) and lanes arrive on their own request and never enter b.tasks
// by construction (boardlanes.go), so no walk of that list can ever see a
// running lane; and `awaiting_input` holds a slot — its agent process is
// alive, idle on stdin (§7.4) — while not being the literal state `running`.
//
// The fallback is for a board that never reached /v1/info: it renders exactly
// what every earlier version rendered rather than a confident zero.
func (b *board) slotsUsed() int {
	if b.infoOK {
		return b.info.Slots.Used
	}
	return countRunning(b.tasks)
}

// slotBreakdown explains a numerator that does not match the rows on screen:
// how many of the held slots are fan-out lanes the board does not list, and
// how many are parked on a question rather than working. A zero clause is
// dropped rather than printed — an ordinary board reads as it always did —
// which is also why they are ordered widest-explanation first: the lanes are
// the slots with no row at all, while an `awaiting_input` task is on screen.
func (b *board) slotBreakdown() []string {
	if !b.infoOK {
		return nil
	}
	var out []string
	if n := b.info.Slots.Lanes; n > 0 {
		noun := " lanes"
		if n == 1 {
			noun = " lane"
		}
		out = append(out, styleDim.Render(strconv.Itoa(n)+noun))
	}
	if n := b.info.Slots.AwaitingInput; n > 0 {
		out = append(out, styleDim.Render(strconv.Itoa(n)+" on input"))
	}
	return out
}

// headerLine reports what the daemon is doing overall (§15): how much work
// is in flight against the caps, how much needs a human, and which adapters
// are actually usable. The attention count comes from the selected project's
// whole fetched list, not the filtered view — a filter must not hide that
// something needs you — and a task on a question counts in both it and the
// slot count, because it is both holding a slot and waiting on a person.
//
// The line says only what needs a look (task 129.15): at zero the attention
// clause is omitted rather than reading "0 need attention", and healthy
// adapters collapse into one dim `agents ✓`. While a filter is committed the
// count says `(all tasks)`, because it is deliberately not the filtered one.
//
// The count is the selected project's (task 132.14). Other projects'
// attention is the app header's `(! N elsewhere)` badge, which every view
// draws, so a selection still hides no question (decision 2).
//
// The breakdown clauses are shed rather than wrapped when the panel is too
// narrow for them, last one first. The budget follows from what the line
// actually measures rather than from a threshold constant that could
// silently disagree with it; an unsized board (b.width <= 0) has no budget
// to fail, so it keeps them.
func (b *board) headerLine() string {
	if b.archived {
		return b.archivedHeaderLine()
	}
	attention := b.attentionTally().here

	sep := styleDim.Render(" · ")
	head := b.slotHead(sep)

	var tail []string
	if attention > 0 {
		clause := fmt.Sprintf("%s %d need attention", attentionBadge, attention)
		if b.filter.Value() != "" {
			clause += " (all tasks)"
		}
		tail = append(tail, styleAsk.Render(clause))
	}
	if b.infoOK {
		tail = append(tail, b.agentsSummary())
	}

	breakdown := b.slotBreakdown()
	for {
		parts := append([]string{head}, breakdown...)
		line := strings.Join(append(parts, tail...), sep)
		if len(breakdown) == 0 || b.width <= 0 || lipgloss.Width(line) <= b.width {
			return line
		}
		breakdown = breakdown[:len(breakdown)-1]
	}
}

// archivedHeaderLine is the archived board's header (#804 AR-9): the date
// window and the page, the way the archived chats board names them, then how
// many rows the page holds. Not the slot tally: an archive holds no slot, and
// the live count on top of it read as though these rows were running.
func (b *board) archivedHeaderLine() string {
	sep := styleDim.Render(" · ")
	line := " " + styleTitle.Render("archived tasks") + sep + styleDim.Render(b.label())
	if b.loaded {
		line += sep + styleDim.Render(plural(len(b.tasks), "task", "tasks"))
	}
	return line
}

// slotHead is the header's slot clause (task 132 decisions 11 and 54): the
// selected project's slots, its own cap when it has one, and the daemon's
// figure — `2 running · cap 3 · daemon 5/8`. A project with no cap of its
// own has no `cap` clause (decision 33): the global cap shown as a
// per-project one would claim a limit that does not exist.
//
// Without both answers — /v1/info and the projects listing that rides it —
// or with a selection the listing does not hold, it falls back to the global
// `U/C running` every earlier version drew rather than a confident zero.
func (b *board) slotHead(sep string) string {
	if p, ok := b.selectedProject(); ok && b.infoOK {
		head := fmt.Sprintf(" %d running", p.SlotsUsed)
		if p.MaxParallelTasks != nil {
			head += sep + fmt.Sprintf("cap %d", *p.MaxParallelTasks)
		}
		return head + sep + fmt.Sprintf("daemon %d/%d", b.info.Slots.Used, b.info.MaxParallelTasks)
	}
	limit := "?"
	if b.infoOK {
		limit = strconv.Itoa(b.info.MaxParallelTasks)
	}
	return fmt.Sprintf(" %d/%s running", b.slotsUsed(), limit)
}

// selectedProject is the selection's row in the info fetch's projects
// listing.
func (b *board) selectedProject() (apiclient.Project, bool) {
	if !b.projectsOK || b.project.id == 0 {
		return apiclient.Project{}, false
	}
	for _, p := range b.projects {
		if p.ID == b.project.id {
			return p, true
		}
	}
	return apiclient.Project{}, false
}

// attentionTally splits the live listings' attention count at the selected
// project (task 132.14): here feeds the board header, elsewhere the app
// header's badge, and their sum the footer's `!` hint, which counts
// everything `!` will visit (decision 53).
//
// It counts root tasks in a taskstate.NeedsHuman state, and since #1067 an
// `awaiting_children` parent one of whose lanes needs a human
// (keepsAttention) — once, however many lanes: `!` lands on the parent,
// whose Overview names the lanes and opens the first. Never lanes, which the
// listing does not carry. And since
// task 165, chats in `awaiting_input`, from every project the way tasks are
// (decision row 37). A chat whose turn merely finished unread asks nothing
// and is not counted. That deliberately differs from the daemon's
// `stats.attention`, which counts lanes (decision 21): this is the count of
// what `!` can land on.
func (b *board) attentionTally() attentionTally {
	waiting := waitingChats(b.chats)
	here := countAttention(b.projectTasks()) + len(chatsInProject(waiting, b.project.id))
	return attentionTally{here: here, elsewhere: countAttention(b.tasks) + len(waiting) - here}
}

// attentionTargets is one project's attention tasks and waiting chats for
// `!` crossing into it (task 132 decision 52), oldest wait first (task 165).
// The tasks are taken in board order — the order the board would draw them
// in under the current grouping — before the merge, which is what breaks a
// tie. The board's own filters are the selected project's and do not apply
// here.
func (b *board) attentionTargets(project int64) []attentionTarget {
	// The whole project is grouped, not its attention tasks alone: the
	// order of the groups is the order of the tasks that open them.
	tasks := tasksInProject(b.tasks, project)
	sortTasks(tasks)
	var out []apiclient.Task
	for _, r := range groupRows(tasks, b.group) {
		if !r.header && keepsAttention(r.task) {
			out = append(out, r.task)
		}
	}
	return mergeTargets(out, chatsInProject(waitingChats(b.chats), project))
}

// selectionTargets is the selected project's targets for `!` (task 132
// decision 52, task 165): the attention tasks the board shows through
// visible() — so a committed filter still applies — and the project's
// waiting chats, oldest wait first.
func (b *board) selectionTargets() []attentionTarget {
	var tasks []apiclient.Task
	for _, t := range b.visible() {
		if keepsAttention(t) {
			tasks = append(tasks, t)
		}
	}
	return mergeTargets(tasks, chatsInProject(waitingChats(b.chats), b.project.id))
}

// agentsSummary names only the adapters that need a look (task 129.15): the
// installed, authenticated, in-quota ones collapse into one dim `agents ✓`,
// and an adapter that is not installed is omitted — the catalog lists every
// adapter vincent knows, and one nobody installed is not a problem on this
// board. The doctor and the daemon view still list the whole catalog.
// Nothing installed at all is a problem, and says `no adapters`.
func (b *board) agentsSummary() string {
	now := b.now()
	healthy, installed := 0, 0
	var named []string
	for _, a := range b.info.Agents {
		if !a.Available {
			continue
		}
		installed++
		switch {
		case a.NotAuthenticated():
			// Present but unable to run a step (§9.5) — the board's one-glance
			// summary must not read as healthy.
			named = append(named, styleAsk.Render(a.Name+" ⚠"))
		case a.QuotaSpent(now):
			// Installed, authenticated, and out of quota until a stated time
			// (task 026). A tick here would be the wrong answer to "why is
			// nothing running". Admission is untouched: this warns, it does
			// not withhold.
			named = append(named, styleAsk.Render(a.Name+" "+quotaBadge(a.Quota, now)))
		default:
			healthy++
		}
	}
	if installed == 0 {
		return styleDim.Render("no adapters")
	}
	parts := make([]string, 0, len(named)+1)
	if healthy > 0 {
		parts = append(parts, styleDim.Render("agents ✓"))
	}
	return strings.Join(append(parts, named...), " ")
}

// liveBindings offers the archived board's `<`/`>` only where a page lies
// that way (#804 AR-11). On the live board it drops L where L does nothing;
// the root consults the home shell's liveBindings, which calls this (#1151).
func (b *board) liveBindings(rows []binding) []binding {
	if !b.archived {
		// L is hinted only where it does something (#1072): a fan-out, or
		// a lane hanging under its open parent.
		if b.laneKeyApplies() {
			return rows
		}
		return slices.DeleteFunc(slices.Clone(rows), func(r binding) bool { return r.key == "L" })
	}
	return b.pageBindings(rows, ctxArchived, len(b.tasks))
}

// askDelete opens the confirmation over the marked rows, or the row under the
// cursor when nothing is marked — the same target rule every §6 key on this
// board follows.
func (b *board) askDelete() {
	ids := slices.Clone([]int64(b.projectMarks()))
	if len(ids) == 0 {
		id, ok := b.selected()
		if !ok {
			return
		}
		ids = []int64{id}
	}
	b.delPrompt = &rowDeletePrompt{ids: ids}
}

// answerDelete resolves the confirmation. Anything that is not one of the
// three answers is ignored rather than dismissing the prompt: a permanent
// delete must not be cancelled *or* confirmed by a stray key.
func (b *board) answerDelete(key string) tea.Cmd {
	p := b.delPrompt
	// `b` is this question's third answer; yes and no are the shared rule's
	// (#1162).
	yes, no := confirmAnswer(key)
	switch {
	case key == "b":
		if p.force {
			return nil // a force delete never deletes a branch (task 153)
		}
		b.delPrompt = nil
		b.actions.setStatus("deleting…", false)
		return dispatchDelete(b.client, p.ids, deleteAsk{archived: b.archived, branch: true})
	case yes:
		b.delPrompt = nil
		b.actions.setStatus("deleting…", false)
		return dispatchDelete(b.client, p.ids, deleteAsk{archived: b.archived, force: p.force})
	case no:
		b.delPrompt = nil
	}
	return nil
}

// statusLines surfaces a stale board and the filter prompt while it is being
// typed — a committed filter moves to the panel title (§15). A refresh that
// failed says so and says how old the rows are, rather than the board
// quietly showing yesterday's truth.
// It is lines rather than a line because the filter is a wrapping field
// (issue #299): a long filter grows the row it is typed on, and the two line
// budgets below have to count what it actually drew.
func (b *board) statusLines() []string {
	if b.archived {
		return append(b.archivedStatus(), b.liveStatusLines()...)
	}
	return b.liveStatusLines()
}

// archivedStatus is the archived board's own line: the confirmation while one
// is up; the sweep's report is the status line's (#1164). The window and page it is showing are the
// header's (#804 AR-9), so with neither there is no line. The
// question and the report are wrapped to the board's width rather than cut:
// both run past 80 columns, and what a cut loses is the answer keys and the
// failed: clause (#790).
func (b *board) archivedStatus() []string {
	switch {
	case b.delPrompt != nil:
		return wrapStatus(b.delPrompt.question(), b.width, styleAsk)
	default:
		return nil
	}
}

func (b *board) liveStatusLines() []string {
	switch {
	case b.filtering:
		b.filter.SetWidth(max(b.width-1, 10))
		rows := fieldRows(" ", b.filter)
		if b.loadErr != nil {
			rows[len(rows)-1] += styleBad.Render("  ⚠ " + b.staleNote())
		}
		return rows
	case b.loadErr != nil:
		return []string{styleBad.Render(" ⚠ " + b.staleNote())}
	default:
		return nil
	}
}

// filterActive reports there is a filter to clear — typing or committed.
func (b *board) filterActive() bool {
	return b.filtering || b.filter.Value() != ""
}

// commitFilter leaves the typed filter applied and stops capturing (§15:
// tab commits; only esc clears).
func (b *board) commitFilter() {
	b.filtering = false
	b.filter.Blur()
}

// clearFilter is the esc-stack layer: the filter disappears entirely.
func (b *board) clearFilter() {
	b.filtering = false
	b.filter.SetValue("")
	b.filter.Blur()
}

func (b *board) staleNote() string {
	note := "refresh failed: " + errString(b.loadErr)
	if !b.lastLoad.IsZero() {
		note += " — showing " + b.lastLoad.Local().Format("15:04:05")
	}
	return note
}

// emptyBody distinguishes "nothing exists yet" from "your filter matches
// nothing": different problems with different ways out, and the first-run
// case is the one moment a new user most needs pointing at what to do next.
func (b *board) emptyBody(rows []boardRow) (string, bool) {
	if len(rows) > 0 {
		return "", false
	}
	scoped := b.projectTasks()
	switch {
	case b.project.id == 0 && b.noProjects:
		return styleDim.Render("\n  " + noProjectsEmpty() + "\n"), true
	case !b.loaded && b.loadErr == nil:
		// The archived board names the project it is loading: after a switch
		// its rows are cleared until the new project's page arrives (task
		// 132.8), and "loading tasks…" would read as the old one stalling.
		if b.archived && b.project.name != "" {
			return styleDim.Render("\n  loading " + b.project.name + "…\n"), true
		}
		return styleDim.Render("\n  loading tasks…\n"), true
	case !b.loaded:
		// The first load failed: nothing is known about the board yet, so
		// the first-run "no tasks yet" below would be a claim (#798 B8).
		return styleDim.Render("\n  could not load tasks — " + b.loadErr.Error() + "\n"), true
	case b.attentionOnly && len(scoped) > 0:
		// The way out is named by its effective key (118 decision 8).
		line := "nothing needs you"
		if v := b.filter.Value(); v != "" {
			line = fmt.Sprintf("nothing that needs you matches %q", v)
		}
		if key := opKey(keymap.AttentionFilter); key != "" {
			line += " — " + key + " shows every task"
		}
		return styleDim.Render("\n  " + line + "\n"), true
	case len(scoped) > 0:
		return styleDim.Render(fmt.Sprintf(
			"\n  no tasks match %q — esc to clear the filter\n", b.filter.Value())), true
	case b.archived:
		// An archive is not created from, so the way out is a wider window,
		// not the live board's `n` (#798 B9).
		w := b.activeWindow()
		if w.days == 0 {
			return styleDim.Render("\n  no archived tasks\n"), true
		}
		line := "no tasks archived in the " + w.label
		if key := opKey(keymap.Scope); key != "" {
			line += " — " + key + " widens the window"
		}
		return styleDim.Render("\n  " + line + "\n"), true
	default:
		line := "no tasks yet — press " + opName(keymap.New) + " to create one"
		// #1082: an empty board in front of work waiting elsewhere says
		// where it is, rather than one dim line under a header that counts it.
		if n := b.attentionTally().elsewhere; n > 0 {
			line += fmt.Sprintf("\n  %s %d waiting on you in other projects — %s goes to the first",
				attentionBadge, n, opName(keymap.NextAttention))
		}
		return styleDim.Render("\n  " + line + "\n"), true
	}
}

func (b *board) promptKeys() promptAnswers {
	if b.delPrompt != nil {
		return b.delPrompt.keys()
	}
	return nil
}

// capturesInput reports that the filter field or a pending confirmation has
// the keyboard — typing into either must not reach the shell's global keys.
// The archived board's delete question is one of them: it owns the keyboard
// until answered (task 078 decision 3, §15 view 10), so `n` is its "no" and
// never the root's New task (#790).
func (b *board) capturesInput() bool {
	return b.filtering || b.actions.capturing() || b.delPrompt != nil
}

// selectedIDOrCursor is the task under the cursor, in either layout.
func (b *board) selectedIDOrCursor() int64 {
	if b.cards {
		id, _ := b.cardSelected()
		return id
	}
	id, _ := b.selected()
	return id
}

// setStatusHolder hands the root's status line to the board's action bar
// (#1164): the archived board is a view of its own, with its own bar.
func (b *board) setStatusHolder(h *statusHolder) { b.actions.setStatusHolder(h) }

// status is the line the board posts to.
func (b *board) status() *statusHolder { return b.actions.status() }
