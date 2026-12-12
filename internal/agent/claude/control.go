package claude

// Control over one task of a live run (spec §9.2, task 175). The CLI answers
// two control requests about the work it tracks by task_id, both captured
// against 2.1.346: `stop_task` ends one background command or subagent and
// leaves the rest running, and `get_task_output` returns what a background
// command has printed so far — still after it ended, when the text closes
// with the CLI's own `[exited with code N]`. They travel on the stdin an
// input-mode run retains, so a run without one has no task control, and
// neither does one inside a container need a path mapped out of it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lezli01/vincent/internal/agent"
)

// controlPrefix marks a request id as one of vincent's task requests.
const controlPrefix = "vincent-task-"

// stopGrace is how long a held run stays open once everything it waited on
// is gone and the last of it went because vincent stopped it. The CLI wakes
// the model for a task that finished and not for one that was stopped, so
// without this the run would sit out the whole background wait. A wake for
// another task that finished at the same moment starts within a fraction of
// a second (0.2 s in the capture) and cancels it.
const stopGrace = 3 * time.Second

// taskControl correlates the requests with their replies. The zero value is
// ready.
type taskControl struct {
	mu      sync.Mutex
	seq     int
	waiting map[string]chan controlReply
	stopped map[string]bool
}

type controlReply struct {
	Subtype   string          `json:"subtype"`
	RequestID string          `json:"request_id"`
	Response  json.RawMessage `json:"response"`
	Error     string          `json:"error"`
}

// open registers a request and returns its id and where its reply arrives.
func (c *taskControl) open() (string, chan controlReply) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	id := controlPrefix + strconv.Itoa(c.seq)
	ch := make(chan controlReply, 1)
	if c.waiting == nil {
		c.waiting = map[string]chan controlReply{}
	}
	c.waiting[id] = ch
	return id, ch
}

func (c *taskControl) close(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.waiting, id)
}

// reply reports whether line answers one of vincent's requests, handing it to
// the caller still waiting for it, if any.
func (c *taskControl) reply(line []byte) bool {
	if !strings.Contains(string(line[:min(len(line), 256)]), controlPrefix) {
		return false
	}
	var msg struct {
		Type     string       `json:"type"`
		Response controlReply `json:"response"`
	}
	if err := json.Unmarshal(line, &msg); err != nil || msg.Type != "control_response" ||
		!strings.HasPrefix(msg.Response.RequestID, controlPrefix) {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch := c.waiting[msg.Response.RequestID]; ch != nil {
		ch <- msg.Response
		delete(c.waiting, msg.Response.RequestID)
	}
	return true
}

func (c *taskControl) markStopped(taskID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped == nil {
		c.stopped = map[string]bool{}
	}
	c.stopped[taskID] = true
}

func (c *taskControl) wasStopped(taskID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopped[taskID]
}

// observeSettled shortens a hold that has nothing left to wait for because
// its last tasks were stopped (stopGrace). Stopping a subagent settles the
// shells it started too, in either order, so what is remembered is that a
// stop happened during this hold and not which task went last.
func (r *run) observeSettled(taskID string) {
	if taskID == "" || !r.holding {
		return
	}
	if r.control.wasStopped(taskID) {
		r.stopSettled = true
	}
	if r.stopSettled && !r.woken && r.background.outstanding() == 0 {
		r.hold.Reset(min(stopGrace, r.bgWait))
	}
}

// wake records that the CLI opened a new turn during a hold, which it does
// with an init line well before the model's first word. A shortened hold goes
// back to the whole wait, so it cannot cut the turn it was cancelled by.
func (r *run) wake() {
	if !r.holding {
		return
	}
	r.woken = true
	if r.stopSettled {
		r.hold.Reset(r.bgWait)
	}
}

// ask writes one control request and waits for its reply.
func (r *run) ask(ctx context.Context, request map[string]any) (json.RawMessage, error) {
	if !r.inputMode || r.stdin == nil {
		return nil, agent.ErrTaskControl
	}
	id, ch := r.control.open()
	defer r.control.close(id)
	line, err := json.Marshal(map[string]any{
		"type": "control_request", "request_id": id, "request": request,
	})
	if err != nil {
		return nil, fmt.Errorf("render control request: %w", err)
	}
	r.stdinMu.Lock()
	_, err = r.stdin.Write(append(line, '\n'))
	r.stdinMu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("write control request: %w", err)
	}
	select {
	case rep := <-ch:
		if rep.Subtype != "success" {
			return nil, fmt.Errorf("%w: %s", agent.ErrTaskControl, rep.Error)
		}
		return rep.Response, nil
	case <-r.readerDone:
		return nil, errors.New("the claude run ended")
	case <-ctx.Done():
		return nil, fmt.Errorf("claude did not answer: %w", ctx.Err())
	}
}

// StopTask implements agent.TaskController.
func (r *run) StopTask(ctx context.Context, taskID string) error {
	// Before the write: the task can settle before the reply is read.
	r.control.markStopped(taskID)
	_, err := r.ask(ctx, map[string]any{"subtype": "stop_task", "task_id": taskID})
	return err
}

// TaskOutput implements agent.TaskController.
func (r *run) TaskOutput(ctx context.Context, taskID string) (string, bool, error) {
	raw, err := r.ask(ctx, map[string]any{"subtype": "get_task_output", "task_id": taskID})
	if err != nil {
		return "", false, err
	}
	var out struct {
		Output    string `json:"output"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", false, fmt.Errorf("decode task output: %w", err)
	}
	return out.Output, out.Truncated, nil
}
