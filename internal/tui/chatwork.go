package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

// What the chat's live turn is executing (task 175): a strip of rows above
// the composer, one per subagent and shell command still running, and a
// details pane that shows one of them — or a finished one, opened from its
// line in the conversation — whole.
//
// The list is the daemon's. A `chat.work` chunk says it changed and this view
// re-reads it, so a client that joined mid-turn sees what started before it
// did. The details pane is a pane swap like the diff's (task 169 decision 3).

const (
	// chatWorkRows is how many rows the strip draws before it counts.
	chatWorkRows = 4
	// chatWorkSettle is how long a command the agent waits on runs before it
	// gets a row: most end in milliseconds, and a row for each would move the
	// conversation up and down under the reader.
	chatWorkSettle = time.Second
	// chatWorkStale is how old the list may grow while a turn runs before it
	// is read again: a chunk is dropped for a slow subscriber, and a lost one
	// must not leave a finished row up.
	chatWorkStale = 5 * time.Second
	// chatCallPoll is how often the details of running work are read again. No
	// agent streams a command's output, so reading it is the only way.
	chatCallPoll = 2 * time.Second
)

// chatWorkState is the strip and the details pane.
type chatWorkState struct {
	list apiclient.ChatWork
	// loading is a read in flight, stale a change that arrived meanwhile, and
	// readAt when the last one was asked for.
	loading, stale bool
	readAt         time.Time
	// focus is the strip holding the keyboard and cursor its selected call.
	focus  bool
	cursor string
	// ask is the item `x` asked about, nil when nothing is asked.
	ask *chatWorkAsk
	// drawn is the strip's rows as last drawn, for a click.
	drawn []chatWorkRow

	call chatCallState
}

type chatWorkAsk struct{ callID, title string }

// chatWorkRow is one drawn row: its line and the call a click on it opens.
type chatWorkRow struct {
	line, callID string
}

// chatCallState is the details pane.
type chatCallState struct {
	open   bool
	seq    int
	callID string
	// title is what the opener called it, drawn until the read answers.
	title string
	call  *apiclient.ChatCall
	err   string
	// gen tells this open's reads and ticks from an earlier one's.
	gen int
	// fromWork and fromConv are where the keyboard goes back to.
	fromWork, fromConv bool

	vp        viewport.Model
	following bool
	dirty     bool
	builtW    int
	builtLvl  outputLevel
	cache     mdCache
}

type (
	// chatWorkMsg is GET /v1/chats/{id}/work.
	chatWorkMsg struct {
		chatID int64
		work   *apiclient.ChatWork
		err    error
	}
	// chatCallMsg is GET /v1/chats/{id}/turns/{seq}/call.
	chatCallMsg struct {
		chatID int64
		gen    int
		call   *apiclient.ChatCall
		err    error
	}
	// chatCallTickMsg asks for the details of running work again.
	chatCallTickMsg struct{ gen int }
	// chatWorkStoppedMsg is a stop's answer.
	chatWorkStoppedMsg struct {
		chatID int64
		title  string
		err    error
	}
)

// resetWork forgets a chat's running work for a new open. A read in flight
// answers for the old chat and is dropped, so its guard goes too.
func (v *chatView) resetWork() {
	gen := v.work.call.gen
	v.work = chatWorkState{}
	v.work.call.gen = gen + 1
}

// workCmd reads the list, one read at a time: a change that arrives while one
// is out is read once, after it.
func (v *chatView) workCmd() tea.Cmd {
	client, id := v.client, v.chatID
	if client == nil || id == 0 {
		return nil
	}
	if v.work.loading {
		v.work.stale = true
		return nil
	}
	v.work.loading, v.work.stale, v.work.readAt = true, false, v.now()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		w, err := client.ChatWork(ctx, id)
		return chatWorkMsg{chatID: id, work: w, err: err}
	}
}

// refreshWork re-reads a list that has gone stale under a running turn.
func (v *chatView) refreshWork() tea.Cmd {
	if v.runningTurn() == nil || v.work.loading || v.now().Sub(v.work.readAt) < chatWorkStale {
		return nil
	}
	return v.workCmd()
}

