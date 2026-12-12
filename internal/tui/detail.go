package tui

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

const (
	// maxRecords bounds the output pane's memory. §18 allows an agent to emit
	// gigabytes; the transcript on disk stays the complete record and the
	// pane keeps the end of it.
	maxRecords = 5000
	// maxBufferedChunks bounds chunks held for an attempt the view has not
	// fetched yet. The hold lasts one refetch, so this is a safety valve, not
	// a queue.
	maxBufferedChunks = 500
	// maxLiveTail bounds the now-line's side buffer (task 129.9). It feeds
	// one line, so it keeps only enough records for the renderer to find the
	// last non-blank one.
	maxLiveTail = 32
	// detailRefreshDebounce coalesces a burst of events for this task into
	// one refetch, matching the board.
	detailRefreshDebounce = 150 * time.Millisecond
)

// detailFocus is which pane the keyboard drives. The shell maps its panel
// focus onto it; the answer form is a popup the shell owns (T3.10), not a
// focus target.
type detailFocus int

const (
	focusTimeline detailFocus = iota
	focusOutput
)

// detailTab is which pane the lower half shows.
type detailTab int

const (
	tabOutput detailTab = iota
	tabDiff
)

// Detail messages.
type (
	// detailLoadedMsg carries a completed task fetch. seq orders concurrent
	// fetches — an older response landing late must not clobber a newer one
	// (zero = untracked, for tests that build the message directly).
	detailLoadedMsg struct {
		id   int64
		seq  uint64
		task apiclient.TaskDetail
		err  error
	}
	// detailTranscriptMsg carries one attempt's transcript window.
	detailTranscriptMsg struct {
		runID   int64
		records []apiclient.TranscriptRecord
		next    int64
		err     error
	}
	// detailRefreshMsg fires when the debounce window closes.
	detailRefreshMsg struct{ id int64 }
	// taskNoteMsg is one note from the per-task stream.
	taskNoteMsg struct {
		taskID int64
		note   apiclient.Note
	}
	// taskStreamDoneMsg reports the per-task note channel closed.
	taskStreamDoneMsg struct{}
	// detailTickMsg advances the in-progress indicator's frame (task 089).
	// Render-only: it asks the daemon nothing.
	detailTickMsg time.Time
	// viewActivatedMsg and viewDeactivatedMsg tell a view it came on or off
	// screen. The shell translates them for the detail sub-model, whose live
	// subscription must not stay open for a task nobody is watching.
	viewActivatedMsg   struct{ id viewID }
	viewDeactivatedMsg struct{ id viewID }
)

// detail is the §15 task-detail view: the step timeline above, the output of
// the selected attempt below. PR K adds the diff tab and the action bar to
// the same shell.
type detail struct {
	// pullRecord is the daemon's record of the task's linked pull request,
	// which the workspace fetched (taskView.applyPull) — the one source of
	// the URL the copy picker offers (#1156). Nil until it arrives, and when
	// nothing is linked.
	pullRecord *apiclient.GitHubPullRequest
	// find is the Output pane's search (#1074); feedLines is the content it
	// last built, which the search scans, and findShown what the viewport
	// holds with the current match drawn, so a render only re-sets it when
	// the match moved.
	find      paneFind
	feedLines []string
	findShown string
	findJump  bool
	ctx       context.Context
	client    *apiclient.Client
	now       func() time.Time

	taskID  int64
	task    apiclient.TaskDetail
	loaded  bool
	loadErr error
	// stateHint is the board row's state at open time: it decides whether
	// the subscription opens before the authoritative fetch lands (§13.3 —
	// only a running task has live output worth a stream).
	stateHint string

	// selectedRun tracks the attempt under the cursor by id, so a refresh
	// that adds or reorders rows cannot silently select a different one.
	selectedRun int64
	// selectedLane is the fan-out lane row the timeline's cursor is on, and
	// laneAnchor the attempt it was chosen from; cursorLane says whether the
	// pair still holds (timelinelanes.go).
	selectedLane int64
	laneAnchor   int64
	focus        detailFocus
	tab          detailTab
	active       bool

	// actions is the §6 action bar — the shell's shared instance, rendered
	// by the footer (T3.12); form is the §7.4 answer form, present exactly
	// while the task is parked on a request.
	actions *actionBar
	form    *answerForm
	// repair is the §6 repair form (task 025). Unlike form it is never
	// synthesized from task state: a human opens it with a key, and it closes
	// when they submit or escape.
	repair *repairForm
	// followUp is the §6 follow-up form (task 027), opened the same way and
	// on the same terms as the repair form — by a human pressing a key on a
	// task the daemon offers the action on.
	followUp *followUpForm
	diff     diffPane
	// exec runs $EDITOR for edit+retry, injected so the path is testable
	// without a terminal.
	exec execFunc

	vp viewport.Model
	// sel is the selection being dragged over the pane, or the last one made
	// (task 173), and quick the alt+y walk over its code blocks.
	sel   textSel
	quick quickCopy
	// displayRun is the attempt the output pane is showing; records are its
	// transcript, nextOffset the position to resume from.
	displayRun   int64
	records      []apiclient.TranscriptRecord
	nextOffset   int64
	fetching     bool
	fetchErr     error
	noTranscript bool
	truncated    bool
	// buffer holds chunks for an attempt not yet fetched — a step that
	// advanced while the refetch was in flight. Dropping them would lose the
	// first moments of every step.
	buffer []apiclient.OutputNote
	// liveTail is the newest few records of liveRun, the attempt the per-task
	// stream last delivered output for, whichever attempt the pane displays
	// (task 129.9). It is what the workspace's now-line reads when the
	// displayed attempt is not the live one; it is never fetched — an empty
	// tail says nothing until a chunk arrives (T3.2).
	liveRun  int64
	liveTail []apiclient.TranscriptRecord

	// level is how much of each record the output pane shows (§15 `v`). It
	// is a pointer to the session's one holder rather than a value owned
	// here: switching attempts or tasks must not silently reset what a reader
	// chose to look at, and neither must walking into the chat workspace and
	// back (task 071 decision 3).
	level *levelHolder
	// raw is the session's rendered/raw choice, shared with the chat
	// workspace the same way the level is (task 076 decision 2).
	raw *rawHolder
	// links is the session's `tui.hyperlinks`, shared with the chat
	// workspace (task 111). builtLinks is what the pane was last built with,
	// so a config change that lands while the pane is up rebuilds it.
	links      *hyperlinkHolder
	builtLinks bool
	// builtLevel is the level the pane was last built with. A `v` press
	// marks the pane dirty itself; `tui.output.level` arriving from the
	// daemon (task 129.11) does not, so it is noticed at render time the way
	// builtLinks is.
	builtLevel outputLevel

	following bool
	newLines  int
	// installed is whether the displayed attempt's first transcript window
	// has arrived, and land whether the next build must position a finished,
	// failed attempt at its failure (#597). Landing happens once per
	// attempt: a later rebuild keeps a paused reader's anchor (#291).
	installed bool
	land      bool
	// ticking guards the in-progress indicator's tick loop, and frame is the
	// glyph it is on (task 089). Cleared on every tick and re-armed only
	// while the displayed attempt is live, so a workspace on a finished task
	// arms nothing — the opposite of board.go's arm-once ticker, which is
	// right there because its elapsed column always has something to count.
	ticking bool
	frame   int
	// outputDirty marks the rendered content stale; the pane rebuilds on the
	// next frame rather than on every appended chunk.
	outputDirty bool
	builtWidth  int
	// seqs is the client-assigned identity of each record in d.records,
	// stamped on ingest and pruned with it, and stamp is where they come
	// from (#291). anchors is the last build's per-line provenance, which is
	// what a paused pane restores its position from.
	stamp   seqStamp
	seqs    []int64
	anchors []lineAnchor
	// mdcache memoizes rendered assistant documents for this pane.
	mdcache mdCache
	// expandedCalls are the tool calls of the displayed attempt a reader
	// unfolded with enter (task 168.4), by call id; an attempt change
	// starts them all folded again.
	expandedCalls map[string]bool

	notes      <-chan apiclient.Note
	stopStream context.CancelFunc
	streamID   int64
	// openStream opens the per-task stream; injected so tests can count
	// subscriptions without a server (T3.10 done-when: holding `down`
	// across the table opens one, not one per row).
	openStream func(ctx context.Context, id int64, opts apiclient.StreamOptions) <-chan apiclient.Note

	refreshPending bool
	// loadSeq stamps outgoing fetches; appliedSeq is the newest installed.
	loadSeq    uint64
	appliedSeq uint64

	// laneRows are this task's fan-out lanes (§7.6), handed down by the
	// workspace so the header and the fan_out step row can name the lane
	// that blocked the join *and* what that lane's own block reason was —
	// the one fact the engine's message does not carry (#316). Empty for
	// every task that is not a fan-out parent, which is nearly all of them.
	laneRows []apiclient.Task
	// laneKids are the own lanes of a lane that fanned out itself, fetched
	// when its timeline row unfolds; laneOpen says which rows are unfolded
	// (timelinelanes.go).
	laneKids map[int64][]apiclient.Task
	laneOpen map[int64]bool

	// timelineTop and visibleRuns are the last-rendered timeline geometry,
	// kept so a click can name the attempt on the line it landed on.
	timelineTop int
	visibleRuns []int64
	// timelineOffset is the first drawn line of the windowed timeline, kept
	// across renders so the window moves only when the selection leaves it
	// (#799 W11). timelinePage is how many cursor stops that window showed —
	// the distance pgup/pgdown move the selection.
	timelineOffset int
	timelinePage   int
	// timelineFolds records the iteration and round tiers a reader has opened
	// or closed in the Steps & Attempts timeline. It holds *decisions only*:
	// a tier that is absent renders at the arrival default, latest-open (task
	// 016 decision 14), which is what lets a tier arriving mid-run open by
	// itself while a refresh cannot close one the reader opened. `open` and
	// `deselect` clear it, so another task starts at the default again.
	timelineFolds map[tierKey]bool

	width, height int
}

