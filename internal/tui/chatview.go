package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/chatstate"
	"github.com/lezli01/vincent/internal/clipimage"
	"github.com/lezli01/vincent/internal/keymap"
	"github.com/lezli01/vincent/internal/reasons"
)

// The chat workspace (§15, task 067, closing task 063.2): turn history above,
// a live tail of the running turn, a composer below.
//
// It is taskview.go's structural sibling and none of its code: a task
// workspace is a timeline of steps with a diff pane and a §6 action bar, and
// a chat has one turn at a time, no diff to review mid-conversation and three
// actions. What the two do share is the §7.4 answer popup, which is reused
// rather than forked — the request is the same request.

// chatComposerPlaceholder is the composer's hint on an idle chat.
const chatComposerPlaceholder = "message… (enter sends, ctrl+j or shift+enter for a newline)"

// Chat workspace messages.
type (
	// chatLoadedMsg is the chat and its whole conversation.
	chatLoadedMsg struct {
		id    int64
		chat  *apiclient.Chat
		turns []apiclient.ChatTurn
		// queue is the chat's queued messages (task 156), fetched only
		// when the chat says it has some or a pause.
		queue *apiclient.ChatQueue
		err   error
		// seq orders loads of one view; 0 is always applied.
		seq uint64
	}
	// chatTranscriptMsg is one finished turn's rendered record, or the live
	// turn's records plus the offset the live tail resumes at.
	chatTranscriptMsg struct {
		chatID  int64
		seq     int
		records []apiclient.TranscriptRecord
		// next is the X-Next-Offset the fetch reported. Chunks at or before
		// it are already in records; that is the whole seam (§13.3).
		next int64
		err  error
	}
	// chatSentMsg reports POST /v1/chats/{id}/send.
	chatSentMsg struct {
		chatID int64
		// sent is the trimmed draft the request carried, so acceptance
		// takes that out of the composer and nothing typed since (review F8).
		sent   string
		result *apiclient.ChatSend
		err    error
	}
	// chatAnsweredMsg reports POST /v1/chats/{id}/answer.
	chatAnsweredMsg struct {
		chatID int64
		err    error
	}
	// chatCanceledMsg reports POST /v1/chats/{id}/cancel.
	chatCanceledMsg struct {
		// what is the status line once the daemon has stopped it.
		what   string
		chatID int64
		err    error
	}
	// chatClosedMsg reports POST /v1/chats/{id}/close (task 119).
	chatClosedMsg struct {
		chatID int64
		chat   *apiclient.Chat
		err    error
	}
	// chatSkillsMsg is GET /v1/chats/{id}/skills for the composer's skill
	// list (task 124.13). A result for another chat, or one that arrived
	// after the list was hidden, updates nothing: the probe is not
	// loopback-fast, so a late answer is the ordinary case (decision 76).
	chatSkillsMsg struct {
		chatID int64
		skills *apiclient.ChatSkills
		err    error
	}
	// chatFilesMsg is GET /v1/chats/{id}/files for the composer's `@` picker
	// (task 126.11). It carries the draft token the fetch was fired for, so
	// a failure can be remembered against it rather than re-fired on the
	// next keystroke (task 126 decision 50).
	chatFilesMsg struct {
		chatID int64
		token  string
		files  *apiclient.ChatFiles
		err    error
	}
	// chatTickMsg advances the in-progress indicator's frame (task 089). It
	// asks the daemon nothing: the footer redraws, the body does not.
	chatTickMsg time.Time
)

// chatView is the workspace.
type chatView struct {
	// streamUp is the chat's event stream having connected since the open;
	// its first connect re-reads the chat (see applyChatNote).
	streamUp bool
	// projectScope is the root's selected project (task 132.2), stored for
	// the item that scopes this view to it.
	projectScope

	client *apiclient.Client
	now    func() time.Time
	// exec hands the terminal to $EDITOR for the composer's ctrl+g and the
	// conversation's alt+v (task 163), injected so tests need no terminal.
	exec execFunc

	chatID int64
	chat   *apiclient.Chat
	// loadSeq stamps outgoing loads and appliedSeq is the newest one
	// installed, as the task detail's are: every chat event starts a load,
	// and a slower, older one landing after a newer one would put back a
	// turn as still running after it finished.
	loadSeq    uint64
	appliedSeq uint64
	// turns is the conversation as drawn and allTurns every turn the
	// daemon served (task 167 decision 9): a rewound turn is in allTurns
	// always — its cost still counts — and in turns only while showRewound
	// is on. rewind is the turn picker, nil when closed.
	turns       []apiclient.ChatTurn
	allTurns    []apiclient.ChatTurn
	showRewound bool
	rewind      *chatRewindPicker
	// queue is the chat's queued messages and pause (task 156), nil when it
	// has none; editingQueued is the queued message `↑` put in the
	// composer, 0 when the composer holds a new message.
	queue         *apiclient.ChatQueue
	editingQueued int64
	// draft is the composer's link to the chat's stored draft and stash,
	// recall the `↑`/`↓` walk through earlier prompts, and history the
	// alt+h picker (task 164).
	draft   chatDraftState
	recall  chatRecall
	history chatHistoryPicker
	// back is where esc lands: the view that opened the chat
	// (openChatMsg.back, #932), or the chats board when it is zero. A
	// project switch never reads it — switchFallback sends the workspace to
	// the chats board — and every open sets it afresh.
	back viewID
	// side is the live chats board, whose list the workspace draws beside the
	// conversation, and termW the terminal's width, which v.width stops being
	// once the conversation is drawn in a pane (chatworkspace.go).
	side  *chatsView
	termW int
	// builtMinute is the minute the body's turn ages were drawn in.
	builtMinute time.Time

	// turnRecords is each turn's normalized records, keyed by seq: the
	// running turn's live tail and every finished turn whose transcript has
	// been fetched (task 071 decision 6). They are the same records the task
	// workspace's output pane holds, and go through the same renderer.
	turnRecords map[int][]apiclient.TranscriptRecord
	// fetched marks a turn whose transcript fetch has been issued, so a
	// scroll that lingers does not re-ask for the same turn every frame.
	fetched map[int]bool
	// truncated marks records dropped to the maxRecords cap. A long
	// conversation is bounded the way the output pane is; the transcripts on
	// disk stay whole.
	truncated bool

	// liveFrom is the offset past which the stream's chunks are new for
	// liveTurn. Together they are the catch-up seam: fetch, then keep every
	// chunk whose offset is past liveFrom. Without it a reconnect
	// double-prints the tail.
	liveFrom int64
	liveTurn int64

	// level is the session's one verbosity level, shared with the task
	// workspace's output pane (decision 3).
	level *levelHolder
	// raw is the session's rendered/raw choice, shared with the task
	// workspace's output pane (task 076 decision 2).
	raw *rawHolder
	// links is the session's `tui.hyperlinks`, shared with the task
	// workspace's output pane (task 111), and builtLinks is the value the
	// body was last built with: the setting arrives from the daemon rather
	// than from a key here, so a change is noticed at render time.
	links      *hyperlinkHolder
	builtLinks bool
	// builtLevel is the level the body was last built with, noticed at
	// render time for builtLinks' reason: `tui.output.level` arrives from
	// the daemon rather than from a key here (task 129.11).
	builtLevel outputLevel

	// vp scrolls the conversation; following means it is showing the end,
	// which a manual scroll drops and alt+shift+g re-arms (decision 5, task 163).
	vp        viewport.Model
	following bool
	bodyDirty bool
	// turnSeqs is the client-assigned identity of each record in
	// turnRecords, keyed the same way and pruned with it, and stamp is where
	// they come from (#291). anchors is the last build's per-line
	// provenance, which is what a paused conversation restores from, and
	// mdcache memoizes the rendered documents.
	stamp    seqStamp
	turnSeqs map[int][]int64
	anchors  []lineAnchor
	mdcache  mdCache
	// turnAt is each turn's first body line, rebuilt on every render. It is
	// what makes "which turns are on screen" answerable, and so what drives
	// the lazy transcript fetch.
	turnAt map[int]int
	// landSeq is the turn an open from the search lands on (task 158): each
	// render pins that turn's heading to the top of the window, out of
	// follow mode, until the reader scrolls or types. 0 is none.
	landSeq    int
	builtWidth int

	composer textarea.Model
	form     *answerForm
	// formAway is the §7.4 popup esc put away (issue #801 F7): the question
	// is still the chat's, and alt+a brings it back with what was picked.
	// A note under the conversation says so for as long as it is away.
	formAway *answerForm
	// sending is a send in flight. The draft stays in the composer until the
	// daemon takes the turn (#790), so this is what stops a second enter
	// sending it twice meanwhile.
	sending bool
	// resending is the Seq of the failed turn alt+l last resent, until the
	// reload shows a newer turn or the send is refused (#1149): the send
	// lands before the reload does, and in between the failed turn is
	// still the newest, so a second alt+l would send its prompt twice.
	resending int

	// blurred is the terminal having lost focus, from the FocusMsg/BlurMsg
	// the root broadcasts (task 165). The zero value is focused, which is
	// also what a terminal that never reports focus is taken to be. A turn
	// that finishes while blurred leaves the chat unread.
	blurred bool

	// stream is the per-chat SSE subscription's cancel, held so opening a
	// second chat does not leave the first one's stream running.
	streamStop context.CancelFunc

	// ticking guards the in-progress indicator's tick loop, and frame is the
	// glyph it is on (task 089). Unlike board.go's b.ticking this one is
	// *cleared*, and the divergence is deliberate rather than an oversight to
	// unify later: the task board always has an elapsed column to advance, so
	// arming once and ticking forever is right there, while a chat with no
	// running turn has nothing moving and must arm no tick at all (issue
	// #330's own acceptance criterion).
	ticking bool
	frame   int

	// statusPoster is where the chat's results and notes go (#1164);
	// questions and the chat's own hints stay on its note line.
	statusPoster
	loadErr string

	// closing is the close confirmation on screen (task 119). It owns the
	// keyboard until it is answered (#1162): `y` closes, `n` or esc keeps
	// the chat open, and any other key is ignored, so a draft is never
	// typed into by the answer.
	closing bool
	// compacting is the compact confirmation on screen (task 157): like
	// closing, it owns the next key. compactCmds is each adapter's compact
	// command from GET /v1/agents, by name; an adapter without one is absent.
	compacting  bool
	compactCmds map[string]string
	// raising is the full-auto confirmation on screen (task 162 decision
	// 4), owning the next key as compacting does; picker is the alt+p
	// model-and-effort list; agents is GET /v1/agents by name, which the
	// picker is sourced from.
	raising bool
	// clearingQueue is the alt+c confirmation on screen (#1162): clearing
	// deletes every queued message unsent, which nothing brings back, so it
	// asks first and owns the keyboard as compacting does.
	clearingQueue bool
	// clampTask is the restricted task a linked chat's raise was refused
	// for (task 162 decision 3), once the daemon has said so; shift+tab then
	// says why instead of asking (review F3). Zero is "not known".
	clampTask int64
	picker    *chatSettingsPicker
	agents    map[string]apiclient.Agent
	// compare is the compare this chat is a side of (task 171), read once
	// per chat after its first load; compareAsked is the chat it was asked
	// for, so a reload does not ask again.
	compare      *apiclient.ChatCompare
	compareAsked int64

	// skills is the composer's skill list (task 124.13), in either of its
	// two modes: browse, which owns the keyboard and makes `esc` a real
	// layer here, and inline (task 124.14), which the draft's own sigil
	// token opens and which leaves the keyboard to the composer.
	skills chatSkillList
	// files is the composer's `@` file picker (task 126.11), the second list
	// drawn on the chatInlineList core. It and the skills list are mutually
	// exclusive by construction — both read the one token under the cursor
	// and each requires its own first rune — and syncInlineFiles keeps the
	// one case where they could collide out of reach.
	files chatFileList

	// Task 160: convFocus is the conversation holding the keyboard, cursor
	// its line cursor, search the search line and its matches, expanded
	// the per-chat set of calls drawn at verbose (in memory, for the
	// session, surviving a chat switch), lines the last built body,
	// newLines the `↓ N new` count and grew a content change since the last
	// build, and convHit where the conversation was drawn.
	convFocus bool
	cursor    int
	search    chatSearchState
	expanded  map[int64]map[chatCallKey]bool
	lines     []string
	newLines  int
	grew      bool
	convHit   chatConvHit
	// sel is the selection being dragged over the conversation, or the last
	// one made (task 173).
	sel textSel
	// quick is the alt+y walk over the conversation's code blocks.
	quick quickCopy

	// diff is the chat's diff pane (task 169, chatdiff.go): while it is
	// open it is drawn where the conversation is and holds the keyboard.
	diff chatDiffState

	// work is what the live turn is executing and the details of one of its
	// calls (task 175, chatwork.go).
	work chatWorkState

	// shell is the shell passthrough (task 170, chatshell.go): the prompt,
	// the chat's runs and their output, drawn as cards in the conversation.
	shell chatShellState
	// vim is the composer's modal layer (task 170, chatvim.go), consulted
	// only while `tui.chat.vim` is on.
	vim *chatVim

	width, height int
}

