package tui

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

// The §15 footer: one line, never wraps. Left to right: the focused
// surface's keys — as many as the width holds, in registry priority order —
// then the selected task's available_actions, then `+N`: how many of this
// surface's palette-reachable keys the line is not showing. Pinned right and
// never truncated: `: commands  ? help  q quit`, or `ctrl+p commands  f1 help
// ctrl+c quit` while a text field has the keyboard and the other three would
// be typed into it (task 114 decision 4). Hint overflow truncates from the
// left with `…`: the pinned segment is the escape hatch that makes every
// other key optional, so a narrow terminal dropping it would fail exactly
// when the human is most lost.
//
// A confirmation or a status — `cancel #42? … (y/n)`, a failed retry — is
// the exception (task 135.10 decision 2; the status is the TUI's one status
// line since #1164, msgline.go): it leads the line and is cut from
// the right, since its start is what it says, and the hints follow it while
// there is room, dropped into `+N` when there is not. The line stays one row.
//
// The five-key cap the phase 3 refactor and the PR R / T3.12 decisions fixed
// here is superseded by task 094 (spec §15, amended 2026-09-10; decision
// record row 32). What those decisions were protecting — one line that never
// wraps and never truncates the pinned escape hatch — is unchanged. Five was
// the mechanism, and it was wrong at both 80 and 200 columns.

// footerHit is one clickable span: clicking it fires the key it shows
// (§15 Mouse) — the palette's one-execution-path rule again. global marks a
// span standing for one of the root's own keys, which a click fires past the
// input-capture gate (task 114 decision 3).
type footerHit struct {
	x0, x1 int
	key    string
	global bool
}

// footerSeg is one composed segment; key is empty for unclickable text
// (statuses).
type footerSeg struct {
	text string
	key  string
	// counts marks a segment standing for something `+N` would otherwise
	// report as hidden — a registry row the palette lists, or a task action.
	// Losing one to the `…` puts it back into the count (task 094).
	counts bool
	// global marks a segment firing one of the root's own keys: the pinned
	// part, `!`, `r retry` and `+N`'s palette.
	global bool
	// droppable marks a segment that gives its place up to the task actions
	// ordered before it when the line cannot hold them all
	// (footerAdmitActions): the actions themselves, `T` and `!`. Losing a
	// counted one puts it into `+N`, the way the `…` does.
	droppable bool
}

// renderFooter composes the line; buildFooter additionally reports the
// clickable spans. bar is the shell's action bar (nil on a takeover); a
// pending confirmation replaces the left segments outright — it owns the
// keyboard, so nothing else is actionable anyway. attention is the
// needs-a-human count behind the `!` hint, shown only when non-zero; retry
// adds the reconnect hint while the daemon is unreachable. textField reports
// that the active surface is capturing text, which picks the pinned part.
func renderFooter(width int, panelRows []binding, bar *actionBar, target taskActions, attention int, retry bool) string {
	line, _ := buildFooter(width, panelRows, bar, target, attentionTally{here: attention}, retry, false)
	return line
}

// attentionTally is the live listing's needs-a-human count split at the
// selected project (task 132.14): here is the board header's clause,
// elsewhere the app header's badge, and total the footer's `!` hint.
type attentionTally struct {
	here      int
	elsewhere int
}

// total is everything `!` will visit (task 132 decision 53).
func (t attentionTally) total() int { return t.here + t.elsewhere }

func buildFooter(width int, panelRows []binding, bar *actionBar, target taskActions, attention attentionTally, retry, textField bool) (string, []footerHit) {
	status := ""
	if bar != nil {
		status = bar.status().shown()
	}
	return buildFooterStatus(width, panelRows, bar, target, attention, retry, textField, status)
}

