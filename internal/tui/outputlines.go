package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
)

// cols is a string's printable width in terminal cells. Every measurement in
// this file goes through it: the gutters are glyphs, so `·` is one column and
// three bytes, and byte-wise column math would indent every wrapped reasoning
// line wrong.
//
// Cells rather than runes (task 073 decision 2). A rune count is right for
// ASCII and wrong for everything an agent actually prints: a CJK glyph or an
// emoji occupies two columns, a combining mark occupies none, and a ZWJ
// sequence is one grapheme of several runes. ansi.StringWidth is what
// wrapCellLines and the rest of the TUI already measure with, so there is now
// one answer to "how wide is this" in the package.
//
// This does not make the wrapping ANSI-aware, and it is not meant to: §15's
// invariant stands — text is wrapped while plain and each produced line is
// styled afterwards, so no break can land inside an escape sequence.
func cols(s string) int { return ansi.StringWidth(s) }

// sanitizeText removes everything in agent-supplied text that would drive the
// terminal rather than fill it (task 073 decision 7).
//
// Every record goes through it, not just the Markdown path: agent text
// reached the pane unfiltered before, so a tool result summary or a command's
// output body carrying `\x1b[2J` could already clear the screen, and an OSC
// sequence could already rewrite the window title. Doing it here — at
// wrapLine's segment emission — covers every record type at one site and
// cannot be bypassed by a record type added later. It also runs before any
// measurement, so an escape sequence can never influence the width
// arithmetic either.
//
// Newlines and tabs survive: the first is the pane's own paragraph break and
// the second is indentation a fenced code block must keep.
func sanitizeText(s string) string {
	if strings.IndexFunc(s, isTerminalControl) < 0 {
		return s
	}
	// ansi.Strip removes whole escape sequences, parameters included, which
	// dropping the ESC alone would not: it would leave `[2J` as text.
	s = ansi.Strip(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if isTerminalControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// isTerminalControl reports the C0 and C1 controls and DEL, minus the two
// whitespace characters the pane renders itself.
func isTerminalControl(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f)
}

// The output pane's line model (T4.16).
//
// Every record renders to a two-column **gutter** plus styled content.
// Assistant prose gets a blank gutter and so sits flush against the pane's
// left edge; everything the agent *did* is marked. That is the whole scheme:
// what the agent says is unmarked, what it does is glyphed, and a monochrome
// terminal or an SSH session loses nothing, which colour alone would not
// survive.
//
// Wrapping happens here rather than via the viewport's SoftWrap because
// SoftWrap would fold a continuation to column 0, where a wrapped line of
// reasoning becomes indistinguishable from assistant text — destroying the
// distinction the gutter exists to make. Continuations get a hanging indent
// the width of their gutter instead.

// outputLevel is how much of a record the pane shows. One key cycles it
// (§15 `v`); the level is session state, so switching attempts does not
// silently reset what a reader is looking at.
//
// Four levels, quietest first, so `l < levelNormal` reads as "quieter than
// the default" and a guard meaning "compact and below" is spelled
// `level <= levelCompact`. Nothing outside this file may depend on the
// numbers: they renumbered once already, when quiet was added underneath,
// and nothing persists them. What `tui.output.level` persists is the name
// (task 129.11), which parseOutputLevel maps back.
type outputLevel int

const (
	// levelQuiet is the reading level: the agent's prose and anything that
	// went wrong, and nothing it narrated about its own machinery. Below
	// compact it drops the tool calls and their outcomes, the `done · …`
	// outcome of a run that succeeded, and unrecognized lines entirely —
	// not even their count, since a count is an offer to expand and quiet
	// is the level that makes no offers.
	//
	// One exception, amended by task 129.11: a command's output cut to its
	// tail states the cut, count and key included, at quiet as at compact.
	// Task 070 decision 2's "truncation is stated rather than silent"
	// outranks the no-offers rule there, because a tail with no count reads
	// as the whole output — an unrecognized line's absence misleads nobody
	// about what a command printed.
	levelQuiet outputLevel = iota
	// levelCompact hides reasoning: what the agent said and did, nothing
	// else. Unrecognized lines stay behind their count at compact and at
	// normal — the count is the affordance that says there is more, and
	// quiet is the one level that does not show even that.
	levelCompact
	// levelNormal is the default — reasoning truncated to its first lines.
	levelNormal
	// levelVerbose shows everything, including the lines vincent's parsers
	// do not model and the adapter-native usage payloads.
	levelVerbose
)

func (l outputLevel) String() string {
	switch l {
	case levelQuiet:
		return "quiet"
	case levelCompact:
		return "compact"
	case levelVerbose:
		return "verbose"
	default:
		return "normal"
	}
}

// parseOutputLevel maps a `tui.output.level` value (task 129.11) to its
// level. ok is false for anything else — an empty value from a daemon that
// predates the key included — which the caller treats as nothing configured.
func parseOutputLevel(s string) (outputLevel, bool) {
	for l := levelQuiet; l <= levelVerbose; l++ {
		if l.String() == s {
			return l, true
		}
	}
	return levelNormal, false
}

// next cycles quiet → compact → normal → verbose → quiet. One press is still
// "one louder, wrap to the quietest", so the gesture did not change when the
// fourth level went in underneath.
func (l outputLevel) next() outputLevel {
	if l >= levelVerbose {
		return levelQuiet
	}
	return l + 1
}

// levelHolder is the one verbosity level the whole session is on. The task
// workspace's output pane and the chat workspace share it by pointer rather
// than each keeping their own (task 071 decision 3): §15's reason for the
// level being session state — moving around should not reset what a reader
// chose to see — does not stop at a view boundary.
//
// Where it starts is `tui.output.level` (task 129.11, superseding decision
// 3's "never persisted" per task 129 decision 6): the root sets it from the
// first config it fetches and again only when the configured value changes
// (see applyOutputLevel), so a reconnect never undoes a `v` press. `v` itself
// is still session-only — nothing writes the level back.
type levelHolder struct {
	level outputLevel
	// configured is the last `tui.output.level` adopt saw, "" before the
	// first. Tracking it is what lets a refetch that carries the same value
	// leave a `v` press alone.
	configured string
}

// adopt applies a configured level (task 129.11 decision 2): the first one
// seen, and afterwards only one that differs from the last one seen. A value
// this client does not know — or "" from a daemon that predates the key —
// changes nothing.
func (h *levelHolder) adopt(name string) {
	l, ok := parseOutputLevel(name)
	if !ok || name == h.configured {
		return
	}
	h.configured = name
	h.level = l
}

// newLevelHolder starts at levelNormal, which since issue #321 is no longer
// the zero value: a session must be constructed through here rather than as a
// bare levelHolder{}, which would open every pane at quiet.
func newLevelHolder() *levelHolder { return &levelHolder{level: levelNormal} }

func (h *levelHolder) get() outputLevel { return h.level }

func (h *levelHolder) set(l outputLevel) { h.level = l }

// cycle advances the level.
func (h *levelHolder) cycle() { h.level = h.level.next() }

// rawHolder is the one rendered/raw choice the whole session is on, held the
// way the verbosity level beside it is (task 076 decision 2): both panes that
// render assistant prose point at one holder, so toggling in the chat is
// visible in the task workspace and walking between them resets nothing.
//
// Nothing persists it — no tui.json entry, no `tui:` config key — and it
// dies with the process (task 076 decision 2). The level beside it gained a
// config key in task 129.11; this did not: the level is how much of a record
// a reader wants every session, raw is a look at one message's source.
//
// Raw is presentation only. It does not touch the records, the streaming
// offset, the verbosity level, the transcript, follow mode, or any task or
// chat state.
type rawHolder struct{ raw bool }

func newRawHolder() *rawHolder { return &rawHolder{} }

func (h *rawHolder) get() bool { return h.raw }

// toggle flips between the rendered view and the stored Markdown.
func (h *rawHolder) toggle() { h.raw = !h.raw }

// thinkingLines is how many wrapped lines of a reasoning block levelNormal
// shows before collapsing the rest behind a count. It is counted in *display*
// lines rather than source lines because the two dialects disagree about
// source lines — claude sends paragraphs, cursor sends one coalesced run —
// and a cap that means different things per adapter is not a cap.
const thinkingLines = 3

// commandTailLines is how many lines of one command run's output quiet and
// compact show (task 129.11 decision 3): the last ones, below a count of the
// rest. Counted in records — source lines — rather than display lines, since
// a command's line is the unit its reader thinks in.
const commandTailLines = 20

// segment is a run of text sharing one style. A record is a list of them, so
// a tool call can render its name and its subject differently and still wrap
// as one line.
type segment struct {
	text  string
	style lipgloss.Style
	// code marks an inline code span, whose text still carries its backticks
	// — they are what a monochrome terminal has left once the colour is
	// gone. The pane ignores this; the plain-text clipboard payload is what
	// reads it, because that is the one consumer that must strip the
	// delimiters (task 076 decision 5). Marking the span here rather than
	// re-scanning the line keeps one inline scanner.
	code bool
}

// paneLine is one record laid out but not yet wrapped.
type paneLine struct {
	// gutter is the marker, in plain text, and gutterStyle is how to draw
	// it. It is kept unstyled so wrapLine can fold it into the first
	// segment when they share a style: rendering them separately would put
	// an escape sequence between "▸ " and the tool name, splitting a phrase
	// that reads as one. Continuations are indented by its printable width.
	gutter      string
	gutterStyle lipgloss.Style
	segs        []segment
	// contPrefix replaces the spaces a continuation is otherwise indented
	// with. A blockquote's bar has to appear on every line of the quote: a
	// marker drawn once and then dropped is a content gutter that is not a
	// gutter (task 073 decision 6). Empty means the spaces, which is every
	// caller that predates Markdown.
	contPrefix string
	// pre marks preformatted content — a fenced code block's line — which
	// hard-wraps at the cell boundary and keeps every space and tab instead
	// of going through splitWords, whose strings.Fields would collapse the
	// indentation the block exists to show.
	pre bool
	// isOutput marks assistant prose, which drives the blank line that
	// separates one turn from the next.
	isOutput bool
	// keep is how many of the gutter's last cells are the source's own rather
	// than the pane's — a list item's marker and its nesting — which a
	// selection copies (task 173).
	keep int
}

var (
	styleThinking = lipgloss.NewStyle().Faint(true).Italic(true)
	styleOKDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("2")).Faint(true)
	styleErrDim   = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Faint(true)
)