func newDetail(ctx context.Context, level *levelHolder, raw *rawHolder, links *hyperlinkHolder) *detail {
	return &detail{
		ctx:       ctx,
		now:       time.Now,
		vp:        viewport.New(),
		level:     level,
		raw:       raw,
		links:     links,
		following: true,
		actions:   &actionBar{},
		diff:      newTaskDiffPane(),
		exec:      tea.ExecProcess,
	}
}

// setClient wires the view to a connected daemon. Called again on reconnect,
// which is when a fresh load and a fresh subscription are exactly right.
func (d *detail) setClient(c *apiclient.Client) tea.Cmd {
	d.client = c
	d.openStream = c.StreamTask
	if d.taskID == 0 {
		return nil
	}
	return tea.Batch(d.loadCmd(), d.syncStream())
}

// update handles the message and then re-arms the in-progress indicator if
// the attempt on screen is still live. One arming site, for the reason
// chatView.update gives: a load, a stream note and a cursor move all change
// whether something is running.
func (d *detail) update(msg tea.Msg) tea.Cmd {
	cmd := d.updateMsg(msg)
	return tea.Batch(cmd, d.armTick())
}

// armTick starts the tick loop if the displayed attempt is live and one is not
// already in flight.
//
// The gate is liveness, not step type. The issue says "a running agent step",
// but a long `command:` step is silent for exactly the same reason and for
// exactly as long, so what earns the indicator is that the attempt is still
// producing output — which is what StepRun.Live() already means.
//
// It stops by not re-arming; a stray tick is a no-op, since tea.Tick cannot be
// cancelled.
func (d *detail) armTick() tea.Cmd {
	if d.ticking || !d.runByID(d.displayRun).Live() {
		return nil
	}
	d.ticking = true
	return tea.Tick(SpinnerTick, func(t time.Time) tea.Msg { return detailTickMsg(t) })
}

func (d *detail) updateMsg(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		d.width, d.height = msg.Width, msg.Height
		return nil
	case detailLoadedMsg:
		return d.applyLoaded(msg)
	case laneKidsMsg:
		d.applyLaneKids(msg)
		return nil
	case taskCreatedMsg:
		// The 201's advisory findings — a catalog-unknown model, say. The
		// task exists and will run, so this is a status line, not an error.
		var notes []string
		if len(msg.task.Warnings) > 0 {
			notes = append(notes, "created with warnings: "+strings.Join(msg.task.Warnings, "; "))
		}
		// A main task the issue's main worktree is busy for (task 134
		// decision 10): the issue was free when the form opened and taken by
		// submit, so say what the CLI says.
		if id := msg.task.MainWorktreeOccupantTaskID; id != nil {
			notes = append(notes, "queued behind #"+strconv.FormatInt(*id, 10)+
				" (main worktree busy); a separate worktree would run now")
		}
		if id := msg.task.MainWorktreeOccupantChatID; id != nil {
			notes = append(notes, "queued behind chat "+strconv.FormatInt(*id, 10)+
				" (main worktree busy); a separate worktree would run now")
		}
		if len(notes) > 0 {
			d.actions.setStatus(strings.Join(notes, " · "), false)
		}
		return nil
	case detailTranscriptMsg:
		d.applyTranscript(msg)
		return nil
	case detailTickMsg:
		// Render-only: update's armTick decides whether the attempt is still
		// live enough to keep animating.
		d.ticking = false
		d.frame++
		return nil
	case detailRefreshMsg:
		if msg.id != d.taskID {
			return nil
		}
		d.refreshPending = false
		return d.loadCmd()
	case noteMsg:
		// The global stream drives refreshes; the per-task stream is for live
		// output. One refresh trigger, not two.
		return d.updateGlobalNote(msg.note)
	case taskNoteMsg:
		return d.updateTaskNote(msg)
	case taskStreamDoneMsg:
		return nil
	case diffLoadedMsg:
		d.diff.apply(msg)
		return nil
	case actionResultMsg:
		return d.applyAction(msg)
	case taskChatOpenedMsg:
		if msg.taskID != d.taskID {
			return nil
		}
		d.actions.applyChat(msg)
		d.refreshPending = false
		return d.loadCmd()
	case editRetryMsg:
		return d.applyEdit(msg)
	case repairAgentsLoadedMsg:
		if d.repair != nil {
			d.repair.applyAgents(msg)
		}
		return nil
	case repairEditMsg:
		if d.repair != nil {
			d.repair.applyEdit(msg)
		}
		return nil
	case followUpLoadedMsg:
		if d.followUp != nil {
			d.followUp.applyLoaded(msg)
		}
		return nil
	case followUpEditMsg:
		if d.followUp != nil {
			d.followUp.applyEdit(msg)
		}
		return nil
	case transcriptOpenedMsg:
		// Nothing to apply — the file was only read. A failed viewer is worth
		// saying, since the terminal handover leaves no other trace of it.
		if msg.err != nil {
			d.actions.setStatus("transcript viewer: "+errString(msg.err), true)
		}
		return nil
	case tea.KeyPressMsg:
		return d.updateKey(msg)
	}
	return nil
}

