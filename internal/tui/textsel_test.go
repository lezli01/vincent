package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
)

// Task 173: drag selection, the code-block labels, alt+y and the copy
// picker's way into the shell prompt.

const selDoc = "The quick brown fox jumps over the lazy dog and then it keeps running for a good while longer than any pane is wide, see (https://example.test/a/path).\n\n" +
	"Run `go vet ./...` first:\n\n```sh\n$ go test ./...\nok  everything\n```\n\nthen\n\n```\nplain block\n\tindented\n```\n\n- item one"

// selChat is a chat whose one answer is selDoc, drawn at w columns.
func selChat(t *testing.T, w int) (*chatView, []string) {
	t.Helper()
	v := chatViewFixture()
	v.client = offlineClient()
	v.side = chatWorkspaceFixture(t)
	v.turns = []apiclient.ChatTurn{{ID: 1, Seq: 1, State: "done", Prompt: "what do I run, and what does it say when it has been run by me"}}
	v.turnRecords[1] = []apiclient.TranscriptRecord{{Type: "agent.output", Text: selDoc}}
	v.bodyDirty = true
	return v, clickScreen(t, v, w, 50)
}

func mouseDown(v *chatView, x, y int) tea.Cmd {
	_, cmd := v.update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	return cmd
}

func mouseMove(v *chatView, x, y int) tea.Cmd {
	_, cmd := v.update(tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft})
	return cmd
}

func mouseUp(v *chatView, x, y int) tea.Cmd {
	_, cmd := v.update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	return cmd
}

// copiedBy runs a command and returns what it put on the clipboard.
func copiedBy(t *testing.T, cmd tea.Cmd) string {
	t.Helper()
	wrote := stubClipboard(t, nil)
	drainAll(cmd)
	if len(*wrote) == 0 {
		return ""
	}
	return (*wrote)[len(*wrote)-1]
}

// TestDragSelectsTheConversationAlone is the complaint the task opened with:
// a drag from the first line of a message to its last, pointer out over the
// other panes, takes the message and nothing else — at both layouts, with the
// pane's wraps undone and its gutters and headers left out.
func TestDragSelectsTheConversationAlone(t *testing.T) {
	for _, w := range []int{150, 90} {
		v, screen := selChat(t, w)
		x, y := cellOf(t, screen, "The quick")
		_, y1 := cellOf(t, screen, "item one")
		mouseDown(v, x, y)
		mouseMove(v, w-1, y1)
		rw, rh := w, 50
		if !v.frameless() {
			rw, rh = w-2, 48 // inside the root's frame
		}
		if drawn := v.render(rw, rh); !strings.Contains(drawn, "\x1b[7m") {
			t.Errorf("%d columns: the selection is not drawn", w)
		}
		got := copiedBy(t, mouseUp(v, w-1, y1))
		want := "The quick brown fox jumps over the lazy dog and then it keeps running for a good while longer than any pane is wide, see (https://example.test/a/path).\n\n" +
			"Run `go vet ./...` first:\n\n$ go test ./...\nok  everything\n\nthen\n\nplain block\n    indented\n\n• item one"
		if got != want {
			t.Errorf("%d columns: copied\n%q\nwant\n%q", w, got, want)
		}
		if !v.sel.shown {
			t.Errorf("%d columns: the highlight did not outlive the release", w)
		}
		v.updateMsg(tea.KeyPressMsg{Code: 'x', Text: "x"})
		if v.sel.shown {
			t.Errorf("%d columns: the highlight outlived a key", w)
		}
	}
}

// TestDragBackwardsIsTheSameText: the order of the two ends does not matter.
func TestDragBackwardsIsTheSameText(t *testing.T) {
	v, screen := selChat(t, 90)
	x, y := cellOf(t, screen, "go vet")
	mouseDown(v, x+5, y)
	mouseMove(v, x, y)
	if got := copiedBy(t, mouseUp(v, x, y)); got != "go vet" {
		t.Fatalf("copied %q, want %q", got, "go vet")
	}
}

// TestDragOverThePromptCard: the human's card gives its words back, joined,
// without its border or padding.
func TestDragOverThePromptCard(t *testing.T) {
	v, screen := selChat(t, 60)
	_, top := cellOf(t, screen, "─ You ")
	_, bottom := cellOf(t, screen, "turn 1")
	mouseDown(v, 2, top)
	mouseMove(v, 55, bottom-1)
	if got := copiedBy(t, mouseUp(v, 55, bottom-1)); got != v.turns[0].Prompt {
		t.Fatalf("copied %q, want %q", got, v.turns[0].Prompt)
	}
}