// gutters. Two columns each, so content aligns whatever the record is.
const (
	gutterNone     = "  "
	gutterThinking = "· "
	gutterTool     = "▸ "
	// gutterHeader marks the run header — the frame of the run rather than
	// anything that happened inside it (task 066).
	gutterHeader = "# "
	// gutterResult is four columns: a result is indented under its call, so
	// a run of calls and outcomes reads as a tree rather than a list.
	gutterResult = "    "
	// gutterPlan marks the agent's running to-do list (task 070). Two
	// columns like the rest, and its own glyph because a plan is neither
	// something the agent said nor something it ran.
	gutterPlan = "☰ "
	// gutterRail is drawn in front of every line a subagent produced, and
	// in front of its label and its completion line (task 109). The record's
	// own gutter follows it, so a nested call is `┊ ▸ ` and nested prose is
	// the rail and then the prose.
	gutterRail = "┊ "
	// gutterLabel names the subagent the rail belongs to.
	gutterLabel = "↳ "
	// gutterCheck marks command output a step's check produced (#597), so
	// a check_failed attempt's evidence is not mistaken for its body's. It
	// is a word, not a colour, so it reads under the ASCII profile; the bar
	// carries down its wrapped lines.
	gutterCheck     = "check ▏"
	gutterCheckCont = "      ▏"
	// gutterOutput is the margin bar in front of what a command printed
	// (task 168.4).
	gutterOutput = "┃ "
)

// The subagent records (task 109). A subagent's own records are ordinary
// records carrying parent_call_id; these three are the main loop's account of
// the sub-run.
const (
	recSubagentStarted  = "agent.subagent_started"
	recSubagentProgress = "agent.subagent_progress"
	recSubagentFinished = "agent.subagent_finished"
)

// recTask is a background shell command starting or ending outside its own
// call (task 175), and recWorkFinished vincent's note of how long a call ran
// and what a background command printed. The note is the details pane's and
// never a line; of recTask, only the end of a command nothing waited for is.
const (
	recTask         = "agent.task"
	recWorkFinished = "vincent.work_finished"
)

// taskEnded is a recTask that gets a line: the end of a background command
// the main loop started. One the agent waited on has its outcome under its
// call, and a subagent's own is the subagent's business.
func taskEnded(rec apiclient.TranscriptRecord) bool {
	return rec.Type == recTask && rec.Background && !rec.Nested && rec.Status != ""
}

// recInputEcho is the CLI's echo of the prompt vincent wrote to its stdin
// (task 124.2). It carries nothing: the prompt is already on screen as the
// chat's own message or the step's prompt.
const recInputEcho = "agent.input_echo"

// recSkill is a skill load (task 124.12): a skill the human's message named or
// one the model asked for, and never the skill's body — no record carries
// that (task 124 decision 39).
const recSkill = "agent.skill"

// recConversationReset is the point at which the agent CLI threw away its own
// conversation and started a new one (task 124.20) — what a `/clear` passed
// through a chat does. It carries nothing: the mark is the whole record.
const recConversationReset = "agent.conversation_reset"

// wrapLine lays a paneLine out across a pane of the given width, styling each
// produced line's pieces separately so an escape sequence is never split by a
// break. Words longer than the available width are hard-split rather than
// allowed to overflow — a base64 blob or a path with no spaces would
// otherwise reintroduce the clipping this replaces.
func wrapLine(pl paneLine, width int) []string {
	return unmarkLines(wrapMarked(pl, width))
}

