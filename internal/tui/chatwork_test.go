package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
)

// chatWorkFixture is a chat mid-turn with a background subagent, a background
// command and a command the agent waits on.
func chatWorkFixture(t *testing.T) *chatView {
	t.Helper()
	v := chatViewFixture()
	v.client = offlineClient()
	v.update(tea.WindowSizeMsg{Width: 100, Height: 30})
	v.chat.State = "running"
	started := v.now().Add(-90 * time.Second)
	v.turns = []apiclient.ChatTurn{{ID: 9, Seq: 1, State: "running", Prompt: "go", StartedAt: started}}
	v.turnRecords[1] = []apiclient.TranscriptRecord{
		{Type: "agent.tool_use", Tools: []apiclient.TranscriptTool{{Name: "Task", Summary: "Look around", CallID: "sub"}}},
		{Type: recSubagentStarted, CallID: "sub", Description: "Look around", Background: true},
		{Type: "agent.tool_use", Tools: []apiclient.TranscriptTool{{Name: "Bash", Summary: "npm run dev", CallID: "dev", Command: true}}},
		{Type: recTask, CallID: "dev", Description: "Serve the app", Background: true},
		{Type: "agent.tool_use", Tools: []apiclient.TranscriptTool{{Name: "Read", Summary: "main.go", CallID: "read"}}},
		{Type: "agent.tool_use", Tools: []apiclient.TranscriptTool{{Name: "Bash", Summary: "go test ./...", CallID: "test", Command: true}}},
	}
	v.turnSeqs[1] = v.stamp.take(6)
	v.applyWork(chatWorkMsg{chatID: 1, work: &apiclient.ChatWork{TurnID: 9, Items: []apiclient.ChatWorkItem{
		{CallID: "sub", Kind: apiclient.WorkSubagent, Title: "Look around", SubagentType: "Explore", Background: true, CanStop: true, StartedAt: started, LastTool: "Grep"},
		{CallID: "dev", Kind: apiclient.WorkCommand, Title: "npm run dev", Background: true, CanStop: true, StartedAt: started},
		{CallID: "test", Kind: apiclient.WorkCommand, Title: "go test ./...", StartedAt: started},
	}}})
	v.render(100, 30)
	return v
}

func workScreen(v *chatView) string { return ansi.Strip(v.render(100, 30)) }

// chatCallFixture is that chat with the dev server's details open and read.
func chatCallFixture(t *testing.T) *chatView {
	t.Helper()
	v := chatWorkFixture(t)
	v.updateKey(synthKey(opKey("running_work")))
	v.updateKey(synthKey("down"))
	if _, cmd := v.updateKey(synthKey("enter")); cmd == nil || !v.work.call.open {
		t.Fatal("enter did not open the details")
	}
	v.applyCall(chatCallMsg{chatID: 1, gen: v.work.call.gen, call: &apiclient.ChatCall{
		CallID: "dev", TurnSeq: 1, Kind: apiclient.WorkCommand, Title: "npm run dev", State: apiclient.WorkRunning,
		Background: true, CanStop: true, Command: "npm run dev -- --port 1", Output: strings.Repeat("a line\n", 80) + "the last line\n",
	}})
	v.render(100, 30)
	return v
}