// applyAction records what an action did and refetches: the response already
// carries the new state, and the refetch picks up everything hanging off it
// (a new step row, a cleared pending request, a 409's real state).
func (d *detail) applyAction(msg actionResultMsg) tea.Cmd {
	if msg.taskID != d.taskID {
		return nil
	}
	d.actions.applyResult(msg)
	if msg.action == actionForceDelete && msg.err == nil {
		// The task is gone (task 153): there is nothing left to show here.
		return backToTab
	}
	if msg.action == apiclient.ActionRepair && d.repair != nil {
		if msg.err != nil {
			// Same reasoning as the answer form: keep what was typed on
			// screen rather than making the human write it again.
			d.repair.submitting = false
			d.repair.err = errString(msg.err)
		} else {
			d.repair = nil
		}
	}
	if msg.action == apiclient.ActionFollowUp && d.followUp != nil {
		if msg.err != nil {
			// Same reasoning as the repair form: keep what was typed on
			// screen rather than making the human write it again.
			d.followUp.submitting = false
			d.followUp.err = errString(msg.err)
		} else {
			d.followUp = nil
		}
	}
	if msg.action == apiclient.ActionAnswer && msg.err != nil && d.form != nil {
		// The daemon refused the answer: keep the form and its typed values on
		// screen, since re-entering them is the last thing a human wants.
		d.form.submitting = false
		d.form.err = errString(msg.err)
	}
	d.refreshPending = false
	return d.loadCmd()
}

// open switches the view to a task, discarding everything about the last
// one. stateHint is the board row's state, deciding whether the stream
// opens before the fetch confirms the task is running.
func (d *detail) open(id int64, stateHint string) tea.Cmd {
	if id == d.taskID {
		return nil
	}
	d.taskID = id
	d.stateHint = stateHint
	d.task = apiclient.TaskDetail{}
	d.loaded, d.loadErr = false, nil
	d.selectedRun, d.displayRun = 0, 0
	d.timelineFolds = nil // the folds a reader opened belong to that task
	// So is where they scrolled the timeline to (review F20).
	d.timelineOffset, d.timelinePage = 0, 0
	d.resetOutput()
	d.buffer = nil // held output belongs to the task being left
	d.focus = focusTimeline
	d.tab = tabOutput
	d.actions.clear()
	d.form, d.repair, d.followUp = nil, nil, nil
	// A search belongs to the task it was typed on (#1154).
	d.find.end()
	d.diff.openTask(id)
	return tea.Batch(d.loadCmd(), d.syncStream())
}

// deselect drops the task without opening another: the table cursor moved
// and the settle window is still open. The subscription is torn down here,
// immediately — an explicit unsubscribe on move (PR P decision) — while any
// new subscription waits for the settle.
func (d *detail) deselect() {
	d.taskID = 0
	d.stateHint = ""
	d.task = apiclient.TaskDetail{}
	d.loaded, d.loadErr = false, nil
	d.selectedRun, d.displayRun = 0, 0
	d.timelineFolds = nil
	d.timelineOffset, d.timelinePage = 0, 0
	d.resetOutput()
	d.buffer = nil
	d.liveRun, d.liveTail = 0, nil
	d.find.end() // #1154, as open
	d.actions.clear()
	d.form, d.repair, d.followUp = nil, nil, nil
	d.syncStream()
}

// resetOutput clears the pane for a different attempt. It deliberately keeps
// the held-chunk buffer: switching to a newly started attempt is exactly the
// case those chunks were held for, and drainBuffer discards whatever belongs
// to another attempt.
func (d *detail) resetOutput() {
	d.records = nil
	d.seqs = nil
	d.anchors = nil
	d.nextOffset = 0
	d.fetching = false
	d.fetchErr = nil
	d.noTranscript = false
	d.truncated = false
	d.following = true
	d.newLines = 0
	d.installed = false
	d.land = false
	d.outputDirty = true
	d.expandedCalls = nil
	d.vp.SetContent("")
}

func (d *detail) loadCmd() tea.Cmd {
	client, id := d.client, d.taskID
	if client == nil || id == 0 {
		return nil
	}
	d.loadSeq++
	seq := d.loadSeq
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		task, err := client.GetTask(ctx, id)
		return detailLoadedMsg{id: id, seq: seq, task: cleanTaskDetail(task), err: err}
	}
}

// scheduleRefresh opens a debounce window, or does nothing if one is open.
func (d *detail) scheduleRefresh() tea.Cmd {
	if d.refreshPending || d.taskID == 0 {
		return nil
	}
	d.refreshPending = true
	id := d.taskID
	return tea.Tick(detailRefreshDebounce, func(time.Time) tea.Msg {
		return detailRefreshMsg{id: id}
	})
}

// applyLoaded installs a fetched task and decides what the cursor and the
// output pane should now be showing.
func (d *detail) applyLoaded(msg detailLoadedMsg) tea.Cmd {
	if msg.id != d.taskID {
		return nil // a fetch for a task the view has already left
	}
	if msg.seq != 0 && msg.seq <= d.appliedSeq {
		return nil // a slower, older fetch landing after a newer one
	}
	if msg.err != nil {
		// Keep what is on screen: a failed refresh is not a lost connection,
		// and blanking a running task's timeline over one 500 destroys the
		// view exactly when it is being watched.
		d.loadErr = msg.err
		return nil
	}
	// Whether the cursor was tracking the live attempt decides whether it
	// follows a step advance or stays where the user put it.
	wasLive := d.selectedRun == 0 || d.runByID(d.selectedRun).Live()

	d.loadErr = nil
	d.loaded = true
	d.task = msg.task
	d.appliedSeq = msg.seq
	d.syncForm()
	// The feed folds every attempt the pane is not showing from these rows
	// (task 168.4), so a refresh can change it without a record arriving.
	d.outputDirty = true

	runs := d.attempts()
	if len(runs) == 0 {
		d.selectedRun = 0
		// The authoritative state may disagree with the hint the open used —
		// a task that stopped running drops its stream, one that started
		// gains it.
		return d.syncStream()
	}
	if wasLive || d.runIndex(d.selectedRun) < 0 {
		d.selectedRun = runs[len(runs)-1].ID
	}
	return tea.Batch(d.syncOutput(), d.syncStream())
}

