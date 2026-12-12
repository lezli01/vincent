package agent

import (
	"strings"
	"testing"
	"time"
)

func command(id, cmd string) Event {
	return Event{Type: EventToolUse, Tools: []ToolUse{{Name: "Bash", CallID: id, Command: cmd}}}
}

func result(id string) Event {
	return Event{Type: EventToolResult, Results: []ToolResult{{CallID: id}}}
}

func workIDs(s *WorkSet) string {
	ids := make([]string, 0, len(s.Items()))
	for _, w := range s.Items() {
		id := w.CallID
		if w.Background {
			id += "&"
		}
		ids = append(ids, id)
	}
	return strings.Join(ids, " ")
}

func TestWorkSetBlockingCommand(t *testing.T) {
	var s WorkSet
	t0 := time.Unix(100, 0)
	if changed, _ := s.Observe(Event{Type: EventToolUse, Tools: []ToolUse{{Name: "Read", CallID: "r"}}}, t0); changed {
		t.Error("a read is not work")
	}
	s.Observe(command("a", "go test ./...\necho done"), t0)
	if got := s.Items(); len(got) != 1 || got[0].Title != "go test ./... …" || got[0].Background || !got[0].StartedAt.Equal(t0) {
		t.Fatalf("items = %+v", got)
	}
	changed, ended := s.Observe(result("a"), t0.Add(time.Second))
	if !changed || len(ended) != 1 || ended[0].CallID != "a" || len(s.Items()) != 0 {
		t.Errorf("the result left %q (ended %+v)", workIDs(&s), ended)
	}
}

// TestWorkSetBackgroundedCall: a call that returns while its task runs on goes
// from blocking to background instead of ending.
func TestWorkSetBackgroundedCall(t *testing.T) {
	var s WorkSet
	now := time.Unix(0, 0)
	s.Observe(command("a", "npm run dev"), now)
	s.Observe(Event{Type: EventTask, Task: &Task{CallID: "a", TaskID: "t1", Background: true}}, now)
	s.Observe(Event{Type: EventToolResult, Results: []ToolResult{{CallID: "a", Background: true}}}, now)
	if got := workIDs(&s); got != "a&" || s.Waiting() {
		t.Fatalf("items = %q, waiting %v", got, s.Waiting())
	}
	if changed, _ := s.Observe(Event{Type: EventResult}, now); !changed || !s.Waiting() {
		t.Error("the answer over running work did not start a wait")
	}
	if changed, _ := s.Observe(Event{Type: EventOutput}, now); !changed || s.Waiting() {
		t.Error("the model speaking again did not end the wait")
	}
	_, ended := s.Observe(Event{Type: EventTask, Task: &Task{CallID: "a", Status: "completed"}}, now)
	if len(ended) != 1 || len(s.Items()) != 0 {
		t.Errorf("the task's end left %q", workIDs(&s))
	}
}

// TestWorkSetForegroundTask: claude reports a long foreground command as a
// task too, and that task's end is not the call's.
func TestWorkSetForegroundTask(t *testing.T) {
	var s WorkSet
	now := time.Unix(0, 0)
	s.Observe(command("a", "make"), now)
	s.Observe(Event{Type: EventTask, Task: &Task{CallID: "a", TaskID: "t1"}}, now)
	s.Observe(Event{Type: EventTask, Task: &Task{CallID: "a", TaskID: "t1", Status: "completed"}}, now)
	if got := workIDs(&s); got != "a" {
		t.Fatalf("items = %q, want the call still listed until its result", got)
	}
	if _, ended := s.Observe(result("a"), now); len(ended) != 1 {
		t.Error("the result did not end it")
	}
}

// TestWorkSetSubagent: the subagent's row carries its tally, its own commands
// get no row, and one it leaves running gets one once it is gone.
func TestWorkSetSubagent(t *testing.T) {
	var s WorkSet
	now := time.Unix(0, 0)
	s.Observe(Event{Type: EventSubagentStarted, Subagent: &Subagent{CallID: "s", Description: "Look", AgentType: "Explore", Background: true}}, now)
	s.Observe(Event{Type: EventSubagentProgress, Subagent: &Subagent{CallID: "s", LastTool: "Grep", ToolUses: 3, TotalTokens: 900}}, now)
	nested := command("n", "sleep 40")
	nested.ParentCallID = "s"
	s.Observe(nested, now)
	s.Observe(Event{Type: EventTask, Task: &Task{CallID: "n", TaskID: "t2", Description: "nap", Background: true, Nested: true}}, now)
	items := s.Items()
	if len(items) != 1 || items[0].ToolUses != 3 || items[0].TotalTokens != 900 || items[0].LastTool != "Bash" || items[0].AgentType != "Explore" {
		t.Fatalf("items = %+v, want the subagent alone", items)
	}
	s.Observe(Event{Type: EventSubagentFinished, Subagent: &Subagent{CallID: "s", Status: "completed"}}, now)
	if got := workIDs(&s); got != "n&" {
		t.Errorf("items after the subagent = %q, want the command it left", got)
	}
	if changed, _ := s.Observe(Event{Type: EventSubagentProgress, Subagent: &Subagent{CallID: "s"}}, now); changed {
		t.Error("late progress brought an ended subagent back")
	}
}

// TestWorkSetResultClearsBlocking: a dialect that lost a call's outcome must
// not leave it listed once the agent has answered.
func TestWorkSetResultClearsBlocking(t *testing.T) {
	var s WorkSet
	now := time.Unix(0, 0)
	s.Observe(command("a", "ls"), now)
	if changed, ended := s.Observe(Event{Type: EventResult}, now); !changed || len(ended) != 1 || s.Waiting() || len(s.Items()) != 0 {
		t.Errorf("items = %q, waiting %v", workIDs(&s), s.Waiting())
	}
}