// buildFooterStatus is buildFooter with the status line given rather than
// read from the bar: the root passes its own (#1164), which every screen
// shows, bar or no bar. status is styled already; "" shows none.
func buildFooterStatus(width int, panelRows []binding, bar *actionBar, target taskActions, attention attentionTally, retry, textField bool, status string) (string, []footerHit) {
	pinnedSegs := footerPinnedSegs(textField)
	var pinned strings.Builder
	for _, s := range pinnedSegs {
		pinned.WriteString(s.text)
	}
	pw := ansi.StringWidth(pinned.String())

	// The pending y/n owns the keyboard and the left of the line: nothing
	// else is actionable, so nothing else — `+N` included — is advertised.
	capturing := bar != nil && bar.capturing()
	var hints, rest []footerSeg
	if capturing {
		rest = []footerSeg{{text: strings.TrimPrefix(bar.render(target), " ")}}
	} else {
		hints = footerHintSegs(panelRows)
		rest = footerRestSegs(bar, target, attention, retry, textField, status)
	}

	if width > 0 {
		hints = footerMainHints(hints)
	}
	if width <= 0 {
		// No width to budget against and nothing to truncate, so nothing is
		// hidden by a layout that was never laid out: every hint, no `+N`.
		line, _ := composeFooter(append(hints, rest...))
		return line + "  " + pinned.String(), nil
	}
	avail := width - pw - 2
	if avail <= 0 {
		// Below any §15 floor: the pinned segment alone, never truncated.
		return " " + pinned.String(), pinnedHits(1, pinnedSegs)
	}

	// A confirmation or a status leads the line and is cut from the right
	// (task 135.10 decision 2): its start is the question or the error, and
	// the left cut hints take would remove exactly that.
	if capturing {
		return footerLead(rest[0].text, avail, width, pinned.String(), pinnedSegs)
	}
	lead := ""
	if n := len(rest); n > 0 && status != "" && rest[n-1].key == "" && !rest[n-1].counts {
		lead, rest = rest[n-1].text, rest[:n-1]
	}
	leadW := 0
	if lead != "" {
		_, sepW := footerSep()
		lead = ansi.Truncate(lead, avail-1, "…")
		leadW = ansi.StringWidth(lead) + sepW
		if avail-leadW < footerLeadFloor {
			// No room left for a hint worth reading: the status alone.
			return footerLead(lead, avail, width, pinned.String(), pinnedSegs)
		}
		avail -= leadW
	}

	// What `+N` counts against: this surface's palette-reachable rows, plus
	// the task actions on the line — each of those is one more thing the
	// palette can reach that the `…` may take away. A confirmation counts
	// nothing: it replaced the left side, and nothing else is actionable.
	countable, pool := 0, 0
	if !capturing {
		countable = footerCountable(panelRows)
		pool = countable
		for _, s := range rest {
			if s.counts {
				pool++
			}
		}
		rest = footerAdmitActions(rest, countable, avail)
	}

	k := footerAdmit(hints, rest, countable, avail)
	segs := make([]footerSeg, 0, k+len(rest)+1)
	segs = append(segs, hints[:k]...)
	segs = append(segs, rest...)
	shown := 0
	for _, s := range segs {
		if s.counts {
			shown++
		}
	}

	// `+N` is composed against the count it reports, and that count grows
	// with whatever the `…` removed — which depends on the `+N`'s own width.
	// It is 0, 2 or 3 cells, and a pass can only widen it, so the two settle
	// within three passes; the loop is bounded rather than trusted.
	var (
		line string
		hits []footerHit
	)
	n := pool - shown
	for range 4 {
		l, h, lost := footerFit(segs, n, avail)
		line, hits = l, h
		if pool-shown+lost == n {
			break
		}
		n = pool - shown + lost
	}

	if lead != "" && strings.TrimSpace(ansi.Strip(line)) == "" {
		// Nothing was admitted after the status: a separator there would
		// lead to nothing (review F3).
		return footerLead(lead, avail+leadW, width, pinned.String(), pinnedSegs)
	}
	if lead != "" {
		sep, _ := footerSep()
		line = " " + lead + sep + strings.TrimPrefix(line, " ")
		for i := range hits {
			hits[i].x0 += leadW
			hits[i].x1 += leadW
		}
	}
	lw := ansi.StringWidth(line)
	pad := max(width-lw-pw, 2)
	hits = append(hits, pinnedHits(lw+pad, pinnedSegs)...)
	return line + strings.Repeat(" ", pad) + pinned.String(), hits
}