func (v *chatView) applyWork(msg chatWorkMsg) tea.Cmd {
	if msg.chatID != v.chatID {
		return nil
	}
	w := &v.work
	w.loading = false
	if msg.err == nil && msg.work != nil {
		w.list = *msg.work
	}
	var cmds []tea.Cmd
	if w.stale {
		cmds = append(cmds, v.workCmd())
	}
	if msg.err == nil && w.call.open && w.call.running() && v.workItem(w.call.callID) == nil {
		// The one on screen just ended: its ending is read now rather than
		// at the next tick.
		cmds = append(cmds, v.callFetchCmd())
	}
	return tea.Batch(cmds...)
}

// workItem is the running item with call id id, nil when it is not running.
func (v *chatView) workItem(id string) *apiclient.ChatWorkItem {
	for i := range v.work.list.Items {
		if v.work.list.Items[i].CallID == id {
			return &v.work.list.Items[i]
		}
	}
	return nil
}

// workShown is the items that get a row now. With the keyboard in the strip
// every one does, so what is selected never depends on the clock.
func (v *chatView) workShown() []apiclient.ChatWorkItem {
	if v.runningTurn() == nil {
		return nil
	}
	now := v.now()
	out := make([]apiclient.ChatWorkItem, 0, len(v.work.list.Items))
	for _, it := range v.work.list.Items {
		if !v.work.focus && it.Kind == apiclient.WorkCommand && !it.Background && now.Sub(it.StartedAt) < chatWorkSettle {
			continue
		}
		out = append(out, it)
	}
	return out
}

// workCursor is the selected row's index, the first row when the one that was
// selected has ended.
func (v *chatView) workCursor(items []apiclient.ChatWorkItem) int {
	for i := range items {
		if items[i].CallID == v.work.cursor {
			return i
		}
	}
	return 0
}

// progressLine is the in-progress indicator. Once the agent has answered and
// only background work holds the turn (§9.2, task 133) it says what is being
// waited for, where "working" would say the agent still is.
func (v *chatView) progressLine(since time.Duration) string {
	if n := len(v.work.list.Items); v.work.list.Waiting && n > 0 {
		return spinnerFrame(v.frame) + " waiting on " + plural(n, "background task", "background tasks") +
			" · " + formatElapsed(max(since, 0))
	}
	return ProgressLabel(v.frame, since)
}

// workHint names the key that selects a row, while rows are up and the
// composer has the keyboard: the footer is too full to.
func (v *chatView) workHint() string {
	if v.work.focus || v.work.call.open || v.convFocus || len(v.workShown()) == 0 {
		return ""
	}
	return " · " + opName(keymap.RunningWork) + " selects"
}

// workLines draws the strip and remembers its rows for a click.
func (v *chatView) workLines(width int) []string {
	v.work.drawn = nil
	items := v.workShown()
	if len(items) == 0 {
		if v.work.focus {
			// The keyboard stays where it was put until it is taken back: a
			// press meant for a row that just ended must not reach the draft,
			// where enter sends.
			return []string{styleDim.Render("   nothing is running — esc goes back to the message")}
		}
		return nil
	}
	cur := v.workCursor(items)
	from := 0
	if v.work.focus {
		from = max(0, min(cur-chatWorkRows+1, len(items)-chatWorkRows))
	}
	to := min(from+chatWorkRows, len(items))
	out := make([]string, 0, chatWorkRows+1)
	for i := from; i < to; i++ {
		line := v.workRow(items[i], v.work.focus && i == cur, width)
		out = append(out, line)
		v.work.drawn = append(v.work.drawn, chatWorkRow{line: line, callID: items[i].CallID})
	}
	if more := len(items) - (to - from); more > 0 {
		out = append(out, styleDim.Render(fmt.Sprintf("   +%d more", more)))
	}
	return out
}