func init() {
	panelKeyProbes[ctxChat]["alt+j"] = func(t *testing.T) {
		v := chatWorkFixture(t)
		v.composer.SetValue("half a draft")
		v.updateKey(registryKey(t, "alt+j"))
		if !v.work.focus || v.capturesInput() || v.bindingContext() != ctxChatWork || v.composer.Value() != "half a draft" {
			t.Fatalf("alt+j: focus %v, captures %v, context %q", v.work.focus, v.capturesInput(), v.bindingContext())
		}
	}
	focused := func(t *testing.T) *chatView {
		v := chatWorkFixture(t)
		v.updateKey(registryKey(t, "alt+j"))
		return v
	}
	leaves := func(key string) func(*testing.T) {
		return func(t *testing.T) {
			v := focused(t)
			v.updateKey(registryKey(t, key))
			if v.work.focus || !v.composer.Focused() {
				t.Fatalf("%s did not give the keyboard back", key)
			}
		}
	}
	panelKeyProbes[ctxChatWork] = map[string]func(*testing.T){
		"down": func(t *testing.T) {
			v := focused(t)
			v.updateKey(registryKey(t, "down"))
			if v.work.cursor != "dev" {
				t.Fatalf("down selected %q", v.work.cursor)
			}
		},
		"enter": func(t *testing.T) {
			v := focused(t)
			if _, cmd := v.updateKey(registryKey(t, "enter")); cmd == nil || !v.work.call.open || v.work.call.callID != "sub" {
				t.Fatalf("enter opened %+v", v.work.call.callID)
			}
		},
		"x": func(t *testing.T) {
			v := focused(t)
			if _, cmd := v.updateKey(registryKey(t, "x")); cmd != nil || v.work.ask == nil {
				t.Fatal("x did not ask before stopping")
			}
			if _, cmd := v.updateKey(registryKey(t, "y")); cmd == nil || v.work.ask != nil {
				t.Fatal("x then y sent no stop")
			}
		},
		"esc":   leaves("esc"),
		"alt+j": leaves("alt+j"),
	}
	panelKeyProbes[ctxChatCall] = map[string]func(*testing.T){
		"down": func(t *testing.T) {
			v := chatCallFixture(t)
			v.updateKey(registryKey(t, "g"))
			v.updateKey(registryKey(t, "down"))
			if v.work.call.vp.YOffset() != 1 {
				t.Fatalf("down scrolled to %d", v.work.call.vp.YOffset())
			}
		},
		"pgdown": func(t *testing.T) {
			v := chatCallFixture(t)
			v.updateKey(registryKey(t, "g"))
			v.updateKey(registryKey(t, "pgdown"))
			if v.work.call.vp.YOffset() < 2 {
				t.Fatalf("pgdown scrolled to %d", v.work.call.vp.YOffset())
			}
		},
		"G": func(t *testing.T) {
			v := chatCallFixture(t)
			v.updateKey(registryKey(t, "g"))
			v.updateKey(registryKey(t, "G"))
			if !v.work.call.following || !v.work.call.vp.AtBottom() {
				t.Fatal("G is not following the end")
			}
		},
		"x": func(t *testing.T) {
			v := chatCallFixture(t)
			v.updateKey(registryKey(t, "x"))
			if v.work.ask == nil || v.work.ask.callID != "dev" {
				t.Fatalf("x asked about %+v", v.work.ask)
			}
		},
		"ctrl+r": func(t *testing.T) {
			v := chatCallFixture(t)
			before := v.level.get()
			v.updateKey(registryKey(t, "ctrl+r"))
			if v.level.get() == before {
				t.Fatal("ctrl+r left the level")
			}
		},
		"esc": func(t *testing.T) {
			v := chatCallFixture(t)
			v.updateKey(registryKey(t, "esc"))
			if v.work.call.open || !v.work.focus {
				t.Fatal("esc did not go back to the strip the details were opened from")
			}
		},
	}
}

// TestChatWorkStrip: one row an item, naming what it is, whether the agent
// waits on it and for how long.
func TestChatWorkStrip(t *testing.T) {
	v := chatWorkFixture(t)
	screen := workScreen(v)
	for _, want := range []string{"Explore: Look around", "Grep · background · 1m", "npm run dev", "blocking · 1m", "working…"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the strip lacks %q:\n%s", want, screen)
		}
	}
	// A finished turn has nothing running, whatever the last list said.
	v.turns[0].State = "done"
	if screen := workScreen(v); strings.Contains(screen, "Explore: Look around") {
		t.Errorf("the strip outlived the turn:\n%s", screen)
	}
}