// footerMainKeys is how many of a surface's palette-reachable keys the status
// bar offers (task 150 decision 11, reversing task 094's width-only contest):
// the main ones, however wide the terminal. The rest are one `+N` away.
const footerMainKeys = 6

// footerMainHints keeps the first footerMainKeys counted hints. A hint the
// palette cannot reach — a popup's or a form's own keys — is never held back,
// because nothing else on screen would name it.
func footerMainHints(hints []footerSeg) []footerSeg {
	out := make([]footerSeg, 0, len(hints))
	n := 0
	for _, h := range hints {
		if h.counts {
			if n == footerMainKeys {
				continue
			}
			n++
		}
		out = append(out, h)
	}
	return out
}

// footerLeadRoom is how many cells buildFooterStatus gives a leading status
// at width before it cuts it with "…" — the budget the root measures a
// result against when it decides on a row of its own (#1207).
func footerLeadRoom(width int, textField bool) int {
	pw := 0
	for _, s := range footerPinnedSegs(textField) {
		pw += ansi.StringWidth(s.text)
	}
	return width - pw - 2 - 1
}

// footerLeadFloor is the fewest cells left beside a leading status that are
// worth giving to hints; under it the status has the left of the line alone.
const footerLeadFloor = 8

// footerLead is a footer whose left side is lead alone, cut from the right
// with "…" to avail, beside the pinned segment.
func footerLead(lead string, avail, width int, pinned string, pinnedSegs []footerSeg) (string, []footerHit) {
	line := " " + ansi.Truncate(lead, avail-1, "…")
	lw := ansi.StringWidth(line)
	pad := max(width-lw-ansi.StringWidth(pinned), 2)
	return line + strings.Repeat(" ", pad) + pinned, pinnedHits(lw+pad, pinnedSegs)
}

// prompter is a view that can hold a single-key question — a delete or an
// archive confirmation — which owns the keyboard until it is answered. While
// one is up, promptKeys names its answers and the footer shows those and
// nothing else, the way the action bar's own y/n does (#790).
type prompter interface {
	promptKeys() promptAnswers
}

// promptAnswers is a question's answers as key/label pairs; empty means no
// question is up.
type promptAnswers []string

// promptHint is the answers to a question, given as key/label pairs.
func promptHint(pairs ...string) promptAnswers { return pairs }

// segs renders each answer the way the footer renders a binding, as a
// segment of its own carrying its key, so clicking one answers the question
// the way pressing it does (§15: a footer hint fires its key; review F13).
func (a promptAnswers) segs() []footerSeg {
	out := make([]footerSeg, 0, len(a)/2)
	for i := 0; i+1 < len(a); i += 2 {
		out = append(out, footerSeg{text: styleKey.Render(keyText(a[i])) + " " + a[i+1], key: a[i]})
	}
	return out
}