// workRow is one item: what it is on the left, and how it is going on the
// right, which is never what a long title pushes off.
func (v *chatView) workRow(it apiclient.ChatWorkItem, selected bool, width int) string {
	mark, glyph, style := "  ", toneCyan.Render(ic("$ ")), lipgloss.NewStyle()
	if it.Kind == apiclient.WorkSubagent {
		glyph = toneMagenta.Render(ic("◈ "))
	}
	if selected {
		mark, style = chatCursorMark+" ", styleTitle
	}
	var parts []string
	if it.LastTool != "" {
		parts = append(parts, oneLine(it.LastTool))
	}
	if it.Background {
		parts = append(parts, "background")
	} else {
		parts = append(parts, "blocking")
	}
	parts = append(parts, formatElapsed(max(v.now().Sub(it.StartedAt), 0)))
	right := styleDim.Render(strings.Join(parts, " · "))
	title := firstNonEmpty(oneLine(it.Title), it.Kind)
	if it.SubagentType != "" {
		title = oneLine(it.SubagentType) + ": " + title
	}
	room := max(width-ansi.StringWidth(right)-7, 8)
	return padBetweenCells(" "+mark+glyph+style.Render(ansi.Truncate(title, room, "…")), right+" ", width)
}

// focusWork moves the keyboard from the composer into the strip.
func (v *chatView) focusWork() {
	if v.runningTurn() == nil || len(v.work.list.Items) == 0 {
		v.status().note("no subagent or command is running", false)
		return
	}
	v.focusComposer()
	v.hideInline("")
	v.hideFiles()
	v.hideSkills()
	v.composer.Blur()
	v.work.focus = true
	v.work.cursor = v.work.list.Items[v.workCursor(v.work.list.Items)].CallID
}

// leaveWork gives the keyboard back to the composer.
func (v *chatView) leaveWork() {
	v.work.focus, v.work.ask = false, nil
	v.composer.Focus()
}

// updateWorkKey is the strip's keyboard. It answers every key, as the
// conversation focus does: none is typed into the draft under it.
func (v *chatView) updateWorkKey(msg tea.KeyPressMsg) tea.Cmd {
	items := v.workShown()
	cur := v.workCursor(items)
	move := func(d int) {
		if len(items) > 0 {
			v.work.cursor = items[min(max(cur+d, 0), len(items)-1)].CallID
		}
	}
	switch msg.String() {
	case "esc", opKey(keymap.RunningWork):
		v.leaveWork()
	case "up", "k":
		move(-1)
	case "down", "j":
		move(1)
	case "enter":
		if len(items) > 0 {
			return v.openWorkItem(items[cur])
		}
	case "x":
		if len(items) > 0 {
			v.work.cursor = items[cur].CallID
			v.askStopWork(items[cur].CallID, items[cur].Title)
		}
	}
	return nil
}

// openWorkItem opens a running item's details.
func (v *chatView) openWorkItem(it apiclient.ChatWorkItem) tea.Cmd {
	turn := v.runningTurn()
	if turn == nil {
		return nil
	}
	v.work.cursor = it.CallID
	return v.openCall(turn.Seq, it.CallID, it.Title)
}

// openCall swaps the conversation for one call's details. esc goes back to
// where the keyboard was.
func (v *chatView) openCall(seq int, callID, title string) tea.Cmd {
	if v.diff.open {
		v.closeDiff()
	}
	old := v.work.call
	v.work.call = chatCallState{
		open: true, seq: seq, callID: callID, title: title, gen: old.gen + 1,
		fromWork: v.work.focus, fromConv: v.convFocus, vp: viewport.New(), dirty: true,
	}
	v.work.focus = false
	v.composer.Blur()
	return v.callFetchCmd()
}

// closeCall gives the pane back to the conversation and the keyboard back to
// whatever had it.
func (v *chatView) closeCall() {
	c := v.work.call
	v.work.call = chatCallState{gen: c.gen + 1}
	v.work.ask = nil
	v.bodyDirty = true
	switch {
	case c.fromConv:
	case c.fromWork && len(v.workShown()) > 0:
		v.work.focus = true
	default:
		v.composer.Focus()
	}
}

func (c *chatCallState) running() bool {
	return c.call == nil || c.call.State == apiclient.WorkRunning
}

