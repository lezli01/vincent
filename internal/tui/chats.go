package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/chatstate"
	"github.com/lezli01/vincent/internal/keymap"
)

// The chats board (§15, task 067, closing task 063.2).
//
// It is a second board, not a filter on the first. A chat runs no workflow,
// waits for no scheduler slot and has no §6 action set, so it shares none of
// the task board's columns and none of its keys beyond the four every table
// in this TUI has. Decision row 29 says a chat never appears on the task
// board; this is where it appears instead.
//
// An awaiting_input chat is sorted to the top and badged in this header, and
// since task 165 it counts in `!` and the home board's attention count too,
// superseding task 067 decision 4's task-only rule: a question is a human's
// to answer wherever it was asked. A turn that finished unread is not
// attention — nothing is waiting on anyone — so it is only the ● mark on
// its card and row (unread.go).

// Chats board messages.
type (
	// chatsRefreshMsg fires when the debounce window closes (task 132.5).
	chatsRefreshMsg struct{ archived bool }
	// chatsLoadedMsg is one whole board: every chat in the selected project.
	chatsLoadedMsg struct {
		// archived tags the board instance this answer belongs to (task 092).
		archived bool
		stamp    loadStamp
		chats    []apiclient.Chat
		err      error
	}
	// chatArchivedMsg reports a completed archive, or the refusal that came
	// back instead — a dirty worktree answers 409 and is offered the force.
	chatArchivedMsg struct {
		id  int64
		err error
	}
	// openChatMsg asks the root to open one chat's workspace. It goes through
	// the root rather than straight to the view because the view is not
	// active yet, and an inactive view receives nothing.
	// projectID is the chat's project, for selectTaskMsg's reason.
	// back is where the workspace's esc lands — the view that opened it,
	// the way openIssueMsg.back and selectTaskMsg.back carry theirs (#932).
	// Zero is the live chats board.
	openChatMsg struct {
		id        int64
		projectID int64
		back      viewID
		// seq is the turn to land on (task 158): the chat opens scrolled to
		// that turn's heading, out of follow mode. 0 opens it as usual.
		seq int
		// draft and note carry a first message the daemon did not send
		// back into the composer, with the reason (task 161 decision 5):
		// nothing typed is lost to a refused send.
		draft string
		note  string
	}
	// chatsTickMsg advances the in-progress indicator's frame (task 089) and,
	// as a consequence of the repaint, the "last activity" column: that cell
	// already renders now - UpdatedAt, and UpdatedAt is only written on a
	// state change, so for a running chat it is time-since-the-turn-started
	// and was simply never redrawn.
	chatsTickMsg struct {
		archived bool
		at       time.Time
	}
)

// archivePromptTitleWidth is how much of a chat's title the archive question
// quotes. Enough to recognise the chat; the row under the cursor carries the
// rest.
const archivePromptTitleWidth = 40

// archivePrompt is the inline confirmation an archive takes. force is set on
// the second pass, after the daemon refused a dirty worktree.
type archivePrompt struct {
	id    int64
	title string
	force bool
	text  string
}