// buildPromptFooter is buildFooter for a view's pending question: its answer
// keys on the left, the pinned globals on the right, and nothing else — no
// panel hints and no `+N`, because nothing else is actionable.
//
// The palette is not pinned: it is the one global that navigates, and it
// stands down while a question is up (review F3) — offering it, clickable,
// beside the answers would leave the question armed behind another view.
func buildPromptFooter(width int, keys promptAnswers, textField bool) (string, []footerHit) {
	pinnedSegs := footerPinnedSegs(textField)[:0:0]
	for _, s := range footerPinnedSegs(textField) {
		if s.key != opKey(keymap.Palette) && s.key != opKey(keymap.PaletteAlt) {
			pinnedSegs = append(pinnedSegs, s)
		}
	}
	var pinned strings.Builder
	for _, s := range pinnedSegs {
		pinned.WriteString(s.text)
	}
	pw := ansi.StringWidth(pinned.String())
	segs := keys.segs()
	if width <= 0 {
		line, _ := composeFooter(segs)
		return line + "  " + pinned.String(), nil
	}
	avail := width - pw - 2
	if avail <= 0 {
		return " " + pinned.String(), pinnedHits(1, pinnedSegs)
	}
	line, hits, _ := footerFit(segs, 0, avail)
	lw := ansi.StringWidth(line)
	pad := max(width-lw-pw, 2)
	hits = append(hits, pinnedHits(lw+pad, pinnedSegs)...)
	return line + strings.Repeat(" ", pad) + pinned.String(), hits
}

// buildPopupFooter is the footer under a root popup (#1180): the popup's
// hinted registry rows on the left and ctrl+c quit on the right, the one
// root key a popup lets through. The palette, help and `q` are not pinned —
// each would be typed into the popup's query or swallowed. No `+N`: the
// palette lists none of a popup's keys. The line carries no click targets,
// since a click on the footer reaches nothing while a popup is open.
func buildPopupFooter(width int, rows []binding) string {
	var quit []footerSeg
	for _, s := range footerPinnedSegs(true) {
		if s.key == "ctrl+c" {
			quit = append(quit, s)
		}
	}
	pinned := ""
	for _, s := range quit {
		pinned += s.text
	}
	segs := footerHintSegs(rows)
	if width <= 0 {
		line, _ := composeFooter(segs)
		return line + "  " + pinned
	}
	pw := ansi.StringWidth(pinned)
	avail := width - pw - 2
	if avail <= 0 {
		return " " + pinned
	}
	line, _, _ := footerFit(segs, 0, avail)
	pad := max(width-ansi.StringWidth(line)-pw, 2)
	return line + strings.Repeat(" ", pad) + pinned
}

// footerSep joins two segments. Its width is the per-gap cost every budget
// here has to pay for.
func footerSep() (string, int) {
	const sep = "  "
	return sep, ansi.StringWidth(sep)
}

// composeFooter joins the segments into the left side of the line and
// reports the column each one starts at.
func composeFooter(segs []footerSeg) (string, []int) {
	sep, sepW := footerSep()
	var sb strings.Builder
	sb.WriteString(" ")
	x := 1
	at := make([]int, len(segs))
	for i, s := range segs {
		if i > 0 {
			sb.WriteString(sep)
			x += sepW
		}
		at[i] = x
		sb.WriteString(s.text)
		x += ansi.StringWidth(s.text)
	}
	return sb.String(), at
}

// footerFit composes segs with a `+N` for n, truncates from the left to
// avail, and reports the surviving spans plus how many counting segments the
// `…` removed. A span whose start was cut cannot be clicked — the text that
// remains of it is a fragment, and clicking a fragment would fire a key the
// reader cannot see.
func footerFit(segs []footerSeg, n, avail int) (string, []footerHit, int) {
	all := segs
	if n > 0 {
		all = make([]footerSeg, 0, len(segs)+1)
		all = append(all, segs...)
		all = append(all, footerMoreSeg(n))
	}
	line, at := composeFooter(all)
	shift := 0
	if lw := ansi.StringWidth(line); lw > avail {
		cut := lw - avail + 1
		line = "…" + ansi.TruncateLeft(line, cut, "")
		shift = cut - 1
	}
	hits := make([]footerHit, 0, len(all)+3)
	lost := 0
	for i, s := range all {
		x0 := at[i] - shift
		if x0 < 1 {
			if s.counts {
				lost++
			}
			continue
		}
		if s.key != "" {
			hits = append(hits, footerHit{x0: x0, x1: x0 + ansi.StringWidth(s.text), key: s.key, global: s.global})
		}
	}
	return line, hits, lost
}