func (v *chatView) callFetchCmd() tea.Cmd {
	client, id, c := v.client, v.chatID, &v.work.call
	if client == nil || id == 0 || !c.open {
		return nil
	}
	seq, callID, gen := c.seq, c.callID, c.gen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		call, err := client.ChatCall(ctx, id, seq, callID)
		return chatCallMsg{chatID: id, gen: gen, call: call, err: err}
	}
}

// applyCall folds a read in and, while the work runs, arms the next one. The
// pane stays open when the work ends, on how it ended.
func (v *chatView) applyCall(msg chatCallMsg) tea.Cmd {
	c := &v.work.call
	if msg.chatID != v.chatID || msg.gen != c.gen || !c.open {
		return nil
	}
	first := c.call == nil
	switch {
	case msg.err != nil:
		c.err = errString(msg.err)
	case msg.call != nil:
		c.err, c.call = "", msg.call
	}
	c.dirty = true
	if first && c.call != nil {
		// Running work is read at its live end, finished work from its start.
		c.following = c.running()
	}
	if !c.running() || (first && c.call == nil) {
		return nil
	}
	// One loop: a read that answered between two ticks moves the generation,
	// so the tick already armed finds nothing to do.
	c.gen++
	gen := c.gen
	return tea.Tick(chatCallPoll, func(time.Time) tea.Msg { return chatCallTickMsg{gen: gen} })
}

// askStopWork is `x`: it names what would stop and waits for y.
func (v *chatView) askStopWork(callID, title string) {
	it := v.workItem(callID)
	switch {
	case it == nil:
		v.status().note("that is not running any more", false)
	case !it.Background:
		v.status().note("the agent is waiting on this — ctrl+x stops the whole turn", false)
	case !it.CanStop:
		v.status().note("this agent cannot stop one task — ctrl+x stops the whole turn", false)
	default:
		v.work.ask = &chatWorkAsk{callID: callID, title: firstNonEmpty(oneLine(title), it.Kind)}
	}
}

// answerStopWork answers by the shared rule (#1162).
func (v *chatView) answerStopWork(key string) tea.Cmd {
	yes, no := confirmAnswer(key)
	if !yes && !no {
		return nil
	}
	ask := *v.work.ask
	v.work.ask = nil
	if no {
		v.status().result("it keeps running", false)
		return nil
	}
	client, id := v.client, v.chatID
	if client == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		defer cancel()
		return chatWorkStoppedMsg{chatID: id, title: ask.title, err: client.StopChatWork(ctx, id, ask.callID)}
	}
}

func (v *chatView) applyWorkStopped(msg chatWorkStoppedMsg) tea.Cmd {
	if msg.chatID != v.chatID {
		return nil
	}
	if msg.err != nil {
		var apiErr *apiclient.Error
		text := errString(msg.err)
		if errors.As(msg.err, &apiErr) && apiErr.Status == http.StatusConflict {
			text = sanitizeText(apiErr.Message)
		}
		v.status().result(text, true)
	} else {
		v.status().result("stopped "+ansi.Truncate(msg.title, 60, "…"), false)
	}
	return v.workCmd()
}

// updateCallKey is the details pane's keyboard.
func (v *chatView) updateCallKey(msg tea.KeyPressMsg) {
	c := &v.work.call
	switch msg.String() {
	case "esc":
		v.closeCall()
		return
	case "x":
		v.askStopWork(c.callID, c.heading())
		return
	case chatExpandKey:
		v.level.cycle()
		v.bodyDirty = true
		return
	case "down", "j":
		c.vp.ScrollDown(1)
	case "up", "k":
		c.vp.ScrollUp(1)
	case "pgdown":
		c.vp.PageDown()
	case "pgup":
		c.vp.PageUp()
	case "g":
		c.vp.GotoTop()
	case "G":
		c.vp.GotoBottom()
	default:
		return
	}
	c.following = c.vp.AtBottom()
}

func (c *chatCallState) heading() string {
	if c.call != nil && c.call.Title != "" {
		return c.call.Title
	}
	return c.title
}