// running reports whether the task has live output worth a stream: the
// loaded state when there is one, the board row's hint before that.
func (d *detail) running() bool {
	if d.loaded {
		return d.task.State == stateRunning
	}
	return d.stateHint == stateRunning
}

// syncForm keeps the answer form in step with the task: it exists exactly
// while a request is pending, and survives a refresh that did not change the
// request, so a refetch mid-typing does not discard what was typed.
func (d *detail) syncForm() {
	req, ok, err := d.task.PendingRequest()
	if err != nil || !ok {
		d.form = nil
		return
	}
	if d.form != nil && d.form.sameRequest(req) {
		return
	}
	// The form exists as state; it renders as a popup the human opens. It
	// never steals focus — auto-opening under a keystroke is how an answer
	// gets lost (§15).
	d.form = newAnswerForm(req)
}

// syncOutput makes the output pane match the selected attempt, fetching its
// transcript when the selection moved.
func (d *detail) syncOutput() tea.Cmd {
	if d.selectedRun == 0 || d.selectedRun == d.displayRun {
		return nil
	}
	run := d.runByID(d.selectedRun)
	d.displayRun = d.selectedRun
	d.resetOutput()
	// A manual gate or a skipped step never opened a transcript; there is
	// nothing to fetch and saying so beats an empty pane.
	if run.TranscriptPath == nil {
		d.noTranscript = true
		return nil
	}
	d.following = run.Live()
	d.fetching = true
	return d.transcriptCmd(d.displayRun, apiclient.TranscriptOptions{Tail: apiclient.DefaultTailBytes})
}

func (d *detail) transcriptCmd(runID int64, opts apiclient.TranscriptOptions) tea.Cmd {
	client, taskID := d.client, d.taskID
	if client == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		recs, next, err := client.Transcript(ctx, taskID, runID, opts)
		return detailTranscriptMsg{runID: runID, records: recs, next: next, err: err}
	}
}

// applyTranscript installs a fetched window and closes the catch-up seam:
// buffered chunks the fetch already covered are dropped by offset, and the
// rest are appended in order.
func (d *detail) applyTranscript(msg detailTranscriptMsg) {
	if msg.runID != d.displayRun {
		return
	}
	d.fetching = false
	if msg.err != nil {
		d.fetchErr = msg.err
		return
	}
	d.fetchErr = nil
	d.records = msg.records
	d.seqs = d.stamp.take(len(msg.records))
	d.nextOffset = msg.next
	d.drainBuffer()
	d.outputDirty = true
	if !d.installed {
		d.installed = true
		run := d.runByID(d.displayRun)
		d.land = run.FinishedAt != nil && run.State != "succeeded"
	}
}

// drainBuffer appends held chunks belonging to the displayed attempt that the
// transcript fetch did not already cover.
func (d *detail) drainBuffer() {
	if len(d.buffer) == 0 {
		return
	}
	kept := d.buffer[:0]
	for _, note := range d.buffer {
		if note.RunID != d.displayRun {
			continue // another attempt's output; durable in its own transcript
		}
		if note.Offset <= d.nextOffset {
			continue // the fetch already covered this line
		}
		d.appendChunk(note)
	}
	d.buffer = kept[:0]
}

// appendChunk turns one live chunk into a record and advances the resume
// offset, so a later fetch and this stream cannot double-count a line.
func (d *detail) appendChunk(note apiclient.OutputNote) {
	rec := recordFromChunk(note)
	d.records = append(d.records, rec)
	d.seqs = append(d.seqs, d.stamp.take(1)...)
	if len(d.records) > maxRecords {
		d.records = d.records[len(d.records)-maxRecords:]
		d.seqs = d.seqs[len(d.seqs)-maxRecords:]
		d.truncated = true
	}
	if note.Offset > d.nextOffset {
		d.nextOffset = note.Offset
	}
	if !d.following {
		d.newLines++
	}
}

// updateGlobalNote reacts to the shell's stream: any durable event about this
// task means the timeline may have changed.
func (d *detail) updateGlobalNote(n apiclient.Note) tea.Cmd {
	if c, ok := n.(apiclient.ConnectedNote); ok && c.Reset && d.taskID != 0 {
		// A restored event history (issue #1001): no event will say what
		// changed, so re-read the task.
		return d.scheduleRefresh()
	}
	ev, ok := n.(apiclient.EventNote)
	if !ok || d.taskID == 0 {
		return nil
	}
	// A linked chat opening or closing names its task only in the payload
	// (task 119), and it is the one change to the task's `open_chat_id` and
	// available_actions that no task event announces.
	if id, ok := lockEventTask(ev.Event); ok && id == d.taskID {
		return d.scheduleRefresh()
	}
	if ev.Event.TaskID == nil || *ev.Event.TaskID != d.taskID {
		return nil
	}
	// A step that moved on changed the worktree, so a diff that was read is
	// read again (#1074); the fetch guard keeps a burst to one at a time.
	if d.diff.loaded && !d.diff.review && d.diff.taskID == d.taskID &&
		(ev.Event.Type == "task.step_advanced" || ev.Event.Type == "task.state_changed") {
		return tea.Batch(d.scheduleRefresh(), d.diff.fetch(d.client))
	}
	return d.scheduleRefresh()
}

// updateTaskNote handles the per-task stream: live output, and a reconnect
// that means live output was missed while the connection was down.
func (d *detail) updateTaskNote(msg taskNoteMsg) tea.Cmd {
	if msg.taskID != d.streamID {
		return nil // a note from a subscription already torn down
	}
	cmds := []tea.Cmd{waitTaskNote(d.notes, msg.taskID)}
	switch n := msg.note.(type) {
	case apiclient.OutputNote:
		cmds = append(cmds, d.handleChunk(n))
	case apiclient.ConnectedNote:
		// Live output is not replayable, so the only honest catch-up after a
		// gap is to re-read the transcript (§13.3).
		if d.displayRun != 0 && !d.noTranscript {
			d.fetching = true
			cmds = append(cmds, d.transcriptCmd(d.displayRun,
				apiclient.TranscriptOptions{Tail: apiclient.DefaultTailBytes}))
		}
	case apiclient.EventNote, apiclient.DisconnectedNote:
		// Durable events arrive on the shell's stream, which already drives
		// the refresh; a drop is visible there too.
	}
	return tea.Batch(cmds...)
}