// footerAdmit is §15's width contest (task 094 decision 1): the largest
// prefix of the priority-ordered hint segments whose whole composed line —
// the hints, everything that follows them, and a `+N` sized for the count
// that admission implies — still fits in avail. Every candidate is measured
// against its own N, so there is no "admitted because +9 shrank to +8" state
// left to detect afterwards. It is a prefix rather than a best fit because
// priority means priority: a wide row is never skipped to squeeze in a
// narrow one behind it. A context declares at most a dozen rows, so the
// sweep costs nothing.
//
// The segments that follow the hints are measured first and come out of the
// budget (decision 2). The line truncates from the left, so hints are what it
// loses first; admitting them against the whole width would let the actions,
// `!`, `r retry` and the status push the just-admitted hints straight back
// off the line.
func footerAdmit(hints, rest []footerSeg, countable, avail int) int {
	_, sepW := footerSep()
	restW := 0
	for _, s := range rest {
		restW += ansi.StringWidth(s.text)
	}
	best, sum, shown := 0, 0, 0
	for k := 0; k <= len(hints); k++ {
		if k > 0 {
			sum += ansi.StringWidth(hints[k-1].text)
			if hints[k-1].counts {
				shown++
			}
		}
		total, count := 1+sum+restW, k+len(rest)
		if n := countable - shown; n > 0 {
			total += ansi.StringWidth(footerMoreSeg(n).text)
			count++
		}
		if count > 1 {
			total += sepW * (count - 1)
		}
		if total <= avail {
			best = k
		}
	}
	return best
}

// footerMoreSeg is the `+N`: how many of this surface's keys the line is not
// showing. It is a normal segment keyed `:` — clicking it opens the palette
// those keys live in, which is the one-execution-path rule every other span
// follows, and the truncation shift gives it "a cut span cannot be clicked"
// for free. The palette is deliberately the target rather than a second
// menu: paletteEntries already lists exactly these rows from the same
// registry, and a second surface would be a second thing to keep in sync.
func footerMoreSeg(n int) footerSeg {
	return footerSeg{text: styleDim.Render(fmt.Sprintf("+%d", n)), key: opKey(keymap.Palette), global: true}
}

// footerCountable is what `+N` counts against (task 094 decision 3): the rows
// of this surface that the palette lists. Global rows are never in it — the
// pinned `: commands  ? help  q quit` is what stands for those, and counting
// them would put `N` around 14 on every board and never at zero. Neither are
// the alias rows another row's hint already advertises, or a grouped board
// would carry a permanent `+2` for `right` and `O` with nothing actually
// hidden. The rows arrive already filtered by withoutGitHub and
// shell.liveBindings, so a key that does nothing right now is neither shown
// nor counted (task 054 decision 5).
func footerCountable(rows []binding) int {
	n := 0
	for _, b := range rows {
		if (!b.noPalette || b.echo) && !b.aliased {
			n++
		}
	}
	return n
}

// padBetween pins right to the right edge of width, left where it is, and at
// least two spaces between them. It never truncates: callers that can
// overflow (the contextual footer) trim their left side first.
func padBetween(left, right string, width int) string {
	pad := 2
	if width > 0 {
		pad = max(width-ansi.StringWidth(left)-ansi.StringWidth(right), 2)
	}
	return left + strings.Repeat(" ", pad) + right
}