// chatsView is the chats board.
type chatsView struct {
	// tabRoot is set by the root while this view is one of tui.tabs (task
	// 136.2): esc then stops at the view's own layers instead of leaving.
	tabRoot bool
	// projectScope is the root's selected project (task 132.2). A switch
	// reloads, and stamps drops a load issued for the previous project or
	// overtaken by a newer one (task 132.5).
	projectScope
	stamps loadStamps
	// noProjects is a listing that came back empty. A selection of 0 means
	// "no project registered" only then; before the first listing, or after
	// a failed one, it is a selection not resolved yet (review F9).
	noProjects bool

	client  *apiclient.Client
	now     func() time.Time
	dataDir string

	chats []apiclient.Chat

	loaded  bool
	loading bool
	// refreshPending is the open debounce window (scheduleRefresh).
	refreshPending bool
	lastLoad       time.Time
	loadErr        string

	cursor     int
	selectedID int64

	filter    textField
	filtering bool

	confirm *archivePrompt

	// scope is which listing the board asks for (issue #298). Its zero value
	// is the server's default — terminal chats hidden — and `s` cycles it.
	scope apiclient.ArchivedScope

	// archived puts the board in archived mode (§15 view 10, task 092): the
	// terminal chats only, in pages and inside a date window, with a
	// permanent delete. `s` is untouched on the live board — it is still the
	// way a reader peeks at history from there — and absent here, where the
	// scope is what the screen is.
	archived bool
	archivedPager
	delPrompt *rowDeletePrompt

	// create is the new-chat form, a layer over this board rather than a
	// seventh view: it is opened from here, it returns here, and it has no
	// meaning anywhere else. `n` on the chats board makes a chat; `n`
	// everywhere else still makes a task.
	create *newChatForm

	// ticking guards the in-progress indicator's tick loop, and frame is the
	// glyph it is on (task 089). It is cleared on every tick and re-armed
	// only while some chat is running — a board of idle chats must not
	// repaint forever. board.go arms once and never clears, which is right
	// there and wrong here; see chatView.ticking for the argument.
	ticking bool
	frame   int

	// statusPoster is where the board's results and notes go (#1164).
	statusPoster

	width, height int

	// termW is the terminal's width, which decides whether the archive is
	// drawn as the workspace.
	termW int
	// cardHits is where the last render drew each chat card, for a click.
	cardHits []chatCardHit
	// previewOn is whether the conversation is on screen beside the list.
	// previews holds the chats read for it; previewArmed is the read waiting
	// for the selection to rest, and previewReading the one under way
	// (chatworkspace.go).
	previewOn      bool
	previews       map[int64]chatPreview
	previewArmed   chatPreviewKey
	previewReading chatPreviewKey
}

func newChatsView() *chatsView {
	fi := newTextField()
	fi.SetPlaceholder("filter by title, agent or branch")
	fi.SetPrompt("/")
	v := &chatsView{now: time.Now, filter: fi}
	v.reload = v.loadCmd
	return v
}

// newArchivedChatsView is the same model in archived mode (§15 view 10, task
// 092). The scope is fixed rather than cycled: a board whose whole purpose is
// the archive has nothing to say about the live listing.
func newArchivedChatsView() *chatsView {
	v := newChatsView()
	v.archived, v.scope = true, apiclient.ArchivedOnly
	return v
}

// viewID is the view this instance is routed as.
func (v *chatsView) viewID() viewID {
	if v.archived {
		return viewArchivedChats
	}
	return viewChats
}

func (v *chatsView) title() string {
	if v.archived {
		return "Archived Chats"
	}
	return "Chats"
}

func (v *chatsView) setClient(c *apiclient.Client) tea.Cmd {
	v.client = c
	return v.loadCmd()
}

func (v *chatsView) setDataDir(dir string) { v.dataDir = dir }

// setProject wraps projectScope's: a switch empties the board before the
// reload goes out (task 132.10), so the rows of the project just left are
// never shown under the name of the one just chosen, and the header reads
// "loading ‹name›…" until the stamped load lands. The archived page goes back
// to the first, because an offset belongs to the old project's listing; the
// filter text and the archived window stay, because they say what the human
// wants to see, not where.
// setProjects records whether any project is registered (projectListAware).
// The root hands it only a listing that succeeded.
func (v *chatsView) setProjects(ps []apiclient.Project) { v.noProjects = len(ps) == 0 }

func (v *chatsView) setProject(p projectSel) tea.Cmd {
	if p.id != v.project.id {
		v.chats, v.loaded, v.loadErr = nil, false, ""
		v.cursor, v.page = 0, 0
		v.confirm, v.delPrompt = nil, nil
		v.forgetPreviews()
	}
	return v.projectScope.setProject(p)
}

func (v *chatsView) promptKeys() promptAnswers {
	switch {
	case v.create != nil:
		return nil
	case v.delPrompt != nil:
		return v.delPrompt.keys()
	case v.confirm != nil:
		return promptHint("y", "archive", "n", "no")
	}
	return nil
}

// capturesInput is true while a text field or a confirmation owns the
// keyboard. The archive confirmation and the permanent-delete question are
// answered here or not at all (task 078 decision 3, §15 view 10): the root's
// `q`, `:` and `n` must not run under them (#790).
func (v *chatsView) capturesInput() bool {
	if v.delPrompt != nil || v.confirm != nil {
		return true
	}
	if v.create != nil {
		return v.create.capturesInput()
	}
	return v.filtering
}

func (v *chatsView) paste(text string) tea.Cmd {
	if v.create != nil {
		return v.create.paste(text)
	}
	if !v.filtering {
		return nil
	}
	var cmd tea.Cmd
	v.filter, cmd = v.filter.Update(tea.PasteMsg{Content: text})
	return cmd
}