func newChatView(level *levelHolder, raw *rawHolder, links *hyperlinkHolder) *chatView {
	ta := textarea.New()
	ta.Placeholder = chatComposerPlaceholder
	// enter sends — updateKey takes it before the composer sees it — so the
	// textarea's newline moves to the keys issue #500 names. Rebound here
	// rather than matched in updateKey and handed to InsertString, because
	// the textarea's own newline replaces a selection and scrolls the cursor
	// into view, and InsertString does neither. ctrl+j leads the placeholder
	// because a legacy terminal can always send it: there shift+enter arrives
	// as a bare CR, which is enter, which sends.
	ta.KeyMap.InsertNewline.SetKeys("ctrl+j", "shift+enter", "alt+enter")
	ta.SetHeight(3)
	return &chatView{
		now:         time.Now,
		exec:        tea.ExecProcess,
		composer:    ta,
		level:       level,
		raw:         raw,
		links:       links,
		vp:          viewport.New(),
		following:   true,
		turnRecords: map[int][]apiclient.TranscriptRecord{},
		turnSeqs:    map[int][]int64{},
		fetched:     map[int]bool{},
		recall:      chatRecall{idx: -1},
		diff:        chatDiffState{pane: newDiffPane()},
		vim:         newChatVim(),
	}
}

func (v *chatView) title() string {
	if v.chat != nil {
		return "Chat: " + v.chat.Title
	}
	return "Chat"
}

func (v *chatView) setClient(c *apiclient.Client) tea.Cmd {
	v.client = c
	if v.chatID == 0 {
		return nil
	}
	return v.open(v.chatID)
}

// capturesInput is true whenever the composer has the keyboard, which is
// almost always: this screen is a text field with a conversation above it, so
// the single-key global bindings must not fire while someone types "q".
//
// The one exception is the conversation focus (task 160 decision 1): with no
// search line open, its keys are single letters that are not typed anywhere.
func (v *chatView) capturesInput() bool {
	if v.form != nil {
		return v.form.capturing()
	}
	if v.shell.prompt {
		return true
	}
	if v.diff.open {
		// The diff's keys are single letters typed nowhere (task 169
		// decision 3), exactly as the conversation focus's are — but for its
		// search line while it is typed (#1163).
		return v.diff.pane.find.typing
	}
	if v.work.focus || v.work.call.open {
		return false // single letters, as the conversation focus's are
	}
	if v.convFocus {
		return v.search.typing
	}
	return v.composer.Focused()
}

func (v *chatView) paste(text string) tea.Cmd {
	if v.form != nil {
		return v.form.paste(text)
	}
	if v.shell.prompt {
		v.pasteShell(text)
		return nil
	}
	if path, ok := clipimage.ImagePath(text); ok && v.takesImagePaste() && v.imagesRefused() == "" {
		// A dropped image file pastes as its path: the image goes up and
		// its chip goes in instead (task 170). For an agent that takes no
		// images the path stays text — claude, say, can read the file by
		// path itself, which is what a dropped file always gave it.
		return v.pasteImagePathCmd(path, text)
	}
	return v.pasteText(text)
}

// pasteText is a paste into the composer as text.
func (v *chatView) pasteText(text string) tea.Cmd {
	if v.ended() {
		v.status().note(endedChatNote(v.chat), false)
		return nil
	}
	var cmd tea.Cmd
	before := v.composer.Value()
	v.composer, cmd = v.composer.Update(tea.PasteMsg{Content: text})
	cmd = tea.Batch(cmd, v.draftEdited(before))
	// A pasted `/co` or `@src` opens the inline list exactly as a typed one
	// does: the list is derived from the draft, not from the keys that made it.
	return tea.Batch(cmd, v.syncInline())
}

// syncInline re-derives both inline lists from the draft — except in vim's
// normal mode, where nothing is being typed and the lists open in insert
// mode only (task 170).
func (v *chatView) syncInline() tea.Cmd {
	if v.vimNormal() {
		v.hideInline("")
		v.hideFiles()
		return nil
	}
	return tea.Batch(v.syncInlineSkills(), v.syncInlineFiles())
}

// vimNormal reports the composer's vim layer on and in normal mode.
func (v *chatView) vimNormal() bool {
	return chatVimEnabled() && v.vim != nil && v.vim.mode() == vimNormal
}

// resetVim returns the layer to insert mode with nothing pending: the
// composer was emptied or refilled from outside it.
func (v *chatView) resetVim() {
	if v.vim != nil {
		v.vim.reset()
	}
}

// updateVimKey offers a composer key to the vim layer (task 170) and
// reports whether it took it. A normal-mode edit is a draft edit like any
// other, so the draft (task 164) is saved from it the same way.
func (v *chatView) updateVimKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if !chatVimEnabled() || v.vim == nil {
		return nil, false
	}
	before := v.composer.Value()
	handled, cmd := v.vim.update(&v.composer, msg)
	if !handled {
		return nil, false
	}
	if v.vim.mode() == vimNormal {
		v.hideInline("")
		v.hideFiles()
	}
	return tea.Batch(cmd, v.draftEdited(before), v.syncInline()), true
}

func (v *chatView) bindingContext() bindingContext {
	switch {
	case v.form != nil:
		return ctxForm
	case v.shell.prompt:
		return ctxChatShell
	case v.work.call.open:
		return ctxChatCall
	case v.work.focus:
		return ctxChatWork
	case v.diff.open && v.diff.rejectAsk == nil && v.diff.pane.find.active():
		// The task Diff's search layer (#1163), with its keys.
		return ctxPaneFind
	case v.diff.open:
		return ctxChatDiff
	case v.convFocus && v.search.typing:
		return ctxChatFind
	case v.convFocus:
		return ctxChatConversation
	case v.skills.open && v.skills.mode == skillModeInline:
		return ctxChatSkillsInline
	case v.skills.open:
		return ctxChatSkills
	case v.files.open:
		return ctxChatFiles
	}
	return ctxChat
}

// open points the workspace at a chat: it loads the conversation and
// subscribes to that chat's stream, dropping any previous subscription. It
// records the view (task 165) — opening a chat is looking at it.
func (v *chatView) open(id int64) tea.Cmd { return v.openAt(id, 0) }

// openAt opens chat id landed on turn seq (task 158); seq 0 is a plain open.
func (v *chatView) openAt(id int64, seq int) tea.Cmd {
	// The chat being left keeps what was typed in it (task 164): the flush
	// is its draft's, taken before anything below forgets it.
	leave := v.leaveDraft()
	v.resetDraft()
	if v.streamStop != nil {
		v.streamStop()
		v.streamStop = nil
	}
	v.chatID = id
	v.streamUp = false
	v.chat, v.turns, v.allTurns = nil, nil, nil
	v.showRewound, v.rewind = false, nil
	v.form, v.formAway = nil, nil
	v.resetRecords()
	v.loadErr = ""
	v.closing, v.sending, v.compacting = false, false, false
	v.resending = 0
	v.raising, v.picker, v.clampTask = false, nil, 0
	v.clearingQueue = false
	v.skills = chatSkillList{}
	v.files = chatFileList{}
	v.composer.SetValue("")
	v.composer.Focus()
	v.resetVim()
	v.resetShell()
	// The expanded set is kept per chat (task 160 decision 4); the focus,
	// the search and the marker are this visit's.
	v.convFocus, v.cursor, v.search = false, 0, chatSearchState{}
	v.newLines, v.grew = 0, false
	v.resetDiff()
	v.resetWork()
	v.landSeq = seq
	if seq > 0 {
		v.following = false
	}
	// The `changes` row is read alongside the open (task 169 decision 10).
	return tea.Batch(leave, v.loadCmd(), v.streamCmd(), v.loadAgentsCmd(), v.markViewedCmd(), v.diffStatCmd(), v.shellRunsCmd(), v.workCmd())
}

// landFetch asks for the landing turn's transcript, which the load's own
// fetch of the newest turns may not include: an old turn is the usual
// target of a search.
func (v *chatView) landFetch() tea.Cmd {
	if v.landSeq == 0 {
		return nil
	}
	for _, t := range v.turns {
		if t.Seq == v.landSeq {
			return v.fetchTurn(t)
		}
	}
	return nil
}

func (v *chatView) loadCmd() tea.Cmd {
	client, id := v.client, v.chatID
	if client == nil || id == 0 {
		return nil
	}
	v.loadSeq++
	seq := v.loadSeq
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		chat, turns, err := client.GetChat(ctx, id)
		var queue *apiclient.ChatQueue
		if err == nil && queueWanted(chat) {
			queue, err = client.ChatQueue(ctx, id)
		}
		return chatLoadedMsg{id: id, chat: chat, turns: turns, queue: queue, err: err, seq: seq}
	}
}

// streamCmd subscribes to GET /v1/chats/{id}/events and republishes every
// note as a tea.Msg. It is the per-task subscription's twin: durable events
// re-render the header and the turn list, live chunks extend the tail.
func (v *chatView) streamCmd() tea.Cmd {
	client, id := v.client, v.chatID
	if client == nil || id == 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.streamStop = cancel
	ch := client.StreamChat(ctx, id, apiclient.StreamOptions{})
	return func() tea.Msg {
		note, ok := <-ch
		if !ok {
			return nil
		}
		return chatNoteMsg{chatID: id, note: note, next: ch}
	}
}

// chatNoteMsg is one note off the per-chat stream, carrying the channel so
// the next read is scheduled without re-subscribing.
type chatNoteMsg struct {
	chatID int64
	note   apiclient.Note
	next   <-chan apiclient.Note
}

// readNext schedules the next read off an already-open subscription.
func readNextChatNote(id int64, ch <-chan apiclient.Note) tea.Cmd {
	return func() tea.Msg {
		note, ok := <-ch
		if !ok {
			return nil
		}
		return chatNoteMsg{chatID: id, note: note, next: ch}
	}
}

// update handles the message and then re-arms the in-progress indicator if a
// turn is still running. Arming in one place rather than at every site that
// can start or end a turn is what makes the guard hold: a send, a load, a
// stream note and a cancel all change whether something is running, and a
// missed site would leave the indicator either frozen or ticking forever.
func (v *chatView) update(msg tea.Msg) (panel, tea.Cmd) {
	p, cmd := v.updateMsg(msg)
	return p, tea.Batch(cmd, v.armTick())
}

// armTick starts the tick loop if a turn is running and one is not already in
// flight. It stops by not re-arming: tea.Tick cannot be cancelled (recorded in
// docs/history/v0-tasks.md and honoured by daemon.go's log poll), so the only
// way a ticker ends is that the tick which arrives after the turn finished
// finds nothing running and returns no command.
func (v *chatView) armTick() tea.Cmd {
	if v.ticking || v.runningTurn() == nil {
		return nil
	}
	v.ticking = true
	return tea.Tick(SpinnerTick, func(t time.Time) tea.Msg { return chatTickMsg(t) })
}