// TestAFailureCanBeSelected: the lines drawn around a turn's records are text
// too, and why a turn failed is the one most worth pasting somewhere.
func TestAFailureCanBeSelected(t *testing.T) {
	v, _ := selChat(t, 90)
	v.turns[0].State, v.turns[0].FailReason = "failed", "timeout"
	v.bodyDirty = true
	screen := clickScreen(t, v, 90, 50)
	line := ""
	y := -1
	for i, a := range v.anchors {
		if text := strings.TrimSpace(ansi.Strip(v.lines[i])); a.rec == 0 && strings.Contains(text, "timed out") {
			line, y = text, i-v.vp.YOffset()+v.convHit.y0
			break
		}
	}
	if y < 0 {
		t.Fatalf("no failure line on screen:\n%s", strings.Join(screen, "\n"))
	}
	mouseDown(v, 1, y)
	mouseMove(v, 88, y)
	if got := copiedBy(t, mouseUp(v, 88, y)); got != line {
		t.Fatalf("copied %q, want %q", got, line)
	}
}

// TestDoubleAndTripleClick: a word is taken without what punctuates it, and
// a line whole however many rows it was wrapped onto.
func TestDoubleAndTripleClick(t *testing.T) {
	v, screen := selChat(t, 90)
	now := time.Now()
	v.now = func() time.Time { return now }
	x, y := cellOf(t, screen, "example.test")
	mouseDown(v, x, y)
	if got := copiedBy(t, mouseUp(v, x, y)); got != "" {
		t.Fatalf("a single click copied %q", got)
	}
	mouseDown(v, x, y)
	if got := copiedBy(t, mouseUp(v, x, y)); got != "https://example.test/a/path" {
		t.Fatalf("a double click copied %q", got)
	}
	mouseDown(v, x, y)
	if got := copiedBy(t, mouseUp(v, x, y)); got != strings.SplitN(selDoc, "\n", 2)[0] {
		t.Fatalf("a triple click copied %q", got)
	}
	// Slowly, they are three clicks.
	v.sel.clicks = 0
	for range 2 {
		mouseDown(v, x, y)
		if got := copiedBy(t, mouseUp(v, x, y)); got != "" {
			t.Fatalf("slow clicks copied %q", got)
		}
		now = now.Add(time.Second)
	}
}

// TestDragOnAToolCallDoesNotFoldIt: the button coming up where it went down
// is a click, and anywhere else it is a selection.
func TestDragOnAToolCallDoesNotFoldIt(t *testing.T) {
	v := chatFindFixture(t)
	screen := clickScreen(t, v, 90, 40)
	x, y := cellOf(t, screen, "main.go")
	mouseDown(v, x, y)
	mouseMove(v, x+6, y)
	if got := copiedBy(t, mouseUp(v, x+6, y)); got != "main.go" {
		t.Fatalf("copied %q", got)
	}
	if len(v.expanded) != 0 || v.convFocus {
		t.Fatal("a drag toggled the call it started on")
	}
}

// TestDragHoldsTheLines: what an agent writes mid-drag waits for the release,
// so the two ends keep naming the text under them.
func TestDragHoldsTheLines(t *testing.T) {
	v, screen := selChat(t, 90)
	x, y := cellOf(t, screen, "then")
	mouseDown(v, x, y)
	mouseMove(v, x+2, y)
	before := len(v.lines)
	v.turnRecords[1] = append([]apiclient.TranscriptRecord{{Type: "agent.error", Message: "pushed in above"}}, v.turnRecords[1]...)
	v.turnSeqs[1] = nil
	v.bodyDirty = true
	clickScreen(t, v, 90, 50)
	if len(v.lines) != before {
		t.Fatal("the pane was rebuilt under the drag")
	}
	mouseMove(v, x+3, y)
	if got := copiedBy(t, mouseUp(v, x+3, y)); got != "then" {
		t.Fatalf("copied %q", got)
	}
	clickScreen(t, v, 90, 50)
	if len(v.lines) == before {
		t.Fatal("the release did not let the new lines in")
	}
	if v.sel.shown {
		t.Fatal("the highlight stayed on lines that moved")
	}
}

