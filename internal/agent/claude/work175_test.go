package claude

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/agent"
)

const taskControlFixture = "stream_task_control_2.1.346.jsonl"

// TestWorkSetOverTheRealStream walks the capture — a background command, a
// background subagent that starts one of its own, and a monitor — and checks
// what is listed at the moments a reader would look.
func TestWorkSetOverTheRealStream(t *testing.T) {
	var (
		p     streamParser
		set   agent.WorkSet
		at    = time.Unix(0, 0)
		ended []string
		waits []string
	)
	titles := func() string {
		out := make([]string, 0, 3)
		for _, w := range set.Items() {
			if !w.Background {
				t.Errorf("%q is listed as blocking; everything here is background", w.Title)
			}
			out = append(out, w.Kind+":"+w.Title)
		}
		return strings.Join(out, " | ")
	}
	for _, line := range fixtureLines(t, taskControlFixture) {
		ev := p.parse(line)
		_, done := set.Observe(ev, at)
		for _, w := range done {
			ended = append(ended, w.Title)
		}
		if ev.Type == agent.EventResult {
			if !set.Waiting() {
				t.Error("a result over running work is not a wait")
			}
			waits = append(waits, titles())
		}
		if ev.Type == agent.EventOutput && ev.ParentCallID == "" && set.Waiting() {
			t.Error("still waiting after the model spoke again")
		}
	}
	const shell, sub, mon = "command:echo hello; sleep 12; echo bye; exit 3", "subagent:Sleeper",
		"command:while true; do echo tick; sleep 30; done"
	want := []string{
		shell + " | " + sub + " | " + mon,
		shell + " | " + sub + " | " + mon,
		shell + " | " + mon, // the subagent and the command it left were stopped
		mon, mon, mon, mon,
	}
	if strings.Join(waits, "\n") != strings.Join(want, "\n") {
		t.Errorf("listed at each result:\n%s\nwant:\n%s", strings.Join(waits, "\n"), strings.Join(want, "\n"))
	}
	if len(ended) != 3 || ended[0] != "Sleeper" {
		t.Errorf("ended = %q", ended)
	}
}

// TestTaskLinesCarryWhatTheStartSaid: an end names neither the task's type
// nor its description; the parser remembers them from the start.
func TestTaskLinesCarryWhatTheStartSaid(t *testing.T) {
	var last *agent.Task
	var p streamParser
	for _, line := range fixtureLines(t, taskControlFixture) {
		if ev := p.parse(line); ev.Type == agent.EventTask && ev.Task.Status == "failed" {
			last = ev.Task
		}
	}
	if last == nil || last.TaskID != "bghleq9n3" || !last.Background || last.Nested ||
		last.Description != "Background: echo, sleep 12, echo, exit 3" || last.Duration != 12017*time.Millisecond ||
		!strings.Contains(last.Summary, "exit code 3") {
		t.Fatalf("the failed command's end = %+v", last)
	}
}

// startAndHold starts the background scenario and returns once the run is
// held on its first result.
func startAndHold(t *testing.T, env ...string) (agent.RunHandle, <-chan []agent.Event) {
	t.Helper()
	h := startBackgroundRun(t, time.Minute, append(env, "FAKEAGENT_BACKGROUND_MS=60000")...)
	held, all := make(chan struct{}), make(chan []agent.Event, 1)
	go func() {
		var events []agent.Event
		for ev := range h.Events() {
			events = append(events, ev)
			if ev.Type == agent.EventResult && countResults(events) == 1 {
				close(held)
			}
		}
		all <- events
	}()
	<-held
	return h, all
}

// TestStoppingTheLastTaskEndsTheHold: the CLI does not wake the model for a
// task vincent stopped, so a run with nothing left to wait for ends after
// the grace instead of sitting out the whole background wait.
func TestStoppingTheLastTaskEndsTheHold(t *testing.T) {
	h, all := startAndHold(t)
	ctl, ok := h.(agent.TaskController)
	if !ok {
		t.Fatal("a claude run has no task control")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	out, cut, err := ctl.TaskOutput(ctx, "bfake0001")
	if err != nil || cut || out != "ok  fake/pkg  0.1s\n" {
		t.Fatalf("TaskOutput = %q, %v, %v", out, cut, err)
	}
	start := time.Now()
	if err := ctl.StopTask(ctx, "bfake0001"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	events := <-all
	if took := time.Since(start); took > 40*time.Second {
		t.Errorf("the run ended %s after the stop; the grace should have ended it", took)
	}
	res, err := h.Wait()
	if err != nil || res.IsError || res.ResultText != "waiting on the suite" {
		t.Fatalf("Wait = %+v, %v; want a success on the first answer", res, err)
	}
	for _, ev := range events {
		if strings.Contains(string(ev.Raw), "control_response") {
			t.Errorf("the reply to vincent's own request reached the stream: %s", ev.Raw)
		}
	}
}

// TestStoppingOneOfTwoKeepsTheHold: work is still out, so the run waits on.
func TestStoppingOneOfTwoKeepsTheHold(t *testing.T) {
	h, all := startAndHold(t, "FAKEAGENT_BACKGROUND_LINGER=1")
	if err := h.(agent.TaskController).StopTask(t.Context(), "bfake0001"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	select {
	case <-all:
		t.Fatal("the run ended with a task still running")
	case <-time.After(stopGrace + time.Second):
	}
	_ = h.Kill()
	<-all
	if _, err := h.Wait(); err != nil {
		t.Logf("Wait after the kill: %v", err)
	}
}

// TestTaskControlAfterTheRun: a request on a run that has ended fails at once
// rather than waiting for a reply nobody will send.
func TestTaskControlAfterTheRun(t *testing.T) {
	h := startBackgroundRun(t, 0)
	drain(t, h)
	if err := h.(agent.TaskController).StopTask(t.Context(), "bfake0001"); err == nil {
		t.Error("stopping a task of an ended run succeeded")
	}
	_, _ = h.Wait()
}

// TestTaskControlRefusal: an error reply is ErrTaskControl with the CLI's
// reason, and a reply to somebody else's request is not vincent's.
func TestTaskControlRefusal(t *testing.T) {
	var c taskControl
	if c.reply([]byte(`{"type":"control_response","response":{"subtype":"success","request_id":"other"}}`)) {
		t.Error("swallowed a reply to a request vincent never made")
	}
	id, ch := c.open()
	if !c.reply([]byte(`{"type":"control_response","response":{"subtype":"error","request_id":"` + id + `","error":"no shell"}}`)) {
		t.Fatal("did not take its own reply")
	}
	if rep := <-ch; rep.Subtype != "error" || rep.Error != "no shell" {
		t.Errorf("reply = %+v", rep)
	}
	r := &run{}
	if err := r.StopTask(t.Context(), "x"); !errors.Is(err, agent.ErrTaskControl) {
		t.Errorf("a run with no stdin: %v, want ErrTaskControl", err)
	}
}