// wrapMarked is wrapLine with each line marked with how it was broken
// (linesel.go), for the panes whose text can be selected.
func wrapMarked(pl paneLine, width int) []string {
	if pl.pre {
		return wrapPre(pl, width)
	}
	gutterWidth := cols(pl.gutter)
	avail := width - gutterWidth
	if avail < 8 {
		// Too narrow to lay anything out; the viewport clips, which at this
		// width is all that is left.
		avail = 8
	}
	indent := continuationIndent(pl, gutterWidth)

	var out []string
	var cur strings.Builder
	col := 0
	pendingSpace := false

	// Words are accumulated into a run and styled once, not styled one at a
	// time. Two reasons, and the second is why it is not a micro-optimization:
	// a Render per word puts an escape sequence between every pair of words,
	// which multiplies the pane's byte count, and it means no phrase a human
	// reads ever exists as contiguous text — including for anything that
	// searches or asserts on the rendered output.
	var run strings.Builder
	runStyle := lipgloss.NewStyle()
	flushRun := func() {
		if run.Len() > 0 {
			cur.WriteString(runStyle.Render(run.String()))
			run.Reset()
		}
	}
	// pendingGutter joins the marker to the first run when they share a
	// style, so "▸ Edit" is one phrase rather than two.
	pendingGutter := pl.gutter
	// kind is how the line being built follows the one before it.
	kind := lineNew
	flushLine := func() {
		flushRun()
		skip := gutterWidth
		if len(out) == 0 {
			skip = max(gutterWidth-pl.keep, 0)
		}
		out = append(out, markLine(kind, skip, -1, cur.String()))
		cur.Reset()
		col = 0
		pendingSpace = false
		pendingGutter = ""
	}
	emit := func(text string, style lipgloss.Style) {
		if !sameStyle(style, runStyle) {
			flushRun()
			runStyle = style
		}
		if pendingGutter != "" {
			if sameStyle(style, pl.gutterStyle) {
				run.WriteString(pendingGutter)
			} else {
				cur.WriteString(pl.gutterStyle.Render(pendingGutter))
			}
			pendingGutter = ""
		} else if col == 0 && cur.Len() == 0 && run.Len() == 0 && len(out) > 0 {
			cur.WriteString(indent)
		}
		run.WriteString(text)
	}
	for _, seg := range pl.segs {
		// Hard breaks in the source are honored: a multi-paragraph assistant
		// message keeps its paragraphs.
		for i, para := range strings.Split(sanitizeText(seg.text), "\n") {
			if i > 0 {
				flushLine()
				kind = lineNew
			}
			for _, tok := range splitWords(para, avail) {
				if tok == "" {
					continue // a word cut here, which is not a space
				}
				if tok == " " {
					// Held, not emitted: a separator written eagerly before
					// a word that turns out not to fit leaves the line
					// ending in whitespace, which a terminal's own text
					// selection then picks up.
					pendingSpace = col > 0
					continue
				}
				need := cols(tok)
				if pendingSpace {
					need++
				}
				if col+need > avail && col > 0 {
					next := lineTight
					if pendingSpace {
						next = lineSpaced
					}
					flushLine()
					kind = next
					need = cols(tok)
				}
				if pendingSpace {
					emit(" ", separatorStyle(runStyle, seg.style))
					pendingSpace = false
				}
				emit(tok, seg.style)
				col += need
			}
		}
	}
	if col > 0 || len(out) == 0 {
		// A record that rendered nothing still emits its gutter, so an empty
		// assistant message does not vanish without trace.
		if pendingGutter != "" {
			cur.WriteString(pl.gutterStyle.Render(pendingGutter))
		}
		flushLine()
	}
	return out
}

// sameStyle reports whether two styles render identically. Comparing the
// rendering of a probe string is the only comparison lipgloss offers, and it
// is exact for this purpose: two styles that paint a marker the same way can
// share one escape run.
func sameStyle(a, b lipgloss.Style) bool {
	const probe = "x"
	return a.Render(probe) == b.Render(probe)
}

// continuationIndent is what a wrapped line starts with. It is the gutter's
// width in spaces unless the caller asked for a prefix, which is padded or
// cut to exactly that width so the column arithmetic above still holds.
func continuationIndent(pl paneLine, gutterWidth int) string {
	if pl.contPrefix == "" {
		return strings.Repeat(" ", gutterWidth)
	}
	return pl.gutterStyle.Render(padCells(pl.contPrefix, gutterWidth))
}

// padCells makes a string exactly width cells wide.
func padCells(s string, width int) string {
	switch n := cols(s); {
	case n == width:
		return s
	case n > width:
		return ansi.Cut(s, 0, width)
	default:
		return s + strings.Repeat(" ", width-n)
	}
}

// wrapPre lays a preformatted line out: no word breaking, no collapsing of
// whitespace, no ellipsis. A code line longer than the pane continues on the
// next line at the block's own rail (task 073 decision 3), which is what the
// pane already does for a long path — truncating would put the tail of a
// long line out of reach of the TUI entirely, and clipping is what T4.16
// removed.
// A preformatted line may carry several segments (task 075): a highlighted
// code line is one run per token and a reference line is its number plus its
// destination. They are laid out as one continuous stream of cells — the run
// boundaries are styling, not layout — so a wrap lands wherever the cell
// boundary falls, exactly as it did when the line was a single run.
func wrapPre(pl paneLine, width int) []string {
	gutterWidth := cols(pl.gutter)
	avail := width - gutterWidth
	if avail < 8 {
		avail = 8
	}
	head := pl.gutterStyle.Render(pl.gutter)
	cont := head
	if pl.contPrefix != "" {
		cont = continuationIndent(pl, gutterWidth)
	}

	var (
		out []string
		cur strings.Builder
	)
	col := 0
	kind := lineNew
	flush := func(next lineKind) {
		prefix := cont
		if len(out) == 0 {
			prefix = head
		}
		out = append(out, markLine(kind, gutterWidth, -1, prefix+cur.String()))
		kind = next
		cur.Reset()
		col = 0
	}
	for _, seg := range pl.segs {
		// Tabs are expanded to the four columns lipgloss renders them as.
		// Measuring the tab and rendering the spaces would disagree —
		// ansi.StringWidth calls a tab zero columns wide — and a
		// tab-indented code block would then overflow the pane by exactly
		// its indentation.
		text := strings.ReplaceAll(sanitizeText(seg.text), "\t", "    ")
		for i, src := range strings.Split(text, "\n") {
			if i > 0 {
				flush(lineNew)
			}
			for src != "" {
				room := avail - col
				if room <= 0 {
					flush(lineTight)
					room = avail
				}
				chunk := src
				if cols(src) > room {
					chunk = ansi.Cut(src, 0, room)
				}
				if chunk == "" {
					// A single grapheme wider than the room left. Take the
					// next line if there is one to take, and otherwise emit
					// it whole rather than spin, since cutting it produces
					// nothing.
					if col > 0 {
						flush(lineTight)
						continue
					}
					chunk = src
				}
				cur.WriteString(seg.style.Render(chunk))
				col += cols(chunk)
				rest := ansi.TruncateLeft(src, cols(chunk), "")
				if rest == src {
					break
				}
				src = rest
			}
		}
	}
	flush(lineNew)
	return out
}

// splitWords breaks a paragraph into words and single-space separators,
// preserving a leading space so a segment that begins with one — a tool
// call's " subject" following its name — is not silently joined to the
// segment before it, and a trailing one so a segment that ends in a space —
// the prose before an inline `code` span — is not joined to the segment
// after it. A held separator is dropped at a line break, so preserving it
// cannot leave trailing whitespace on a rendered line.
//
// Over-long words are hard-split rather than allowed to overflow: a path or a
// base64 blob with no spaces would otherwise reintroduce the clipping this
// wrapping replaces. The split is by cell, not by rune (task 073 decision 2):
// slicing a rune index cuts a ZWJ emoji into its parts and mis-measures every
// wide glyph, for the same reason a rune count did. An empty token marks where
// a word was cut, which is a line break but never a space.
func splitWords(para string, avail int) []string {
	fields := strings.Fields(para)
	out := make([]string, 0, len(fields)*2)
	if len(fields) > 0 && strings.HasPrefix(para, " ") {
		out = append(out, " ")
	}
	for i, field := range fields {
		if i > 0 {
			out = append(out, " ")
		}
		for cols(field) > avail {
			head := ansi.Cut(field, 0, avail)
			rest := ansi.TruncateLeft(field, cols(head), "")
			if head == "" || rest == "" || rest == field {
				break
			}
			out = append(out, head, "")
			field = rest
		}
		out = append(out, field)
	}
	if len(fields) > 0 && strings.HasSuffix(para, " ") {
		out = append(out, " ")
	}
	return out
}

// scriptMore is the count after a script's first line, naming the key that
// shows the rest where the pane has one.
func scriptMore(n int, expandKey string) string {
	more := "  (+" + plural(n, "line", "lines")
	if expandKey != "" {
		more += " · " + expandKey + " shows them"
	}
	return more + ")"
}