// handleChunk routes one live-output chunk. A chunk for the displayed
// attempt appends (unless a fetch is in flight, which owns the seam); a
// chunk for an attempt the view has not seen yet is held and forces an
// immediate refetch rather than being dropped.
func (d *detail) handleChunk(n apiclient.OutputNote) tea.Cmd {
	d.feedLiveTail(n)
	switch {
	case d.fetching:
		d.hold(n)
		return nil
	case n.RunID == d.displayRun:
		if n.Offset > d.nextOffset {
			d.appendChunk(n)
			d.outputDirty = true
		}
		return nil
	case d.runIndex(n.RunID) < 0:
		// An attempt that started since the last fetch: hold its output and
		// go get the step row that explains it, without the debounce.
		d.hold(n)
		d.refreshPending = false
		return d.loadCmd()
	default:
		return nil // a known attempt the user is not looking at
	}
}

// feedLiveTail keeps the now-line's side buffer: every chunk on the stream,
// whichever attempt is displayed. A chunk for a different attempt starts the
// tail over, because the stream only carries output for the attempt running
// now.
func (d *detail) feedLiveTail(n apiclient.OutputNote) {
	if n.RunID != d.liveRun {
		d.liveRun, d.liveTail = n.RunID, nil
	}
	d.liveTail = append(d.liveTail, recordFromChunk(n))
	if len(d.liveTail) > maxLiveTail {
		d.liveTail = d.liveTail[len(d.liveTail)-maxLiveTail:]
	}
}

func (d *detail) hold(n apiclient.OutputNote) {
	if len(d.buffer) >= maxBufferedChunks {
		return
	}
	d.buffer = append(d.buffer, n)
}

// syncStream opens or closes the per-task subscription so it exists exactly
// while this sub-model is on screen with a *running* task — a finished or
// parked task has no live output, and its transcript is the durable copy
// (§13.3). The running-only rule plus the shell's settle window is what
// keeps a cursor sweep from opening a stream per row.
func (d *detail) syncStream() tea.Cmd {
	want := int64(0)
	if d.active && d.openStream != nil && d.running() {
		want = d.taskID
	}
	if want == d.streamID {
		return nil
	}
	if d.stopStream != nil {
		d.stopStream()
		d.stopStream, d.notes, d.streamID = nil, nil, 0
	}
	if want == 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(d.ctx)
	d.stopStream = cancel
	d.streamID = want
	d.notes = d.openStream(ctx, want, apiclient.StreamOptions{})
	return waitTaskNote(d.notes, want)
}

// waitTaskNote receives the next note as a message; update re-arms it.
func waitTaskNote(ch <-chan apiclient.Note, taskID int64) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		n, ok := <-ch
		if !ok {
			return taskStreamDoneMsg{}
		}
		return taskNoteMsg{taskID: taskID, note: n}
	}
}

func (d *detail) updateKey(msg tea.KeyPressMsg) tea.Cmd {
	// A pending confirmation is a question: it owns the keyboard until it is
	// answered. (The answer form is a popup the shell routes to before the
	// key ever reaches here.)
	if d.actions.capturing() {
		cmd, _ := d.actions.handleKey(msg.String(), d.client, d.target())
		return cmd
	}

	if d.tab == tabDiff && outputPaneKey(msg.String()) {
		// The Output pane's own keys act on a pane the Diff tab is not
		// showing (#1212): e opened a transcript, ctrl+l listed links and v
		// and ctrl+o changed the Output tab out of sight. None of them is a
		// Diff row, so on Diff they do nothing.
		return nil
	}

	switch msg.String() {
	case "]", "[", "d":
		// The registry names `]` canonical with `[` and `d` as aliases, and
		// all three toggle: with two tabs, "next" and "previous" and "the
		// other one" are the same move. A third tab would have to split them,
		// and this is the place that changes.
		return d.toggleTab()
	case opKey(keymap.Editor):
		return d.openTranscript()
	case opKey(keymap.EditRetry):
		return d.editRetryKey()
	case opKey(keymap.Repair):
		// The repair form (§6, task 025). `r` is retry and `E` is edit+retry;
		// `R` is free in the task workspace, where the takeover screens that use
		// it for re-probing never are.
		return d.openRepair()
	case opKey(keymap.FollowUp):
		// The follow-up form (§6, task 027). `f` is follow-output and is
		// panel-scoped, so the capital is free in the task-action scope.
		return d.openFollowUp()
	case opKey(keymap.Chat):
		// T, alt+t and Q say why when the task does not offer them (#1138).
		// Here and not in the shared commands: on the board a key they do not
		// take falls through to the view's own meaning.
		if !d.target().offersChat() {
			d.actions.setNote(unavailableText("chat", d.target()))
			return nil
		}
		return taskChatCmd(d.client, d.target(), d.actions)
	case opKey(keymap.ChatWith):
		if !d.target().offersChat() {
			d.actions.setNote(unavailableText("chat", d.target()))
			return nil
		}
		return taskChatWithCmd(d.client, d.target(), d.actions)
	case opKey(keymap.Diagnose):
		cmd, handled := diagnoseCmd(d.target(), d.actions)
		if !handled {
			// Named diagnose, as everywhere else `Q` is shown (#1153).
			d.actions.setNote(unavailableText(actionDiagnose, d.target()))
		}
		return cmd
	case "f":
		if d.tab == tabDiff {
			// On Diff, f pages down as b pages up — the chat diff's pair
			// (#1212). Following is the Output pane's, which is not on screen.
			if d.focus == focusOutput {
				return d.diff.updateKey(msg)
			}
			return nil
		}
		d.setFollowing(true)
		return nil
	case "v":
		// Handled here, alongside `d` and `f`, so it works from either focus
		// within the detail view — the key acts on the output pane, and
		// having to focus the pane first to change what it shows is a step
		// nobody would guess at.
		return d.cycleLevel()
	case rawToggleKey:
		return d.toggleRaw()
	case opKey(keymap.QuickCopy):
		cmd, note := d.quick.step(func() []copyDoc {
			return copyDocsFromRecords(d.records, d.recordSeqs())
		}, keyText(msg.String()))
		if note != "" {
			d.actions.setNote(note)
		}
		return cmd
	case copyPickKey:
		// The task's own references first (#1076), then what the output says.
		items := copyDocs(copyDocsFromRecords(d.records, d.recordSeqs()))
		if out, ok := d.outputCopyItem(); ok {
			// The whole attempt, command output included (#1076).
			items = append([]copyItem{out}, items...)
		}
		if d.loaded {
			items = append(taskCopyItems(d.task.Task, d.pullRecord), items...)
		}
		return func() tea.Msg {
			return openCopyPickerMsg{items: items, resolve: func(seq int64) (string, bool) {
				return resolveDocs(d.records, d.recordSeqs(), seq)
			}}
		}
	case linkPickKey:
		return openLinkPicker(copyDocsFromRecords(d.records, d.recordSeqs()),
			func(seq int64) (string, bool) {
				return resolveDocs(d.records, d.recordSeqs(), seq)
			})
	}

	// Action keys work from any focus: they act on the task, not on a pane.
	if cmd, handled := d.actions.handleKey(msg.String(), d.client, d.target()); handled {
		return cmd
	}

	if d.tab == tabDiff && d.focus == focusOutput {
		return d.diff.updateKey(msg)
	}

	if d.focus == focusTimeline {
		switch msg.String() {
		case "up", "k":
			return d.moveTimelineSelection(-1)
		case "down", "j":
			return d.moveTimelineSelection(1)
		case "pgup":
			return d.moveTimelineSelection(-max(d.timelinePage, 1))
		case "pgdown":
			return d.moveTimelineSelection(max(d.timelinePage, 1))
		// moveTimelineSelection clamps, so a move past either end is the
		// first or last stop with every side effect of a plain ↑/↓.
		case "g", "home":
			return d.moveTimelineSelection(-len(d.attempts()))
		case "G", "end":
			return d.moveTimelineSelection(len(d.attempts()))
		// The fold keys live here rather than in the workspace so the popup's
		// timeline and the full-screen one are the same pane in the same
		// state. ←/→ keep no alias: h/l are the Output tab's attempt walk.
		case " ", "space":
			return d.toggleTimelineFold()
		case "right":
			return d.setTimelineFold(true)
		case "left":
			return d.setTimelineFold(false)
		case "O":
			return d.setAllTimelineFolds(true)
		case "C":
			return d.setAllTimelineFolds(false)
		}
		return nil
	}

	// Output pane: scrolling away from the bottom drops follow, and coming
	// back to it re-arms — the pane's own behavior, not a separate mode.
	switch msg.String() {
	case "G", "end":
		d.setFollowing(true)
		return nil
	case "g", "home":
		// The top is as far from the tail as the pane goes, so follow drops.
		d.vp.GotoTop()
	case "j", "down":
		d.vp.ScrollDown(1)
	case "k", "up":
		d.vp.ScrollUp(1)
	default:
		var cmd tea.Cmd
		d.vp, cmd = d.vp.Update(msg)
		d.syncFollowToViewport()
		return cmd
	}
	d.syncFollowToViewport()
	return nil
}

