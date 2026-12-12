package tui

import (
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// What a rendered line is made of (task 173), for a selection over it.
//
// A drag selects cells of a drawn line, and the text it should copy is not
// those cells: the gutter in front of them is vincent's, and a line the pane
// wrapped is one line of the source. Neither can be read back off the drawn
// line — a hard break and a wrap look the same — so the wrap itself says it,
// at the one place that knows.
//
// It travels in the line, as a zero-width APC string the wrap writes in front
// of it, because a line passes through half a dozen functions that only know
// []string — the Markdown emitters, their memo, the rail, the prompt card's
// box — between being wrapped and being placed. finishLines takes the marks
// out as a pane's lines are put together and stamps each on its line's
// anchor, so no mark reaches the screen, a search or the clipboard. Nothing
// an agent wrote can forge one: sanitizeText drops ESC before any of this.

// lineKind is how a line follows the one above it.
type lineKind byte

const (
	// lineNew starts a line of the source, and is an unmarked line's kind.
	lineNew lineKind = 'n'
	// lineSpaced continues the line above, which was broken at a space.
	lineSpaced lineKind = 's'
	// lineTight continues the line above, which was cut mid-word or mid-cell.
	lineTight lineKind = 't'
	// lineChrome is a line of vincent's own, such as a card's border: it is
	// never selected and copies as nothing.
	lineChrome lineKind = 'x'
	// lineCodeHead is a finished code block's header, which carries its
	// language and its `[copy]` label. It is chrome to a selection.
	lineCodeHead lineKind = 'h'
	// lineCodeFirst is the first line of a finished block that declared no
	// language and so has no header; finishLines draws one above it when the
	// pane labels its blocks, and it is a lineNew after that.
	lineCodeFirst lineKind = 'c'
)

// lineSel is one line's half of a selection: the cells [from, to) hold text
// that came from the source, and kind says how it joins the line above. to is
// -1 for "to the end of the line".
type lineSel struct {
	kind     lineKind
	from, to int
}

const (
	lineMarkOpen  = "\x1b_vincent;"
	lineMarkClose = "\x1b\\"
)

// markLine writes a line's mark in front of it. skip is the cells of the line
// itself that are gutter, and width the cells of text after them, or -1 for
// the rest of the line; whatever is later drawn in front of the mark — a
// rail, a card's border — is added to skip when it is read.
func markLine(kind lineKind, skip, width int, line string) string {
	return lineMarkOpen + string(rune(kind)) + ";" + strconv.Itoa(skip) + ";" + strconv.Itoa(width) + lineMarkClose + line
}

// unmarkLine takes a line's mark out. A line with none is a line of its own
// whose blank margin, up to the pane's two-column gutter, is not text.
func unmarkLine(line string) (string, lineSel) {
	at := strings.Index(line, lineMarkOpen)
	if at < 0 {
		plain := ansi.Strip(line)
		margin := len(plain) - len(strings.TrimLeft(plain, " "))
		return line, lineSel{kind: lineNew, from: min(margin, cols(gutterNone)), to: -1}
	}
	body, rest, ok := strings.Cut(line[at+len(lineMarkOpen):], lineMarkClose)
	parts := strings.Split(body, ";")
	if !ok || len(parts) != 3 || len(parts[0]) != 1 {
		return line, lineSel{kind: lineNew, to: -1}
	}
	skip, _ := strconv.Atoi(parts[1])
	width, _ := strconv.Atoi(parts[2])
	sel := lineSel{kind: lineKind(parts[0][0]), from: cols(line[:at]) + skip, to: -1}
	if width >= 0 {
		sel.to = sel.from + width
	}
	return line[:at] + rest, sel
}

// unmarkLines is the lines without their marks, for a caller that only draws
// them. It never writes to the slice it was given, which a memo may own.
func unmarkLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i], _ = unmarkLine(l)
	}
	return out
}

// codeLabels are the labels a pane draws on a finished code block's header
// (task 173): `[copy]` on every one, and `[run…]` on a shell block where the
// pane has a shell prompt to put it in.
type codeLabels struct {
	copy, run bool
}

const (
	codeCopyLabel = "[copy]"
	codeRunLabel  = "[run…]"
)

// finishLines takes the marks off a pane's lines, stamping each on its
// anchor, and draws the code-block labels the pane asked for.
func finishLines(lines []string, anchors []lineAnchor, width int, labels codeLabels) ([]string, []lineAnchor) {
	out := make([]string, 0, len(lines))
	at := make([]lineAnchor, 0, len(lines))
	// headed is the block a header was drawn for, whose own lines each move
	// down one.
	headed := lineAnchor{block: -1}
	for i, l := range lines {
		clean, sel := unmarkLine(l)
		a := anchorAt(anchors, i)
		if a.rec == headed.rec && a.block == headed.block {
			a.off++
		}
		switch {
		case sel.kind == lineCodeHead && labels.copy:
			info := strings.TrimSpace(ansi.Strip(ansi.TruncateLeft(clean, sel.from, "")))
			clean = labelCodeHead(clean, labels.run && shellLang(info), width)
		case sel.kind == lineCodeFirst:
			if labels.copy {
				// The block's own rail, and any rail of a subagent's in front.
				head := a
				head.sel = lineSel{kind: lineCodeHead, from: sel.from, to: -1}
				out = append(out, labelCodeHead(ansi.Truncate(clean, sel.from, ""), false, width))
				at = append(at, head)
				headed = a
				a.off++
			}
			sel.kind = lineNew
		}
		a.sel = sel
		out = append(out, clean)
		at = append(at, a)
	}
	return out, at
}

// labelCodeHead appends the labels to a block's header line, as many as fit.
func labelCodeHead(line string, run bool, width int) string {
	names := []string{codeCopyLabel}
	if run {
		names = append(names, codeRunLabel)
	}
	if ansi.Strip(line) != "" && !strings.HasSuffix(ansi.Strip(line), " ") {
		line += "  "
	}
	for i, name := range names {
		if i > 0 {
			name = " " + name
		}
		if cols(line)+cols(name) > width {
			break
		}
		line += styleDim.Render(name)
	}
	return line
}

// codeLabelAt is the label under column x of a block's header line, or "".
func codeLabelAt(line string, sel lineSel, x int) string {
	if sel.kind != lineCodeHead {
		return ""
	}
	plain := ansi.Strip(line)
	for _, name := range []string{codeCopyLabel, codeRunLabel} {
		// The last one: an info string is the agent's and may say anything.
		i := strings.LastIndex(plain, name)
		if i < 0 {
			continue
		}
		if x0 := cols(plain[:i]); x >= x0 && x < x0+cols(name) {
			return name
		}
	}
	return ""
}

// shellLangs are the fence languages whose content is a command to run.
var shellLangs = []string{
	"sh", "bash", "zsh", "fish", "ksh", "shell", "console", "terminal", "shell-session", "shellsession",
	"powershell", "pwsh", "ps1", "cmd", "bat", "batch",
}

func shellLang(info string) bool {
	return slices.Contains(shellLangs, strings.ToLower(info))
}

// searchableLines blanks the code-block headers, so a search for "copy" does
// not stop on every label.
func searchableLines(lines []string, anchors []lineAnchor) []string {
	out := slices.Clone(lines)
	for i := range out {
		if anchorAt(anchors, i).sel.kind == lineCodeHead {
			out[i] = ""
		}
	}
	return out
}