// footerPinnedSegs is the escape hatch, named in the keys that work on the
// surface in front of the human (task 114 decision 4). While a text field has
// the keyboard `:`, `?` and `q` are characters it would take, so the pinned
// part names the three keys the root hoists above the capture gate instead: a
// footer that advertises a key a chat types into the draft is teaching the
// wrong thing on exactly the surface where help was hardest to find.
func footerPinnedSegs(textField bool) []footerSeg {
	palette, help, quit := opKey(keymap.Palette), opKey(keymap.Help), opKey(keymap.Quit)
	if textField {
		palette, help, quit = opKey(keymap.PaletteAlt), opKey(keymap.HelpAlt), "ctrl+c"
	}
	segs := []footerSeg{
		{text: styleKey.Render(keyText(palette)) + styleDim.Render(" commands  "), key: palette, global: true},
		{text: styleKey.Render(keyText(help)) + styleDim.Render(" help  "), key: help, global: true},
		{text: styleKey.Render(keyText(quit)) + styleDim.Render(" quit"), key: quit, global: true},
	}
	// An operation a lenient load left unbound (task 128) has no key to pin.
	out := segs[:0]
	for _, s := range segs {
		if s.key != "" {
			out = append(out, s)
		}
	}
	return out
}

func pinnedHits(x int, segs []footerSeg) []footerHit {
	out := make([]footerHit, 0, len(segs))
	for _, s := range segs {
		w := ansi.StringWidth(s.text)
		out = append(out, footerHit{x0: x, x1: x + w, key: s.key, global: s.global})
		x += w
	}
	return out
}

// footerActionOps is the footer's reading of a task's §6 actions (issue
// #595): the action bar's actionOps plus the two whose keys open a form rather
// than post — `E` edit+retry and `R` repair — which the action bar cannot
// dispatch and so never listed, leaving a blocked task's footer without the
// two recovery keys it exists to offer. A row with a label is one of those:
// it names itself rather than its action (E is gated on retry), and it is
// withheld under a bulk selection, because both forms are written for one
// task. The order is admission order when the line is short: the recovery
// keys come ahead of skip, cancel and archive.
var footerActionOps = []struct {
	action string
	op     keymap.Op
	label  string
}{
	{apiclient.ActionPause, keymap.Pause, ""},
	{apiclient.ActionResume, keymap.Pause, ""},
	{apiclient.ActionApprove, keymap.Approve, ""},
	{apiclient.ActionReject, keymap.Reject, ""},
	{apiclient.ActionRetry, keymap.Retry, ""},
	{apiclient.ActionRetry, keymap.EditRetry, "edit+retry"},
	{apiclient.ActionRepair, keymap.Repair, "repair"},
	{apiclient.ActionSkip, keymap.Skip, ""},
	{apiclient.ActionCancel, keymap.Cancel, ""},
	// A finished task's next step (#1068): F opens the follow-up form, so it
	// is a labelled row, withheld under a selection like E and R.
	{apiclient.ActionFollowUp, keymap.FollowUp, "follow up"},
	{apiclient.ActionArchive, keymap.Archive, ""},
}

// footerStateLead is which of a task's actions lead its footer segments in
// each state (#1152): the ones that move a task in that state on — the
// answer it waits on, the verdict at a gate, the recovery keys of a blocked
// task, a finished task's next step. The rest follow in footerActionOps'
// §6 order. Lead is position, and position is what the width keeps:
// footerAdmitActions gives places up from the end, so a narrow line sheds
// the other actions first. It reorders the task's own segments only; the
// surface's hints keep their registry priority (task 094: priority means
// priority), and they are budgeted after these anyway.
var footerStateLead = map[string][]string{
	stateAwaitingInput: {apiclient.ActionAnswer},
	stateAwaitingGate:  {apiclient.ActionApprove, apiclient.ActionReject},
	stateBlocked:       {apiclient.ActionRetry, apiclient.ActionRepair},
	stateDone:          {apiclient.ActionFollowUp, apiclient.ActionArchive},
	stateAborted:       {apiclient.ActionFollowUp, apiclient.ActionArchive},
	statePaused:        {apiclient.ActionResume},
}

