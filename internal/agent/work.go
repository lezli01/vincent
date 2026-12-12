package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// ErrTaskControl is a run that cannot stop or read one task of its own: its
// CLI has no such request, refused it, or was started without the channel it
// travels on.
var ErrTaskControl = errors.New("the agent has no control over a single task")

// TaskController is implemented by a RunHandle whose CLI can act on one task
// of a live run (task 175, §9.1). Claude's is the one (§9.2); for the rest a
// client offers neither, because stopping one of several things by killing
// the whole process would be emulation.
type TaskController interface {
	// StopTask ends one background task and leaves the rest of the run alone.
	StopTask(ctx context.Context, taskID string) error
	// TaskOutput is what a background command has printed so far, and whether
	// the CLI cut it.
	TaskOutput(ctx context.Context, taskID string) (text string, truncated bool, err error)
}

// The kinds of Work.
const (
	WorkSubagent = "subagent"
	WorkCommand  = "command"
)

// Work is one thing a run is executing right now: a subagent, or a shell
// command (task 175).
type Work struct {
	// CallID is the tool call that started it, and TaskID the CLI's own id,
	// empty for work the CLI gives none.
	CallID string
	TaskID string
	Kind   string
	// Title is one line: a subagent's description, a command's text.
	Title     string
	AgentType string
	// Background is work the main loop is not waiting on.
	Background bool
	StartedAt  time.Time
	// LastTool, ToolUses and TotalTokens are a subagent's tally, zero where
	// the dialect reports none.
	LastTool    string
	ToolUses    int
	TotalTokens int64

	// nested is a command a subagent started; it is listed only once no
	// subagent is left to stand for it.
	nested bool
}

// WorkSet tracks what a run is executing, from its normalized events alone, so
// that every runner and every dialect shares one definition (task 175). It
// starts no goroutine and takes no lock: one goroutine feeds it, and a reader
// elsewhere takes the copies Items hands out. The zero value is ready.
type WorkSet struct {
	items []Work
	// waiting is a run that gave its answer and is held open for work still
	// out (§9.2, task 133).
	waiting bool
}

// Items is what is running, oldest first. A copy.
func (s *WorkSet) Items() []Work {
	agents := slices.ContainsFunc(s.items, func(w Work) bool { return w.Kind == WorkSubagent })
	out := make([]Work, 0, len(s.items))
	for _, w := range s.items {
		// A subagent's own command is part of that subagent's row. One it
		// left running behind it has no row to be part of.
		if w.nested && (agents || !w.Background) {
			continue
		}
		out = append(out, w)
	}
	return out
}

// Waiting reports that the agent has answered and only background work keeps
// the run open.
func (s *WorkSet) Waiting() bool { return s.waiting && len(s.items) > 0 }

func (s *WorkSet) find(callID string) int {
	if callID == "" {
		return -1
	}
	return slices.IndexFunc(s.items, func(w Work) bool { return w.CallID == callID })
}

func (s *WorkSet) remove(i int) { s.items = slices.Delete(s.items, i, i+1) }

