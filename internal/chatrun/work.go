package chatrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/lezli01/vincent/internal/agent"
	"github.com/lezli01/vincent/internal/events"
	"github.com/lezli01/vincent/internal/store"
	"github.com/lezli01/vincent/internal/transcript"
)

// What a live turn is executing right now (task 175, §5.5): the subagents and
// shell commands the main loop started, and whether the agent has already
// answered and only background work keeps the turn open. The daemon owns the
// list because a client that joins mid-turn cannot rebuild it — the start of a
// long command may be far behind the transcript tail it read.
//
// The list is memory only. It describes a process this daemon holds, and a
// turn whose daemon died is `interrupted` with nothing left running.

// WorkChunk is the live-output chunk published whenever the list changes. It
// carries no list: a client re-reads GET /v1/chats/{id}/work, so the wire
// shape has one definition and a dropped chunk costs nothing but its delay.
const WorkChunk = "chat.work"

// WorkNote is the transcript annotation that records how long a piece of work
// ran and, for a background command, what it had printed: no dialect puts
// either on the stream.
const WorkNote = "work_finished"

// WorkOutputMax caps the output a WorkNote keeps and a details read serves, in
// bytes. The end is what is kept: a test run says how it went last.
const WorkOutputMax = 64 * 1024

const (
	// shortestNoted is the shortest work worth an annotation on duration
	// alone; most commands of a turn end well inside it.
	shortestNoted = time.Second
	// taskControlTimeout bounds one request to the agent CLI about a task.
	taskControlTimeout = 5 * time.Second
)

// ErrNoSuchWork is a stop or an output read for a call that is not running.
var ErrNoSuchWork = errors.New("that work is not running")

// ChatWork is one read of what a chat's live turn is executing.
type ChatWork struct {
	TurnID int64
	// Waiting is a turn whose agent has answered and which is held open for
	// the background work in Items (§9.2, task 133).
	Waiting bool
	Items   []agent.Work
	// CanStop says the turn's agent can end one background item (§9.1's
	// TaskController).
	CanStop bool
}

// turnWork is a live turn's tracker: set belongs to consume's goroutine, and
// items and waiting are the copy every other goroutine reads.
type turnWork struct {
	set agent.WorkSet

	mu      sync.Mutex
	items   []agent.Work
	waiting bool
}

func (w *turnWork) snapshot() ([]agent.Work, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.items, w.waiting
}

// publishSnapshot refreshes the readers' copy and reports whether the waiting
// state flipped.
func (w *turnWork) publishSnapshot() (flipped bool) {
	items, waiting := w.set.Items(), w.set.Waiting()
	w.mu.Lock()
	defer w.mu.Unlock()
	flipped = waiting != w.waiting
	w.items, w.waiting = items, waiting
	return flipped
}

// Work is what the chat's live turn is executing; the zero value when nothing
// is.
func (r *Runner) Work(chatID int64) ChatWork {
	r.mu.Lock()
	live := r.live[chatID]
	r.mu.Unlock()
	if live == nil {
		return ChatWork{}
	}
	items, waiting := live.work.snapshot()
	_, ok := live.handle.(agent.TaskController)
	return ChatWork{TurnID: live.turnID, Waiting: waiting, Items: items, CanStop: ok}
}

// liveTask resolves a running call to the handle that controls it.
func (r *Runner) liveTask(chatID int64, callID string) (agent.TaskController, agent.Work, error) {
	r.mu.Lock()
	live := r.live[chatID]
	r.mu.Unlock()
	if live == nil {
		return nil, agent.Work{}, ErrNoLiveTurn
	}
	items, _ := live.work.snapshot()
	for _, w := range items {
		if w.CallID != callID {
			continue
		}
		ctl, ok := live.handle.(agent.TaskController)
		if !ok || w.TaskID == "" || !w.Background {
			return nil, w, agent.ErrTaskControl
		}
		return ctl, w, nil
	}
	return nil, agent.Work{}, ErrNoSuchWork
}