// footerAnswerKey is the key the footer's answer segment names, or "" when
// there is none: the workspace's enter, or — where the answer is a screen
// away — the board's open key (#1152). Never under a bulk selection: a
// question belongs to one task.
func footerAnswerKey(t taskActions) string {
	if t.bulk() || !t.has(apiclient.ActionAnswer) {
		return ""
	}
	if t.answerOpens {
		return opKey(keymap.OpenRow)
	}
	return answerBinding.key
}

// footerTaskActionSegs is the task's §6 action segments, its state's lead
// first (footerStateLead) and the rest in footerActionOps order.
func footerTaskActionSegs(target taskActions) []footerSeg {
	type staged struct {
		action string
		seg    footerSeg
	}
	var all []staged
	if key := footerAnswerKey(target); key != "" {
		label := "answer"
		if target.answerOpens {
			label = "open to answer"
		}
		// Never droppable: it is the one way on for a task waiting on a
		// question, and a short line sheds the other actions instead.
		all = append(all, staged{apiclient.ActionAnswer, footerSeg{
			text: styleAsk.Render(keyText(key) + " " + label), key: key, counts: true,
		}})
	}
	for _, o := range footerActionOps {
		if !target.has(o.action) || (o.label != "" && target.bulk()) {
			continue
		}
		if o.op == keymap.EditRetry && !target.editRetry {
			continue // nothing to edit here, or no editor (#1059)
		}
		key := opKey(o.op)
		if key == "" {
			// Unbound on a lenient load (task 128): no key to show.
			continue
		}
		label := o.label
		if label == "" {
			label = actionLabel(target, o.action)
		}
		all = append(all, staged{o.action, footerSeg{
			text: styleKey.Render(keyText(key)) + " " + label, key: key, counts: true, droppable: true,
		}})
	}
	// Under a selection the state is only the cursor row's, and the marked
	// tasks may be in any: §6 order alone.
	lead := footerStateLead[target.state]
	if target.bulk() {
		lead = nil
	}
	rank := func(action string) int {
		if i := slices.Index(lead, action); i >= 0 {
			return i
		}
		return len(lead)
	}
	sort.SliceStable(all, func(i, j int) bool { return rank(all[i].action) < rank(all[j].action) })
	out := make([]footerSeg, len(all))
	for i, s := range all {
		out[i] = s.seg
	}
	return out
}

// footerAdmitActions drops droppable segments from the end — `!` first, then
// `T`, then the task actions in reverse order — until the segments right of
// the hints fit avail with every hint withheld, the widest `+N` the line can
// carry. The line truncates from the left (task 094 decision 2), so without
// this a blocked task's actions would push its first ones, retry and the
// recovery keys, under the `…` and keep archive and the attention count: at 80
// columns a task's own way out outranks the nudge towards another task, which
// `!` still reaches.
func footerAdmitActions(rest []footerSeg, countable, avail int) []footerSeg {
	_, sepW := footerSep()
	out := slices.Clone(rest)
	dropped := 0
	for {
		total, count := 1, len(out)
		for _, s := range out {
			total += ansi.StringWidth(s.text)
		}
		if n := countable + dropped; n > 0 {
			total += ansi.StringWidth(footerMoreSeg(n).text)
			count++
		}
		if count > 1 {
			total += sepW * (count - 1)
		}
		if total <= avail {
			return out
		}
		last := -1
		for i, s := range out {
			if s.droppable {
				last = i
			}
		}
		if last < 0 {
			return out
		}
		if out[last].counts {
			dropped++
		}
		out = slices.Delete(out, last, last+1)
	}
}