// TestDragPastTheEdgeScrolls: the pane scrolls while the pointer is held
// outside it, and stops once it is back or the button is up.
func TestDragPastTheEdgeScrolls(t *testing.T) {
	v, _ := selChat(t, 90)
	clickScreen(t, v, 90, 18)
	v.vp.GotoTop()
	v.syncFollowToViewport()
	clickScreen(t, v, 90, 18)
	y := v.convHit.y0 + 5
	mouseDown(v, 5, y)
	if cmd := mouseMove(v, 5, v.convHit.y0+v.convHit.rows+2); cmd == nil || !v.sel.ticking {
		t.Fatal("holding the drag below the pane armed no scroll")
	}
	at := v.vp.YOffset()
	_, cmd := v.update(selScrollMsg{sel: &v.sel})
	if v.vp.YOffset() <= at || cmd == nil {
		t.Fatalf("the tick left the pane at %d (was %d)", v.vp.YOffset(), at)
	}
	if v.sel.to.line < v.vp.YOffset()+v.vp.Height()-1 {
		t.Fatalf("the selection ends at %d, above the window's last line", v.sel.to.line)
	}
	if v.update(selScrollMsg{sel: &textSel{}}); v.sel.to.line < v.vp.YOffset() {
		t.Fatal("another pane's tick moved this one")
	}
	mouseMove(v, 5, y)
	v.update(selScrollMsg{sel: &v.sel})
	if v.sel.ticking {
		t.Fatal("the scroll went on with the pointer back inside")
	}
}

// TestCodeLabels: every finished block carries `[copy]`, a shell block
// `[run…]` too, and one still being written neither.
func TestCodeLabels(t *testing.T) {
	v, screen := selChat(t, 90)
	text := strings.Join(screen, "\n")
	if strings.Count(text, codeCopyLabel) != 2 || strings.Count(text, codeRunLabel) != 1 {
		t.Fatalf("want two copy labels and one run label:\n%s", text)
	}
	x, y := cellOf(t, screen, codeCopyLabel)
	if got := copiedBy(t, mouseDown(v, x+1, y)); got != "$ go test ./...\nok  everything" {
		t.Fatalf("[copy] copied %q", got)
	}
	x, y = cellOf(t, screen, codeRunLabel)
	if cmd := mouseDown(v, x+1, y); cmd != nil {
		drain(cmd)
	}
	if !v.shell.prompt || v.shell.busy || v.shell.buf.String() != "go test ./..." {
		t.Fatalf("[run…]: prompt %v, busy %v, buf %q", v.shell.prompt, v.shell.busy, v.shell.buf.String())
	}

	v.chat.State = "closed"
	v.shell.prompt, v.bodyDirty = false, true
	if text := strings.Join(clickScreen(t, v, 90, 50), "\n"); strings.Contains(text, codeRunLabel) || !strings.Contains(text, codeCopyLabel) {
		t.Fatalf("an ended chat offers to run, or not to copy:\n%s", text)
	}
	v.turnRecords[1] = []apiclient.TranscriptRecord{{Type: "agent.output", Text: "```sh\nmake"}}
	v.bodyDirty = true
	if text := strings.Join(clickScreen(t, v, 90, 50), "\n"); strings.Contains(text, codeCopyLabel) {
		t.Fatalf("a block still being written is labelled:\n%s", text)
	}
}

// TestCodeLabelOnARetainedAnswer: a turn drawn from its answer alone (§17)
// has the same labels, and they work.
func TestCodeLabelOnARetainedAnswer(t *testing.T) {
	v, _ := selChat(t, 90)
	delete(v.turnRecords, 1)
	v.turns[0].ResultText = selDoc
	v.bodyDirty = true
	screen := clickScreen(t, v, 90, 50)
	x, y := cellOf(t, screen, codeCopyLabel)
	if got := copiedBy(t, mouseDown(v, x, y)); got != "$ go test ./...\nok  everything" {
		t.Fatalf("copied %q", got)
	}
}

// TestNoMarkReachesTheScreen: the marks are the renderer's, never the
// terminal's.
func TestNoMarkReachesTheScreen(t *testing.T) {
	v, _ := selChat(t, 150)
	if strings.Contains(v.render(150, 50), "\x1b_") {
		t.Fatal("a line mark was drawn")
	}
	for _, l := range append(wrapLine(plain(selDoc, styleDim, false), 30), markdownLines(selDoc, 30)...) {
		if strings.Contains(l, "\x1b_") {
			t.Fatalf("marked line %q", l)
		}
	}
}

