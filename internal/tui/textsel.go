package tui

import (
	"slices"
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Drag selection (task 173, §15 Mouse), shared by the chat's conversation and
// the task workspace's output pane.
//
// A terminal's own selection takes whole rows of the screen, so highlighting
// a message took the panes beside it along. This one belongs to the pane: it
// starts inside it, is clamped to it, and copies what the lines say rather
// than the cells they were drawn in (linesel.go) — on release, which is when
// the text is known and needs no second key.
//
// While the button is down the pane is not rebuilt (dragging): its lines are
// what the selection's two ends name, and an agent that keeps talking would
// otherwise move them under the pointer. What arrived is drawn on release.

const (
	// selClickGap is how close together two presses on one cell are a
	// double click.
	selClickGap = 400 * time.Millisecond
	// selScrollTick is how often a drag held past the pane's edge scrolls.
	selScrollTick = 60 * time.Millisecond
)

var selStyle = lipgloss.NewStyle().Reverse(true)

// selScrollMsg is one scroll of a drag held past the pane's edge. It names
// the selection it belongs to, since every view is handed it.
type selScrollMsg struct{ sel *textSel }

// selPoint is a cell of the pane's content: a built line and a column in it.
type selPoint struct{ line, col int }

func (p selPoint) before(q selPoint) bool {
	return p.line < q.line || p.line == q.line && p.col < q.col
}

// selPane is the pane a selection is over: its built lines, their
// provenance, and the window on them.
type selPane struct {
	lines   []string
	anchors []lineAnchor
	vp      *viewport.Model
}

// textSel is one pane's selection.
type textSel struct {
	// dragging is the button being down, and moved whether the pointer has
	// left the cell it went down on: until it has, this is a click.
	dragging, moved bool
	// from and to are both inside the selection, in the order they were
	// made; shown is whether there is one to draw.
	from, to selPoint
	shown    bool
	// row and col are where the pointer last was, relative to the pane; row
	// runs past its edges, which is what scrolls.
	row, col int
	ticking  bool
	// clicks counts presses on one cell in quick succession, the last at
	// pressed.
	clicks  int
	pressed time.Time
	// drawn is the selected lines as they were, which a rebuild must still
	// find in place for the highlight to stay.
	drawn []string
}

// clear drops the selection, as a key or a press elsewhere does.
func (s *textSel) clear() {
	s.dragging, s.moved, s.shown, s.ticking, s.drawn = false, false, false, false, nil
}

// point is the content cell under a pane-relative position, clamped into the
// content.
func (p selPane) point(row, col int) selPoint {
	row = min(max(row, 0), max(p.vp.Height()-1, 0))
	line := p.vp.YOffset() + row
	if last := len(p.lines) - 1; line > last {
		// Below the last line is its end.
		return selPoint{line: max(last, 0), col: max(p.vp.Width(), 0)}
	}
	return selPoint{line: line, col: min(max(col, 0), max(p.vp.Width(), 0))}
}

// span is the selectable cells of a line.
func (p selPane) span(line int) (from, to int) {
	if line < 0 || line >= len(p.lines) {
		return 0, 0
	}
	sel := anchorAt(p.anchors, line).sel
	if sel.kind == 0 {
		// A line drawn around the records — a turn's heading, its failure —
		// carries no mark, and is text all the same.
		_, sel = unmarkLine(p.lines[line])
	}
	if sel.kind == lineChrome || sel.kind == lineCodeHead {
		return 0, 0
	}
	to = cols(p.lines[line])
	if sel.to >= 0 {
		to = min(to, sel.to)
	}
	return min(sel.from, to), to
}

// press starts a selection at a pane-relative position. A second and a third
// press on the same cell take its word and its line; toggles says the line is
// one a click acts on, where a second click is only that again.
func (s *textSel) press(p selPane, row, col int, now time.Time, toggles bool) {
	again := s.clicks > 0 && s.clicks < 3 && s.row == row && s.col == col && now.Sub(s.pressed) <= selClickGap && !toggles
	n := 1
	if again {
		n = s.clicks + 1
	}
	s.clear()
	s.clicks, s.pressed, s.row, s.col = n, now, row, col
	s.dragging = true
	at := p.point(row, col)
	s.from, s.to = at, at
	switch n {
	case 2:
		s.from, s.to, s.shown = p.wordAt(at)
	case 3:
		s.from, s.to, s.shown = p.lineAt(at)
	}
}

// motion follows the pointer, and returns the scroll to arm when it is held
// past the pane's edge.
func (s *textSel) motion(p selPane, row, col int) tea.Cmd {
	if !s.dragging || s.clicks > 1 || row == s.row && col == s.col {
		return nil
	}
	s.row, s.col = row, col
	s.moved, s.shown = true, true
	s.clicks = 0
	s.to = p.point(row, col)
	if s.ticking || !s.outside(p) {
		return nil
	}
	s.ticking = true
	return s.tick()
}

func (s *textSel) outside(p selPane) bool { return s.row < 0 || s.row >= p.vp.Height() }

func (s *textSel) tick() tea.Cmd {
	return tea.Tick(selScrollTick, func(time.Time) tea.Msg { return selScrollMsg{sel: s} })
}

// scroll is one tick of a drag past the edge: further out scrolls faster. It
// returns the next tick, or nil once the pointer is back or the button up.
func (s *textSel) scroll(p selPane) tea.Cmd {
	if !s.dragging || !s.ticking || !s.outside(p) {
		s.ticking = false
		return nil
	}
	if s.row < 0 {
		p.vp.ScrollUp(min(1-s.row/2, 5))
	} else {
		p.vp.ScrollDown(min(1+(s.row-p.vp.Height())/2, 5))
	}
	s.to = p.point(s.row, s.col)
	return s.tick()
}

// release ends the drag. click reports a press that never moved, for the
// pane to act on; otherwise text is what was selected, "" for nothing.
func (s *textSel) release(p selPane) (text string, click bool) {
	if !s.dragging {
		return "", false
	}
	s.dragging, s.ticking = false, false
	if !s.moved && s.clicks == 1 {
		return "", true
	}
	if !s.shown {
		return "", false
	}
	text = p.text(s.from, s.to)
	if text == "" {
		s.clear()
		return "", false
	}
	from, to := s.ordered()
	s.drawn = slices.Clone(p.lines[from.line:min(to.line+1, len(p.lines))])
	return text, false
}

// rebuilt is told the pane's new lines: a highlight whose lines have moved or
// changed names text that is no longer there, and goes. What it copied stays
// copied.
func (s *textSel) rebuilt(lines []string) {
	if !s.shown || s.dragging {
		return
	}
	from, _ := s.ordered()
	if end := from.line + len(s.drawn); end > len(lines) || !slices.Equal(lines[from.line:end], s.drawn) {
		s.clear()
	}
}

func (s *textSel) ordered() (from, to selPoint) {
	if s.to.before(s.from) {
		return s.to, s.from
	}
	return s.from, s.to
}

// cells is the part of a line between two ordered points that is selected.
func (p selPane) cells(line int, from, to selPoint) (a, b int) {
	a, b = p.span(line)
	if line == from.line {
		a = max(a, from.col)
	}
	if line == to.line {
		b = min(b, to.col+1)
	}
	return a, b
}

// render draws the selection over the pane's view. It runs over the window
// the viewport returned rather than its content, so a drag re-sets nothing.
func (s *textSel) render(p selPane, view string) string {
	if !s.shown {
		return view
	}
	from, to := s.ordered()
	rows := strings.Split(view, "\n")
	for i := range rows {
		line := p.vp.YOffset() + i
		if line < from.line || line > to.line || line >= len(p.lines) {
			continue
		}
		if a, b := p.cells(line, from, to); a < b {
			rows[i] = lipgloss.StyleRanges(rows[i], lipgloss.NewRange(a, b, selStyle))
		}
	}
	return strings.Join(rows, "\n")
}

// text is what the cells between two points say: the pane's gutters left out
// and the lines it wrapped made whole again.
func (p selPane) text(from, to selPoint) string {
	if to.before(from) {
		from, to = to, from
	}
	var b strings.Builder
	begun := false
	for line := from.line; line <= to.line && line < len(p.lines); line++ {
		kind := anchorAt(p.anchors, line).sel.kind
		if kind == lineChrome || kind == lineCodeHead {
			continue
		}
		x0, x1 := p.cells(line, from, to)
		part := ""
		if x0 < x1 {
			part = ansi.Strip(ansi.Cut(p.lines[line], x0, x1))
		}
		if begun {
			switch kind {
			case lineSpaced:
				b.WriteByte(' ')
			case lineTight:
			default:
				b.WriteByte('\n')
			}
		}
		begun = true
		b.WriteString(part)
	}
	// The cells a line was padded to are not its text.
	out := strings.Split(b.String(), "\n")
	for i := range out {
		out[i] = strings.TrimRight(out[i], " ")
	}
	text := strings.Trim(strings.Join(out, "\n"), "\n")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}

// logical is the drawn lines one source line was wrapped into.
func (p selPane) logical(line int) (first, last int) {
	wraps := func(i int) bool {
		k := anchorAt(p.anchors, i).sel.kind
		return k == lineSpaced || k == lineTight
	}
	first, last = line, line
	for first > 0 && wraps(first) {
		first--
	}
	for last+1 < len(p.lines) && wraps(last+1) {
		last++
	}
	return first, last
}

// lineAt is the whole source line a cell is on.
func (p selPane) lineAt(at selPoint) (from, to selPoint, ok bool) {
	first, last := p.logical(at.line)
	a, _ := p.span(first)
	_, b := p.span(last)
	from, to = selPoint{line: first, col: a}, selPoint{line: last, col: max(b-1, 0)}
	return from, to, p.text(from, to) != ""
}

// wordTrim are the marks around a word that are not part of it.
const (
	wordTrimLeft  = "([{<\"'`“‘"
	wordTrimRight = ">\"'`”’,.;:!?…"
)

// wordAt is the word, path or URL a cell is on: the run between spaces,
// without the quotes and punctuation around it, followed across a line the
// pane cut mid-word.
func (p selPane) wordAt(at selPoint) (from, to selPoint, ok bool) {
	type cell struct {
		at selPoint
		w  int
		r  rune
	}
	var run []cell
	hit := -1
	first, last := p.logical(at.line)
	for line := first; line <= last; line++ {
		if line > first && anchorAt(p.anchors, line).sel.kind == lineSpaced {
			run = append(run, cell{at: selPoint{line: -1}, r: ' '})
		}
		a, b := p.span(line)
		x := a
		for _, r := range ansi.Strip(ansi.Cut(p.lines[line], a, b)) {
			w := ansi.StringWidth(string(r))
			if line == at.line && at.col >= x && at.col < x+w {
				hit = len(run)
			}
			run = append(run, cell{at: selPoint{line: line, col: x}, w: w, r: r})
			x += w
		}
	}
	if hit < 0 || unicode.IsSpace(run[hit].r) {
		return at, at, false
	}
	i, j := hit, hit
	for i > 0 && !unicode.IsSpace(run[i-1].r) {
		i--
	}
	for j+1 < len(run) && !unicode.IsSpace(run[j+1].r) {
		j++
	}
	a, b := i, j
	for a < b && strings.ContainsRune(wordTrimLeft, run[a].r) {
		a++
	}
	// A closing bracket stays when the word opened it: foo(), a[0].
	closes := func(at int) bool {
		open, ok := map[rune]rune{')': '(', ']': '[', '}': '{'}[run[at].r]
		if !ok {
			return false
		}
		depth := 0
		for _, c := range run[a : at+1] {
			switch c.r {
			case open:
				depth++
			case run[at].r:
				depth--
			}
		}
		return depth < 0
	}
	for b > a && (strings.ContainsRune(wordTrimRight, run[b].r) || closes(b)) {
		b--
	}
	if hit < a || hit > b {
		a, b = i, j // the punctuation itself was clicked
	}
	end := run[b].at
	end.col += max(run[b].w-1, 0)
	return run[a].at, end, true
}