// toggleRaw flips the pane between the rendered Markdown and the stored
// source, and rebuilds. Nothing else moves: the records, the offset, the
// level and follow mode are untouched — raw is a way of drawing what is
// already there (task 076 decision 2).
func (d *detail) toggleRaw() tea.Cmd {
	d.raw.toggle()
	d.outputDirty = true
	return nil
}

// cycleLevel advances the session's verbosity and rebuilds the pane.
//
// The level needs no plumbing to outlive a task: the shell builds one holder
// at startup and hands it to every pane that renders records, so nothing
// resets it. That is the whole requirement — a reader who asked for verbose
// keeps it when they open the next task, and when they open a chat.
func (d *detail) cycleLevel() tea.Cmd {
	d.level.cycle()
	d.outputDirty = true
	return nil
}

func (d *detail) setFollowing(on bool) {
	d.following = on
	if on {
		d.newLines = 0
		d.vp.GotoBottom()
	}
}

// syncFollowToViewport keeps follow honest after a manual scroll: the pane is
// following exactly when it is showing the end of the output.
func (d *detail) syncFollowToViewport() {
	if d.vp.AtBottom() {
		d.following = true
		d.newLines = 0
		return
	}
	d.following = false
}

// moveSelection walks every attempt in timeline order, drawn or not. This is
// the Output tab's ←/→, whose job is to reach each attempt's output in turn —
// a fold is a fact about the timeline pane and must not hide an attempt from
// the pane that exists to show it.
func (d *detail) moveSelection(delta int) tea.Cmd {
	runs := d.attempts()
	if len(runs) == 0 {
		return nil
	}
	i := d.runIndex(d.selectedRun)
	if i < 0 {
		i = len(runs) - 1
	}
	return d.selectRun(runs, i+delta)
}

// moveTimelineSelection is ↑/↓ on the timeline, where a folded tier is a
// single cursor stop — its first row — and renderTimeline highlights that
// tier's header while such a row is selected. Every selection this can reach
// is therefore drawn; walking onto an undrawn row left cursorLine at 0, so
// the highlight vanished and the window jumped to the top of the timeline
// (issue #317).
//
// A separate entry point rather than a flag read off d.focus: which of the
// two moves is wanted is the caller's business — the wheel over the Steps
// tab wants this one, the Output tab's ←/→ want the other — and correlating
// it with a field is how the two came to share the wrong behaviour.
func (d *detail) moveTimelineSelection(delta int) tea.Cmd {
	runs := d.attempts()
	if len(runs) == 0 {
		return nil
	}
	stops := withLaneStops(runs, d.timelineStops(runs), d.laneSlots(runs), d.laneTree)
	if len(stops) == 0 {
		return nil
	}
	i := d.runIndex(d.selectedRun)
	if i < 0 {
		i = len(runs) - 1
	}
	lane := d.cursorLane()
	// The cursor can sit on a row that is not itself a stop — `C` folds the
	// tier under it — so a move from there steps to the neighbouring stop
	// instead of counting from a position the list no longer has.
	pos, exact := 0, false
	for p, s := range stops {
		if s.run == i && s.lane == lane {
			pos, exact = p, true
			break
		}
		if s.run < i {
			pos = p + 1
		}
	}
	switch {
	case exact:
		pos += delta
	case delta < 0:
		pos--
	}
	pos = min(max(pos, 0), len(stops)-1)
	if s := stops[pos]; s.lane != 0 {
		d.selectLaneRow(s.lane, runs[s.run].ID)
		return d.syncOutput()
	}
	return d.selectRun(runs, stops[pos].run)
}

// timelineStops are the positions in `runs` that ↑/↓ may land on: every drawn
// row, plus the first row of each folded tier, which stands for the tier its
// header draws.
func (d *detail) timelineStops(runs []apiclient.StepRun) []int {
	loops := loopIndexes(runs)
	latest := latestIterations(runs)
	stops := make([]int, 0, len(runs))
	seen := map[tierKey]bool{}
	for i, r := range runs {
		k := tierKey{r.StepIndex, r.Iteration}
		switch {
		case !loops[r.StepIndex], d.tierOpen(r.StepIndex, r.Iteration, latest[r.StepIndex]):
			stops = append(stops, i)
		case !seen[k]:
			seen[k] = true
			stops = append(stops, i)
		}
	}
	return stops
}

func (d *detail) selectRun(runs []apiclient.StepRun, i int) tea.Cmd {
	d.selectedRun = runs[min(max(i, 0), len(runs)-1)].ID
	// Choosing an attempt leaves any lane row, including one anchored to
	// this very attempt.
	d.selectedLane = 0
	return d.syncOutput()
}

// tierKey identifies one fold tier of the timeline: an iteration of a `loop`
// or a round of a `fan_out`, which ride the same column (task 080 decision 3).
type tierKey struct {
	index     int
	iteration int
}

// tierOpen reports whether a tier renders its attempts. `latest` is the
// highest iteration its step index has a row for — the tier that is open
// until a reader says otherwise.
func (d *detail) tierOpen(index, iteration, latest int) bool {
	if open, ok := d.timelineFolds[tierKey{index, iteration}]; ok {
		return open
	}
	return iteration == latest
}