// Observe folds one event in and reports whether the set changed, returning
// the work that ended on it.
func (s *WorkSet) Observe(ev Event, now time.Time) (changed bool, ended []Work) {
	if ev.ParentCallID != "" {
		return s.observeNested(ev), nil
	}
	switch ev.Type {
	case EventSubagentStarted, EventSubagentProgress, EventSubagentFinished:
		return s.observeSubagent(ev, now)
	case EventTask:
		return s.observeTask(ev, now)
	case EventToolResult:
		for _, r := range ev.Results {
			i := s.find(r.CallID)
			if i < 0 {
				continue
			}
			changed = true
			if w := &s.items[i]; r.Background || w.TaskID != "" {
				// The call returned and the task it started has not ended:
				// from here nothing waits on it.
				w.Background = true
				continue
			}
			ended = append(ended, s.items[i])
			s.remove(i)
		}
		return changed, ended
	case EventResult:
		// The main loop answered, so nothing it was blocked on is left; what
		// remains is background work, and the run now waits on that alone.
		for i := len(s.items) - 1; i >= 0; i-- {
			if !s.items[i].Background {
				ended = append(ended, s.items[i])
				s.remove(i)
			}
		}
		changed = len(ended) > 0 || len(s.items) > 0 && !s.waiting
		s.waiting = len(s.items) > 0
		return changed, ended
	}
	// One line can carry prose and calls at once (claude), and it normalizes
	// to its prose: the calls are read off the event whatever its type.
	if ev.Type == EventOutput || ev.Type == EventToolUse || len(ev.Tools) > 0 {
		changed, s.waiting = s.waiting, false
	}
	for _, t := range ev.Tools {
		if t.Command == "" || t.CallID == "" || s.find(t.CallID) >= 0 {
			continue
		}
		s.items = append(s.items, Work{
			CallID: t.CallID, Kind: WorkCommand, Title: oneLineCommand(t.Command), StartedAt: now,
		})
		changed = true
	}
	return changed, nil
}

// observeNested keeps a subagent's row current from the subagent's own
// records, for a dialect that reports no progress of its own (§9.9).
func (s *WorkSet) observeNested(ev Event) bool {
	i := s.find(ev.ParentCallID)
	if i < 0 || len(ev.Tools) == 0 {
		return false
	}
	last := ev.Tools[len(ev.Tools)-1].Name
	if s.items[i].LastTool == last {
		return false
	}
	s.items[i].LastTool = last
	return true
}

func (s *WorkSet) observeSubagent(ev Event, now time.Time) (bool, []Work) {
	sub := ev.Subagent
	if sub == nil || sub.CallID == "" {
		return false, nil
	}
	i := s.find(sub.CallID)
	if ev.Type == EventSubagentFinished {
		if i < 0 {
			return false, nil
		}
		w := s.items[i]
		s.remove(i)
		return true, []Work{w}
	}
	if i < 0 {
		if ev.Type == EventSubagentProgress {
			return false, nil // one that already ended
		}
		s.items = append(s.items, Work{CallID: sub.CallID, StartedAt: now})
		i = len(s.items) - 1
	}
	w := &s.items[i]
	w.Kind = WorkSubagent
	if ev.Type == EventSubagentStarted {
		w.Title, w.AgentType = OneLine(sub.Description, ToolSummaryMax), sub.AgentType
		w.Background, w.TaskID = sub.Background, sub.TaskID
		return true, nil
	}
	w.LastTool, w.ToolUses, w.TotalTokens = sub.LastTool, sub.ToolUses, sub.TotalTokens
	return true, nil
}

func (s *WorkSet) observeTask(ev Event, now time.Time) (bool, []Work) {
	t := ev.Task
	if t == nil || t.CallID == "" {
		return false, nil
	}
	i := s.find(t.CallID)
	if t.Status != "" {
		if i < 0 {
			return false, nil
		}
		w := s.items[i]
		if !w.Background && !w.nested {
			// A command the main loop waits on ends with its call's result.
			s.items[i].TaskID = ""
			return false, nil
		}
		s.remove(i)
		return true, []Work{w}
	}
	if i < 0 {
		s.items = append(s.items, Work{
			CallID: t.CallID, Kind: WorkCommand, Title: OneLine(t.Description, ToolSummaryMax), StartedAt: now,
		})
		i = len(s.items) - 1
	}
	w := &s.items[i]
	w.TaskID, w.Background, w.nested = t.TaskID, t.Background, t.Nested
	return true, nil
}

// oneLineCommand is a command as a row's title: its first line, so a script's
// own line breaks do not run together into something nobody typed.
func oneLineCommand(cmd string) string {
	first, _, more := strings.Cut(strings.TrimSpace(cmd), "\n")
	if more {
		first += " …"
	}
	return OneLine(first, ToolSummaryMax)
}