// footerRestSegs is everything to the right of the hints: the task's valid
// actions, the answer/attention/retry extras, and the action bar's last
// status.
func footerRestSegs(bar *actionBar, target taskActions, attention attentionTally, retry, textField bool, status string) []footerSeg {
	segs := make([]footerSeg, 0, 8)
	if target.bulk() {
		// The way out of a selection leads it (#1073): esc clears it, and
		// nothing else on the line says the selection is there to clear.
		segs = append(segs, footerSeg{
			text: styleKey.Render("esc") + " " + fmt.Sprintf("clear (%d)", len(target.marked)), key: "esc",
		})
	}
	if bar != nil && (target.id != 0 || target.bulk()) {
		segs = append(segs, footerTaskActionSegs(target)...)
		// `T` has no actionOrder row because it posts to no §6 endpoint that
		// hands back the task, and it is on the line anyway: a locked task
		// offers `c cancel` or nothing, and the chat holding the lock is the
		// one thing that explains why (task 119).
		// `Q` beside it on a stopped task (#1087), and only while no chat
		// holds the task: then the key reopens that chat, which `T` says.
		// Named diagnose, as the card, the question and the keymap name it
		// (#1153): one name everywhere.
		if target.offersDiagnose() && target.openChatID == 0 && opKey(keymap.Diagnose) != "" {
			segs = append(segs, footerSeg{
				text: styleKey.Render(opName(keymap.Diagnose)) + " diagnose", key: opKey(keymap.Diagnose), counts: true, droppable: true,
			})
		}
		if target.offersChat() && opKey(keymap.Chat) != "" {
			label := "chat"
			if target.openChatID != 0 {
				label = fmt.Sprintf("chat #%d", target.openChatID)
			}
			segs = append(segs, footerSeg{
				text: styleKey.Render(opName(keymap.Chat)) + " " + label, key: opKey(keymap.Chat), counts: true, droppable: true,
			})
		}
	}
	// Not while a text field has the keyboard (#1060): `!` is typed there,
	// as footerPinnedSegs already says of the other single-key globals.
	if n := attention.total(); n > 0 && opKey(keymap.NextAttention) != "" && !textField {
		// `!` is a global row, and the pinned segment stands for those: shown
		// here, never counted. The count is every project's and carries no
		// label (task 132 decision 53): `!` crosses projects, and the app
		// header's badge says how much of it is elsewhere.
		segs = append(segs, footerSeg{
			text: styleWarn.Render(fmt.Sprintf("%s next attention (%d)", opName(keymap.NextAttention), n)), key: opKey(keymap.NextAttention), global: true, droppable: true,
		})
	}
	if retry {
		// The reconnect hint has no registry row at all — the only `r` row is
		// the §6 retry action — so the palette cannot reach it and `+N` never
		// speaks for it.
		segs = append(segs, footerSeg{text: styleKey.Render("r") + " retry", key: "r", global: true})
	}
	if status != "" {
		// The status line (#1164). Unclickable text, and nothing the palette
		// can reach: never counted.
		segs = append(segs, footerSeg{text: status})
	}
	return segs
}

// footerHintSegs renders every footer-worthy key of the surface — the rows
// carrying a hint, in priority order. How many of them reach the line is
// footerAdmit's answer, not a constant's.
func footerHintSegs(rows []binding) []footerSeg {
	hinted := make([]binding, 0, len(rows))
	for _, r := range rows {
		if r.hint != "" {
			hinted = append(hinted, r)
		}
	}
	sort.SliceStable(hinted, func(i, j int) bool { return hinted[i].priority < hinted[j].priority })
	out := make([]footerSeg, 0, len(hinted))
	for _, r := range hinted {
		// A hinted row the palette does not list — the popup surfaces — is
		// shown but never counted: `+N` points at a palette that would list
		// none of these keys.
		// An echo row is a global key the palette lists under its own global
		// row, so it counts as one of the surface's main keys (#1073).
		seg := footerSeg{key: r.key, counts: !r.noPalette || r.echo}
		key, rest, ok := strings.Cut(keyText(r.hint), " ")
		if !ok {
			seg.text = styleKey.Render(keyText(r.hint))
		} else {
			seg.text = styleKey.Render(keyText(key)) + " " + styleDim.Render(rest)
		}
		out = append(out, seg)
	}
	return out
}