// TestChatWorkStripCaps: four rows and a count, and the selection stays in
// the window when it moves past them.
func TestChatWorkStripCaps(t *testing.T) {
	v := chatWorkFixture(t)
	for _, id := range []string{"a", "b", "c"} {
		v.work.list.Items = append(v.work.list.Items, apiclient.ChatWorkItem{CallID: id, Kind: apiclient.WorkCommand, Title: "job " + id, Background: true, StartedAt: v.now()})
	}
	if s := workScreen(v); !strings.Contains(s, "+2 more") || strings.Contains(s, "job b") {
		t.Fatalf("not capped at four:\n%s", s)
	}
	pressAll(t, v, "alt+j", "down", "down", "down", "down", "down")
	if s := workScreen(v); !strings.Contains(s, "job c") || strings.Contains(s, "npm run dev  ") {
		t.Errorf("the selected row is out of the window:\n%s", s)
	}
}

// TestChatWorkBriefCommand: a blocking command gets a row only once it has
// run for a moment, so a burst of quick ones does not shake the conversation.
func TestChatWorkBriefCommand(t *testing.T) {
	v := chatWorkFixture(t)
	v.work.list.Items = []apiclient.ChatWorkItem{{CallID: "q", Kind: apiclient.WorkCommand, Title: "ls", StartedAt: v.now()}}
	if got := v.workShown(); len(got) != 0 {
		t.Errorf("a command just started is drawn: %+v", got)
	}
	at := v.now()
	v.now = func() time.Time { return at.Add(chatWorkSettle) }
	if got := v.workShown(); len(got) != 1 {
		t.Error("a command still running after the settle is not drawn")
	}
}

// TestChatWorkWaiting: once the agent has answered, the indicator and the
// board's card say what is being waited for.
func TestChatWorkWaiting(t *testing.T) {
	v := chatWorkFixture(t)
	v.work.list.Items = v.work.list.Items[:2]
	v.work.list.Waiting = true
	if s := workScreen(v); !strings.Contains(s, "waiting on 2 background tasks · 1m") || strings.Contains(s, "working…") {
		t.Errorf("the indicator does not say what is waited for:\n%s", s)
	}
	c := apiclient.Chat{State: "running", WaitingOn: 2}
	if got, _ := chatCardStatus(c, 0); !strings.Contains(got, "waiting · 2 background") {
		t.Errorf("card = %q", got)
	}
	c.WaitingOn = 0
	if got, _ := chatCardStatus(c, 0); !strings.Contains(got, "working") {
		t.Errorf("card = %q", got)
	}
}

// TestChatWorkRowEndsUnderTheKeyboard: the keyboard stays in the strip when
// its last row ends, so a press meant for the row never reaches the draft.
func TestChatWorkRowEndsUnderTheKeyboard(t *testing.T) {
	v := chatWorkFixture(t)
	v.composer.SetValue("half a draft")
	pressAll(t, v, "alt+j")
	v.applyWork(chatWorkMsg{chatID: 1, work: &apiclient.ChatWork{TurnID: 9}})
	if _, cmd := v.updateKey(registryKey(t, "enter")); cmd != nil || v.sending || v.composer.Value() != "half a draft" {
		t.Fatal("enter sent the draft")
	}
	if s := workScreen(v); !strings.Contains(s, "nothing is running") {
		t.Errorf("no word on the empty strip:\n%s", s)
	}
	pressAll(t, v, "esc")
	if !v.composer.Focused() {
		t.Error("esc did not give the keyboard back")
	}
}

// TestChatWorkCannotStop: what cannot be stopped alone says so and never asks.
func TestChatWorkCannotStop(t *testing.T) {
	v := chatWorkFixture(t)
	v.askStopWork("test", "go test ./...")
	if v.work.ask != nil || !strings.Contains(v.status().text, "waiting on this") {
		t.Errorf("a blocking command: ask %v, note %q", v.work.ask, v.status().text)
	}
	v.work.list.Items[0].CanStop = false
	v.askStopWork("sub", "Look around")
	if v.work.ask != nil || !strings.Contains(v.status().text, "cannot stop one task") {
		t.Errorf("an agent without the request: ask %v, note %q", v.work.ask, v.status().text)
	}
}