// bindingContext names the layer that has the keyboard, so the footer and the
// ? overlay describe the keys that actually work.
func (v *chatsView) bindingContext() bindingContext {
	if v.create != nil {
		return ctxNewChat
	}
	if v.archived {
		return ctxArchivedChats
	}
	return ctxChats
}

// update handles the message and then re-arms the in-progress indicator if
// any chat on the board is still running. One arming site, for the reason
// chatView.update gives.
func (v *chatsView) update(msg tea.Msg) (panel, tea.Cmd) {
	p, cmd := v.updateMsg(msg)
	return p, tea.Batch(cmd, v.armTick(), v.previewCmd())
}

// anyRunning reports whether the board has a chat worth animating.
//
// Only `running` counts. `awaiting_input` does not: by this board's own
// reading it is waiting on the human rather than working, and the header
// already badges it (issue #330 left it off its list of non-animating states,
// which is the omission this decides).
func (v *chatsView) anyRunning() bool {
	for i := range v.chats {
		if v.chats[i].State == "running" {
			return true
		}
	}
	return false
}

// armTick starts the tick loop if something is running and one is not already
// in flight. It stops by not re-arming; a stray tick is a no-op, the rule
// tea.Tick's un-cancellability forces.
func (v *chatsView) armTick() tea.Cmd {
	if v.ticking || !v.anyRunning() {
		return nil
	}
	v.ticking = true
	archived := v.archived
	return tea.Tick(SpinnerTick, func(t time.Time) tea.Msg {
		return chatsTickMsg{archived: archived, at: t}
	})
}

// addressed reports whether a broadcast message belongs to this board. Two
// chats boards are alive at once — the live one and the archived one (task
// 092) — and the root hands every background message to every view, so each
// takes only the messages stamped with its own mode. An untagged tick would be
// worse than an untagged fetch: both boards re-arm on every tick they see.
func (v *chatsView) addressed(msg tea.Msg) bool {
	switch m := msg.(type) {
	case chatsLoadedMsg:
		return m.archived == v.archived
	case chatsRefreshMsg:
		return m.archived == v.archived
	case chatsTickMsg:
		return m.archived == v.archived
	case deleteResultMsg:
		// Only a chat sweep is this board's, and only one this board sent: the
		// archived board's sweep, or the live board's force delete after a
		// stuck archive (task 153). A task sweep's outcome is the archived
		// tasks board's (#790).
		return m.chats && m.archived == v.archived
	default:
		return true
	}
}

func (v *chatsView) updateMsg(msg tea.Msg) (panel, tea.Cmd) {
	if !v.addressed(msg) {
		return v, nil
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		v.width, v.height, v.termW = msg.Width, msg.Height, msg.Width
		v.previewOn = msg.Width >= chatWorkspaceMinW
		return v, nil
	case chatPreviewDueMsg:
		return v, v.previewDue(msg.key)
	case chatPreviewMsg:
		v.applyPreview(msg)
		return v, nil
	case viewActivatedMsg:
		// The instance's own id: the archived board is this model too, and
		// it had never reloaded on its activation (#804 AR-12).
		if msg.id == v.viewID() {
			// A board that was off-screen through a burst of events opens on
			// what it last fetched; refetching on activation is what keeps
			// "off-screen" from meaning "stale".
			return v, v.loadCmd()
		}
		return v, nil
	case chatsRefreshMsg:
		v.refreshPending = false
		return v, v.loadCmd()
	case chatsLoadedMsg:
		v.applyLoaded(msg)
		return v, nil
	case chatsTickMsg:
		// Render-only: no fetch, and update's armTick decides whether there
		// is still anything to animate.
		v.ticking = false
		v.frame++
		return v, nil
	case newChatFieldsMsg:
		// The new-chat form's own fetch landing. The form is a layer over
		// this board rather than a view, so it has no `update` for anything
		// but keys: this is its only message entry point, and without this
		// case the projects the daemon listed are dropped and both pickers
		// stay empty for the life of the form (issue #279). A draft
		// discarded before its fetch landed must not be resurrected by it,
		// so a closed form drops the message rather than reopening.
		if v.create != nil {
			return v, v.create.applyFields(msg)
		}
		return v, nil
	case newChatBranchesMsg:
		// The branch listing landing, dropped by a closed form for the same
		// reason: a discarded draft must not be resurrected by its own fetch.
		if v.create != nil {
			v.create.applyBranches(msg)
		}
		return v, nil
	case chatArchivedMsg:
		return v, v.applyArchived(msg)
	case deleteResultMsg:
		v.status().result(msg.summary(), msg.bad())
		v.delPrompt = msg.forceOffer()
		return v, v.loadCmd()
	case chatCreatedMsg:
		return v, v.applyCreated(msg)
	case noteMsg:
		// A chat.* event is this board's reconciler tick. Task events are
		// none of its business and are dropped here, which is the same
		// separation in the other direction as the task board dropping
		// chat.* — one entity per board, both ways (decision row 29).
		return v, v.applyNote(msg)
	case tea.KeyPressMsg:
		return v.updateKey(msg)
	case tea.MouseWheelMsg:
		v.updateWheel(msg)
		return v, nil
	case tea.MouseClickMsg:
		v.updateClick(msg)
		return v, nil
	}
	return v, nil
}