func (v *chatView) updateMsg(msg tea.Msg) (panel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		v.width, v.height, v.termW = msg.Width, msg.Height, msg.Width
		v.composer.SetWidth(chatComposerWidth(msg.Width))
		return v, nil
	case openChatMsg:
		v.back = msg.back
		v.sel.clear()
		cmd := v.open(msg.id)
		v.restoreDraft(msg.draft, msg.note)
		return v, cmd
	case viewActivatedMsg:
		if msg.id == viewChat && v.chatID != 0 {
			return v, tea.Batch(v.loadCmd(), v.shellRunsCmd(), v.workCmd(), v.callFetchCmd())
		}
		return v, nil
	case chatLoadedMsg:
		finished := v.applyLoaded(msg)
		var mark tea.Cmd
		if finished && !v.blurred {
			// A turn ended in front of the reader (task 165). Blurred, it
			// stays unread: the terminal is open, nobody is looking at it.
			mark = v.markViewedCmd()
		}
		var diff tea.Cmd
		if finished {
			// A turn ended: what it wrote is read once, here, and never per
			// event from the stream (task 169 decision 10).
			diff = v.turnEndedDiff()
		}
		return v, tea.Batch(v.fetchTranscripts(), v.landFetch(), mark, diff, v.compareOfCmd())
	case chatWorkMsg:
		return v, v.applyWork(msg)
	case chatCallMsg:
		return v, v.applyCall(msg)
	case chatCallTickMsg:
		if msg.gen == v.work.call.gen {
			return v, v.callFetchCmd()
		}
		return v, nil
	case chatWorkStoppedMsg:
		return v, v.applyWorkStopped(msg)
	case chatDiffMsg:
		v.applyDiff(msg)
		return v, nil
	case chatDiffStatMsg:
		v.applyDiffStat(msg)
		return v, nil
	case chatHunkRejectedMsg:
		return v, v.applyHunkRejected(msg)
	case chatHunkMarkedMsg:
		return v, v.applyHunkMarked(msg)
	case tea.FocusMsg:
		v.blurred = false
		return v, nil
	case tea.BlurMsg:
		v.blurred = true
		if v.sel.dragging {
			v.sel.clear() // the button may come up in another window
		}
		return v, nil
	case chatSwitchListMsg:
		return v, v.applySwitchList(msg)
	case chatTranscriptMsg:
		v.applyTranscript(msg)
		return v, nil
	case chatShellRunsMsg:
		return v, v.applyShellRuns(msg)
	case chatShellFillMsg:
		if msg.chatID == v.chatID {
			v.fillShell(msg.command)
		}
		return v, nil
	case chatShellStartedMsg:
		return v, v.applyShellStarted(msg)
	case chatShellOutputMsg:
		v.applyShellOutput(msg)
		return v, nil
	case chatShellAttachedMsg:
		v.applyShellAttached(msg)
		return v, nil
	case chatImageClipMsg:
		return v, v.applyImageClip(msg)
	case chatImageAddedMsg:
		return v, v.applyImageAdded(msg)
	case chatImagePathFailedMsg:
		if msg.chatID != v.chatID {
			return v, nil
		}
		return v, v.pasteText(msg.text)
	case chatSearchMsg:
		return v, v.applySearch(msg)
	case chatNoteMsg:
		return v, v.applyChatNote(msg)
	case chatQueueDoneMsg:
		return v, v.applyQueueDone(msg)
	case chatSentMsg:
		return v, v.applySent(msg)
	case viewDeactivatedMsg:
		// Another view took over — the palette, a key that left, a switch
		// (review F3). The draft is saved now: a debounce tick still pending
		// would be delivered to that view and dropped.
		v.sel.clear()
		return v, v.leaveDraft()
	case chatDraftTickMsg:
		return v, v.applyDraftTick(msg)
	case chatDraftSavedMsg:
		return v, v.applyDraftSaved(msg)
	case chatDraftFetchedMsg:
		v.applyDraftFetched(msg)
		return v, nil
	case chatPromptsMsg:
		v.applyPrompts(msg)
		return v, nil
	case chatAnsweredMsg:
		return v, v.applyAnswered(msg)
	case chatCanceledMsg:
		return v, v.applyCanceled(msg)
	case chatClosedMsg:
		return v, v.applyClosed(msg)
	case chatSkillsMsg:
		v.applySkills(msg)
		return v, nil
	case chatAgentsMsg:
		v.compactCmds, v.agents = msg.compact, msg.agents
		return v, nil
	case chatPatchedMsg:
		v.applyPatched(msg)
		return v, nil
	case chatRewoundMsg:
		return v, v.applyRewound(msg)
	case openRewindPickerMsg:
		if msg.chatID == v.chatID {
			if msg.compare {
				v.openComparePicker()
			} else {
				v.openRewindPicker(msg.fork)
			}
		}
		return v, nil
	case chatComparedMsg:
		return v, v.applyCompared(msg)
	case chatCompareOfMsg:
		if msg.chatID == v.chatID {
			v.compare = msg.cmp
		}
		return v, nil
	case editPreambleMsg:
		if msg.chatID == v.chatID {
			return v, v.editPreamble()
		}
		return v, nil
	case chatPreambleEditedMsg:
		return v, v.applyPreambleEdit(msg)
	case chatPreambleSavedMsg:
		v.applyPreambleSaved(msg)
		return v, nil
	case toggleRewoundMsg:
		if msg.chatID == v.chatID {
			v.toggleRewound()
		}
		return v, nil
	case chatFilesMsg:
		v.applyFiles(msg)
		return v, nil
	case chatEditorMsg:
		return v, v.applyEditorDraft(msg)
	case chatMarkdownMsg:
		return v, v.openChatMarkdown(msg)
	case chatMarkdownClosedMsg:
		if msg.err != nil {
			v.status().result("editor: "+errString(msg.err), true)
		}
		return v, nil
	case chatTickMsg:
		// Render-only, and a no-op for a stray tick: clearing the guard is
		// all this does, and update's armTick re-arms only while a turn is
		// still running.
		v.ticking = false
		v.frame++
		return v, v.refreshWork()
	case tea.MouseMotionMsg:
		return v, v.updateMotion(msg)
	case tea.MouseReleaseMsg:
		return v, v.updateRelease()
	case selScrollMsg:
		if msg.sel != &v.sel {
			return v, nil
		}
		return v, v.updateSelScroll()
	case tea.KeyPressMsg:
		v.landSeq = 0
		v.sel.clear()
		if msg.String() != opKey(keymap.QuickCopy) {
			v.quick.reset()
		}
		return v.updateKey(msg)
	case tea.MouseWheelMsg:
		v.landSeq = 0
		return v, v.updateWheel(msg)
	case tea.MouseClickMsg:
		return v, v.updateClick(msg)
	}
	return v, nil
}

// updateWheel scrolls the conversation, one line per tick — the step and the
// follow semantics the output pane's arm of taskView.updateWheel uses, because
// §15 view 9 makes this body that pane.
//
// It is not gated on where the pointer is. §15's Mouse section says the wheel
// scrolls "the focused panel", and PR S recorded that as the focused panel and
// not the hovered one (docs/history/v0-tasks.md) — hover tracking being
// drag-adjacent machinery for a behaviour §15 does not ask for. This workspace
// has exactly one scrollable pane, so that pane is the focused panel and the
// rule needs no exception; the cost, knowingly taken, is that a tick with the
// pointer in a long draft scrolls the conversation rather than the draft.
//
// The §7.4 popup takes the wheel out of the conversation behind it, the way
// updateKey and taskView.updateClick already take the keyboard and clicks.
func (v *chatView) updateWheel(msg tea.MouseWheelMsg) tea.Cmd {
	// The skill list takes the wheel out of the conversation for the reason
	// the §7.4 popup does: "popups stay keyboard" (§15 Mouse), and a list
	// that scrolled the page behind it would move the rows out from under
	// the reader's eye. It scrolls again the moment the list closes.
	if v.form != nil || v.skills.open || v.files.open {
		return nil
	}
	if v.work.call.open {
		if c := &v.work.call; msg.Button == tea.MouseWheelUp {
			c.vp.ScrollUp(1)
			c.following = false
		} else {
			c.vp.ScrollDown(1)
			c.following = c.vp.AtBottom()
		}
		return nil
	}
	if v.diff.open {
		// The diff is the pane on screen, so it is what the wheel scrolls.
		if msg.Button == tea.MouseWheelUp {
			v.diff.pane.scroll(-1)
		} else {
			v.diff.pane.scroll(1)
		}
		return nil
	}
	if msg.Button == tea.MouseWheelUp {
		v.vp.ScrollUp(1)
	} else {
		v.vp.ScrollDown(1)
	}
	v.syncFollowToViewport()
	// The lazy half of task 071 decision 6 runs on a wheel scroll exactly as
	// it does on pgup/pgdown: without it, wheeling back into turns whose
	// transcripts were never fetched scrolls into blank space.
	return v.fetchVisibleTranscripts()
}

// applyLoaded adopts a load of the open chat. finished reports a turn that
// ended since the previous load of the same chat — never on the first load
// after an open, which open's own mark already covers.
func (v *chatView) applyLoaded(msg chatLoadedMsg) (finished bool) {
	if msg.id != v.chatID {
		return false
	}
	if msg.seq != 0 && msg.seq <= v.appliedSeq {
		return false // a slower, older load landing after a newer one
	}
	if msg.err != nil {
		v.loadErr = errString(msg.err)
		return false
	}
	v.loadErr = ""
	if msg.seq != 0 {
		v.appliedSeq = msg.seq
	}
	finished = v.chat != nil && turnFinished(v.everyTurn(), msg.turns)
	v.chat, v.allTurns, v.queue = msg.chat, msg.turns, msg.queue
	v.turns = visibleTurns(msg.turns, v.showRewound)
	// The resent turn is on the page once the failed one is no longer the
	// newest (#1149).
	if f := v.failedTurn(); f == nil || f.Seq != v.resending {
		v.resending = 0
	}
	v.applyLoadedDraft(msg.chat)
	// The message being edited may have started or been deleted elsewhere:
	// the edit ends with it, and what was typed stays in the composer.
	if v.editingQueued != 0 && !v.queueHas(v.editingQueued) {
		v.editingQueued = 0
		v.status().result("the queued message already started — what you typed stays here", true)
	}
	v.syncPlaceholder()
	v.bodyDirty = true
	v.grew = true
	if v.search.query != "" {
		v.recomputeMatches()
	}
	// The popup follows the chat's own state: it opens when the daemon says
	// awaiting_input and closes when it stops saying so, which is what makes
	// an answer given elsewhere — the CLI, curl — close it here too.
	v.syncForm()
	return finished
}

// syncForm opens, keeps or closes the §7.4 popup to match the chat's state.
func (v *chatView) syncForm() {
	if v.chat == nil || v.chat.State != "awaiting_input" {
		v.form, v.formAway = nil, nil
		return
	}
	req, ok, err := v.chat.PendingRequest()
	if err != nil || !ok {
		v.form, v.formAway = nil, nil
		return
	}
	if v.form != nil && v.form.sameRequest(req) {
		return
	}
	// A question esc put away stays away across reloads (issue #801 F7):
	// bringing it back on the next chat.* event undid the esc at a moment
	// the reader did not choose. A new question opens over it.
	if v.formAway != nil && v.formAway.sameRequest(req) {
		return
	}
	v.formAway = nil
	v.form = newAnswerForm(req)
	// No task details here: only the task workspace answers ctrl+t.
	v.form.noDetails = true
	v.form.card = true
	// The popup owns the keyboard and the screen; an inline list drawn under
	// it would be an aid to typing on a surface nobody can type into.
	v.hideInline("")
	v.hideFiles()
}

// runningTurn is the turn currently producing output, if any.
func (v *chatView) runningTurn() *apiclient.ChatTurn {
	for i := range v.turns {
		if v.turns[i].State == "running" {
			return &v.turns[i]
		}
	}
	return nil
}

// stoppable is whether ctrl+x has something to stop: a live turn, or a shell
// command, which no clock ends by default and which outlives the turn it
// started beside (task 176). The daemon's one cancel reaches both.
func (v *chatView) stoppable() bool {
	return v.runningTurn() != nil || slices.ContainsFunc(v.shell.runs, func(r apiclient.ChatShellRun) bool {
		return r.State == apiclient.ChatShellRunning
	})
}

// eagerTurns is how many of the newest finished turns are fetched when a chat
// opens (task 071 decision 6). It is the part of a conversation a reader is
// almost certainly about to look at; everything older waits to be scrolled to,
// so opening a hundred-turn chat is still one small burst of requests.
const eagerTurns = 5

// resetRecords clears everything derived from a chat's turns. It runs on open:
// the next load rebuilds it. A send does not run it (issue #801 F10) — the
// finished turns' records are still the conversation, and blanking them
// redrew every turn from its bare ResultText until the refetches landed.
func (v *chatView) resetRecords() {
	v.turnRecords = map[int][]apiclient.TranscriptRecord{}
	v.turnSeqs = map[int][]int64{}
	v.anchors = nil
	v.fetched = map[int]bool{}
	v.truncated = false
	v.liveFrom, v.liveTurn = 0, 0
	v.following, v.bodyDirty = true, true
	v.vp.SetContent("")
}