// TestChatCallDetails: the command whole, its output followed to its end while
// it runs, and the pane staying open on how it ended.
func TestChatCallDetails(t *testing.T) {
	v := chatCallFixture(t)
	if s := workScreen(v); !strings.Contains(s, "the last line") || !strings.Contains(s, "running · background") {
		t.Fatalf("the live end is not on screen:\n%s", s)
	}
	pressAll(t, v, "g")
	if s := workScreen(v); !strings.Contains(s, "npm run dev -- --port 1") {
		t.Errorf("the command is not shown whole:\n%s", s)
	}
	gen := v.work.call.gen
	code := 3
	if cmd := v.applyCall(chatCallMsg{chatID: 1, gen: gen, call: &apiclient.ChatCall{
		CallID: "dev", Kind: apiclient.WorkCommand, Title: "npm run dev", State: "failed", ExitCode: &code, DurationMS: 12000, Output: "boom\n",
	}}); cmd != nil {
		t.Error("finished work is still polled")
	}
	if s := workScreen(v); !v.work.call.open || !strings.Contains(s, "failed · 12.0s · exit 3") || !strings.Contains(s, "boom") {
		t.Errorf("the ending is not shown:\n%s", s)
	}
	if v.applyCall(chatCallMsg{chatID: 1, gen: gen - 1, err: errors.New("late")}); v.work.call.err != "" {
		t.Error("a stale answer was applied")
	}
}