// runHeaderLine renders what the CLI announced about the run before it
// started: where it ran and what it was allowed to reach (task 066). It is
// the answer to "what could this agent actually do", which the pane could not
// give at any level before.
//
// It is dim throughout, gutter included: it is context for everything below
// it rather than a thing that happened, and it must not compete with the
// first assistant line for a reader's eye.
func runHeaderLine(rec apiclient.TranscriptRecord) paneLine {
	dir := rec.WorkDir
	if dir == "" {
		// A header with no cwd still says the run began and lists its tools,
		// which is the half a reader cannot get anywhere else.
		dir = "run started"
	}
	segs := []segment{{text: dir, style: styleDim}}
	if len(rec.AvailableTools) > 0 {
		segs = append(segs, segment{
			text:  " · " + plural(len(rec.AvailableTools), "tool", "tools") + ": " + strings.Join(rec.AvailableTools, ", "),
			style: styleDim,
		})
	}
	return paneLine{gutter: gutterHeader, gutterStyle: styleDim, segs: segs}
}

// planLine renders the agent's running to-do list — the plan it wrote for
// itself, ticked over as it works (task 070). Every version of the list
// arrives whole, so this renders the current state rather than a diff: a
// reader who joins mid-run wants to know where the agent is, not how it got
// there.
//
// Done items are dimmed and pending ones are not, so the list scans to the
// line the agent is on. It is one paneLine, which the pane wraps to the
// hanging indent under gutterPlan rather than clipping.
func planLine(items []apiclient.TranscriptPlanItem) paneLine {
	segs := make([]segment, 0, len(items)*2)
	for i, item := range items {
		if i > 0 {
			segs = append(segs, segment{text: " · ", style: styleDim})
		}
		mark, style := "○ ", lipgloss.NewStyle()
		if item.Completed {
			mark, style = "✓ ", styleOKDim
		}
		segs = append(segs, segment{text: mark + item.Text, style: style})
	}
	return paneLine{gutter: gutterPlan, gutterStyle: styleDim, segs: segs}
}

// commandOutputLine renders what a command printed. It is dim and gutterless
// like the output of a command step, because it is the same thing: the body
// a tool wrote, not vincent's account of it. Truncation is stated rather than
// silent — output that stops mid-line and says nothing is indistinguishable
// from a command that printed exactly that much (task 070 decision 2).
func commandOutputLine(rec apiclient.TranscriptRecord) paneLine {
	text := strings.TrimRight(rec.Output, "\n")
	if rec.Truncated {
		text += "\n… output truncated"
	}
	return paneLine{
		gutter:      gutterNone,
		gutterStyle: styleDim,
		segs:        []segment{{text: text, style: styleDim}},
	}
}

// patchLine renders an edit's hunks under its outcome (task 110). It is
// gutterless like command output, and styled the way the Diff tab styles the
// same lines: additions and removals in its colors, hunk headers dim. The
// line is preformatted — a patch's indentation is part of what changed, and
// word wrapping would collapse it — so a long line continues on the next row
// rather than being clipped. Truncation is stated for commandOutputLine's
// reason.
func patchLine(rec apiclient.TranscriptRecord) paneLine {
	lines := strings.Split(strings.TrimRight(rec.Patch, "\n"), "\n")
	segs := make([]segment, 0, len(lines)+1)
	for i, l := range lines {
		style := lipgloss.NewStyle()
		switch {
		case strings.HasPrefix(l, "@@"):
			style = styleDim
		case strings.HasPrefix(l, "+"):
			style = styleDiffAdd
		case strings.HasPrefix(l, "-"):
			style = styleDiffDel
		}
		if i > 0 {
			l = "\n" + l
		}
		segs = append(segs, segment{text: l, style: style})
	}
	if rec.Truncated {
		segs = append(segs, segment{text: "\n… patch truncated", style: styleDim})
	}
	return paneLine{gutter: gutterNone, gutterStyle: styleDim, segs: segs, pre: true}
}

// toolResultLine renders one outcome under its call.
func toolResultLine(r apiclient.TranscriptToolResult) paneLine {
	mark, style := "✓ ", styleOKDim
	switch {
	case r.Blocked:
		// A call a permission rule refused never ran at all. It gets its own
		// mark because "the tool failed" and "the tool was not allowed" send
		// a reader to two different places — one is the agent's problem, the
		// other is the step's permission mode (task 066).
		mark, style = "⊘ ", styleErrDim
	case r.IsError:
		mark, style = "✗ ", styleErrDim
	}
	text := r.Summary
	if r.Verb != "" {
		// The verb leads: it is the dialect's own structured account of what
		// happened, where the summary is the tool's prose about it.
		text = r.Verb
		if r.Summary != "" {
			text += " · " + r.Summary
		}
	}
	if text == "" {
		// An outcome with nothing to say still says whether it worked, which
		// is the question a reader is asking.
		switch {
		case r.Blocked:
			text = "blocked"
		case r.IsError:
			text = "failed"
		default:
			text = "done"
		}
	}
	return paneLine{
		gutter:      gutterResult + mark,
		gutterStyle: style,
		segs:        []segment{{text: text, style: style}},
	}
}

// skillLine renders a skill load drawn at its own position (task 124.12): one
// the human invoked, or a model's load whose `Skill` call is not in the
// window.
func skillLine(rec apiclient.TranscriptRecord) paneLine {
	style := styleTool
	if rec.Error != "" {
		style = styleBad
	}
	return paneLine{gutter: gutterTool, gutterStyle: style, segs: skillSegs(rec)}
}

// skillSegs is a load as `skill <name> <args>`, or its failure. The word
// `skill` is lowercase where the tool's own name, `Skill`, is not, and it is
// the words rather than a new glyph or a colour that say a skill ran, so the
// line reads the same under NO_COLOR (task 124.12). A failure is one styleBad
// run whatever the level, because a display level may not hide one.
func skillSegs(rec apiclient.TranscriptRecord) []segment {
	if rec.Error != "" {
		return []segment{{
			text:  "skill " + firstNonEmpty(rec.Name, "invocation") + " failed: " + rec.Error,
			style: styleBad,
		}}
	}
	segs := []segment{{text: "skill", style: styleTool}}
	for _, part := range []string{rec.Name, rec.Args} {
		if part != "" {
			segs = append(segs, segment{text: " " + part, style: styleDim})
		}
	}
	if rec.Forked {
		segs = append(segs, segment{text: " (forked)", style: styleDim})
	}
	return segs
}

// conversationResetLine marks where the agent CLI threw away its own
// conversation (task 124.20): one line, like a skill load, and never a
// full-width rule — renderRecord does not know the pane's width, and every
// other normalized record is one line through it.
//
// The gutter is the run header's, because the run header's `#` already means
// the frame of the run rather than anything that happened inside it, and a
// reset is that frame changing mid-chat; no new glyph is invented for it.
// What says a reset happened is the words, so the line reads the same under
// NO_COLOR — the rule skillSegs follows.
func conversationResetLine() paneLine {
	return paneLine{
		gutter:      gutterHeader,
		gutterStyle: styleTool,
		segs: []segment{
			{text: "conversation reset", style: styleTool},
			{text: " · the agent no longer sees the turns above", style: styleDim},
		},
	}
}

// skillLoadsAtCalls maps a `Skill` call to the model's load that came from it
// (task 124.12), for every load whose call is earlier in the window. That
// call draws as the load, so the stream's order — call, outcome, load — reads
// as one skill line with its outcome directly under it, and the load draws
// nothing at its own position. The pairing is by call id and never by the
// tool's name. A load whose call is not in the window — pruned, or before the
// tail the pane opened on — is absent here and draws where it arrived.
func skillLoadsAtCalls(records []apiclient.TranscriptRecord) map[string]apiclient.TranscriptRecord {
	var calls map[string]bool
	var out map[string]apiclient.TranscriptRecord
	for _, rec := range records {
		switch rec.Type {
		case "agent.tool_use":
			for _, t := range rec.Tools {
				if t.CallID == "" {
					continue
				}
				if calls == nil {
					calls = map[string]bool{}
				}
				calls[t.CallID] = true
			}
		case recSkill:
			if !isModelLoad(rec) || !calls[rec.CallID] {
				continue
			}
			if _, seen := out[rec.CallID]; seen {
				continue
			}
			if out == nil {
				out = map[string]apiclient.TranscriptRecord{}
			}
			out[rec.CallID] = rec
		}
	}
	return out
}

