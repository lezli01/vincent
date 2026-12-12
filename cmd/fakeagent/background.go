package main

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"time"
)

// The `background` scenario (task 133): the model starts work in the
// background and ends its turn promising to report, the way claude 2.1.289
// writes it (internal/agent/claude/testdata/stream_background_2.1.289.jsonl).
// What happens next is the CLI's, and it depends on stdin, exactly as the
// real one's does:
//
//   - stdin still open when the work finishes: the work's task_updated and
//     task_notification, a woken model turn, and a second result;
//   - stdin closed first: the work is killed — task_updated `killed`,
//     task_notification `stopped` — and the process exits on the first
//     result, which is the hang-up vincent used to cause on every run.
//
// While stdin is open it answers stop_task and get_task_output about either
// task (task 175).
//
// FAKEAGENT_BACKGROUND_MS is how long the work takes (default 300 ms).
// FAKEAGENT_BACKGROUND_LINGER=1 starts a second task that never finishes on
// its own, the dev server nobody stopped, so only closing stdin ends the run.

const (
	fakeBackgroundTask   = "bfake0001"
	fakeBackgroundLinger = "bfake0002"
)

func background(rd *bufio.Reader) {
	lingering := os.Getenv("FAKEAGENT_BACKGROUND_LINGER") == "1"
	emitTaskStarted(fakeBackgroundTask, "Run the test suite")
	running := []string{fakeBackgroundTask}
	if lingering {
		emitTaskStarted(fakeBackgroundLinger, "Serve the app")
		running = append(running, fakeBackgroundLinger)
	}
	emitText("the suite is running in the background; I'll report when it finishes")
	emitResult("waiting on the suite", 100, 42, 0.01)

	work := envMillis("FAKEAGENT_BACKGROUND_MS")
	if work == 0 {
		work = 300 * time.Millisecond
	}
	requests, hangup := taskRequests(rd)
	finished := time.After(work)
	settle := func(id, patch, notification string) {
		running = slices.DeleteFunc(running, func(t string) bool { return t == id })
		emitTaskSettled(id, patch, notification)
	}
	for {
		select {
		case <-hangup:
			for len(running) > 0 {
				settle(running[0], "killed", "stopped")
			}
			return
		case req := <-requests:
			answerTaskRequest(req)
			if req.Request.Subtype == "stop_task" && slices.Contains(running, req.Request.TaskID) {
				// A stopped task settles and does not wake the model.
				settle(req.Request.TaskID, "killed", "stopped")
			}
		case <-finished:
			if !slices.Contains(running, fakeBackgroundTask) {
				continue
			}
			settle(fakeBackgroundTask, "completed", "completed")
			emitText("the suite passed")
			emitResult("the suite passed", 10, 5, 0.02)
		}
	}
}

// taskRequest is a control_request about one task (task 175), as captured
// against 2.1.346.
type taskRequest struct {
	ID      string `json:"request_id"`
	Request struct {
		Subtype string `json:"subtype"`
		TaskID  string `json:"task_id"`
	} `json:"request"`
}

// taskRequests reads stdin: the requests about a task as they arrive, and a
// hang-up at EOF, which is how the CLI learns no further user message is
// coming. A plain run has no stdin left to read: its prompt was all of it, so
// it is closed already.
func taskRequests(rd *bufio.Reader) (<-chan taskRequest, <-chan struct{}) {
	requests, done := make(chan taskRequest), make(chan struct{})
	if rd == nil {
		close(done)
		return requests, done
	}
	go func() {
		defer close(done)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			var req taskRequest
			if json.Unmarshal([]byte(line), &req) == nil && req.Request.TaskID != "" {
				requests <- req
			}
		}
	}()
	return requests, done
}

// answerTaskRequest is the CLI's reply: what the command has printed so far,
// or an empty success for a stop.
func answerTaskRequest(req taskRequest) {
	body := map[string]any{}
	if req.Request.Subtype == "get_task_output" {
		text := "ok  fake/pkg  0.1s\n"
		body = map[string]any{"output": text, "total_bytes": len(text), "truncated": false}
	}
	emit(map[string]any{"type": "control_response", "response": map[string]any{
		"subtype": "success", "request_id": req.ID, "response": body,
	}})
}

func emitTaskStarted(id, description string) {
	emit(map[string]any{
		"type": "system", "subtype": "task_started", "task_id": id,
		"tool_use_id": "toolu_" + id, "description": description,
		"task_type": "local_bash", "is_backgrounded": true,
	})
}

// emitTaskSettled is the pair claude writes when a task ends: the patch,
// then the notification the model is woken with.
func emitTaskSettled(id, patch, notification string) {
	emit(map[string]any{
		"type": "system", "subtype": "task_updated", "task_id": id,
		"patch": map[string]any{"status": patch},
	})
	emit(map[string]any{
		"type": "system", "subtype": "task_notification", "task_id": id,
		"tool_use_id": "toolu_" + id, "status": notification,
	})
}

// emitResult is a success result as a held run writes them: usage is the
// turn's own, total_cost_usd the process's running total.
func emitResult(text string, inTok, outTok int64, cost float64) {
	emit(map[string]any{
		"type": "result", "subtype": "success", "is_error": false,
		"result": text, "total_cost_usd": cost,
		"usage": map[string]int64{"input_tokens": inTok, "output_tokens": outTok},
	})
}