// callBody is the details where the conversation is drawn: two fixed lines
// saying what it is and how it is going, then the rest, scrolled.
func (v *chatView) callBody(width, height int) []string {
	c := &v.work.call
	inner := max(width-2, 1)
	kind := ic("$ ") + "Command"
	if c.call != nil && c.call.Kind == apiclient.WorkSubagent {
		kind = ic("◈ ") + "Subagent"
	}
	lines := []string{
		" " + styleTitle.Render(kind) + " " + ansi.Truncate(oneLine(c.heading()), max(inner-ansi.StringWidth(kind)-1, 1), "…"),
		" " + v.callStatus(),
		"",
	}
	room := max(height-len(lines), 1)
	switch {
	case c.call == nil && c.err != "":
		lines = append(lines, styled(wrapText(" the details could not be read: "+c.err, inner, wrapOpts{indent: 1}), styleWarn)...)
	case c.call == nil:
		lines = append(lines, styleDim.Render("  loading…"))
	default:
		c.vp.SetWidth(max(width, 1))
		c.vp.SetHeight(room)
		if level := v.level.get(); c.dirty || c.builtW != width || c.builtLvl != level {
			y := c.vp.YOffset()
			c.cache.begin()
			body := v.callLines(c.call, inner)
			c.cache.sweep()
			for i, l := range body {
				body[i] = " " + l
			}
			c.vp.SetContent(strings.Join(body, "\n"))
			c.vp.SetYOffset(y)
			c.dirty, c.builtW, c.builtLvl = false, width, level
		}
		if c.following {
			c.vp.GotoBottom()
		}
		lines = append(lines, strings.Split(c.vp.View(), "\n")...)
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return lines[:max(height, 1)]
}

// callStatus is the pane's second line: state first, then every number the
// agent reported and none it did not.
func (v *chatView) callStatus() string {
	call := v.work.call.call
	if call == nil {
		return ""
	}
	style := styleDim
	switch call.State {
	case apiclient.WorkRunning:
		style = toneCyan
	case "completed":
		style = styleOK
	case "failed", "blocked":
		style = styleBad
	}
	var parts []string
	if call.SubagentType != "" {
		parts = append(parts, oneLine(call.SubagentType))
	}
	if call.Background {
		parts = append(parts, "background")
	}
	switch {
	case call.DurationMS > 0:
		parts = append(parts, formatAgentDuration(call.DurationMS))
	case call.State == apiclient.WorkRunning && call.StartedAt != nil:
		parts = append(parts, formatElapsed(max(v.now().Sub(*call.StartedAt), 0)))
	}
	if call.ExitCode != nil {
		parts = append(parts, fmt.Sprintf("exit %d", *call.ExitCode))
	}
	if call.ToolUses > 0 {
		parts = append(parts, plural(call.ToolUses, "tool use", "tool uses"))
	}
	if call.TotalTokens > 0 {
		parts = append(parts, chatTokens(call.TotalTokens)+" tokens")
	}
	if call.State == apiclient.WorkRunning && call.LastTool != "" {
		parts = append(parts, "now "+oneLine(call.LastTool))
	}
	out := style.Render(call.State)
	if len(parts) > 0 {
		out += styleDim.Render(" · " + strings.Join(parts, " · "))
	}
	return out
}

// callLines is everything under the fixed lines.
func (v *chatView) callLines(call *apiclient.ChatCall, width int) []string {
	var out []string
	section := func(name string, lines []string) {
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(append(out, styleTitle.Render(name)), lines...)
	}
	verbatim := func(text string, style lipgloss.Style) []string {
		return wrapMarked(paneLine{segs: []segment{{text: strings.TrimRight(text, "\n"), style: style}}, pre: true}, width)
	}
	prose := func(text string) []string {
		lines, _ := v.work.call.cache.lines(text, width, levelVerbose, v.raw.get(), v.links.get())
		return lines
	}
	if call.Command != "" {
		section("Command", verbatim(call.Command, lipgloss.NewStyle()))
	}
	if call.Prompt != "" {
		section("Prompt", prose(call.Prompt))
	}
	if call.Summary != "" {
		section("Result", wrapText(sanitizeText(call.Summary), width, wrapOpts{}))
	}
	if len(call.Records) > 0 {
		records := make([]apiclient.TranscriptRecord, len(call.Records))
		for i, rec := range call.Records {
			// The pane is the subagent's own: here its records are the main
			// loop, with no rail and no level taken off.
			rec.ParentCallID = ""
			records[i] = rec
		}
		opts := lineOpts{expandKey: chatExpandKey, raw: v.raw.get(), hyperlinks: v.links.get(), toolChecks: true, hideRaw: true}
		if call.RecordsTruncated {
			opts.truncatedNote = "… earlier activity left out — the transcript on disk is whole"
		}
		section("Activity", outputLines(records, max(v.level.get(), levelNormal), width, opts))
	}
	if call.Report != "" {
		section("Report", prose(call.Report))
	}
	if call.Output != "" {
		var lines []string
		if call.OutputTruncated {
			lines = append(lines, styleDim.Render("… earlier output left out"))
		}
		section("Output", append(lines, verbatim(call.Output, styleDim)...))
	}
	if len(out) == 0 || (call.Kind == apiclient.WorkCommand && call.Output == "") {
		section("Output", []string{styleDim.Render(noOutputText(call))})
	}
	return out
}

// noOutputText says why there is no output, without claiming a command was
// silent when its agent simply does not report what it printed.
func noOutputText(call *apiclient.ChatCall) string {
	switch {
	case call.State == apiclient.WorkRunning && call.Background && call.CanStop:
		return "nothing printed yet"
	case call.State == apiclient.WorkRunning:
		return "shown when it ends"
	}
	return "none reported"
}

// detailCalls is the calls of one turn that open in the details pane: every
// subagent and every shell command (task 175, amending task 160 decision 4).
func detailCalls(records []apiclient.TranscriptRecord) map[string]string {
	out := map[string]string{}
	for _, rec := range records {
		switch rec.Type {
		case "agent.tool_use":
			for _, t := range rec.Tools {
				if t.Command && t.CallID != "" {
					out[t.CallID] = t.Summary
				}
			}
		case recSubagentStarted, recSubagentFinished, recTask:
			if rec.CallID != "" && (out[rec.CallID] == "" || rec.Description != "") {
				out[rec.CallID] = rec.Description
			}
		}
		if p := rec.ParentCallID; p != "" {
			if _, ok := out[p]; !ok {
				out[p] = ""
			}
		}
	}
	return out
}

// openCallAt opens the subagent or command under body line y, and reports
// whether there was one. A line the search expanded folds first, as any
// expanded line does.
func (v *chatView) openCallAt(y int) (tea.Cmd, bool) {
	a := anchorAt(v.anchors, y)
	if a.call == "" || v.expandedSet()[chatCallKey{turn: a.turn, call: a.call}] {
		return nil, false
	}
	title, ok := detailCalls(v.turnRecords[a.turn])[a.call]
	if !ok {
		return nil, false
	}
	return v.openCall(a.turn, a.call, title), true
}

// workClick opens the strip row under a left click.
func (v *chatView) workClick(msg tea.MouseClickMsg) (tea.Cmd, bool) {
	h := v.convHit
	row := msg.Y - h.workY
	if msg.Button != tea.MouseLeft || h.workY < 0 || msg.X < h.x0 || msg.X >= h.x1 || row < 0 || row >= len(v.work.drawn) {
		return nil, false
	}
	it := v.workItem(v.work.drawn[row].callID)
	if it == nil {
		return nil, true
	}
	return v.openWorkItem(*it), true
}

// workRowsAt is where the strip's rows are in a drawn footer, -1 when the
// footer had no room for them.
func (v *chatView) workRowsAt(foot []string) int {
	rows := v.work.drawn
	for at := 0; len(rows) > 0 && at+len(rows) <= len(foot); at++ {
		if foot[at] == rows[0].line && foot[at+len(rows)-1] == rows[len(rows)-1].line {
			return at
		}
	}
	return -1
}