// TestQuickCopyWalksBack: alt+y is the newest block, again the one before,
// and any other key starts over.
func TestQuickCopyWalksBack(t *testing.T) {
	v, _ := selChat(t, 90)
	press := func() string {
		_, cmd := v.update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModAlt})
		return copiedBy(t, cmd)
	}
	for i, want := range []string{"plain block\n\tindented", "$ go test ./...\nok  everything", ""} {
		if got := press(); got != want {
			t.Fatalf("press %d copied %q, want %q", i+1, got, want)
		}
	}
	if !strings.Contains(v.status().text, "oldest") {
		t.Fatalf("past the last block the chat said %q", v.status().text)
	}
	v.update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if got := press(); got != "plain block\n\tindented" {
		t.Fatalf("after another key alt+y copied %q", got)
	}
	v.turnRecords[1] = []apiclient.TranscriptRecord{{Type: "agent.output", Text: "try `make a` or `make b`"}}
	v.quick.reset()
	if got := press(); got != "make b" {
		t.Fatalf("with no block alt+y copied %q", got)
	}
}

// TestPickerSendsCodeToTheShellPrompt drives alt+x in the copy picker
// through the root: the prompt opens filled in, and nothing runs.
func TestPickerSendsCodeToTheShellPrompt(t *testing.T) {
	wrote := stubClipboard(t, nil)
	m := connectedChatRoot(t)
	v := m.views[viewChat].(*chatView)
	v.turnRecords[v.turns[0].Seq] = []apiclient.TranscriptRecord{{Type: "agent.output", Text: selDoc}}
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	m.Update(drain(cmd))
	if m.reader == nil || m.reader.runKey != "alt+x" {
		t.Fatalf("the picker offers no way to the shell prompt: %+v", m.reader)
	}
	if !strings.Contains(ansi.Strip(m.reader.render(80, 20)), "alt+x") {
		t.Fatal("the picker does not name the key")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd}) // a whole message
	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModAlt})
	if m.reader == nil {
		t.Fatal("alt+x took a whole message for a command")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModAlt})
	if m.reader != nil {
		t.Fatal("alt+x left the picker open")
	}
	m.Update(drain(cmd))
	if !v.shell.prompt || v.shell.busy || v.shell.buf.String() != "go test ./..." || len(*wrote) != 0 {
		t.Fatalf("prompt %v, busy %v, buf %q, copied %q", v.shell.prompt, v.shell.busy, v.shell.buf.String(), *wrote)
	}
}