// timelineTier is the tier the timeline cursor sits in, and false when the
// selected row is at a step index that renders no tiers at all.
func (d *detail) timelineTier() (tierKey, int, bool) {
	runs := d.attempts()
	sel := d.runByID(d.selectedRun)
	if sel.ID == 0 || !loopIndexes(runs)[sel.StepIndex] {
		return tierKey{}, 0, false
	}
	return tierKey{sel.StepIndex, sel.Iteration}, latestIterations(runs)[sel.StepIndex], true
}

// timelineFolded reports whether the cursor sits inside a tier that is folded
// shut — the state in which `enter` opens the tier instead of carrying the
// reader to the Output tab.
func (d *detail) timelineFolded() bool {
	if d.cursorLane() != 0 {
		// A lane row is drawn whatever the fold above it: enter there opens
		// the lane, not the tier.
		return false
	}
	k, latest, ok := d.timelineTier()
	return ok && !d.tierOpen(k.index, k.iteration, latest)
}

// setTimelineFold opens (→) or closes (←) the tier under the cursor.
func (d *detail) setTimelineFold(open bool) tea.Cmd {
	if k, _, ok := d.timelineTier(); ok {
		d.setFold(k, open)
	}
	return nil
}

// toggleTimelineFold is `space`, and `enter` on a folded tier.
func (d *detail) toggleTimelineFold() tea.Cmd {
	if k, latest, ok := d.timelineTier(); ok {
		d.setFold(k, !d.tierOpen(k.index, k.iteration, latest))
	}
	return nil
}

// setAllTimelineFolds acts on every tier of the task — `O` and `C`, the Diff
// tab's two letters in the same meaning.
func (d *detail) setAllTimelineFolds(open bool) tea.Cmd {
	runs := d.attempts()
	loops := loopIndexes(runs)
	for _, r := range runs {
		if loops[r.StepIndex] {
			d.setFold(tierKey{r.StepIndex, r.Iteration}, open)
		}
	}
	return nil
}

func (d *detail) setFold(k tierKey, open bool) {
	if d.timelineFolds == nil {
		d.timelineFolds = map[tierKey]bool{}
	}
	d.timelineFolds[k] = open
}

// attempts returns every attempt in timeline order: by step, then by
// iteration, then — inside a `parallel` group, whose sub-steps share one step
// index (task 014) — by sub-step, then by attempt. Without the middle tiers a
// structure step's attempts interleave by number and neither a sub-step nor
// an iteration reads as a unit.
//
// Iteration sits above the sub-step tier because a `loop` body is a
// *sequence* run more than once (§7.8): iteration 2's first step belongs
// under iteration 2, not beside iteration 1's copy of itself. Every row
// outside a loop carries iteration 0, so this tier is invisible there.
//
// The order within a group is the server's: ListStepRuns returns rows by
// index, iteration, attempt and id, so the first row of each sub-step appears
// in the order the sub-steps started. A stable sort keeps that, which is as
// close to declaration order as the rows can honestly report.
func (d *detail) attempts() []apiclient.StepRun {
	runs := make([]apiclient.StepRun, len(d.task.Steps))
	copy(runs, d.task.Steps)
	order := map[string]int{}
	for _, r := range runs {
		key := stepRunKey(r)
		if _, seen := order[key]; !seen {
			order[key] = len(order)
		}
	}
	sort.SliceStable(runs, func(i, j int) bool {
		if runs[i].StepIndex != runs[j].StepIndex {
			return runs[i].StepIndex < runs[j].StepIndex
		}
		if runs[i].Iteration != runs[j].Iteration {
			return runs[i].Iteration < runs[j].Iteration
		}
		if runs[i].StepID != runs[j].StepID {
			return order[stepRunKey(runs[i])] < order[stepRunKey(runs[j])]
		}
		return runs[i].Attempt < runs[j].Attempt
	})
	return runs
}

// stepRunKey identifies one step's run history within a task: the index alone
// is not enough once a group's sub-steps, or a loop body's iterations, share
// it.
func stepRunKey(r apiclient.StepRun) string {
	return strconv.Itoa(r.StepIndex) + "/" + strconv.Itoa(r.Iteration) + "/" + r.StepID
}

func (d *detail) runIndex(id int64) int {
	if id == 0 {
		return -1
	}
	for i, r := range d.attempts() {
		if r.ID == id {
			return i
		}
	}
	return -1
}

func (d *detail) runByID(id int64) apiclient.StepRun {
	for _, r := range d.task.Steps {
		if r.ID == id {
			return r
		}
	}
	return apiclient.StepRun{}
}

// capturesInput reports whether the sub-model is consuming raw keystrokes:
// a y/n confirmation. (The answer form's text entry is captured by
// taskView's popup routing, updatePopupKey, before keys reach here.)
func (d *detail) capturesInput() bool {
	return d.actions.capturing() || d.find.typing || d.diff.find.typing
}

// openRepair opens the repair form for a blocked task, fetching the adapter
// catalog its pickers render. It offers nothing the daemon does not: the
// action has to be on the task's available_actions (§6).
func (d *detail) openRepair() tea.Cmd {
	if !d.target().has(apiclient.ActionRepair) {
		// Said, not silent (#1138), as the board says it (#1059).
		d.actions.setNote(unavailableText("repair", d.target()))
		return nil
	}
	reason := ""
	if d.task.BlockReason != nil {
		reason = *d.task.BlockReason
	}
	d.repair = newRepairForm(d.taskID, reason, d.currentStepName())
	d.repair.openEditor = d.editRepairPrompt
	return d.repair.loadAgents(d.client)
}

// openFollowUp opens the follow-up form for a finished task, fetching the
// adapter and workflow catalogs its pickers render. It offers nothing the
// daemon does not: the action has to be on the task's available_actions (§6),
// which is `done` and `aborted` and no other state.
func (d *detail) openFollowUp() tea.Cmd {
	if !d.target().has(apiclient.ActionFollowUp) {
		d.actions.setNote(unavailableText("follow-up", d.target()))
		return nil
	}
	d.followUp = newFollowUpForm(d.taskID, d.task.ProjectID, d.task.State)
	d.followUp.openEditor = d.editFollowUpBody
	return d.followUp.load(d.client)
}

// editRetryKey is `E`. The same gate the hint line and the palette use:
// retry on offer *and* a step carrying text to edit. A fan_out parent parked
// in `awaiting_children` offers retry — as the cascade (task 090) — and its
// cursor step has no editable text, which the daemon answers with a 400
// rather than an edited snapshot.
func (d *detail) editRetryKey() tea.Cmd {
	if d.target().has(apiclient.ActionRetry) && d.stepEditable() {
		return d.editRetry()
	}
	// Hinted wherever retry is, so it says why it did nothing (#1059).
	if d.target().has(apiclient.ActionRetry) {
		d.actions.setNote("edit+retry: this step has no prompt or command to edit — " +
			opName(keymap.Retry) + " retries it as it is")
	} else {
		d.actions.setNote(unavailableText("edit+retry", d.target()))
	}
	return nil
}