// fetchTranscripts asks for the transcripts the view needs now: the running
// turn's, so the live tail has scrollback and a seam to resume past, and the
// newest finished turns', so the conversation reads at the current level
// rather than as bare result text (decision 6).
func (v *chatView) fetchTranscripts() tea.Cmd {
	var cmds []tea.Cmd
	if cmd := v.fetchLiveTranscript(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	eager := 0
	for i := len(v.turns) - 1; i >= 0 && eager < eagerTurns; i-- {
		if v.turns[i].State == "running" {
			continue // the live tail's business, fetched above
		}
		eager++
		if cmd := v.fetchTurn(v.turns[i]); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
}

// fetchLiveTranscript fetches the running turn's transcript, and records the
// offset the stream resumes past.
func (v *chatView) fetchLiveTranscript() tea.Cmd {
	turn := v.runningTurn()
	if turn == nil {
		return nil
	}
	if turn.ID == v.liveTurn && v.liveFrom > 0 {
		return nil // already seamed onto this turn
	}
	return v.transcriptCmd(turn.Seq)
}

// fetchTurn fetches one finished turn's transcript, once. A turn that is
// running is the live tail's business, and a turn already asked for is not
// asked again — including one whose fetch came back empty, which is what a
// transcript gone to retention looks like.
func (v *chatView) fetchTurn(turn apiclient.ChatTurn) tea.Cmd {
	if turn.State == "running" || v.fetched[turn.Seq] || v.client == nil {
		return nil
	}
	v.fetched[turn.Seq] = true
	return v.transcriptCmd(turn.Seq)
}

func (v *chatView) transcriptCmd(seq int) tea.Cmd {
	client, id := v.client, v.chatID
	if client == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		records, next, err := client.ChatTurnTranscript(ctx, id, seq, apiclient.TranscriptOptions{})
		return chatTranscriptMsg{chatID: id, seq: seq, records: records, next: next, err: err}
	}
}

// fetchVisibleTranscripts asks for the transcripts of the turns currently in
// the viewport. This is the lazy half of decision 6: scrolling back through an
// old conversation fills it in as it is read.
func (v *chatView) fetchVisibleTranscripts() tea.Cmd {
	if len(v.turnAt) == 0 {
		return nil
	}
	top, bottom := v.vp.YOffset(), v.vp.YOffset()+v.vp.Height()
	var cmds []tea.Cmd
	for i := range v.turns {
		at, ok := v.turnAt[v.turns[i].Seq]
		if !ok || at > bottom {
			continue
		}
		// A turn whose header is above the window may still fill it, so the
		// test is "starts before the bottom and is not followed by one that
		// ends above the top" — approximated by the next turn's start.
		if next, ok := v.turnAt[v.nextSeq(i)]; ok && next < top {
			continue
		}
		if cmd := v.fetchTurn(v.turns[i]); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
}

// nextSeq is the seq of the turn after index i, or -1 past the end.
func (v *chatView) nextSeq(i int) int {
	if i+1 < len(v.turns) {
		return v.turns[i+1].Seq
	}
	return -1
}

func (v *chatView) applyTranscript(msg chatTranscriptMsg) {
	if msg.chatID != v.chatID {
		return
	}
	if msg.err != nil {
		// A transcript that is gone to retention is not an error worth a
		// banner (§17): the turn still renders from ResultText, and a running
		// turn's tail simply starts empty.
		return
	}
	if turn := v.runningTurn(); turn != nil && turn.Seq == msg.seq {
		v.liveTurn, v.liveFrom = turn.ID, msg.next
	}
	v.turnRecords[msg.seq] = msg.records
	v.turnSeqs[msg.seq] = v.stamp.take(len(msg.records))
	v.capRecords()
	v.bodyDirty = true
	if v.search.query != "" {
		// A turn that arrived replaces the daemon's count for it with the
		// matches in its own records.
		v.recomputeMatches()
		v.landPending(msg.seq)
	}
}

// capRecords bounds the conversation's memory the way the output pane's
// maxRecords bounds a step's (§18): an agent may emit gigabytes, and a chat
// that never let go of a record would hold all of them. Oldest turns go
// first, and the body says so once.
func (v *chatView) capRecords() {
	total := 0
	for _, recs := range v.turnRecords {
		total += len(recs)
	}
	over := total - maxRecords
	for i := 0; i < len(v.turns) && over > 0; i++ {
		seq := v.turns[i].Seq
		recs := v.turnRecords[seq]
		if len(recs) == 0 {
			continue
		}
		v.truncated = true
		if len(recs) <= over {
			over -= len(recs)
			delete(v.turnRecords, seq)
			delete(v.turnSeqs, seq)
			continue
		}
		// Keep the end of the turn: the newest lines are the ones being read.
		v.turnRecords[seq] = recs[over:]
		if seqs := v.turnSeqs[seq]; len(seqs) >= over {
			v.turnSeqs[seq] = seqs[over:]
		}
		over = 0
	}
}

// applyChatNote folds one stream note in and schedules the next read.
func (v *chatView) applyChatNote(msg chatNoteMsg) tea.Cmd {
	if msg.chatID != v.chatID {
		return nil // a stale subscription from a chat we left
	}
	next := readNextChatNote(msg.chatID, msg.next)
	switch note := msg.note.(type) {
	case apiclient.ConnectedNote:
		first := !v.streamUp
		v.streamUp = true
		if note.Reset || first {
			// A restored event history (issue #1001): no chat event will
			// say what changed, so re-read the chat, and its shell runs
			// with it. The first connect after an open re-reads too: the
			// open's load and this subscription start together, and a turn
			// that ended between that load's answer and this connect sent
			// its event to nobody — the stream only carries what comes after.
			return tea.Batch(next, v.loadCmd(), v.shellRunsCmd(), v.workCmd())
		}
	case apiclient.EventNote:
		if note.Event.Type == chatDraftChangedEvent {
			// Only the draft moved: re-read it, not the whole chat with
			// every turn and the queue (review F5).
			return tea.Batch(next, v.draftEventCmd(note.Event.Payload))
		}
		if note.Event.Type == chatShellChangedEvent {
			// Only a shell run moved (task 170): re-read the runs, not the
			// whole chat.
			return tea.Batch(next, v.shellRunsCmd())
		}
		if note.Event.Type == apiclient.EventChatWork {
			return tea.Batch(next, v.workCmd())
		}
		if strings.HasPrefix(note.Event.Type, "chat.") {
			// The daemon invalidates a chat's skill listing when a turn ends
			// (task 124.9), so the cached answer goes with the reload — but
			// never out from under a list that is on screen.
			if !v.skills.open {
				v.skills.forget()
			}
			// And the file listing with it: a turn that ended may have
			// written, moved or deleted a file, and the picker's cache is
			// the only cache there is (task 126 decision 5).
			if !v.files.open {
				v.files.forget()
			}
			return tea.Batch(next, v.loadCmd())
		}
	case apiclient.OutputNote:
		if note.Type == apiclient.ChatWorkChunk {
			// Not a line of the turn: what it is executing moved (task 175).
			return tea.Batch(next, v.workCmd())
		}
		// The seam: a chunk at or before the offset the transcript fetch
		// reported is one the fetch already returned. Dropping it here is
		// what keeps the tail from double-printing a line across a reconnect
		// or across a turn boundary.
		if note.TurnID == v.liveTurn && note.Offset <= v.liveFrom {
			return next
		}
		v.appendChunk(note)
	}
	return next
}

// appendChunk turns one live chunk into a record on the running turn. It is
// the task pane's appendChunk with the turn in place of the step_run: the
// chunk is normalized daemon-side (decision 1), so recordFromChunk is the same
// call in both views and a live line and a refetched one are one record.
func (v *chatView) appendChunk(note apiclient.OutputNote) {
	turn := v.runningTurn()
	if turn == nil {
		return
	}
	v.turnRecords[turn.Seq] = append(v.turnRecords[turn.Seq], recordFromChunk(note))
	if note.Offset > v.liveFrom {
		v.liveFrom = note.Offset
	}
	v.capRecords()
	v.bodyDirty = true
	v.grew = true
}

// setFollowing arms or drops the bottom anchor.
func (v *chatView) setFollowing(on bool) {
	v.following = on
	if on {
		v.vp.GotoBottom()
	}
}

// syncFollowToViewport keeps follow honest after a manual scroll: the body is
// following exactly when it is showing the end of the conversation.
func (v *chatView) syncFollowToViewport() {
	v.following = v.vp.AtBottom()
}

func (v *chatView) applySent(msg chatSentMsg) tea.Cmd {
	// A result for a chat this view has since left is not this view's: its
	// refusal would tell the chat now open to resend a draft it never had,
	// and its acceptance would wipe and reload that chat (review F4). The
	// chat it was for reloads on its own when it is opened again.
	if msg.chatID != v.chatID {
		return nil
	}
	v.sending = false
	if msg.err != nil {
		v.resending = 0 // refused: nothing was resent (#1149)
		// A 409 chat_cap_reached is a refusal, never a queued turn and never
		// a spinner: the daemon will not run this turn, and a client that
		// showed one pending would be inventing state (§11, decision 1).
		var apiErr *apiclient.Error
		if errors.As(msg.err, &apiErr) && apiErr.Code == "chat_cap_reached" {
			v.status().result("too many chats are running — "+
				"finish or cancel one and send again", true)
			return v.flushDraft()
		}
		// A refused send keeps the stored draft too (task 164): it is
		// saved now rather than waiting out a debounce enter cut short.
		v.status().result(errString(msg.err), true)
		return v.flushDraft()
	}
	// The draft leaves the composer only once the daemon has taken the turn:
	// a refusal or a send that never arrived keeps what was typed, so "send
	// again" is a keypress rather than a retype (#790). The draft stays
	// editable while the send is in flight, so what leaves is what was
	// sent: text added after it stays (review F8).
	v.composer.SetValue(unsentRest(v.composer.Value(), msg.sent))
	v.resetVim()
	v.endRecall()
	// The stored draft goes at the same acceptance point (task 164): what
	// is written is what is left, usually nothing.
	saveCmd := v.flushDraft()
	// The draft the inline hints were about is gone with it (task 124.14).
	v.skills.inlineNote, v.skills.noteFor = "", ""
	v.status().clear()
	if msg.result != nil && msg.result.Queued != nil {
		// Queued behind the live turn (task 156): nothing new is running,
		// so the live seam stays where it is.
		v.status().result("queued — it runs after the current turn", false)
		v.bodyDirty = true
		return tea.Batch(saveCmd, v.loadCmd())
	}
	// Only the live seam is the new turn's to reset: the records of every
	// finished turn stay (issue #801 F10), and the new turn's tail is fetched
	// once the reload shows it running.
	v.liveFrom, v.liveTurn = 0, 0
	v.setFollowing(true)
	v.bodyDirty = true
	return tea.Batch(saveCmd, v.loadCmd())
}

// unsentRest is what is left of the composer once sent has gone: nothing
// when it still holds just that draft, what follows it when the human kept
// typing after it, and all of it when the draft was edited rather than
// extended: that edit is the human's to keep or discard.
func unsentRest(value, sent string) string {
	trimmed := strings.TrimLeft(value, " \t\r\n")
	switch {
	case strings.TrimSpace(value) == sent:
		return ""
	case sent != "" && strings.HasPrefix(trimmed, sent):
		return strings.TrimLeft(trimmed[len(sent):], " \t\r\n")
	}
	return value
}

func (v *chatView) applyAnswered(msg chatAnsweredMsg) tea.Cmd {
	if msg.err != nil {
		// esc may have put the form away while the answer was in flight
		// (review F5): the failure lands on it all the same, so alt+a brings
		// back a form that can be sent again and says why it was not.
		if f := cmp.Or(v.form, v.formAway); f != nil {
			f.err = errString(msg.err)
			f.submitting = false
		}
		return nil
	}
	v.form, v.formAway = nil, nil
	return v.loadCmd()
}

func (v *chatView) applyCanceled(msg chatCanceledMsg) tea.Cmd {
	if msg.err != nil {
		v.status().result(errString(msg.err), true)
		return nil
	}
	v.status().result(msg.what, false)
	return v.loadCmd()
}

func (v *chatView) updateKey(msg tea.KeyPressMsg) (panel, tea.Cmd) {
	// The chat switch comes first (task 165): it is a hatch that works from
	// the composer, and over a pending question's popup too — the question
	// stays the chat's, and the popup is back when the chat is.
	if sw, ok := chatSwitchFor(msg.String()); ok {
		v.closing, v.clearingQueue = false, false
		return v, v.switchChat(sw)
	}
	if v.form != nil {
		// A question that arrived under the close confirmation replaces it:
		// the popup owns the keyboard, and a `y` meant for the prompt must
		// not be read as an answer to something else later.
		v.closing, v.compacting, v.raising, v.picker, v.rewind = false, false, false, nil, nil
		v.clearingQueue, v.work.ask = false, nil
		cmd, exit := v.form.updateWith(msg, v.answerCmd)
		if exit {
			// Put away, not dropped (issue #801 F7): alt+a brings it back
			// with the picks kept, and the note line says so meanwhile.
			v.form, v.formAway = nil, v.form
		}
		return v, cmd
	}
	// The chat's own questions answer by the shared rule (#1162): y or Y
	// goes ahead, n, N or esc declines, and any other key leaves the
	// question up rather than declining it.
	if v.closing {
		yes, no := confirmAnswer(msg.String())
		switch {
		case yes:
			v.closing = false
			return v, v.closeCmd()
		case no:
			v.closing = false
			v.status().result("the chat stays open", false)
		}
		return v, nil
	}
	if v.compacting {
		yes, no := confirmAnswer(msg.String())
		switch {
		case yes:
			v.compacting = false
			return v, v.sendMessage(v.compactCommand())
		case no:
			v.compacting = false
			v.status().result("nothing was sent", false)
		}
		return v, nil
	}
	if v.raising {
		yes, no := confirmAnswer(msg.String())
		switch {
		case yes:
			v.raising = false
			mode := modeFullAuto
			return v, v.patchSettingsCmd(apiclient.PatchChatRequest{PermissionMode: &mode})
		case no:
			v.raising = false
			v.status().result("the chat stays restricted", false)
		}
		return v, nil
	}
	if v.clearingQueue {
		yes, no := confirmAnswer(msg.String())
		switch {
		case yes:
			v.clearingQueue = false
			return v, v.clearQueueCmd()
		case no:
			v.clearingQueue = false
			v.status().result("the queue stays", false)
		}
		return v, nil
	}
	if v.work.ask != nil {
		return v, v.answerStopWork(msg.String())
	}
	if v.picker != nil {
		return v, v.updatePickerKey(msg)
	}
	if v.rewind != nil {
		return v, v.updateRewindKey(msg)
	}
	if v.history.open {
		// The prompt history picker owns the keyboard while it is up (task
		// 164 decision 3), as the skills browse list does.
		return v, v.updateHistoryKey(msg)
	}
	if v.shell.prompt {
		// The shell prompt owns every key while it is up (task 170), as
		// the search line does.
		return v, v.updateShellPromptKey(msg)
	}
	if v.work.call.open {
		v.updateCallKey(msg)
		return v, nil
	}
	if v.work.focus {
		return v, v.updateWorkKey(msg)
	}
	if v.diff.open {
		// The diff pane holds the keyboard while it is up (task 169
		// decision 3).
		return v, v.updateDiffKey(msg)
	}
	if v.convFocus && v.search.typing {
		return v, v.updateSearchLineKey(msg)
	}
	if v.convFocus {
		return v, v.updateConversationKey(msg)
	}
	if v.skills.open && v.skills.mode == skillModeBrowse {
		// While the browse list is up it owns the keyboard, which is how
		// every other vincent popup behaves and what makes `esc` a real
		// layer here (task 124 decision 70).
		return v, v.updateSkillsKey(msg)
	}
	// The vim layer sees a composer key first (task 170): insert mode takes
	// esc alone, to normal; normal mode takes its own keys and leaves enter,
	// ctrl and alt keys, the arrows and an esc with nothing pending to
	// everything below — so esc from normal mode peels on as it always did.
	if cmd, taken := v.updateVimKey(msg); taken {
		return v, cmd
	}
	if v.skills.open {
		// The inline list takes only the keys it means something for
		// (decision 94): everything else — a printable rune, `backspace`,
		// `ctrl+j` — is the draft's, and the list recomputes from it.
		if cmd, taken := v.updateInlineSkillsKey(msg); taken {
			return v, cmd
		}
	}
	if v.files.open {
		// The file picker takes the same five presses, and for the same
		// reason: the composer keeps everything else. It sits below the
		// skills arms so a chat whose adapter claimed `@` behaves as it did
		// before this picker existed — though syncInlineFiles has already
		// stood the picker down in that case.
		if cmd, taken := v.updateInlineFilesKey(msg); taken {
			return v, cmd
		}
	}
	if v.editingQueued != 0 {
		switch msg.String() {
		case "esc":
			v.stopQueueEdit()
			return v, nil
		case "enter":
			return v, v.saveQueueEditCmd()
		case chatQueueDeleteKey:
			return v, v.deleteQueuedCmd()
		}
	}
	if op := endedComposerOp(msg.String()); op != "" && v.ended() {
		// The composer's own keys on a chat with no composer (#1135): each
		// would put text where it is never drawn nor sent — ctrl+g's
		// $EDITOR text, a picked or recalled prompt — so each says why.
		v.status().note(op+": not available — the chat has ended", false)
		return v, nil
	}
	if key := opKey(keymap.Compact); key != "" && msg.String() == key {
		v.askCompact()
		return v, nil
	}
	if key := opKey(keymap.ChatModel); key != "" && msg.String() == key {
		v.openSettingsPicker()
		return v, nil
	}
	if key := opKey(keymap.ChatMode); key != "" && msg.String() == key {
		return v, v.toggleMode()
	}
	if key := opKey(keymap.ChatDiff); key != "" && msg.String() == key {
		return v, v.openDiff()
	}
	if key := opKey(keymap.RunningWork); key != "" && msg.String() == key {
		v.focusWork()
		return v, nil
	}
	if key := opKey(keymap.Conversation); key != "" && msg.String() == key {
		v.focusConversation()
		return v, nil
	}
	if key := opKey(keymap.Rewind); key != "" && msg.String() == key {
		v.openRewindPicker(false)
		return v, nil
	}
	if cmd, ok := v.quickCopyKey(msg); ok {
		return v, cmd
	}
	if key := opKey(keymap.ShellCommand); key != "" && msg.String() == key {
		v.openShellPrompt()
		return v, nil
	}
	switch msg.String() {
	case chatQueueEditKey:
		// The queue first, then recall (task 164 decision 4): a queued
		// message is the newer thing to fix, and recall walks history only
		// when nothing is queued.
		if v.recall.active() {
			v.recallUp()
			return v, v.armDraftSave()
		}
		if v.startQueueEdit() {
			return v, nil
		}
		if v.recallUp() {
			return v, v.armDraftSave()
		}
	case chatRecallDownKey:
		if v.recall.active() {
			v.recallDown()
			return v, v.armDraftSave()
		}
	case opKey(keymap.Stash):
		return v, v.toggleStash()
	case opKey(keymap.PromptHistory):
		return v, v.openHistory()
	case chatQueueResumeKey:
		return v, v.resumeQueueCmd()
	case chatQueueClearKey:
		v.askClearQueue()
		return v, nil
	case opKey(keymap.Steer):
		v.steerNote()
		return v, nil
	case opKey(keymap.ComposeEditor):
		return v, v.composeInEditor()
	case opKey(keymap.ChatMarkdown):
		return v, v.fetchChatMarkdown()
	case "esc":
		// The opener, not always the chats board (#932). A selectViewMsg
		// rather than a re-open, so an issue detail keeps its selection and
		// scroll.
		back := v.back
		if back == 0 {
			back = viewChats
		}
		return v, tea.Batch(v.leaveDraft(), func() tea.Msg { return selectViewMsg{id: back} })
	case "ctrl+c":
		return v, nil
	case "ctrl+v":
		// The root catches ctrl+v first and asks takesImagePaste; this arm
		// is the same press reaching a view driven directly.
		return v, v.pasteImageCmd()
	// `tab` is the taught key and `f2` the alias for a terminal that
	// swallows it (task 124 decision 69). Both are literals rather than
	// constants so TestEveryMatchedKeyIsRegistered sees them.
	case "tab", "f2":
		return v, v.openSkills()
	case chatCloseKey:
		v.askClose()
		return v, nil
	case "enter":
		return v, v.sendCmd()
	case "ctrl+x":
		if !v.stoppable() {
			// Said, not silent (#1070).
			v.status().note("nothing is running here — nothing to stop", false)
			return v, nil
		}
		return v, v.cancelCmd()
	case chatRetryKey:
		return v, v.retryFailedTurn()
	case chatHandoffKey:
		return v, v.handoffCmd()
	case chatExpandKey:
		// The level, not the composer: ctrl+r is the one key here that can
		// raise or lower how much of the conversation is drawn (decision 4).
		v.level.cycle()
		v.bodyDirty = true
		return v, nil
	case rawToggleKey:
		// Ctrl-modified for the same reason ctrl+r is: the composer owns
		// every letter, so a bare key would land in the draft (task 076
		// decision 7).
		v.raw.toggle()
		v.bodyDirty = true
		return v, nil
	case copyPickKey:
		return v, v.openCopyPickerCmd()
	case linkPickKey:
		return v, openLinkPicker(v.copyDocs(), v.resolveDoc)
	case "pgup":
		v.vp.PageUp()
		v.syncFollowToViewport()
		return v, v.fetchVisibleTranscripts()
	case "pgdown":
		v.vp.PageDown()
		v.syncFollowToViewport()
		return v, v.fetchVisibleTranscripts()
	// The line step and the jump to the start (issue #801 F8): pgup/pgdown
	// alone moved a page at a time, and the only way to the first turn was
	// to page there.
	case "alt+up":
		v.vp.ScrollUp(1)
		v.syncFollowToViewport()
		return v, v.fetchVisibleTranscripts()
	case "alt+down":
		v.vp.ScrollDown(1)
		v.syncFollowToViewport()
		return v, v.fetchVisibleTranscripts()
	case "alt+g":
		v.vp.GotoTop()
		v.syncFollowToViewport()
		return v, v.fetchVisibleTranscripts()
	// alt+G as typed, the upper-case twin of alt+g (task 163 decision 1):
	// ctrl+g, task 071 decision 5's key, is the composer's editor now. The
	// terminal reports that press as alt+shift+g — ESC G and kitty's
	// CSI 103;4u both decode so — and never as alt+G (review F1).
	case "alt+shift+g":
		v.follow()
		return v, nil
	case chatSearchKey:
		// The conversation takes the keyboard, with the search line open
		// (task 160 decision 1). The draft stays as it is.
		v.openSearchLine()
		return v, nil
	case "alt+a":
		v.reopenForm()
		return v, nil
	case opKey(keymap.ExportChat):
		// The draft stays exactly as it is: the form is a root popup, and
		// esc on it comes back to the composer untouched.
		if v.chat == nil {
			return v, nil
		}
		return v, openChatExportCmd(v.chat.ID, v.chat.Title)
	}
	if v.ended() {
		// No text where nothing can be sent (#1054): an ended chat stores
		// no draft, so what was typed would be lost on leaving.
		if msg.Text != "" {
			v.status().note(endedChatNote(v.chat), false)
		}
		return v, nil
	}
	var cmd tea.Cmd
	before := v.composer.Value()
	v.composer, cmd = v.composer.Update(msg)
	return v, tea.Batch(cmd, v.draftEdited(before), v.syncInline())
}

// updateSkillsKey is the browse list's keyboard (task 124.13). It answers
// every key: a press the list has no meaning for is spent here rather than
// falling through to the composer, which is what "the list owns the
// keyboard" means and what makes `esc` close one layer rather than two.
func (v *chatView) updateSkillsKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		// Nothing to undo: the list never wrote into the draft.
		v.hideSkills()
		return nil
	case "up":
		v.skills.move(-1)
		return nil
	case "down":
		v.skills.move(1)
		return nil
	case "tab", "f2":
		return v.acceptSkill()
	case "enter":
		if v.skills.cursor < 0 {
			// The human never moved into the list, so `enter` still means
			// what it meant before it opened: send the message as typed.
			v.hideSkills()
			return v.sendCmd()
		}
		return v.acceptSkill()
	case "backspace":
		if v.skills.backspace() {
			v.hideSkills()
		} else {
			// The core moves the filter and says so; re-ranking the rows is
			// the list that owns the data's job (issue #554 decision 1).
			v.skills.build()
		}
		return nil
	}
	// A printable key extends the filter. The press's own Text is what is
	// read, so no ctrl, alt or named key can reach the buffer.
	if v.skills.typeText(msg.Text) {
		v.skills.build()
	}
	return nil
}