// isModelLoad is a load the model asked for through a call, which is the only
// kind that has a call to be drawn at.
func isModelLoad(rec apiclient.TranscriptRecord) bool {
	return rec.By == "agent" && rec.CallID != ""
}

// drawnAtCall reports a load that skillLoadsAtCalls placed on its call's line.
func drawnAtCall(rec apiclient.TranscriptRecord, skills map[string]apiclient.TranscriptRecord) bool {
	if rec.Type != recSkill || !isModelLoad(rec) {
		return false
	}
	_, ok := skills[rec.CallID]
	return ok
}

// subagentLabels maps every spawning call in a record window to the name its
// rail label shows (task 109): the description the subagent's start gave,
// else the spawning call's own subject. Nothing here reads a tool's name —
// claude has called the tool both `Task` and `Agent` — so a call that spawned
// nothing simply has an entry nobody asks for.
func subagentLabels(records []apiclient.TranscriptRecord) map[string]string {
	out := map[string]string{}
	started := map[string]bool{}
	for _, rec := range records {
		switch rec.Type {
		case "agent.tool_use":
			for _, t := range rec.Tools {
				if t.CallID != "" && t.Summary != "" && !started[t.CallID] {
					out[t.CallID] = t.Summary
				}
			}
		case recSubagentStarted:
			if rec.CallID != "" && rec.Description != "" {
				out[rec.CallID] = rec.Description
				started[rec.CallID] = true
			}
		}
	}
	return out
}

// subagentLabel is the name a rail label or completion line gives a call.
func subagentLabel(labels map[string]string, callID string) string {
	return firstNonEmpty(labels[callID], "subagent")
}

// subagentFinishedLine renders how a subagent ended (task 109): its status,
// its name, and the tally it reported. The marks follow the tool outcome's:
// `stopped` gets its own, because "the agent was stopped" and "the agent
// failed" send a reader to different places, and a status no capture has
// shown gets a neutral mark and its own word rather than a guessed meaning
// (the T4.17 rule).
func subagentFinishedLine(rec apiclient.TranscriptRecord, label string) paneLine {
	mark, style := "· ", styleDim
	switch rec.Status {
	case "completed":
		mark, style = "✓ ", styleOKDim
	case "failed":
		mark, style = "✗ ", styleErrDim
	case "stopped":
		mark = "■ "
	}
	parts := []string{firstNonEmpty(rec.Status, "finished"), label}
	if rec.ToolUses > 0 {
		parts = append(parts, plural(rec.ToolUses, "tool use", "tool uses"))
	}
	if rec.DurationMS > 0 {
		parts = append(parts, formatAgentDuration(rec.DurationMS))
	}
	return paneLine{
		gutter:      mark,
		gutterStyle: style,
		segs:        []segment{{text: strings.Join(parts, " · "), style: style}},
	}
}

// railed draws lines behind the rail, or returns them untouched for the main
// loop. The lines were wrapped two columns narrower, so a continuation keeps
// the rail too.
func railed(on bool, lines []string) []string {
	if !on {
		return lines
	}
	rail := styleDim.Render(gutterRail)
	for i, l := range lines {
		lines[i] = rail + l
	}
	return lines
}

// thinkingBlock renders a reasoning block at the given level: hidden at
// compact and below, truncated at normal, whole at verbose. Truncation is
// applied after wrapping, so "3 lines" means three lines of the pane.
func thinkingBlock(text string, level outputLevel, width int, expandKey string) []string {
	if level <= levelCompact || text == "" {
		return nil
	}
	lines := wrapMarked(paneLine{
		gutter:      gutterThinking,
		gutterStyle: styleThinking,
		segs:        []segment{{text: text, style: styleThinking}},
	}, width)
	if level == levelVerbose || len(lines) <= thinkingLines {
		return lines
	}
	hidden := len(lines) - thinkingLines
	return append(lines[:thinkingLines:thinkingLines],
		gutterNone+styleDim.Render(fmt.Sprintf("… +%d lines (%s)", hidden, expandKey)))
}

// formatAgentDuration renders a duration the agent itself reported. Under a
// minute it keeps a decimal, because most agent runs are seconds long and
// "0s" for a 400 ms turn is worse than no number at all; above that it hands
// over to the board's own formatter so one duration does not spell two ways.
func formatAgentDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return formatElapsed(d)
}

// lineOpts are the pane-specific parts of a render: what to say when records
// were dropped, and the label of the key that expands what a level collapsed.
// The key differs between the two panes — `v` in the task workspace, `ctrl+r`
// in a chat, where every letter belongs to the composer — and a hint naming a
// key that does something else where it is read is worse than no hint.
type lineOpts struct {
	expandKey     string
	truncatedNote string
	// raw shows assistant prose as its stored Markdown source instead of
	// the rendered view (task 076). It reaches the renderer on the opts
	// rather than as a fourth argument because it is a pane-specific
	// display choice, which is exactly what this struct carries.
	raw bool
	// hyperlinks is the session's `tui.hyperlinks` (task 111): Markdown
	// links whose destination passes hyperlinkTarget are drawn as OSC 8
	// hyperlinks. Raw mode ignores it — source is shown, never linked.
	hyperlinks bool
	// cache memoizes rendered documents for the pane that owns it (#291).
	// Nil renders every document every time, which is what a caller with no
	// pane behind it wants.
	cache *mdCache
	// toolChecks draws each paired tool call and its outcome as one check line
	// at compact and normal (task 150.5). Verbose keeps both records' lines,
	// because that level means "show me the machine".
	toolChecks bool
	// hideRaw drops the unrecognized-line count below verbose, so a line no
	// parser models leaves no trace at quiet, compact or normal — only
	// verbose, which shows the lines whole, admits they exist. The chat sets
	// it: a claude chat's stream carries rate-limit, thinking-token and
	// control lines vincent does not model, and their counts between every
	// message were noise a reader cycled the level to escape. The task
	// output pane keeps the count, its affordance to expand.
	hideRaw bool
	// expanded reports whether one record renders as it would at verbose,
	// whatever the level (task 160 decision 4): call is the tool call the
	// record belongs to ("" for none) and rec its client-assigned identity.
	// An expanded tool call is drawn under a ▾ line in place of its check
	// line, and every folded check line carries ▸. Nil expands nothing and
	// draws no affordance — the task output pane does not wire it yet.
	expanded func(call string, rec int64) bool
	// expandHint is the key text the ▸/▾ affordance names, set only while
	// that key works where the line is read (071 decision 7).
	expandHint string
	// latestPlan draws the main loop's plan once, where it first appeared,
	// with the newest version's items (task 168.4): every version of the
	// list arrives whole, so the newest is the list as it stands, and the
	// task's feed shows it as one row that changes in place rather than a
	// history of the plan.
	latestPlan bool
	// labels draws the copy and run labels on a finished code block's
	// header (task 173).
	labels codeLabels
	// details is the calls whose lines open the details pane instead of
	// expanding in place (task 175), by call id.
	details map[string]string
}

// hasDetails reports whether a call opens the details pane.
func (o lineOpts) hasDetails(call string) bool {
	_, ok := o.details[call]
	return ok
}