// updateWheel is one wheel notch on the board (task 114 decision 5): the
// cursor moves one chat, the way a notch moves
// one task on the home board. The board is its one scrollable panel, so it is
// the focused one and PR S's rule needs no exception. A layer that owns the
// keyboard owns the wheel too (task 078 decision 3) — the new-chat form covers
// the board, and each confirmation asks about the chat under the cursor, which
// a stray notch would walk away from while the question still names it. An
// open filter does not: it narrows the
// rows the wheel walks, as it does on the home board. The wheel never turns an
// archived page, which is a fetch and stays on its keys.
func (v *chatsView) updateWheel(msg tea.MouseWheelMsg) {
	if v.create != nil || v.confirm != nil || v.delPrompt != nil {
		return
	}
	if msg.Button == tea.MouseWheelUp {
		v.moveCursor(-1)
	} else {
		v.moveCursor(1)
	}
}

// applyNote reloads when a chat event in the selected project says the board
// changed. The reload is debounced the way every other list's is: a turn
// writes a burst of chat.* events, and each one used to be its own fetch.
func (v *chatsView) applyNote(msg noteMsg) tea.Cmd {
	ev, ok := msg.note.(apiclient.EventNote)
	if !ok || !forProject(ev.Event, v.project.id) || !strings.HasPrefix(ev.Event.Type, "chat.") {
		return nil
	}
	return v.scheduleRefresh()
}

// scheduleRefresh opens a debounce window, or does nothing if one is open.
func (v *chatsView) scheduleRefresh() tea.Cmd {
	if v.refreshPending || v.client == nil {
		return nil
	}
	v.refreshPending = true
	archived := v.archived
	return tea.Tick(refreshDebounce, func(time.Time) tea.Msg {
		return chatsRefreshMsg{archived: archived}
	})
}

// loadCmd fetches the selected project's chats. With no project selected it
// fetches nothing (task 132.10): GET /v1/chats without project_id is every
// project's list, which is exactly what a scoped board must never show.
func (v *chatsView) loadCmd() tea.Cmd {
	client := v.client
	if client == nil {
		return nil
	}
	if v.project.id == 0 {
		v.chats, v.loading = nil, false
		v.cursor = 0
		return nil
	}
	opts := v.listOptions()
	archived := v.archived
	stamp := v.stamps.next(v.project.id)
	v.loading = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		chats, err := client.ListChats(ctx, opts)
		return chatsLoadedMsg{archived: archived, stamp: stamp, chats: chats, err: err}
	}
}

// listOptions is what the board asks GET /v1/chats for — a method for the
// reason board.listOptions is one. Both modes filter on the server (task
// 132.10): the archived board pages there, so only a server filter is right
// for it, and the live board has no global consumer to keep — a chat's
// attention is this board's alone (task 067), unlike the task board's live
// listing, which feeds the attention badge (task 132 decision 17).
func (v *chatsView) listOptions() apiclient.ListChatsOptions {
	opts := apiclient.ListChatsOptions{Archived: v.scope, ProjectID: v.project.id}
	if v.archived {
		// Paged and date-bounded, the task board's archived mode exactly. The
		// daemon measures the bounds over `updated_at`, which for a terminal
		// chat is when it ended (task 074 decision 6).
		opts.Limit = archivedPageSize
		opts.Offset = v.page * archivedPageSize
		opts.ArchivedSince = v.activeWindow().since(v.now())
	}
	return opts
}