// hideSkills closes the list and forgets the filter. The draft is untouched,
// because nothing here ever wrote to it. The mode goes back to browse: it
// only means anything while the list is up, and `tab` is what opens it next.
func (v *chatView) hideSkills() {
	v.skills.open = false
	v.skills.mode = skillModeBrowse
	v.skills.reset()
	v.skills.build()
}

// openSkills raises the list, from the answer already in hand or by asking
// for one.
//
// A terminal chat is refused locally and asks the daemon nothing, the way
// close and hand-off already refuse: no turn will run here, so there is
// nothing to type a skill into.
func (v *chatView) openSkills() tea.Cmd {
	chat := v.chat
	if chat == nil {
		return nil
	}
	if chatstate.Terminal(chatstate.State(chat.State)) {
		v.status().note("this chat has ended — no turn will run here", true)
		return nil
	}
	v.skills.mode = skillModeBrowse
	v.skills.reset()
	// `tab` is the human asking, so decision 91's latch — which exists only
	// to stop an *unasked* probe firing on every keystroke — is lifted, and
	// this path keeps 124.13's explaining note verbatim.
	v.skills.probeFailed = false
	if v.skills.data != nil {
		v.showSkills()
		return nil
	}
	client, id := v.client, v.chatID
	if client == nil {
		v.status().result("not connected", true)
		return nil
	}
	v.skills.open, v.skills.loading = true, true
	return func() tea.Msg {
		// Not loadTimeout: a cold cache spawns the agent CLI to answer, so
		// this call is held to the client's probe deadline rather than to a
		// loopback one (task 124.9).
		ctx, cancel := context.WithTimeout(context.Background(), chatSkillsTimeout)
		defer cancel()
		skills, err := client.ChatSkills(ctx, id, false)
		return chatSkillsMsg{chatID: id, skills: skills, err: err}
	}
}