// recordCall is the tool call a record belongs to: a tool_use's or a
// tool_result's first call id, or an outcome record's own call_id.
func recordCall(rec apiclient.TranscriptRecord) string {
	switch {
	case len(rec.Tools) > 0:
		return rec.Tools[0].CallID
	case len(rec.Results) > 0:
		return rec.Results[0].CallID
	}
	return rec.CallID
}

// detailCall is the call a line of rec opens in the details pane, "" for a
// record with none: a subagent's own lines stay lines.
func (o lineOpts) detailCall(rec apiclient.TranscriptRecord) string {
	if call := recordCall(rec); o.hasDetails(call) {
		return call
	}
	return ""
}

// isExpanded applies opts.expanded to one record, checking every call a
// tool_use or tool_result carries.
func (o lineOpts) isExpanded(rec apiclient.TranscriptRecord, seq int64) bool {
	if o.expanded == nil {
		return false
	}
	for _, t := range rec.Tools {
		if t.CallID != "" && o.expanded(t.CallID, seq) {
			return true
		}
	}
	for _, r := range rec.Results {
		if r.CallID != "" && o.expanded(r.CallID, seq) {
			return true
		}
	}
	return o.expanded(rec.CallID, seq)
}

// detailsAffordance is the segment a line that opens the details pane carries.
func (o lineOpts) detailsAffordance() segment {
	glyph := " ›"
	if o.expandHint != "" {
		glyph += " (" + o.expandHint + " opens)"
	}
	return segment{text: glyph, style: styleDim}
}

// expandAffordance is the ▸/▾ segment a check line or an expanded call's
// head carries.
func (o lineOpts) expandAffordance(open bool) segment {
	glyph, verb := " ▸", "expands"
	if open {
		glyph, verb = " ▾", "folds"
	}
	if o.expandHint != "" {
		glyph += " (" + o.expandHint + " " + verb + ")"
	}
	return segment{text: glyph, style: styleDim}
}

// outputLines renders the normalized records into wrapped pane lines.
//
// A subagent's records are drawn where they arrived, behind a rail, one level
// quieter than the main loop's (task 109): quiet shows none of them, compact
// its prose and errors, normal its tool calls and outcomes too, and verbose
// its reasoning, its plan and a count of its unrecognized lines. A label names
// the subagent whenever the rendered stream moves onto a rail, and is drawn
// only in front of a line that renders, so no level leaves one dangling. Its
// command output and its unrecognized lines are never shown whole.
//
// Three rules shape the result beyond the per-record rendering. Consecutive
// unrecognized lines collapse into a count — a dialect vincent does not model
// must not be able to drown the output a human is reading — and `v` expands
// them rather than leaving the count a dead end. An assistant message that
// follows anything else gets a blank line before it, which is what separates
// one turn from the next without spending a column on it. And a run of
// consecutive assistant records is one Markdown document (#291): see
// assistantdoc.go for what closes one and why.
func outputLines(records []apiclient.TranscriptRecord, level outputLevel, width int, opts lineOpts) []string {
	lines, _ := outputLinesAt(records, nil, level, width, opts)
	return lines
}