func (v *chatsView) applyLoaded(msg chatsLoadedMsg) {
	if !v.stamps.accepts(msg.stamp) {
		return // an older load landing late, or one for the previous project
	}
	v.stamps.apply(msg.stamp)
	v.noteLoad(msg.err)
	v.loading = false
	if msg.err != nil {
		v.loadErr = errString(msg.err)
		return
	}
	v.loadErr = ""
	v.loaded = true
	v.lastLoad = v.now()
	sortChats(msg.chats)
	v.chats = msg.chats
	v.restoreSelection()
}

func (v *chatsView) applyArchived(msg chatArchivedMsg) tea.Cmd {
	if msg.err != nil {
		// A dirty worktree is a refusal to re-offer with the force, not an
		// error to swallow: the same shape the task board's archive takes.
		if isChatWorktreeDirty(msg.err) {
			v.confirm = &archivePrompt{
				id: msg.id, force: true,
				text: fmt.Sprintf("worktree has local changes — archive anyway and lose them%s? (y/n)",
					queueDiscardNote(v.chatByID(msg.id))),
			}
			return nil
		}
		if isStuckArchive(apiclient.ActionArchive, msg.err) {
			// An archive no retry fixes (task 153): offer the way out
			// rather than leaving the chat on the board for good.
			v.delPrompt = &rowDeletePrompt{
				ids: []int64{msg.id}, chats: true, force: true,
				cause: "archive failed: " + actionErrString(msg.err),
			}
			return nil
		}
		v.status().result(errString(msg.err), true)
		return nil
	}
	v.status().result("chat archived", false)
	return v.loadCmd()
}

func (v *chatsView) applyCreated(msg chatCreatedMsg) tea.Cmd {
	if msg.err != nil {
		if v.create != nil {
			v.create.applyFailure(msg.err)
		}
		return nil
	}
	v.create = nil
	v.selectedID = msg.chat.ID
	// Straight into the workspace: the human asked for a conversation, and
	// landing them on the board to press enter on the row they just made
	// would be a step for nothing. A first message the daemon refused goes
	// back into the composer with the reason (task 161 decision 5).
	open := openChatMsg{id: msg.chat.ID, projectID: msg.chat.ProjectID}
	open.draft, open.note = unsentFirstMessage(msg.chat, msg.message)
	return tea.Batch(v.loadCmd(), func() tea.Msg { return open })
}

// rows is the board as it is currently laid out.
func (v *chatsView) rows() []chatRow {
	return chatRows(filterChats(v.chats, v.filter.Value()))
}

func (v *chatsView) current() (apiclient.Chat, bool) {
	rows := v.rows()
	if v.cursor < 0 || v.cursor >= len(rows) {
		return apiclient.Chat{}, false
	}
	return *rows[v.cursor].chat, true
}

// chatByID is the loaded chat with this id, nil when the board has none.
func (v *chatsView) chatByID(id int64) *apiclient.Chat {
	for i := range v.chats {
		if v.chats[i].ID == id {
			return &v.chats[i]
		}
	}
	return nil
}

func (v *chatsView) restoreSelection() {
	rows := v.rows()
	if v.selectedID != 0 {
		for i, r := range rows {
			if r.chat != nil && r.chat.ID == v.selectedID {
				v.cursor = i
				return
			}
		}
	}
	v.cursor = min(v.cursor, max(len(rows)-1, 0))
	v.moveCursor(0)
}

// moveCursor walks by delta, clamped to the board. delta 0 re-clamps, which
// is what a re-layout needs after a reload or a filter.
func (v *chatsView) moveCursor(delta int) {
	rows := v.rows()
	if len(rows) == 0 {
		v.cursor = 0
		return
	}
	v.cursor = min(max(v.cursor+delta, 0), len(rows)-1)
	v.rememberSelection()
}

// pageRows is how far pgup/pgdown move: the rows the board has room for
// under its header, heading and footer, and at least one.
func (v *chatsView) pageRows() int {
	return max(v.height-6, 1)
}

func (v *chatsView) rememberSelection() {
	if c, ok := v.current(); ok {
		v.selectedID = c.ID
	}
}

// isChatWorktreeDirty reports the 409 an archive gets when the chat's
// worktree has local changes (§10). It is the same refusal a task's archive
// takes, read off the same `reason` detail — the block-reason vocabulary is
// shared, so the client reads one name here too.
func isChatWorktreeDirty(err error) bool {
	var apiErr *apiclient.Error
	return errors.As(err, &apiErr) && apiErr.Details["reason"] == "worktree_dirty"
}