// applySkills folds one answer in. A result for another chat, or one that
// arrived after the list was hidden, changes nothing (decision 76).
func (v *chatView) applySkills(msg chatSkillsMsg) {
	if msg.chatID != v.chatID {
		return
	}
	if v.skills.mode == skillModeInline {
		v.applyInlineSkills(msg)
		return
	}
	if !v.skills.open {
		return
	}
	v.skills.loading = false
	if msg.err != nil {
		v.skills.open = false
		v.skills.err = errString(msg.err)
		v.status().result("could not list skills: "+v.skills.err, true)
		return
	}
	v.skills.data = msg.skills
	v.showSkills()
}

// showSkills opens the list on the answer in hand, or says on the note line
// why there is none. Typing and sending are never blocked by any of it.
func (v *chatView) showSkills() {
	d := v.skills.data
	switch {
	case d == nil:
		return
	case d.ListVerdict == "supported":
		v.skills.open = true
		v.skills.build()
	case d.ListVerdict == "unsupported":
		v.skills.open = false
		v.status().note(chatSkillsUnsupportedNote(d), false)
	default:
		v.skills.open = false
		v.status().result("could not list skills: "+chatSkillsUnknownWhy(d), true)
	}
}

// chatSkillsUnsupportedNote is the sentence for an adapter that does not
// list skills, plus how to invoke one by hand where it can still do that.
func chatSkillsUnsupportedNote(d *apiclient.ChatSkills) string {
	note := chatSkillFlatten(d.UnavailableReason)
	if note == "" {
		note = d.Agent + " does not report its skills — vincent does not guess them"
	}
	if d.InvokeVerdict == "supported" && d.InvokeSigil != "" {
		note += " — type " + d.InvokeSigil + "name to invoke one"
	}
	return note
}

// chatSkillsUnknownWhy is the best word available for a probe that neither
// answered nor said no.
func chatSkillsUnknownWhy(d *apiclient.ChatSkills) string {
	if d.ProbeError != nil && *d.ProbeError != "" {
		return chatSkillFlatten(*d.ProbeError)
	}
	if d.UnavailableReason != "" {
		return chatSkillFlatten(d.UnavailableReason)
	}
	return "the " + d.Agent + " CLI did not answer"
}

// acceptSkill writes the picked row's invocation into the draft — once, and
// the adapter's own bytes: the invocation plus one space, with the cursor
// left after the space so the existing draft becomes the arguments.
//
// Where it goes depends on which opener is up. Browse inserts: at the start
// of the draft for `leading` and at the cursor for `anywhere`, because it
// has no token to stand in for. Inline *replaces* the token the human typed
// (decision 95) — without that, `/co` plus `/code-review` would read
// `/co/code-review`.
func (v *chatView) acceptSkill() tea.Cmd {
	row, ok := v.skills.pick()
	if !ok {
		return nil
	}
	if row.disabled {
		v.status().note(row.reason, true)
		return nil
	}
	inline := v.skills.mode == skillModeInline
	switch {
	case inline:
		v.replaceDraftToken(row.insert + " ")
	case v.skills.data != nil && v.skills.data.InvokePosition == "leading":
		v.composer.MoveToBegin()
		v.composer.InsertString(row.insert + " ")
	default:
		v.composer.InsertString(row.insert + " ")
	}
	note := chatSkillAcceptNote(row)
	v.hideSkills()
	if inline {
		// What the skill takes, dimmed under the composer until the
		// invocation leaves the draft (issue #510 item 3). The token the
		// list was suppressed on is gone, so the suppression goes with it.
		v.skills.inlineNote, v.skills.noteFor = note, row.insert
		v.skills.suppressed = ""
	}
	return nil
}

// ---- the inline opener (task 124.14, issue #510) ----

// syncInlineSkills re-reads the draft after every composer update and opens,
// refilters or hides the inline list. It is the whole trigger: `/` and `$`
// are never matched as keys, so a rebound `filter` operation is irrelevant
// here and TestEveryMatchedKeyIsRegistered has nothing to catch.
//
// A browse list is left alone — it owns the keyboard and its own buffer.
func (v *chatView) syncInlineSkills() tea.Cmd {
	if v.skills.open && v.skills.mode == skillModeBrowse {
		return nil
	}
	tok, ok := chatDraftTokenAt(&v.composer)
	if !ok || tok.text != v.skills.suppressed {
		v.skills.suppressed = ""
	}
	// The layers the list must never open under, and the chat it must never
	// ask about: the §7.4 popup and the close confirmation own the keyboard,
	// and no turn will run in a terminal chat. Ordering in updateKey already
	// returns before this for the first two; this is the same refusal for
	// the paths that do not go through a key at all.
	if !ok || v.form != nil || v.closing || v.compacting || v.clearingQueue || v.chat == nil ||
		chatstate.Terminal(chatstate.State(v.chat.State)) ||
		tok.text == v.skills.suppressed {
		v.hideInline("")
		return nil
	}
	if v.skills.data == nil {
		v.hideInline("")
		return v.fetchInlineSkills(tok)
	}
	filter, want := v.skills.inlineFilter(tok)
	if !want {
		v.hideInline("")
		return nil
	}
	v.skills.mode, v.skills.filter, v.skills.cursor = skillModeInline, filter, -1
	v.skills.build()
	switch {
	case len(v.skills.rows) == 0:
		// Nothing matches, so nothing is drawn: `/tmp/notes.md` never keeps
		// a list open. A name-shaped token earns the dim hint instead.
		v.hideInline(v.unmatchedInlineHint(tok, filter))
	case tok.spaceAfter && v.skills.exact(tok.text):
		// The invocation is typed out in full and a space follows it, so
		// what comes next is its arguments, not more of its name.
		v.hideInline("")
	default:
		v.skills.open = true
		v.setInlineNote("", true)
	}
	return nil
}

// hideInline takes the inline list off the screen — leaving a browse one
// alone — and leaves hint, usually none, under the composer.
func (v *chatView) hideInline(hint string) {
	if v.skills.mode == skillModeInline {
		v.skills.open = false
		v.skills.mode = skillModeBrowse
		v.skills.reset()
		v.skills.build()
	}
	v.setInlineNote(hint, false)
}

// setInlineNote settles what the note line carries under the composer. The
// after-accept note wins while it is still about something in the draft;
// the transient hint is recomputed from scratch every time, so a token that
// has stopped earning one stops showing one — `/tmp` earns the hint on its
// way to `/tmp/notes.md`, which does not.
func (v *chatView) setInlineNote(hint string, opened bool) {
	v.skills.refreshNote(v.composer.Value(), opened)
	if v.skills.noteFor == "" {
		v.skills.inlineNote = hint
	}
}

// unmatchedInlineHint is decision 92's dim note for a leading token that
// carries the sigil and matches nothing the agent reported.
//
// It is only for name-shaped text: a path under the sigil — `/tmp/notes.md`,
// `/Users/you` — is ordinary prose, and nagging about it is exactly what
// Claude Code is quiet about. It is not shown under `anywhere` either, where
// a sigil is ordinary text more often still. It stays a hint and never a
// block (task 124 decision 9, task 025 decision 5).
func (v *chatView) unmatchedInlineHint(tok chatDraftToken, filter string) string {
	if v.skills.data == nil || v.skills.data.InvokePosition != "leading" ||
		!chatSkillNameShaped(filter) {
		return ""
	}
	return chatSkillFlatten(tok.text) + " is not a skill " + v.skills.agentName() +
		" reported for this chat — it is sent as typed"
}

// fetchInlineSkills is the first inline open's probe (decision 91): the same
// call, on the same deadline, as the `tab` path's.
//
// It is silent in both directions. It draws no loading row, because the
// sigil is not known yet and a row saying "asking claude which skills it
// has…" over a token that may be a shell variable is noise the human did not
// ask for; and applyInlineSkills writes nothing when it fails. `tab` still
// opens with the loading row and still explains a failure.
func (v *chatView) fetchInlineSkills(tok chatDraftToken) tea.Cmd {
	if v.skills.probeFailed || v.skills.loading || !chatSkillSigilShaped(tok.text) {
		return nil
	}
	client, id := v.client, v.chatID
	if client == nil {
		return nil
	}
	v.skills.mode, v.skills.loading = skillModeInline, true
	return func() tea.Msg {
		// Not loadTimeout, for the reason openSkills is not: a cold cache
		// spawns the agent CLI to answer.
		ctx, cancel := context.WithTimeout(context.Background(), chatSkillsTimeout)
		defer cancel()
		skills, err := client.ChatSkills(ctx, id, false)
		return chatSkillsMsg{chatID: id, skills: skills, err: err}
	}
}

// applyInlineSkills folds one silent probe's answer in. A failure, and a
// verdict the list cannot be drawn from, latch the inline opener off for
// this chat and say nothing (decision 91) — the latch being what stops a
// failing probe being re-fired on every keystroke.
func (v *chatView) applyInlineSkills(msg chatSkillsMsg) {
	v.skills.loading = false
	if msg.err != nil || msg.skills == nil {
		v.skills.probeFailed = true
		v.skills.mode = skillModeBrowse
		return
	}
	v.skills.data = msg.skills
	if !v.skills.canList() {
		v.skills.probeFailed = true
		v.skills.mode = skillModeBrowse
		return
	}
	v.syncInlineSkills()
}

// updateInlineSkillsKey is the inline list's keyboard. Unlike the browse
// list's it answers only the keys the list itself means something for, and
// reports whether it took the press: the composer keeps everything else,
// which is the one structural difference between the two modes and the
// reason inline is its own binding context (decision 94).
func (v *chatView) updateInlineSkillsKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	switch msg.String() {
	case "esc":
		// Nothing to undo — the list never wrote into the draft — and the
		// arrows go back to editing it (decision 90). The list stays shut
		// for this token until the token changes.
		if tok, ok := chatDraftTokenAt(&v.composer); ok {
			v.skills.suppressed = tok.text
		}
		v.hideInline("")
		return nil, true
	case "up":
		v.skills.move(-1)
		return nil, true
	case "down":
		v.skills.move(1)
		return nil, true
	case "tab", "f2":
		return v.acceptSkill(), true
	case "enter":
		if v.skills.cursor < 0 {
			// Nothing is highlighted until the human walks into the list,
			// so `enter` still means what it meant before it opened.
			v.hideInline("")
			return v.sendCmd(), true
		}
		return v.acceptSkill(), true
	}
	return nil, false
}

// ---- the `@` file picker (task 126.11, issue #555) ----

// syncInlineFiles re-reads the draft after every composer update and opens,
// refilters or hides the file picker. It is the whole trigger: `@` is never
// matched as a key, so TestEveryMatchedKeyIsRegistered has nothing to catch
// and a rebound operation is irrelevant here.
//
// It is syncInlineSkills' twin and carries every refusal that one does, plus
// three of its own: the skills list wins whenever it is up or owns the sigil,
// and a mention already in the draft keeps the list shut while the cursor is
// inside it.
func (v *chatView) syncInlineFiles() tea.Cmd {
	// A browse list owns the keyboard and its own buffer; an inline skills
	// list owns the token. Either way this one has nothing to say.
	if v.skills.open {
		v.hideFiles()
		return nil
	}
	tok, ok := chatDraftTokenAt(&v.composer)
	if !ok || tok.text != v.files.suppressed {
		v.files.suppressed = ""
	}
	// The layers the picker must never open under, and the chat it must
	// never ask about: the §7.4 popup and the close confirmation own the
	// keyboard, and no turn will run in a terminal chat. Ordering in
	// updateKey already returns before this for the first two; this is the
	// same refusal for the paths that do not go through a key at all.
	if !ok || v.form != nil || v.closing || v.compacting || v.clearingQueue || v.chat == nil ||
		chatstate.Terminal(chatstate.State(v.chat.State)) ||
		tok.text == v.files.suppressed || v.skillsOwnTheMentionSigil() ||
		v.files.insideAccepted(tok.text, v.composer.Value()) {
		v.hideFiles()
		return nil
	}
	filter, want := v.files.mentionFilter(tok)
	if !want {
		v.hideFiles()
		return nil
	}
	if v.files.data == nil {
		v.hideFiles()
		return v.fetchFiles(tok)
	}
	if !v.files.canMention() {
		// The adapter cannot mention a file at all, so there is no picker to
		// offer and nothing to say about it (task 126 decision 38).
		v.hideFiles()
		return nil
	}
	v.files.filter, v.files.cursor = filter, -1
	v.files.build()
	if len(v.files.rows) == 0 {
		// Nothing matches, so nothing is drawn and nothing is said: every
		// `@` token is path-shaped, which is exactly what task 124 decision
		// 92 refuses to nag about, and `@lezli01` is the token that makes it
		// matter.
		v.hideFiles()
		return nil
	}
	v.files.open = true
	return nil
}