func TestRunnableText(t *testing.T) {
	for in, want := range map[string]string{
		"make all\n":                           "make all",
		"cd x\nmake":                           "cd x\nmake",
		"$ a\nout\n$ b \\\n  --flag\nmore out": "a\nb \\\n  --flag",
		"echo \"$ HOME\"":                      "echo \"$ HOME\"",
		"  $ indented\nresult":                 "indented",
		"if true; then\n  echo $x\nfi\n":       "if true; then\n  echo $x\nfi",
	} {
		if got := runnableText(in); got != want {
			t.Errorf("runnableText(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestShellPromptIsMultiLine: ↑/↓ move between the prompt's lines before they
// reach its history, and lines there is no room for are counted.
func TestShellPromptIsMultiLine(t *testing.T) {
	v := chatViewFixture()
	v.shell.runs = []apiclient.ChatShellRun{{ID: 1, Command: "old", State: apiclient.ChatShellExited}}
	v.fillShell("one\ntwo\nthree")
	v.update(tea.KeyPressMsg{Code: tea.KeyUp})
	v.update(tea.KeyPressMsg{Code: '!', Text: "!"})
	if got := v.shell.buf.String(); got != "one\ntwo!\nthree" {
		t.Fatalf("buf %q", got)
	}
	v.update(tea.KeyPressMsg{Code: tea.KeyUp})
	v.update(tea.KeyPressMsg{Code: tea.KeyUp})
	if got := v.shell.buf.String(); got != "old" {
		t.Fatalf("↑ on the first line left %q, want the history", got)
	}
	v.shell.buf.Set(strings.Repeat("x\n", 20) + "x")
	lines := plainLines(v.shellPromptLines(80, 5))
	if len(lines) != 6 || !strings.Contains(lines[5], "16 more lines not shown") {
		t.Fatalf("a long command draws:\n%s", strings.Join(lines, "\n"))
	}
}

// TestDragInTheTaskOutput is the same gesture in the task workspace, in both
// its layouts, and the label on its blocks.
func TestDragInTheTaskOutput(t *testing.T) {
	for _, w := range []int{90, 170} {
		d := outputStripDetail(t, attempt(1, 0, 1, "implement", "running", true))
		d.records = []apiclient.TranscriptRecord{{Type: "agent.output", Text: selDoc}}
		d.seqs = d.stamp.take(1)
		d.outputDirty = true
		v := newTaskView(d)
		v.tab = taskTabOutput
		v.update(tea.WindowSizeMsg{Width: w, Height: 50})
		var out string
		if v.frameless() {
			out = v.render(w, 50)
		} else {
			out = frame("", v.render(w-2, 48), w, 50, true)
		}
		screen := plainLines(strings.Split(out, "\n"))
		x, y := cellOf(t, screen, "The quick")
		_, y1 := cellOf(t, screen, "$ go test")
		v.update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
		v.update(tea.MouseMotionMsg{X: w - 1, Y: y1, Button: tea.MouseLeft})
		_, cmd := v.update(tea.MouseReleaseMsg{X: w - 1, Y: y1, Button: tea.MouseLeft})
		want := strings.SplitN(selDoc, "\n", 2)[0] + "\n\nRun `go vet ./...` first:\n\n$ go test ./..."
		if got := copiedBy(t, cmd); got != want {
			t.Errorf("%d columns: copied\n%q\nwant\n%q", w, got, want)
		}
		x, y = cellOf(t, screen, codeCopyLabel)
		_, cmd = v.update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
		if got := copiedBy(t, cmd); got != "$ go test ./...\nok  everything" {
			t.Errorf("%d columns: [copy] copied %q", w, got)
		}
		if strings.Contains(strings.Join(screen, "\n"), codeRunLabel) {
			t.Errorf("%d columns: a task offers to run a block", w)
		}
	}
}

// TestRootRoutesTheDrag: the pointer's moves reach the screen on display in
// its own rows, and not one behind a popup.
func TestRootRoutesTheDrag(t *testing.T) {
	m := connectedChatRoot(t)
	v := m.views[viewChat].(*chatView)
	v.turnRecords[v.turns[0].Seq] = []apiclient.TranscriptRecord{{Type: "agent.output", Text: "alpha beta gamma"}}
	v.bodyDirty = true
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	screen := plainLines(strings.Split(m.View().Content, "\n"))
	x, y := cellOf(t, screen, "beta")
	m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	m.Update(tea.MouseMotionMsg{X: x + 3, Y: y, Button: tea.MouseLeft})
	_, cmd := m.Update(tea.MouseReleaseMsg{X: x + 3, Y: y, Button: tea.MouseLeft})
	if got := copiedBy(t, cmd); got != "beta" {
		t.Fatalf("copied %q", got)
	}
}

func init() {
	altY := func(t *testing.T) {
		v, _ := selChat(t, 90)
		if panelKeyFocus := t.Name(); strings.Contains(panelKeyFocus, "conversation") {
			v.focusConversation()
		}
		_, cmd := v.updateKey(registryKey(t, "alt+y"))
		if got := copiedBy(t, cmd); got != "plain block\n\tindented" {
			t.Fatalf("alt+y copied %q", got)
		}
	}
	panelKeyProbes[ctxChat]["alt+y"] = altY
	panelKeyProbes[ctxChatConversation]["alt+y"] = altY
	panelKeyProbes[ctxOutput]["alt+y"] = func(t *testing.T) {
		d := newTestDetail(t)
		d.ctx = context.Background()
		d.taskID, d.focus = 4, focusOutput
		loadDetail(d, []apiclient.StepRun{attempt(1, 0, 1, "implement", "running", true)})
		d.records = []apiclient.TranscriptRecord{{Type: "agent.output", Text: selDoc}}
		if got := copiedBy(t, d.updateKey(registryKey(t, "alt+y"))); got != "plain block\n\tindented" {
			t.Fatalf("alt+y copied %q", got)
		}
	}
	panelKeyProbes[ctxCopyPicker]["alt+x"] = func(t *testing.T) {
		p := newReaderPicker(copyItemsFrom("message 1", copyDoc{text: selDoc}))
		p.runKey = opKey("shell_command")
		run, done, _ := p.update(registryKey(t, "alt+x"))
		if run == nil || !done || !p.toShell {
			t.Fatalf("alt+x: run %v, done %v, toShell %v", run, done, p.toShell)
		}
	}
}
