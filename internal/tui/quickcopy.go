package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// Quick copy (task 173): the code an agent proposes, one key or one click
// away. What counts as code is what Markdown already says is — a fenced block
// or an inline span — with no marker asked of the agent, so it works on every
// adapter and on conversations that are already over.

// quickCopy is the alt+y walk: the first press copies the newest code block
// and each one after it the block before. The list is taken on the first
// press, so a block the agent writes meanwhile does not renumber the walk.
type quickCopy struct {
	items []copyItem
	at    int
}

// reset ends the walk, which any other key does.
func (q *quickCopy) reset() { *q = quickCopy{} }

// step copies the next item back, collecting the list when the walk starts.
// It returns nil when there is nothing further to copy; note says why.
func (q *quickCopy) step(docs func() []copyDoc, key string) (cmd tea.Cmd, note string) {
	switch {
	case len(q.items) == 0:
		q.items, q.at = quickItems(docs()), 0
		if len(q.items) == 0 {
			return nil, "no code block or inline code here to copy"
		}
	case q.at+1 < len(q.items):
		q.at++
	default:
		return nil, "that was the oldest one"
	}
	it := q.items[q.at]
	done := fmt.Sprintf("%s copied (%d of %d) · %s", it.label, q.at+1, len(q.items), oneLine(it.snippet))
	if q.at+1 < len(q.items) && key != "" {
		done = fmt.Sprintf("%s copied (%d of %d, %s for the one before) · %s", it.label, q.at+1, len(q.items), key, oneLine(it.snippet))
	}
	return writeClipboardCmdSaying(it.label, done, it.text), ""
}

// quickItems is what the walk goes over, newest first: every finished code
// block, or the inline code where no message has a block.
func quickItems(docs []copyDoc) []copyItem {
	var blocks, spans []copyItem
	for _, doc := range docs {
		for _, b := range slices.Backward(parseMarkdown(sanitizeText(doc.text), &mdRefs{})) {
			if b.kind == mdCode && b.closed {
				text := strings.Join(b.text, "\n")
				if strings.TrimSpace(text) != "" {
					blocks = append(blocks, copyItem{label: copyLabelCode, snippet: copySnippet(text), text: text})
				}
			}
		}
		for _, text := range slices.Backward(inlineCodes(doc.text)) {
			spans = append(spans, copyItem{label: copyLabelInline, snippet: copySnippet(text), text: text})
		}
	}
	if len(blocks) > 0 {
		return blocks
	}
	return spans
}

// inlineCodes is a document's inline code spans in document order, each said
// once, without the ones that are also a whole block of it.
func inlineCodes(text string) []string {
	blocks := parseMarkdown(sanitizeText(text), &mdRefs{})
	seen := map[string]bool{"": true}
	for _, b := range blocks {
		if b.kind == mdCode {
			seen[strings.TrimSpace(strings.Join(b.text, "\n"))] = true
		}
	}
	var out []string
	add := func(segs []segment) {
		for _, seg := range segs {
			if !seg.code {
				continue
			}
			if code := strings.TrimSpace(codeSpanBody(seg.text)); !seen[code] {
				seen[code] = true
				out = append(out, code)
			}
		}
	}
	for _, b := range blocks {
		if b.kind == mdCode {
			continue
		}
		for _, pl := range b.lines {
			add(pl.segs)
		}
		if b.table == nil {
			continue
		}
		for _, row := range append([][]mdCell{b.table.header}, b.table.rows...) {
			for _, c := range row {
				add(c.segs)
			}
		}
	}
	return out
}

// codeOfBlock is the fenced block at a document's block ordinal, which is
// what a header line's anchor names.
func codeOfBlock(text string, block int) (string, bool) {
	blocks := parseMarkdown(sanitizeText(text), &mdRefs{})
	if block < 0 || block >= len(blocks) || blocks[block].kind != mdCode {
		return "", false
	}
	return strings.Join(blocks[block].text, "\n"), true
}

// copyCodeCmd copies the block a `[copy]` label belongs to.
func copyCodeCmd(text string, block int) tea.Cmd {
	code, ok := codeOfBlock(text, block)
	if !ok {
		return nil
	}
	return writeClipboardCmd(copyLabelCode, code)
}

// runnableText is a piece of code as the command to run: where any of its
// lines opens with a `$ ` prompt, only those lines, without it — and what a
// trailing backslash continues — since the rest is the output the agent was
// showing. Copying never does this: a copy is what was written.
func runnableText(code string) string {
	lines := strings.Split(strings.Trim(code, "\n"), "\n")
	var out []string
	more := false
	for _, l := range lines {
		cmd, prompted := strings.CutPrefix(strings.TrimLeft(l, " \t"), "$ ")
		switch {
		case prompted:
			out = append(out, cmd)
		case more:
			out = append(out, l)
		default:
			continue
		}
		more = strings.HasSuffix(l, "\\")
	}
	if len(out) == 0 {
		out = lines
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// chatShellFillMsg opens a chat's shell prompt with a command in it, for the
// human to read, change and run. Nothing runs until they press enter.
type chatShellFillMsg struct {
	chatID  int64
	command string
}

// fillShellCmd is the message the copy picker's run key sends.
func (v *chatView) fillShellCmd(code string) tea.Cmd {
	id := v.chatID
	return func() tea.Msg { return chatShellFillMsg{chatID: id, command: runnableText(code)} }
}

// openCopyPickerCmd raises the copy picker over the conversation. Its code
// rows can go to the shell prompt too, where the chat has one.
func (v *chatView) openCopyPickerCmd() tea.Cmd {
	msg := openCopyPickerMsg{items: copyDocs(v.copyDocs()), resolve: v.resolveDoc}
	if v.shellAvailable() {
		msg.run = v.fillShellCmd
	}
	return func() tea.Msg { return msg }
}

// codeLabelCmd does what a code block's label says: copies the block, or puts
// it in the shell prompt.
func (v *chatView) codeLabelCmd(label string, a lineAnchor) tea.Cmd {
	text, ok := "", false
	if a.rec != 0 {
		text, ok = v.resolveDoc(a.rec)
	} else {
		// A turn whose transcript went to retention draws its answer (§17).
		for i := range v.turns {
			if v.turns[i].Seq == a.turn {
				text, ok = v.turns[i].ResultText, true
			}
		}
	}
	if !ok {
		return nil
	}
	if label == codeCopyLabel {
		return copyCodeCmd(text, a.block)
	}
	if code, ok := codeOfBlock(text, a.block); ok {
		v.fillShell(code)
	}
	return nil
}