// outputLinesAt is outputLines plus, for every line, what it came from.
//
// seqs is the record window's client-assigned identity slice; the anchors it
// returns are what a paused pane restores its position from after a rebuild.
// A caller with no identities passes nil and gets positional ones, which is
// enough to render but not to survive a prune.
func outputLinesAt(records []apiclient.TranscriptRecord, seqs []int64, level outputLevel, width int, opts lineOpts) ([]string, []lineAnchor) {
	lines := make([]string, 0, len(records)+1)
	anchors := make([]lineAnchor, 0, len(records)+1)
	// note appends lines that belong to no record: they carry the zero
	// anchor and are never a restore target.
	note := func(added []string) {
		lines = append(lines, added...)
		for range added {
			anchors = append(anchors, lineAnchor{})
		}
	}
	// fromRecord appends a record's lines, each anchored to it.
	fromRecord := func(seq int64, added []string) {
		for i, l := range added {
			lines = append(lines, l)
			anchors = append(anchors, lineAnchor{rec: seq, off: i})
		}
	}
	// fromCall is fromRecord for a line that belongs to a tool call, which
	// is what `enter` on it toggles (task 160 decision 4).
	fromCall := func(seq int64, call string, added []string) {
		for i, l := range added {
			lines = append(lines, l)
			anchors = append(anchors, lineAnchor{rec: seq, off: i, call: call})
		}
	}
	if opts.truncatedNote != "" {
		note([]string{styleDim.Render(gutterNone + opts.truncatedNote)})
	}
	// sawOutput drives the T4.16 result de-duplication: every dialect's
	// result text repeats assistant messages already on screen — cursor's is
	// the whole turn concatenated — so the final record shows its outcome
	// alone, unless nothing else ever rendered. Only the main loop's prose
	// counts: a subagent's is not what the result repeats.
	var sawOutput, lastWasOutput bool
	// rail is the subagent the last rendered line belonged to, and "" is the
	// main loop (task 109).
	rail := ""
	labels := subagentLabels(records)
	// enter is called before a rendered record's lines are appended. A
	// main-loop record ends the rail; a subagent's gets the label when the
	// stream moved onto its rail. It reports whether to draw the rail.
	enter := func(parent string) bool {
		if parent == "" {
			rail = ""
			return false
		}
		if rail != parent {
			note(railed(true, wrapMarked(paneLine{
				gutter:      gutterLabel,
				gutterStyle: styleDim,
				segs:        []segment{{text: subagentLabel(labels, parent), style: styleDim}},
			}, max(width-cols(gutterRail), 1))))
			rail = parent
		}
		return true
	}
	// separate draws the blank line in front of assistant prose, which is
	// railed when the prose continues the rail it follows.
	separate := func(parent string) {
		if len(lines) == 0 || (lastWasOutput && rail == parent) {
			return
		}
		if parent != "" && rail == parent {
			note([]string{styleDim.Render(strings.TrimRight(gutterRail, " "))})
			return
		}
		note([]string{""})
	}
	rawRun, rawParent := 0, ""
	flushRaw := func() {
		if rawRun == 0 {
			return
		}
		n := rawRun
		rawRun = 0
		// Quiet is the level below the count. Everywhere else the count is
		// an offer — "there are lines here, `v` shows them" — and quiet is
		// the level that makes no offers, so an unparsed line leaves no
		// trace at all rather than a row of arithmetic about itself.
		if level == levelQuiet || (opts.hideRaw && level != levelVerbose) {
			return
		}
		note(railed(enter(rawParent), []string{styleDim.Render(fmt.Sprintf(
			"%s… %d unrecognized line(s) (%s)", gutterNone, n, opts.expandKey))}))
	}
	cut, cutAt := commandTails(records, level)
	docs := assistantDocs(records, seqs)
	docAt := make(map[int]int, len(docs))
	for i, doc := range docs {
		docAt[doc.first] = i
	}
	skills := skillLoadsAtCalls(records)
	var checks *toolCheckIndex
	if opts.toolChecks && (level == levelCompact || level == levelNormal) {
		checks = newToolCheckIndex(records)
	}
	firstPlan, lastPlan := -1, -1
	if opts.latestPlan {
		for i, r := range records {
			if r.Type == "agent.plan" && r.ParentCallID == "" {
				if firstPlan < 0 {
					firstPlan = i
				}
				lastPlan = i
			}
		}
	}
	for i := 0; i < len(records); i++ {
		rec := records[i]
		parent := rec.ParentCallID
		if firstPlan >= 0 && rec.Type == "agent.plan" && parent == "" {
			if i != firstPlan {
				continue
			}
			// The row stays where the plan first appeared and shows the
			// newest version of it.
			rec.Items = records[lastPlan].Items
		}
		open := opts.isExpanded(rec, seqAt(seqs, i))
		if checks != nil && parent == "" {
			if rec.Type == "agent.tool_result" && checks.absorbs(rec.Results) && !open {
				continue
			}
			if rec.Type == "agent.tool_use" && checks.covers(rec.Tools) {
				enter("")
				for _, t := range rec.Tools {
					pl := checks.line(t)
					if opts.hasDetails(t.CallID) && !open {
						pl.segs = append(pl.segs, opts.detailsAffordance())
					} else if opts.expanded != nil {
						pl.segs = append(pl.segs, opts.expandAffordance(open))
					}
					fromCall(seqAt(seqs, i), t.CallID, wrapMarked(pl, width))
				}
				lastWasOutput = false
				if !open {
					continue
				}
				// Expanded: the call's own lines follow its ▾ line, at
				// verbose (task 160 decision 4).
				if pl, ok := renderRecord(rec, sawOutput, levelVerbose, skills, opts.expandKey); ok {
					fromCall(seqAt(seqs, i), recordCall(rec), wrapMarked(pl, width))
				}
				continue
			}
		}
		if open {
			// One expanded record renders at verbose, whatever the level;
			// the session level is unchanged (task 160 decision 3).
			flushRaw()
			recLevel, recWidth := levelVerbose, width
			if parent != "" {
				recWidth = max(width-cols(gutterRail), 1)
			}
			var block []string
			switch rec.Type {
			case "agent.thinking":
				block = thinkingBlock(rec.Text, recLevel, recWidth, opts.expandKey)
			case "agent.raw":
				block = wrapMarked(paneLine{
					gutter: gutterNone, gutterStyle: styleDim,
					segs: []segment{{text: rec.Line, style: styleDim}},
				}, recWidth)
			default:
				if pl, ok := renderRecord(rec, sawOutput, recLevel, skills, opts.expandKey); ok {
					block = wrapMarked(pl, recWidth)
				}
			}
			if len(block) > 0 {
				fromCall(seqAt(seqs, i), recordCall(rec), railed(enter(parent), block))
				lastWasOutput = false
				continue
			}
		}
		if parent != "" && level == levelQuiet {
			// Quiet is what the agent said and what went wrong; a subagent's
			// internals are neither, one level down.
			continue
		}
		if rec.Type == recSubagentStarted || rec.Type == recSubagentProgress || rec.Type == recInputEcho ||
			rec.Type == recWorkFinished || (rec.Type == recTask && !taskEnded(rec)) || drawnAtCall(rec, skills) {
			// Never a line, and not a break in a run of unrecognized lines
			// either: these were such lines until tasks 109 and 124.2
			// modeled them. A skill load drawn at its call already has its
			// line there (task 124.12).
			continue
		}
		if rec.Type == "agent.raw" {
			if parent != "" {
				// A subagent's unrecognized lines are counted at verbose
				// and never shown whole: whole is the main loop's verbose,
				// and a subagent is one level quieter.
				if level != levelVerbose {
					continue
				}
				if rawRun > 0 && rawParent != parent {
					flushRaw()
				}
				rawParent = parent
				rawRun++
				continue
			}
			if level == levelVerbose {
				flushRaw()
				enter("")
				fromRecord(seqAt(seqs, i), wrapMarked(paneLine{
					gutter:      gutterNone,
					gutterStyle: styleDim,
					segs:        []segment{{text: rec.Line, style: styleDim}},
				}, width))
				lastWasOutput = false
				continue
			}
			rawParent = ""
			rawRun++
			continue
		}
		flushRaw()
		if cut != nil && cut[i] {
			continue
		}
		if n := cutAt[i]; n > 0 {
			// Stated at quiet too: see levelQuiet for why this count is the
			// one offer that level makes.
			note([]string{styleDim.Render(fmt.Sprintf(
				"%s… %d earlier line(s) (%s)", gutterNone, n, opts.expandKey))})
			lastWasOutput = false
		}
		// A subagent's record renders where a main-loop record of its type
		// would render one level down, two columns narrower for the rail.
		recLevel, recWidth := level, width
		if parent != "" {
			recLevel, recWidth = level-1, max(width-cols(gutterRail), 1)
		}
		if rec.Type == recSubagentFinished {
			// The main loop's own line, so it follows a tool call's rule —
			// hidden at quiet — and is drawn on the rail it closes.
			if level == levelQuiet {
				continue
			}
			rail = ""
			fromCall(seqAt(seqs, i), opts.detailCall(rec), railed(true, wrapMarked(
				subagentFinishedLine(rec, subagentLabel(labels, rec.CallID)),
				max(width-cols(gutterRail), 1))))
			lastWasOutput = false
			continue
		}
		if rec.Type == recTask {
			if level == levelQuiet {
				continue
			}
			rail = ""
			fromCall(seqAt(seqs, i), opts.detailCall(rec), wrapMarked(
				subagentFinishedLine(rec, firstNonEmpty(oneLine(rec.Description), "command")), width))
			lastWasOutput = false
			continue
		}
		if k, ok := docAt[i]; ok {
			// Assistant prose is the one record type that is Markdown
			// (task 073 decision 5), and it is handled here rather than in
			// renderRecord because one document now yields several pane
			// lines — the same reason agent.thinking is handled below — and
			// because it spans a run of records rather than one of them.
			doc := docs[k]
			i = doc.last
			block, blockAt := opts.cache.lines(doc.text, recWidth, recLevel, opts.raw, opts.hyperlinks)
			if len(block) == 0 {
				continue
			}
			separate(parent)
			if parent == "" {
				sawOutput = true
			}
			if enter(parent) {
				// The memo owns the slice it hands back.
				block = railed(true, slices.Clone(block))
			}
			off, prev := 0, -1
			for n, l := range block {
				b := blockOrdinal(blockAt, n)
				if b != prev {
					off, prev = 0, b
				}
				lines = append(lines, l)
				anchors = append(anchors, lineAnchor{rec: doc.seq, block: b, off: off})
				off++
			}
			lastWasOutput = true
			continue
		}
		if rec.Type == "agent.thinking" {
			if block := thinkingBlock(rec.Text, recLevel, recWidth, opts.expandKey); len(block) > 0 {
				fromRecord(seqAt(seqs, i), railed(enter(parent), block))
				lastWasOutput = false
			}
			continue
		}
		pl, ok := renderRecord(rec, sawOutput, recLevel, skills, opts.expandKey)
		if !ok {
			continue
		}
		if pl.isOutput {
			separate(parent)
			if parent == "" {
				sawOutput = true
			}
		}
		fromCall(seqAt(seqs, i), opts.detailCall(rec), railed(enter(parent), wrapMarked(pl, recWidth)))
		lastWasOutput = pl.isOutput
	}
	flushRaw()
	return finishLines(lines, anchors, width, opts.labels)
}

// commandTails bounds each command run's output at quiet and compact to its
// last commandTailLines records (task 129.11). A run is the output records
// after one `vincent.command_started` — a command step's body, a parallel or
// fan-out member's, a check's — or from the top of the window when its start
// has been pruned. stdout and stderr count together, in stream order, so a
// failing command's last line is in the tail whatever stream it went to.
//
// cut marks the records not drawn; cutAt maps the first drawn record of a cut
// run to how many were cut ahead of it. Both are nil at normal and verbose,
// which render every line exactly as before, and when nothing was cut.
func commandTails(records []apiclient.TranscriptRecord, level outputLevel) (cut []bool, cutAt map[int]int) {
	if level > levelCompact {
		return nil, nil
	}
	var run []int
	flush := func() {
		if len(run) > commandTailLines {
			n := len(run) - commandTailLines
			if cut == nil {
				cut, cutAt = make([]bool, len(records)), map[int]int{}
			}
			for _, j := range run[:n] {
				cut[j] = true
			}
			cutAt[run[n]] = n
		}
		run = run[:0]
	}
	for i, rec := range records {
		switch rec.Type {
		case "vincent.command_started":
			flush()
		case "command.output", "vincent.output":
			run = append(run, i)
		}
	}
	flush()
	return cut, cutAt
}