// skillsOwnTheMentionSigil reports a chat whose adapter claimed `@` as its
// *invoke* sigil, which stands the file picker down for that chat.
//
// The wire's word is authoritative (§5.5, task 124 decision 9), a skill
// invocation changes what the CLI does while a mention is an aid to typing,
// and no shipped adapter reports it — claude and cursor `/`, codex `$`
// (§9.1). It is one `if` against a case that has never shipped, kept because
// the alternative is two lists fighting over one token.
func (v *chatView) skillsOwnTheMentionSigil() bool {
	return v.skills.data != nil && v.skills.data.InvokeSigil == string(chatFileMentionSigil)
}

// hideFiles takes the picker off the screen and forgets the filter. The draft
// is untouched, because nothing here ever wrote to it.
func (v *chatView) hideFiles() {
	if !v.files.open && v.files.filter == "" {
		return
	}
	v.files.open = false
	v.files.reset()
	v.files.build()
}

// fetchFiles asks GET /v1/chats/{id}/files once, for the token that wants it.
//
// It is held to loadTimeout and not the skills probe's deadline: a listing is
// one `git ls-files` on the host, 10–30 ms at 50,000 files, with no agent CLI
// behind it (task 126 decision 40). It draws no loading row for the reason
// the inline skills probe draws none — the token may be prose — and a failure
// writes nothing.
//
// Task 126 decision 50 is the guard: a fetch starts only when there is no
// cached answer and none in flight, and a failure is remembered against the
// token that fired it, so typing `@src/m` cannot fire six requests. A token
// that still begins with the failed one is that same token still being typed.
func (v *chatView) fetchFiles(tok chatDraftToken) tea.Cmd {
	if v.files.loading || (v.files.failedFor != "" && strings.HasPrefix(tok.text, v.files.failedFor)) {
		return nil
	}
	if _, want := v.files.mentionFilter(tok); !want {
		return nil
	}
	client, id, token := v.client, v.chatID, tok.text
	if client == nil {
		return nil
	}
	v.files.loading = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		// No limit: the daemon's own ceiling is the bound (task 126 decision
		// 36), and `truncated` is what the title line reports from.
		files, err := client.ChatFiles(ctx, id, 0)
		return chatFilesMsg{chatID: id, token: token, files: files, err: err}
	}
}

// applyFiles folds one listing in. A result for another chat changes nothing,
// the way a late skills answer does (task 124 decision 76).
func (v *chatView) applyFiles(msg chatFilesMsg) {
	if msg.chatID != v.chatID {
		return
	}
	v.files.loading = false
	if msg.err != nil || msg.files == nil {
		v.files.failedFor = msg.token
		return
	}
	v.files.failedFor = ""
	v.files.data = msg.files
	v.syncInlineFiles()
}

// updateInlineFilesKey is the picker's keyboard. Like the inline skills
// list's it answers only the keys the list itself means something for, and
// reports whether it took the press: the composer keeps everything else,
// which is why this is its own binding context (task 124 decision 94).
func (v *chatView) updateInlineFilesKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	switch msg.String() {
	case "esc":
		// Nothing to undo — the list never wrote into the draft — and the
		// arrows go back to editing it (task 124 decision 90). The list
		// stays shut for this token until the token changes.
		if tok, ok := chatDraftTokenAt(&v.composer); ok {
			v.files.suppressed = tok.text
		}
		v.hideFiles()
		return nil, true
	case "up":
		v.files.move(-1)
		return nil, true
	case "down":
		v.files.move(1)
		return nil, true
	case "tab", "f2":
		v.acceptFile()
		return nil, true
	case "enter":
		if v.files.cursor < 0 {
			// Nothing is highlighted until the human walks into the list,
			// so `enter` still means what it meant before it opened.
			v.hideFiles()
			return v.sendCmd(), true
		}
		v.acceptFile()
		return nil, true
	}
	return nil, false
}

// acceptFile replaces the `@` token the human typed with the row's mention —
// the daemon's adapter's own bytes plus one space, cursor after the space.
//
// Replacing rather than inserting is task 124 decision 95, and the trailing
// space is its known cost: a token that already had a space after it ends up
// with two. Nothing is rebuilt here, which is what keeps claude's
// `@"path with spaces"` quoting rule in the adapter where it has one
// definition (task 126 decision 1).
//
// There is no after-accept note. A skill earns one because it *takes*
// arguments the human cannot see (issue #510 item 3); a path says what it is.
//
// It returns nothing, where acceptSkill returns a tea.Cmd: accepting a file
// asks the daemon for nothing, and a signature promising otherwise would be
// a command every caller has to remember to batch and none ever gets.
func (v *chatView) acceptFile() {
	row, ok := v.files.pick()
	if !ok {
		return
	}
	if row.disabled {
		v.status().note(row.reason, true)
		return
	}
	v.replaceDraftToken(row.insert + " ")
	v.files.remember(row.insert, v.composer.Value())
	v.hideFiles()
	// The token the list was suppressed on is gone, so the suppression goes
	// with it.
	v.files.suppressed = ""
}

// replaceDraftToken swaps the token under the cursor for text, leaving the
// cursor after it — decision 95's half of the inline accept.
//
// It goes through the composer's own key handling because the textarea
// exports neither a delete-word nor a way to put the cursor on a row:
// SetValue resets the widget and parks the cursor at the very end of the new
// value, and CursorUp walks *wrapped* lines, so counting rows back to the
// token's would land somewhere else entirely on a draft that wraps.
// Synthetic backspaces cannot disagree with the widget about where the
// cursor is.
//
// It is shared by every inline picker the composer draws, not the skills one
// alone (issue #554 decision 3): it stays a chatView method because the
// composer is the view's, while the token reader it calls is the core's.
func (v *chatView) replaceDraftToken(text string) {
	tok, ok := chatDraftTokenAt(&v.composer)
	if !ok {
		v.composer.InsertString(text)
		return
	}
	v.composer.SetCursorColumn(tok.end())
	for range tok.end() - tok.start {
		// The command a press returns is dropped on purpose: this is not a
		// key a human pressed, and the composer's cursor does not blink.
		v.composer, _ = v.composer.Update(synthKey("backspace"))
	}
	v.composer.InsertString(text)
}

// chatSkillsTimeout bounds one skill listing from this view. The client
// already holds GET /v1/chats/{id}/skills to its own three-minute probe
// deadline; this is the shorter one a human waiting at a composer will sit
// through before the note line says the probe failed.
const chatSkillsTimeout = 30 * time.Second

// chatHandoffKey opens the handoff form (task 074). It is a ctrl combination
// for the reason ctrl+r is: the composer owns every printable key, so a plain
// letter would be typed into the message.
const chatHandoffKey = "ctrl+t"

// handoffCmd opens the new-task form as this chat's handoff form. Nothing is
// written here: the form collects the task and the daemon does the whole
// transfer in one transaction.
func (v *chatView) handoffCmd() tea.Cmd {
	chat := v.chat
	if chat == nil {
		return nil
	}
	if chat.LinkedTaskID != nil {
		// The daemon refuses it too (409 chat_linked_to_task). Saying so here
		// is what stops a form being filled in for a transfer that cannot
		// happen: the worktree is the task's already.
		v.status().note(linkedChatDecline(*chat), true)
		return nil
	}
	if chat.State != "idle" {
		v.status().note("only an idle chat can be handed off to a task", true)
		return nil
	}
	seed := *chat
	return func() tea.Msg { return newTaskFromChatMsg{chat: seed} }
}

// askClose raises the close confirmation, for a chat opened on a task or on
// an issue (task 140 decision 3): a free chat ends by archive or hand-off,
// and the daemon refuses its close. It asks because a running turn is killed
// first and a closed chat takes no more messages — the worktree and the
// branch are untouched, and an issue chat's stay for the issue's next main
// task.
func (v *chatView) askClose() {
	chat := v.chat
	switch {
	case chat == nil:
		return
	case chat.LinkedTaskID == nil && chat.IssueID == nil:
		v.status().note("only a chat opened on a task or an issue can be closed — archive this one from the chats board", true)
	case chatstate.Terminal(chatstate.State(chat.State)):
		v.status().note("this chat is already "+chatStateLabel(chat.State), true)
	default:
		v.closing = true
		// The confirmation owns the next key, so an inline list under it
		// would be offering keys it will never get.
		v.hideInline("")
		v.hideFiles()
	}
}

// chatCloseAnswers is the close confirmation's answer keys, kept apart from
// the question so a wrap can never cut them (issue #801 F2).
const chatCloseAnswers = "(y/n)"

// closeQuestion is the confirmation's text: what closing does, and to whom.
// noteLines ends it with chatCloseAnswers.
func (v *chatView) closeQuestion() string {
	prompt := fmt.Sprintf("close this chat? task #%d unlocks, and its worktree and branch stay as they are", derefID(v.chat.LinkedTaskID))
	if v.chat.IssueID != nil {
		prompt = fmt.Sprintf("close this chat? issue #%d's main worktree is freed for its next main task, "+
			"uncommitted work and branch kept as they are", *v.chat.IssueID)
	}
	if v.runningTurn() != nil {
		prompt += " — the running turn is stopped first"
	}
	return prompt + queueDiscardNote(v.chat)
}

// promptKeys names the close confirmation's answers while it is up, so the
// root footer shows those and nothing else (#790): any other key leaves the
// question up (#1162).
func (v *chatView) promptKeys() promptAnswers {
	if v.closing && v.chat != nil && v.form == nil {
		return promptHint("y", "close", "n", "keep it open")
	}
	if v.compacting && v.chat != nil && v.form == nil {
		return promptHint("y", "compact", "n", "don't")
	}
	if v.raising && v.chat != nil && v.form == nil {
		return promptHint("y", "full-auto", "n", "stay restricted")
	}
	if v.clearingQueue && v.chat != nil && v.form == nil {
		return promptHint("y", "clear the queue", "n", "keep it")
	}
	// While a hunk reject waits, x and a answer "no": the footer offers the
	// answers instead of the pane's keys (review finding 4).
	if v.diff.open && v.diff.rejectAsk != nil {
		return promptHint("y", "revert the hunk", "n", "keep it")
	}
	return nil
}

// reopenForm brings back the question esc put away (issue #801 F7), with
// whatever was picked in it.
func (v *chatView) reopenForm() {
	if v.formAway == nil {
		return
	}
	v.form, v.formAway = v.formAway, nil
	v.hideInline("")
	v.hideFiles()
}

// chatFormAwayNote is the persistent line under the conversation while a
// question is put away: the agent is still waiting, and nothing else on
// screen says so or says how to answer.
const chatFormAwayNote = "the agent is waiting on an answer — alt+a reopens the question"

func (v *chatView) closeCmd() tea.Cmd {
	client, id := v.client, v.chatID
	if client == nil {
		v.status().result("not connected", true)
		return nil
	}
	v.status().result("closing…", false)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		defer cancel()
		chat, err := client.CloseChat(ctx, id)
		return chatClosedMsg{chatID: id, chat: chat, err: err}
	}
}

func (v *chatView) applyClosed(msg chatClosedMsg) tea.Cmd {
	if msg.chatID != v.chatID {
		return nil
	}
	if msg.err != nil {
		v.status().result(errString(msg.err), true)
		return nil
	}
	if msg.chat.IssueID != nil {
		v.status().result(fmt.Sprintf("chat closed — issue #%d's main worktree is free for its next main task", *msg.chat.IssueID), false)
	} else {
		v.status().result(fmt.Sprintf("chat closed — task #%d is unlocked", derefID(msg.chat.LinkedTaskID)), false)
	}
	return v.loadCmd()
}

// chatQueueHintPriority is where `enter queue` ranks in a live chat's footer:
// after `ctrl+x stop` and `pgup/pgdown scroll`, which must fit at 80 columns
// (spec §15, issue #801), and ahead of `ctrl+r detail`.
const chatQueueHintPriority = 4