// StopWork ends one background subagent or command of the chat's live turn and
// leaves the turn running. The list drops it when the agent CLI reports the
// ending, not here: the CLI is what knows.
func (r *Runner) StopWork(ctx context.Context, chatID int64, callID string) error {
	ctl, w, err := r.liveTask(chatID, callID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, taskControlTimeout)
	defer cancel()
	return ctl.StopTask(ctx, w.TaskID)
}

// WorkOutput is what a running background command has printed so far, cut to
// its last WorkOutputMax bytes.
func (r *Runner) WorkOutput(ctx context.Context, chatID int64, callID string) (string, bool, error) {
	ctl, w, err := r.liveTask(chatID, callID)
	if err != nil {
		return "", false, err
	}
	if w.Kind != agent.WorkCommand {
		return "", false, agent.ErrTaskControl
	}
	ctx, cancel := context.WithTimeout(ctx, taskControlTimeout)
	defer cancel()
	text, cut, err := ctl.TaskOutput(ctx, w.TaskID)
	if err != nil {
		return "", false, err
	}
	tail, trimmed := TailBytes(text, WorkOutputMax)
	return tail, cut || trimmed, nil
}

// TailBytes is the last n bytes of s, starting on a whole character, and
// whether anything was cut.
func TailBytes(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	at := len(s) - n
	for at < len(s) && s[at]&0xC0 == 0x80 {
		at++
	}
	return s[at:], true
}

// observeWork folds one event into the live turn's list, announces a change
// and annotates whatever ended. captures counts the reads still out.
func (r *Runner) observeWork(
	live *liveTurn, chat *store.Chat, turn *store.ChatTurn, ev agent.Event,
	tr *transcript.Writer, captures *sync.WaitGroup,
) {
	now := r.deps.Now()
	changed, ended := live.work.set.Observe(ev, now)
	for _, w := range ended {
		r.noteWork(live, w, now.Sub(w.StartedAt), tr, captures)
	}
	if !changed {
		return
	}
	if live.work.publishSnapshot() {
		// Durable because a board has to hear it: it subscribes to events,
		// not to every chat's output. Only the flip — once or twice a turn —
		// costs a row; the list itself moves with every command.
		if err := r.deps.Store.RecordChatWork(r.persist, chat.ID, turn.ID, live.work.waiting); err != nil {
			r.deps.Logger.Warn("chat work event not recorded", "chat", chat.ID, "error", err)
		}
	}
	if r.deps.Events != nil {
		r.deps.Events.PublishOutput(chatOutputKey(chat.ID), events.Chunk{
			Type: WorkChunk, Payload: map[string]any{"chat_id": chat.ID, "turn_id": turn.ID},
		})
	}
}

// noteWork annotates a finished piece of work. A background command's output
// is asked for here, while the CLI that holds it is still running, on a
// goroutine of its own: the answer arrives on the stream consume is reading.
func (r *Runner) noteWork(
	live *liveTurn, w agent.Work, ran time.Duration, tr *transcript.Writer, captures *sync.WaitGroup,
) {
	fields := map[string]any{"call_id": w.CallID, "duration_ms": ran.Milliseconds()}
	ctl, ok := live.handle.(agent.TaskController)
	if !ok || w.Kind != agent.WorkCommand || w.TaskID == "" || !w.Background {
		if ran >= shortestNoted {
			tr.Note(WorkNote, fields)
		}
		return
	}
	captures.Add(1)
	go func() {
		defer captures.Done()
		ctx, cancel := context.WithTimeout(r.base, taskControlTimeout)
		defer cancel()
		if text, cut, err := ctl.TaskOutput(ctx, w.TaskID); err == nil {
			tail, trimmed := TailBytes(text, WorkOutputMax)
			fields["output"] = tail
			if cut || trimmed {
				fields["truncated"] = true
			}
		}
		tr.Note(WorkNote, fields)
	}()
}