// updateKey is the chats board's keyboard. The layers answer in order: the
// new-chat form, the confirmation, the filter, then the board itself.
func (v *chatsView) updateKey(msg tea.KeyPressMsg) (panel, tea.Cmd) {
	if v.create != nil {
		cmd, done := v.create.update(msg, v.client)
		if done {
			v.create = nil
		}
		return v, cmd
	}
	if v.confirm != nil {
		return v, v.updateConfirm(msg)
	}
	// The delete confirmation owns the keyboard until it is answered.
	if v.delPrompt != nil {
		return v, v.answerDelete(msg.String())
	}
	if v.filtering {
		return v, v.updateFilter(msg)
	}
	if v.archived {
		switch msg.String() {
		case "tab":
			return v, func() tea.Msg { return selectViewMsg{id: viewArchived} }
		case opKey(keymap.Delete):
			v.askDelete()
			return v, nil
		case opKey(keymap.Scope):
			// The date window, not the live board's scope cycle: `s` means
			// "cycle what this list is showing" on both, and on an archived
			// board the thing to cycle is the window (task 093).
			v.cycleWindow()
			return v, v.loadCmd()
		case ">":
			if v.nextPage(len(v.chats)) {
				return v, v.loadCmd()
			}
			return v, nil
		case "<":
			if v.prevPage() {
				return v, v.loadCmd()
			}
			return v, nil
		case opKey(keymap.Archive), opKey(keymap.New):
			// Archive and new chat have no meaning here: the rows are already
			// terminal and this board makes nothing. Swallowed rather than
			// left to fall through to the live board's handler below — where
			// `s` now lands on the window above rather than on the scope
			// cycle, which is what the screen already is.
			return v, nil
		}
	}
	// The chat switch (task 165), on the live board only: the archived one
	// lists ended chats, which the switch never lands on.
	if sw, ok := chatSwitchFor(msg.String()); ok && !v.archived {
		return v, v.switchChat(sw)
	}
	switch msg.String() {
	// The board's fixed aliases for next_chat and prev_chat (task 165). No
	// text field has the keyboard here, so the brackets are free; they are
	// fixed keys rather than the ops' own because in a chat they are text.
	case "]":
		if !v.archived {
			return v, v.switchChat(chatSwitch{step: 1})
		}
	case "[":
		if !v.archived {
			return v, v.switchChat(chatSwitch{step: -1})
		}
	case "esc":
		if v.filter.Value() != "" {
			v.filter.SetValue("")
			v.restoreSelection()
			return v, nil
		}
		if v.tabRoot {
			// A main tab is not left by esc (task 136.2), the issues
			// list's rule.
			return v, nil
		}
		return v, backToTab
	case "up", "k":
		v.moveCursor(-1)
	case "down", "j":
		v.moveCursor(1)
	// The fixed list-and-pane keys (#804 AR-7), on the live board and the
	// archived one alike: moveCursor clamps, so a whole board's travel is
	// enough to reach either end.
	case "home":
		v.moveCursor(-len(v.chats))
	case "end":
		v.moveCursor(len(v.chats))
	case "pgup":
		v.moveCursor(-v.pageRows())
	case "pgdown":
		v.moveCursor(v.pageRows())
	case opKey(keymap.Filter):
		v.filtering = true
		v.filter.Focus()
		return v, nil
	case opKey(keymap.ExportChat):
		// Every state exports, archived and handed off included (task 159),
		// so this is the one row key the archived board shares unchanged.
		if c, ok := v.current(); ok {
			return v, openChatExportCmd(c.ID, c.Title)
		}
	case opKey(keymap.OpenRow):
		if c, ok := v.current(); ok {
			// The board says which board it is, so a chat opened from the
			// archive returns to the archive (#932).
			id, pid, back := c.ID, c.ProjectID, v.viewID()
			return v, func() tea.Msg { return openChatMsg{id: id, projectID: pid, back: back} }
		}
	case opKey(keymap.New):
		// A chat needs a project, and the form offers no way to register
		// one: opening it on an installation that has none is a dead end
		// whose only exit is `esc` (issue #279). A selection of 0 is "no
		// project registered" only once a listing has said so; before that
		// the selection is still resolving (review F9).
		if v.project.id == 0 {
			if v.noProjects {
				v.status().note("register a project first — the project overview adds one", true)
			} else {
				v.status().note("no project is selected yet — try again once the header names one", true)
			}
			return v, nil
		}
		// Seeded with the selected project, not the cursor's (task 132.10):
		// every row on the board is in it.
		v.create = newNewChatForm(v.client, v.project.id)
		return v, v.create.init()
	case opKey(keymap.Rename):
		// A rename is legal in every state (task 161 decision 4), so the
		// archived board offers it too. The prompt is the root's.
		if c, ok := v.current(); ok {
			id, title := c.ID, c.Title
			return v, func() tea.Msg { return openChatRenameMsg{id: id, title: title} }
		}
	case opKey(keymap.Archive):
		if c, ok := v.current(); ok {
			// A chat opened on a task works in the task's worktree, which
			// the task owns: the daemon refuses its archive (task 119), and
			// closing it is how it ends.
			if c.LinkedTaskID != nil {
				v.status().note(linkedChatDecline(c), true)
				return v, nil
			}
			// A terminal chat has nothing left to archive and no worktree to
			// remove, so the prompt would ask a human to confirm removing
			// something that is already gone — or, for a handed-off chat, one
			// the task owns now (§5.5). The daemon refuses it too (409); this
			// is what stops the question being asked at all (issue #298).
			if chatstate.Terminal(chatstate.State(c.State)) {
				v.status().note(chatArchiveDecline(c.State), true)
				return v, nil
			}
			v.confirm = &archivePrompt{
				id: c.ID, title: c.Title,
				// The title is cut: a long one pushed `(y/n)` off the line,
				// and the answer keys are the part a reader needs (#801 F2).
				text: fmt.Sprintf("archive %q and remove its worktree%s? (y/n)",
					ansi.Truncate(c.Title, archivePromptTitleWidth, "…"), queueDiscardNote(&c)),
			}
		}
	case opKey(keymap.Scope):
		v.cycleScope()
		return v, v.loadCmd()
	case opKey(keymap.ChatSearch):
		if !v.archived {
			return v, func() tea.Msg { return selectViewMsg{id: viewChatSearch} }
		}
	case opKey(keymap.Refresh):
		v.forgetPreviews()
		return v, v.loadCmd()
	}
	return v, nil
}