// liveBindings keeps the ways this chat can end (task 119): close for a chat
// opened on a task, hand-off for a free one, and both for one opened on an
// issue (task 140 decision 3). What the daemon refuses is left out, because a
// footer offering it would describe a press that can only fail. Before the
// chat has loaded none is known, and none is offered.
//
// It drops every other key that would do nothing right now too (issue #801
// F5): send on a chat that has ended or not loaded — sendCmd refuses it
// there — steer outside a running turn, stop with no running turn, skills on a chat that has ended or not
// loaded, the reopen key with no question put away, ctrl+t task details in
// a chat's answer popup — only the task workspace answers it — and the
// composer's own keys while the close confirmation owns the keyboard.
//
// While a turn runs or waits on a question, enter queues rather than sends
// (task 156 decision 5), and the footer says so: `enter queue`. Steer is
// offered only beside a running turn, marked unavailable when the daemon says
// this chat cannot steer.
func (v *chatView) liveBindings(rows []binding) []binding {
	onIssue := v.chat != nil && v.chat.IssueID != nil
	closable := v.chat != nil && v.chat.LinkedTaskID != nil || onIssue
	free := v.chat != nil && v.chat.LinkedTaskID == nil
	ended := v.chat == nil || chatstate.Terminal(chatstate.State(v.chat.State))
	owned := v.closing || v.compacting || v.raising || v.clearingQueue || v.work.ask != nil || v.picker != nil || v.rewind != nil || v.form != nil
	live := v.chat != nil && (v.chat.State == string(chatstate.Running) || v.chat.State == string(chatstate.AwaitingInput))
	running := v.chat != nil && v.chat.State == string(chatstate.Running)
	out := make([]binding, 0, len(rows))
	for _, b := range rows {
		if b.context == ctxForm && b.key == "ctrl+t" {
			continue
		}
		if b.context != ctxChat {
			out = append(out, b)
			continue
		}
		switch {
		case b.key == chatCloseKey && !closable,
			b.key == chatHandoffKey && !free,
			b.key == "ctrl+x" && !v.stoppable(),
			b.key == chatRetryKey && (ended || owned || v.failedTurn() == nil),
			b.key == "tab" && ended,
			b.key == "alt+a" && v.formAway == nil,
			b.key == "enter" && ended,
			b.op == keymap.RunningWork && (len(v.workShown()) == 0 || owned),
			b.op == keymap.Steer && (!running || owned),
			b.op == keymap.ShellCommand && (!v.shellAvailable() || owned),
			// Not offered on a closed chat (task 167 decision 8), and nor
			// is forking one (rewindPaletteExtras).
			b.op == keymap.Rewind && (ended || owned),
			b.op == keymap.Compact && (v.chat == nil || v.compactCommand() == "" || v.chat.State != string(chatstate.Idle)),
			// An ended chat has no composer (#1054), so none of the keys
			// that edit, fill or configure one is offered (#1135); close and
			// hand-off are already done or no longer possible.
			ended && endedHidesRow(b),
			owned && (b.key == "enter" || b.key == "ctrl+j" || b.key == "tab"):
			continue
		}
		switch {
		case b.key == "enter" && live:
			// Ranked behind stop and the scroll keys: at 80 columns those
			// are what a reader of a running turn needs, and the composer's
			// placeholder already says enter queues (syncPlaceholder).
			b.hint, b.priority = "enter queue", chatQueueHintPriority
		case b.op == keymap.Steer && b.hint != "" && !v.chat.CanSteer:
			b.hint += " (unavailable)"
		}
		out = append(out, b)
	}
	return out
}

// queueHas reports whether the loaded queue still holds message id.
func (v *chatView) queueHas(id int64) bool {
	if v.queue == nil {
		return false
	}
	for i := range v.queue.Messages {
		if v.queue.Messages[i].ID == id {
			return true
		}
	}
	return false
}

// syncPlaceholder says in the composer what enter will do: send a turn, or
// queue the message behind the live one (task 156).
func (v *chatView) syncPlaceholder() {
	if v.chat != nil && (v.chat.State == string(chatstate.Running) || v.chat.State == string(chatstate.AwaitingInput)) {
		v.composer.Placeholder = "message… (enter queues it to run after the current turn)"
		return
	}
	v.composer.Placeholder = chatComposerPlaceholder
}

// sendRefusal says why a terminal chat in state s takes no message. Every
// live state takes one: idle sends it, running and awaiting_input queue it
// (task 156).
func sendRefusal(s chatstate.State) string {
	return "this chat is " + chatStateLabel(string(s)) + " and takes no more turns"
}

func (v *chatView) sendCmd() tea.Cmd {
	return v.sendMessage(strings.TrimSpace(v.composer.Value()))
}

// sendMessage sends message as the chat's next turn: the composer's draft, or
// the compact command (task 157), which takes exactly the same route and the
// same refusals.
func (v *chatView) sendMessage(message string) tea.Cmd {
	if message == "" {
		return nil
	}
	client, id := v.client, v.chatID
	if client == nil {
		v.status().result("not connected", true)
		return nil
	}
	// A chat that has not loaded has no state to check the send against,
	// and a failed load is not an empty chat (issue #801 F9): the draft is
	// kept and nothing is sent until the daemon has answered.
	if v.chat == nil {
		v.status().note("this chat has not loaded — nothing was sent", true)
		return nil
	}
	// A live chat takes the message too, and queues it behind the running
	// turn (task 156); only a terminal chat refuses here, with the draft
	// kept, the way close and hand-off are. A message sent while the agent
	// waits on a question never answers it — the popup does.
	if chatstate.Terminal(chatstate.State(v.chat.State)) {
		v.status().note(sendRefusal(chatstate.State(v.chat.State)), true)
		return nil
	}
	if v.sending {
		// Said, not silent (#1070): the draft stays for when it has gone.
		v.status().note("the last message is still being sent — this one waits in the composer", false)
		return nil
	}
	v.sending = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		defer cancel()
		sent, err := client.SendChat(ctx, id, message)
		return chatSentMsg{chatID: id, sent: message, result: sent, err: err}
	}
}

func (v *chatView) answerCmd(resp apiclient.InputResponse) tea.Cmd {
	client, id := v.client, v.chatID
	if client == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		defer cancel()
		return chatAnsweredMsg{chatID: id, err: client.AnswerChat(ctx, id, resp)}
	}
}

func (v *chatView) cancelCmd() tea.Cmd {
	client, id := v.client, v.chatID
	if client == nil || !v.stoppable() {
		return nil
	}
	what := "turn canceled"
	if v.runningTurn() == nil {
		what = "command canceled"
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		defer cancel()
		return chatCanceledMsg{chatID: id, what: what, err: client.CancelChat(ctx, id)}
	}
}

// recordSeqs is one turn's identity slice, stamped if some path installed its
// records without going through applyTranscript.
func (v *chatView) recordSeqs(seq int) []int64 {
	seqs := v.stamp.fit(v.turnSeqs[seq], len(v.turnRecords[seq]))
	if v.turnSeqs == nil {
		v.turnSeqs = map[int][]int64{}
	}
	v.turnSeqs[seq] = seqs
	return seqs
}

// resolveDoc answers a copy pick from the conversation as it stands now.
func (v *chatView) resolveDoc(seq int64) (string, bool) {
	for i := range v.turns {
		t := v.turns[i].Seq
		if text, ok := resolveDocs(v.turnRecords[t], v.recordSeqs(t), seq); ok {
			return text, true
		}
	}
	return "", false
}

// ended is whether the chat is terminal: closed, archived or handed off. It
// takes no more turns, so it has no composer (#1054).
func (v *chatView) ended() bool {
	return v.chat != nil && chatstate.Terminal(chatstate.State(v.chat.State))
}

// endedChatNote says an ended chat takes no text.
func endedChatNote(chat *apiclient.Chat) string {
	return sendRefusal(chatstate.State(chat.State)) + " — nothing typed here can be sent"
}

// endedChatLine is what an ended chat draws where the composer was: that it
// takes no more turns, and the keys that still do something with it.
func endedChatLine(chat *apiclient.Chat, width int) []string {
	var keys []string
	add := func(key, label string) {
		if key != "" {
			keys = append(keys, styleKey.Render(key)+" "+label)
		}
	}
	add(opName(keymap.ExportChat), "export")
	add(copyPickKey, "copy")
	add(chatSearchKey, "search")
	add(opName(keymap.ChatMarkdown), "Markdown")
	out := []string{" " + styleDim.Render(ansi.Truncate("this chat is "+chatStateLabel(chat.State)+" and takes no more turns", max(width-1, 1), "…"))}
	if len(keys) > 0 {
		out = append(out, " "+ansi.Truncate(strings.Join(keys, styleDim.Render(" · ")), max(width-1, 1), "…"))
	}
	return out
}

// chatRetryKey sends the failed turn's prompt again (#1070): before it, the
// route was ↑ on an empty composer, then enter.
const chatRetryKey = "alt+l"

// failedTurn is the newest turn when it failed, nil otherwise: the one a
// retry is about.
func (v *chatView) failedTurn() *apiclient.ChatTurn {
	if n := len(v.turns); n > 0 && v.turns[n-1].FailReason != "" && v.turns[n-1].State != "running" {
		return &v.turns[n-1]
	}
	return nil
}

// retryFailedTurn sends the failed turn's prompt as the next turn, by the
// route any send takes and with its refusals.
func (v *chatView) retryFailedTurn() tea.Cmd {
	t := v.failedTurn()
	if t == nil {
		v.status().note("the last turn did not fail — nothing to retry", false)
		return nil
	}
	if strings.TrimSpace(t.Prompt) == "" {
		v.status().note("the failed turn has no prompt to send again", false)
		return nil
	}
	if v.resending == t.Seq {
		// Once per resend (#1149), the way the forms submit once per
		// request (#1052, #1134).
		v.status().note("already sent again — waiting for the new turn", false)
		return nil
	}
	cmd := v.sendMessage(t.Prompt)
	if cmd != nil {
		v.resending = t.Seq
	}
	return cmd
}

// failedTurnTitle is a failed turn's reason as a title (#1150): the catalogue's,
// or for the two reasons only a chat turn fails with — which the catalogue
// leaves to chats — their words.
func failedTurnTitle(reason string) string {
	switch reason {
	case "session_lost":
		return "session lost"
	case "checkpoint_failed":
		return "checkpoint failed"
	}
	return reasons.Explain(reason).Title
}

// failedTurnText is a failed turn's one account of what went wrong: the
// reason's title with its code beside it — the code is what the logs, the API
// and the troubleshooting guide's headings are keyed by — then the agent's
// message. The chat and the chats board's preview both print it (#1150).
func failedTurnText(t apiclient.ChatTurn) string {
	text := t.FailReason
	if title := failedTurnTitle(t.FailReason); title != t.FailReason {
		text = title + " (" + t.FailReason + ")"
	}
	if t.ErrorMessage != "" {
		text += ": " + t.ErrorMessage
	}
	return text
}

// failedTurnMeaning is what a failed turn's reason means for a chat turn
// (#1149). The reasons catalogue is worded for tasks and steps and leaves
// chat reasons to chats (its doc.go), so a stop reads as a stopped turn here
// rather than "a human cancelled the task", and the reasons only a chat turn
// fails with are worded here; the rest mean what they mean for a step.
func failedTurnMeaning(reason string) string {
	switch reason {
	case "canceled":
		return "The turn was stopped before it finished, and its agent process was killed."
	case "session_lost":
		return "The agent CLI no longer knows this conversation's session, so it could not resume it."
	case "checkpoint_failed":
		return "vincent could not snapshot the chat's worktree before the turn, so the agent never started."
	}
	return reasons.Explain(reason).Meaning
}

// failedTurnNext is the next step a failed turn's reason calls for.
func failedTurnNext(reason string) string {
	retry := keyText(chatRetryKey) + " sends the same prompt again"
	switch reason {
	case "usage_limit":
		return "the quota comes back on its own; once it has, " + retry
	case "agent_unauthenticated":
		return "log the agent CLI in, then " + retry
	case "agent_unavailable": // the chat reason's spelling (#1149)
		return "install the agent CLI or pick another agent, then " + retry
	case "session_lost":
		return "the agent no longer has this conversation; " + retry + " in a fresh session"
	}
	return retry
}

// endedComposerOp names the composer operation key performs, for the keys an
// ended chat refuses with a word rather than passing on to a composer it
// does not draw (#1135); "" for every other key. Stash, model and mode say
// why themselves (toggleStash, openSettingsPicker, toggleMode).
func endedComposerOp(key string) string {
	switch key {
	case opKey(keymap.ComposeEditor):
		return "editor"
	case opKey(keymap.PromptHistory):
		return "history"
	case "ctrl+j", "shift+enter", "alt+enter":
		return "newline"
	case chatQueueEditKey, chatRecallDownKey:
		return "recall"
	}
	return ""
}

// endedHidesRow is whether an ended chat's footer, help and palette leave
// row out (#1135): the composer's keys, and close and hand-off, which an
// ended chat has already been through or can no longer take.
func endedHidesRow(b binding) bool {
	switch b.op {
	case keymap.Stash, keymap.PromptHistory, keymap.ComposeEditor, keymap.ChatModel, keymap.ChatMode:
		return true
	}
	switch b.key {
	case "ctrl+j", "ctrl+v", chatCloseKey, chatHandoffKey,
		chatQueueEditKey, chatRecallDownKey, chatQueueDeleteKey, chatQueueResumeKey, chatQueueClearKey:
		return true
	}
	return false
}