// currentStepName names the step the task is blocked at, for the form's
// subject line; "" when the snapshot has not arrived.
func (d *detail) currentStepName() string {
	step, ok := d.task.Step(d.task.CurrentStep)
	if !ok {
		return ""
	}
	return step.ID
}

// target is the slice of the task the action bar works from.
func (d *detail) target() taskActions {
	return taskActions{
		id: d.taskID, state: d.task.State, actions: d.task.AvailableActions,
		openChatID: derefID(d.task.OpenChatID),
		projectID:  d.task.ProjectID,
		editRetry:  d.loaded && d.stepEditable(),
	}
}

// toggleTab switches the lower pane between output and diff. Opening the diff
// tab fetches it; nothing else does, because the endpoint runs git per call
// and following the event stream would mean a subprocess per event. Leaving
// and re-entering the tab is therefore also how a diff is refreshed.
func (d *detail) toggleTab() tea.Cmd {
	if d.tab == tabDiff {
		d.tab = tabOutput
		return nil
	}
	d.tab = tabDiff
	d.diff.openTask(d.taskID)
	return d.diff.fetch(d.client)
}

// recordSeqs is the pane's identity slice, stamped if some path installed
// records without going through applyTranscript or appendChunk.
func (d *detail) recordSeqs() []int64 {
	d.seqs = d.stamp.fit(d.seqs, len(d.records))
	return d.seqs
}

// fanOutBlockReasons are the §18 reasons a `fan_out` step blocks its task on.
// The attribution below speaks for exactly these and stays silent otherwise:
// a `timeout` on a fan_out is about the step, not about a lane.
var fanOutBlockReasons = map[string]bool{
	reasonLaneFailed:    true,
	reasonMergeConflict: true,
	reasonFanOutInvalid: true,
	reasonFanOutLimit:   true,
}

// The four reason strings, spelled here rather than imported: internal/tui
// depends on internal/apiclient and on nothing under internal/taskrun, and
// the wire vocabulary is snake_case and stable (§18).
const (
	reasonLaneFailed    = "lane_failed"
	reasonMergeConflict = "merge_conflict"
	reasonFanOutInvalid = "fan_out_invalid"
	reasonFanOutLimit   = "fan_out_limit"
)

// laneBlame is what a failed `fan_out` says about which lane caused it.
//
// The engine already names the lane in every case — join.go writes
// `lane "api" (task 42) is blocked, not done` and `lane "api" (task 42)
// conflicts in:` with the paths, and derive.go names the offending line, id
// or bound for an invalid or over-limit fan_out. Nothing here re-derives any
// of that; it is lifted onto the header and the step row, and the lane's own
// state and block reason are added from the lane rows, because that is the
// one thing the message cannot say.
type laneBlame struct {
	// reason is the snake_case §18 reason, message the engine's own sentence.
	reason  string
	message string
	// laneID and taskID identify the lane, when the message or the rows name
	// one. A `fan_out_invalid` names neither, and says so by leaving both
	// empty rather than blaming an arbitrary lane.
	laneID string
	taskID int64
	// state and block are the lane's own, read off the child task.
	state string
	block string
}

// laneBlamePattern matches the lane the engine named. Both join.go messages
// open with it, in the same shape.
var laneBlamePattern = regexp.MustCompile(`lane "([^"]*)" \(task ([0-9]+)\)`)

// laneBlame reads the newest `fan_out` attempt's verdict. ok=false whenever
// the step did not fail on one of the four fan-out reasons, which is what
// keeps the attribution off every other kind of failure.
func (d *detail) laneBlame() (laneBlame, bool) {
	run, ok := d.newestFanOutRun()
	if !ok {
		return laneBlame{}, false
	}
	b := laneBlame{message: strings.TrimSpace(run.ResultSummary)}
	if run.FailureReason != nil {
		b.reason = *run.FailureReason
	}
	if b.reason == "" && d.task.BlockReason != nil {
		b.reason = *d.task.BlockReason
	}
	if !fanOutBlockReasons[b.reason] {
		return laneBlame{}, false
	}
	if b.message == "" && run.StatusMessage != nil {
		b.message = strings.TrimSpace(*run.StatusMessage)
	}
	if m := laneBlamePattern.FindStringSubmatch(b.message); m != nil {
		b.laneID = m[1]
		b.taskID, _ = strconv.ParseInt(m[2], 10, 64)
	}
	d.fillLaneBlame(&b)
	return b, true
}

// fillLaneBlame joins the blame onto the lane rows: the lane's state and its
// own block reason when the message named one, and the lane itself when it
// did not — the first lane in merge order that settled without finishing is
// the one a `lane_failed` join stopped at.
func (d *detail) fillLaneBlame(b *laneBlame) {
	for _, lane := range d.laneRows {
		byID := lane.ID == b.taskID
		byLane := b.taskID == 0 && b.laneID != "" &&
			lane.LaneID != nil && *lane.LaneID == b.laneID
		if !byID && !byLane {
			continue
		}
		d.copyLaneFacts(b, lane)
		return
	}
	if b.taskID != 0 || b.laneID != "" || b.reason == reasonFanOutInvalid ||
		b.reason == reasonFanOutLimit {
		return
	}
	for _, lane := range d.laneRows {
		if lane.State != stateDone && laneSettled(lane.State) {
			d.copyLaneFacts(b, lane)
			return
		}
	}
}

func (d *detail) copyLaneFacts(b *laneBlame, lane apiclient.Task) {
	b.taskID, b.state = lane.ID, lane.State
	if lane.LaneID != nil && *lane.LaneID != "" {
		b.laneID = *lane.LaneID
	}
	if lane.BlockReason != nil {
		b.block = *lane.BlockReason
	}
}

// laneSettled is §6's "this lane will not finish on its own". `blocked` is
// included because a blocked lane is exactly what join.go refuses to merge —
// it is waiting on a human, which the join cannot do for it.
func laneSettled(state string) bool {
	switch state {
	case stateDone, stateAborted, stateBlocked:
		return true
	default:
		return false
	}
}

// newestFanOutRun is the last `fan_out` attempt, which is the one whose
// verdict the task is parked on.
func (d *detail) newestFanOutRun() (apiclient.StepRun, bool) {
	var out apiclient.StepRun
	found := false
	for _, r := range d.task.Steps {
		if r.StepType != stepTypeFanOut {
			continue
		}
		if !found || r.ID >= out.ID {
			out, found = r, true
		}
	}
	return out, found
}

// outputPaneKey reports whether key is one of the Output pane's own keys
// that detail answers ahead of the tabs — what it means acts on the Output
// pane alone (#1212).
func outputPaneKey(key string) bool {
	switch key {
	case opKey(keymap.Editor), "v", rawToggleKey, linkPickKey:
		return true
	}
	return false
}