// askDelete opens the confirmation over the chat under the cursor. The chats
// board has no bulk selection, so it is always one row — which is also why the
// prompt names the chat rather than a count.
func (v *chatsView) askDelete() {
	c, ok := v.current()
	if !ok {
		return
	}
	if chatstate.State(c.State) == chatstate.HandedOff {
		// The daemon refuses this too (409). Saying so here is what stops the
		// question being asked at all — the same shape `a` takes above.
		v.status().note("this chat was handed off to a task, which owns its worktree and branch; delete that task", true)
		return
	}
	v.delPrompt = &rowDeletePrompt{ids: []int64{c.ID}, chats: true}
}

// answerDelete resolves the confirmation. Anything that is not one of the
// three answers is ignored rather than dismissing it: a permanent delete must
// not be cancelled *or* confirmed by a stray key.
func (v *chatsView) answerDelete(key string) tea.Cmd {
	p := v.delPrompt
	// `b` is this question's third answer; yes and no are the shared rule's
	// (#1162).
	yes, no := confirmAnswer(key)
	switch {
	case key == "b":
		if p.force {
			return nil // a force delete never deletes a branch (task 153)
		}
		v.delPrompt = nil
		v.status().result("deleting…", false)
		return dispatchDelete(v.client, p.ids, deleteAsk{chats: true, archived: v.archived, branch: true})
	case yes:
		v.delPrompt = nil
		v.status().result("deleting…", false)
		return dispatchDelete(v.client, p.ids, deleteAsk{chats: true, archived: v.archived, force: p.force})
	case no:
		v.delPrompt = nil
	}
	return nil
}

// chatScopes is the cycle `s` walks (issue #298): the default listing, then
// the terminal chats it hides, then both. It is the pull-request board's `s`
// for a different entity (task 064 decision 9), and it is the way back that
// makes hiding terminal chats safe at all — an archived chat's transcript is
// still worth reading.
var chatScopes = []apiclient.ArchivedScope{
	apiclient.ArchivedExclude, apiclient.ArchivedOnly, apiclient.ArchivedAll,
}