// blockOrdinal is the block a rendered line belongs to, tolerating a renderer
// that reported none.
func blockOrdinal(at []int, i int) int {
	if i < len(at) {
		return at[i]
	}
	return 0
}

// assistantBlockLines renders one assistant document, rendered or raw, and
// reports the Markdown block each line came from.
//
// It is the single branch task 076 adds to the pane: the call sites that draw
// assistant prose — the pane and the chat's §17 retention fallback — reach it
// through the memo (see markdowncache.go), and nothing else changes, because
// nothing else was ever interpreted as Markdown (task 073 decision 5).
//
// links is `tui.hyperlinks` (task 111), and raw wins over it: raw mode shows
// what the agent wrote, and a hyperlink is not source.
func assistantBlockLines(text string, width int, raw, links bool) ([]string, []int) {
	if raw {
		return rawBlockLines(text, width)
	}
	return markdownBlockLinesLinked(text, width, links)
}

// renderRecord maps one normalized record to a pane line. A record with
// nothing a reader wants mid-tail reports ok=false: agent.usage is the whole
// point of that rule, since the timeline row already carries its numbers —
// though levelVerbose does show it, adapter-native payload and all, because
// that level means "show me the machine".
//
// skills is skillLoadsAtCalls over the window: the model's skill loads, by the
// call each is drawn at.
func renderRecord(
	rec apiclient.TranscriptRecord, sawOutput bool, level outputLevel, skills map[string]apiclient.TranscriptRecord,
	expandKey string,
) (paneLine, bool) {
	switch rec.Type {
	case "agent.tool_use":
		if len(rec.Tools) == 0 {
			return paneLine{}, false
		}
		if level == levelQuiet {
			// levelQuiet is "what the agent said, and what went wrong". A
			// tool call is what it *did*, which is exactly the half compact
			// keeps and quiet drops — except a skill load that failed, which
			// is drawn in its call's place and is something that went wrong.
			failed := failedSkillCalls(rec.Tools, skills)
			if len(failed) == 0 {
				return paneLine{}, false
			}
			return toolUsePane(failed, skills), true
		}
		return toolUsePane(rec.Tools, skills), true
	case "agent.tool_result":
		if level == levelQuiet || len(rec.Results) == 0 {
			return paneLine{}, false
		}
		// One record can report several outcomes; the first owns the line
		// and the rest are rare enough to share it rather than earn rows.
		return toolResultLine(rec.Results[0]), true
	case "agent.run_header":
		// levelCompact is "what the agent said and did, nothing else"; the
		// run header is neither, so it appears from normal up (task 066) —
		// and so is hidden at quiet for the same reason, one level down.
		if level <= levelCompact {
			return paneLine{}, false
		}
		return runHeaderLine(rec), true
	case "agent.plan":
		// levelCompact is "what the agent said and did, nothing else". A
		// plan is neither — it is what the agent intends — so it appears
		// from normal up, where the run header does (task 070), and stays
		// hidden at everything below compact too.
		if level <= levelCompact || len(rec.Items) == 0 {
			return paneLine{}, false
		}
		return planLine(rec.Items), true
	case "agent.command_output":
		// Verbose only. This is the output body, and a step that runs
		// `go test ./...` would otherwise flood the level most readers use
		// (task 070 decision 2).
		if level != levelVerbose || rec.Output == "" {
			return paneLine{}, false
		}
		return commandOutputLine(rec), true
	case "agent.patch":
		// Verbose only, for agent.command_output's reason (task 110): the
		// edit's `+N −M` delta is its outcome and already renders from
		// compact up, and the hunks are the body. A subagent's record arrives
		// here one level down, so it never renders at all (task 109).
		if level != levelVerbose || rec.Patch == "" {
			return paneLine{}, false
		}
		return patchLine(rec), true
	case "agent.usage":
		if level != levelVerbose {
			return paneLine{}, false
		}
		return plain(string(rec.Raw), styleDim, false), len(rec.Raw) > 0
	case "agent.error":
		return marked("✗ ", rec.Message, styleBad), true
	case recSkill:
		// A skill the human invoked shows at every level: quiet shows an
		// acknowledgement of what the human did, as it shows an answered
		// question (task 124 decision 37). The model's own load is a tool
		// call and is hidden at quiet like one. A failure shows everywhere.
		if level == levelQuiet && rec.By != "human" && rec.Error == "" {
			return paneLine{}, false
		}
		return skillLine(rec), true
	case recConversationReset:
		// Every level, quiet included (task 124.20 decision 4). Quiet shows
		// an acknowledgement of what the *human* did, as it shows a skill
		// they invoked and a question they answered (task 124 decision 37),
		// and `/clear` is a human act — quiet being the level most likely to
		// leave a reader believing the history on screen is the history the
		// agent has.
		return conversationResetLine(), true
	case "agent.result":
		// The only arm that decides for itself whether it has a line: quiet
		// suppresses the success outcome and keeps the other two forms, so
		// the answer is not "always" (see renderResult).
		return renderResult(rec, sawOutput, level)
	case "command.output", "vincent.output":
		style := lipgloss.NewStyle()
		if rec.Stream == "stderr" {
			style = styleStderr
		}
		if rec.Phase == "check" {
			return paneLine{
				gutter: gutterCheck, gutterStyle: styleDim, contPrefix: gutterCheckCont,
				segs: []segment{{text: rec.Text, style: style}},
			}, true
		}
		// A command's output sits behind a margin bar (task 168.4), so what
		// the command printed cannot be mistaken for vincent's own lines.
		bar := styleDim
		if rec.Stream == "stderr" {
			bar = styleBad
		}
		return paneLine{
			gutter: gutterOutput, gutterStyle: bar, contPrefix: gutterOutput,
			segs: []segment{{text: rec.Text, style: style}},
		}, true
	case "vincent.command_started":
		// A step's script is often several lines; below verbose it is its
		// first line and a count of the rest (task 168.4). The whole script
		// is the Step details tab's, where it can be read as written.
		cmd := strings.TrimRight(fieldOf(rec.Raw, "command"), "\n")
		if first, rest, ok := strings.Cut(cmd, "\n"); ok && level != levelVerbose {
			n := strings.Count(rest, "\n") + 1
			return paneLine{gutter: "$ ", gutterStyle: styleWarn, segs: []segment{
				{text: first, style: lipgloss.NewStyle()},
				{text: scriptMore(n, expandKey), style: styleDim},
			}}, true
		}
		return paneLine{gutter: "$ ", gutterStyle: styleWarn, segs: []segment{{text: cmd, style: lipgloss.NewStyle()}}}, true
	case "vincent.step_started", "vincent.step_finished":
		// The feed's divider and end line say these (task 168.4); a row
		// each of `· step_started` said nothing a reader could use.
		return paneLine{}, false
	case "vincent.input_request":
		return marked("? ", firstNonEmpty(rec.Summary, rec.Kind, "input requested"), styleAsk), true
	case "vincent.input_response":
		return marked("✓ ", "answered", styleAsk), true
	case "vincent.input_timeout", "vincent.input_protocol_error", "vincent.error":
		return marked("✗ ",
			firstNonEmpty(rec.Message, fieldOf(rec.Raw, "error"), rec.Type), styleBad), true
	default:
		if strings.HasPrefix(rec.Type, "vincent.") {
			return marked("· ", strings.TrimPrefix(rec.Type, "vincent."), styleDim), true
		}
		return paneLine{}, false
	}
}