// TestChatCallSubagentDetails: the prompt, the activity without a rail, and
// the whole report — and no escape sequence of the agent's.
func TestChatCallSubagentDetails(t *testing.T) {
	v := chatWorkFixture(t)
	pressAll(t, v, "alt+j", "enter")
	v.applyCall(chatCallMsg{chatID: 1, gen: v.work.call.gen, call: &apiclient.ChatCall{
		CallID: "sub", Kind: apiclient.WorkSubagent, Title: "Look around", State: "completed", SubagentType: "Explore",
		ToolUses: 2, TotalTokens: 12000, Prompt: "Find the \x1b[2Jdoor", Report: "It is **here**.",
		Records: []apiclient.TranscriptRecord{
			{Type: "agent.tool_use", ParentCallID: "sub", Tools: []apiclient.TranscriptTool{{Name: "Grep", Summary: "door", CallID: "g"}}},
			{Type: "agent.tool_result", ParentCallID: "sub", Results: []apiclient.TranscriptToolResult{{CallID: "g", Verb: "found"}}},
		},
	}})
	raw := v.render(100, 30)
	s := ansi.Strip(raw)
	for _, want := range []string{"Subagent Look around", "completed · Explore · 2 tool uses · 12.0k tokens", "Find the", "✓ grep door · found", "It is here."} {
		if !strings.Contains(s, want) {
			t.Errorf("the details lack %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "┊") || strings.Contains(raw, "\x1b[2J") {
		t.Errorf("a rail or an agent's escape reached the pane:\n%s", s)
	}
}

// TestConversationLineOpensDetails: enter on a subagent's or a command's line
// opens the details and esc comes back to the conversation; any other call
// still expands in place (task 175, amending task 160 decision 4).
func TestConversationLineOpensDetails(t *testing.T) {
	v := chatWorkFixture(t)
	v.focusConversation()
	v.render(100, 30)
	lineOf := func(call string) int {
		for y, a := range v.anchors {
			if a.call == call {
				return y
			}
		}
		t.Fatalf("no line belongs to %q:\n%s", call, strings.Join(plainLines(v.lines), "\n"))
		return 0
	}
	for _, call := range []string{"sub", "dev", "test"} {
		v.moveCursor(lineOf(call))
		v.updateKey(registryKey(t, "enter"))
		if !v.work.call.open || v.work.call.callID != call || v.work.call.seq != 1 {
			t.Fatalf("enter on %q opened %+v", call, v.work.call.callID)
		}
		v.updateKey(registryKey(t, "esc"))
		if v.work.call.open || !v.convFocus || v.composer.Focused() {
			t.Fatal("esc did not come back to the conversation")
		}
	}
	v.moveCursor(lineOf("read"))
	v.updateKey(registryKey(t, "enter"))
	if v.work.call.open || len(v.expanded[v.chatID]) != 1 {
		t.Error("enter on a read did not expand it in place")
	}
}

// TestBackgroundCommandEndsInTheConversation: its end is one line, its start
// and vincent's own note none, and neither breaks a run of lines.
func TestBackgroundCommandEndsInTheConversation(t *testing.T) {
	recs := []apiclient.TranscriptRecord{
		{Type: recTask, CallID: "a", Description: "Serve", Background: true},
		{Type: recTask, CallID: "n", Description: "nested", Background: true, Nested: true, Status: "completed"},
		{Type: recTask, CallID: "f", Description: "foreground", Status: "completed"},
		{Type: recWorkFinished, CallID: "a", DurationMS: 1200, Output: "secret"},
		{Type: recTask, CallID: "a", Description: "Serve", Background: true, Status: "failed", DurationMS: 1200},
	}
	got := strings.Join(plainLines(outputLines(recs, levelNormal, 80, lineOpts{expandKey: "v"})), "\n")
	if got != "✗ failed · Serve · 1.2s" {
		t.Errorf("drawn:\n%s", got)
	}
	if got := outputLines(recs, levelQuiet, 80, lineOpts{expandKey: "v"}); len(got) != 0 {
		t.Errorf("quiet draws %q", got)
	}
}

// TestChatWorkClickOpensDetails: a click on a row opens it, in both layouts.
func TestChatWorkClickOpensDetails(t *testing.T) {
	v := chatWorkFixture(t)
	lines := strings.Split(workScreen(v), "\n")
	y := -1
	for i, l := range lines {
		// The conversation has a line for the command too; the strip's row is
		// the one that says how it runs.
		if strings.Contains(l, "npm run dev") && strings.Contains(l, "background · ") {
			y = i
		}
	}
	if y < 0 {
		t.Fatalf("no row to click:\n%s", strings.Join(lines, "\n"))
	}
	// framedView draws this content one row and column in.
	v.update(tea.MouseClickMsg{X: 10, Y: y + 1, Button: tea.MouseLeft})
	if !v.work.call.open || v.work.call.callID != "dev" {
		t.Fatalf("the click opened %q", v.work.call.callID)
	}
}

// TestChatWorkReadsCoalesce: a change that arrives during a read is read once
// after it, and a chunk about the list is never a line of the turn.
func TestChatWorkReadsCoalesce(t *testing.T) {
	v := chatWorkFixture(t)
	before := len(v.turnRecords[1])
	ch := make(chan apiclient.Note)
	for range 3 {
		v.applyChatNote(chatNoteMsg{chatID: 1, next: ch, note: apiclient.OutputNote{Type: apiclient.ChatWorkChunk, TurnID: 9, Offset: 1 << 30}})
	}
	if !v.work.loading || !v.work.stale || len(v.turnRecords[1]) != before {
		t.Fatalf("loading %v, stale %v, records %d → %d", v.work.loading, v.work.stale, before, len(v.turnRecords[1]))
	}
	if cmd := v.applyWork(chatWorkMsg{chatID: 1, work: &v.work.list}); cmd == nil || v.work.stale || !v.work.loading {
		t.Error("the change during the read was not read after it")
	}
	if v.applyWork(chatWorkMsg{chatID: 2, work: &apiclient.ChatWork{}}); len(v.work.list.Items) == 0 {
		t.Error("another chat's list was applied")
	}
}