// chatScopeLabel names a listing as the header and the note read it. The wire
// parameter is spelled `archived` for parity with tasks, but it covers
// `handed_off` (§5.5, task 074 decision 5) and `closed` (task 119) too, so the
// human-readable form names all three rather than repeating the parameter's
// name.
func chatScopeLabel(s apiclient.ArchivedScope) string {
	switch s {
	case apiclient.ArchivedOnly:
		return "archived, handed-off and closed chats"
	case apiclient.ArchivedAll:
		// Short, because the header carries it beside the count, the
		// waiting badge and `updated hh:mm:ss`, and a longer label pushed
		// the stamp off an 80-column header (#801 F11).
		return "all chats"
	default:
		return "live chats"
	}
}

func (v *chatsView) cycleScope() {
	for i, sc := range chatScopes {
		if sc == v.scope {
			v.scope = chatScopes[(i+1)%len(chatScopes)]
			v.status().result("listing "+chatScopeLabel(v.scope)+"…", false)
			return
		}
	}
	v.scope = chatScopes[0]
}

// chatArchiveDecline is the board's half of the refusal the daemon would send
// back. It names the state, for the reason the API's does: a chat that is
// already archived and one that was handed off are refused for two different
// reasons, and neither of them is a live turn.
func chatArchiveDecline(state string) string {
	if state == string(chatstate.HandedOff) {
		return "this chat was handed off to a task, which owns its worktree now"
	}
	return "this chat is already " + state
}

// liveBindings drops `A` while the cursor is on a chat opened on a task (task
// 119): the key only declines there, and the footer should not offer it. The
// archived board offers `<`/`>` only where a page lies that way (#804 AR-11).
func (v *chatsView) liveBindings(rows []binding) []binding {
	if v.archived {
		return v.pageBindings(rows, ctxArchivedChats, len(v.chats))
	}
	c, ok := v.current()
	if !ok || c.LinkedTaskID == nil {
		return rows
	}
	out := make([]binding, 0, len(rows))
	for _, b := range rows {
		if b.context != ctxChats || b.key != "A" {
			out = append(out, b)
		}
	}
	return out
}

// updateConfirm answers the archive question by the shared rule (#1162): a
// key that is neither yes nor no leaves it up.
func (v *chatsView) updateConfirm(msg tea.KeyPressMsg) tea.Cmd {
	yes, no := confirmAnswer(msg.String())
	switch {
	case yes:
		p := *v.confirm
		v.confirm = nil
		return v.archiveCmd(p.id, p.force)
	case no:
		v.confirm = nil
	}
	return nil
}

func (v *chatsView) updateFilter(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "enter":
		v.filtering = false
		v.filter.Blur()
		v.restoreSelection()
		return nil
	case "esc":
		v.filtering = false
		v.filter.Blur()
		v.filter.SetValue("")
		v.restoreSelection()
		return nil
	}
	var cmd tea.Cmd
	v.filter, cmd = v.filter.Update(msg)
	v.restoreSelection()
	return cmd
}

func (v *chatsView) archiveCmd(id int64, force bool) tea.Cmd {
	client := v.client
	if client == nil {
		v.status().result("not connected", true)
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		defer cancel()
		_, err := client.ArchiveChat(ctx, id, force)
		return chatArchivedMsg{id: id, err: err}
	}
}

func (v *chatsView) setTabRoot(on bool) { v.tabRoot = on }

// emptyChatsText says why the list is empty and which key changes that
// (#1082): a filter that matches nothing, a scope with nothing in it, and an
// archive — where n starts nothing — are not "no chats yet".
func (v *chatsView) emptyChatsText() string {
	switch {
	case strings.TrimSpace(v.filter.Value()) != "" && len(v.chats) > 0:
		return fmt.Sprintf("No chat matches %q — esc clears the filter.", strings.TrimSpace(v.filter.Value()))
	case v.archived:
		w := v.activeWindow()
		if w.days == 0 {
			return "No archived, handed-off or closed chats."
		}
		line := "No chats ended in the " + w.label + "."
		if key := opKey(keymap.Scope); key != "" {
			line += " " + key + " widens the window."
		}
		return line
	case v.scope == apiclient.ArchivedOnly:
		line := "No archived, handed-off or closed chats."
		if key := opKey(keymap.Scope); key != "" {
			line += " " + key + " lists the others."
		}
		return line
	}
	return "No chats yet. Press " + opName(keymap.New) + " to start one."
}
