package chatrun

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lezli01/vincent/internal/agent"
	"github.com/lezli01/vincent/internal/chatstate"
	"github.com/lezli01/vincent/internal/store"
)

// TestStoppingBackgroundWork is task 175 end to end in the runner: the work
// is listed while the turn waits on it, its output is readable, one stop ends
// it, and the turn then ends as done without sitting out the wait.
func TestStoppingBackgroundWork(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKEAGENT_SCENARIO", "background")
	t.Setenv("FAKEAGENT_BACKGROUND_MS", "120000")
	c := h.chat(t)
	turn, err := h.runner.Send(t.Context(), c.ID, "run the suite")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	var work ChatWork
	waitFor(t, func() bool { work = h.runner.Work(c.ID); return work.Waiting })
	if len(work.Items) != 1 || !work.CanStop || work.TurnID != turn.ID {
		t.Fatalf("work = %+v", work)
	}
	it := work.Items[0]
	if it.Kind != agent.WorkCommand || it.Title != "Run the test suite" || !it.Background || it.CallID != "toolu_bfake0001" {
		t.Fatalf("item = %+v", it)
	}
	if out, _, err := h.runner.WorkOutput(t.Context(), c.ID, it.CallID); err != nil || out != "ok  fake/pkg  0.1s\n" {
		t.Errorf("WorkOutput = %q, %v", out, err)
	}
	if err := h.runner.StopWork(t.Context(), c.ID, "toolu_other"); !errors.Is(err, ErrNoSuchWork) {
		t.Errorf("stopping unknown work = %v", err)
	}
	if err := h.runner.StopWork(t.Context(), c.ID, it.CallID); err != nil {
		t.Fatalf("StopWork: %v", err)
	}
	var done *store.ChatTurn
	waitFor(t, func() bool {
		got, err := h.store.GetChatTurn(t.Context(), turn.ID)
		if err != nil {
			t.Fatalf("GetChatTurn: %v", err)
		}
		done = got
		return chatstate.TurnTerminal(got.State)
	})
	if done.State != chatstate.TurnDone || done.ResultText != "waiting on the suite" {
		t.Errorf("turn = %s %q, want done on the answer it had given", done.State, done.ResultText)
	}
	if got := h.runner.Work(c.ID); got.Waiting || len(got.Items) != 0 || got.TurnID != 0 {
		t.Errorf("work after the turn = %+v", got)
	}
	if err := h.runner.StopWork(t.Context(), c.ID, it.CallID); !errors.Is(err, ErrNoLiveTurn) {
		t.Errorf("stopping after the turn = %v", err)
	}

	// The note keeps what the command had printed: nothing on the stream
	// does, and the CLI that knew is gone.
	raw, err := os.ReadFile(filepath.Join(h.runner.transcriptDir(c.ID), "1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var noted bool
	for line := range strings.Lines(string(raw)) {
		var n struct {
			Type, Output string
			CallID       string `json:"call_id"`
		}
		if json.Unmarshal([]byte(line), &n) == nil && n.Type == "vincent."+WorkNote {
			noted = n.CallID == it.CallID && n.Output == "ok  fake/pkg  0.1s\n"
		}
	}
	if !noted {
		t.Errorf("no work_finished note with the output in:\n%s", raw)
	}

	// The wait starting and ending is durable, and nothing between is.
	events, err := h.store.ListEvents(t.Context(), store.EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var waits []string
	for _, ev := range events {
		if ev.Type == store.EventChatWork {
			var p struct {
				Waiting bool  `json:"waiting"`
				TurnID  int64 `json:"turn_id"`
			}
			if err := json.Unmarshal(ev.Payload, &p); err != nil || p.TurnID != turn.ID {
				t.Errorf("payload %s: %v", ev.Payload, err)
			}
			waits = append(waits, map[bool]string{true: "on", false: "off"}[p.Waiting])
		}
	}
	if got := strings.Join(waits, " "); got != "on off" {
		t.Errorf("chat.work_changed = %q, want one wait on and off", got)
	}
}

func TestTailBytes(t *testing.T) {
	if s, cut := TailBytes("abc", 3); s != "abc" || cut {
		t.Errorf("short = %q %v", s, cut)
	}
	s, cut := TailBytes("aéé", 3)
	if !cut || !utf8.ValidString(s) || s != "é" {
		t.Errorf("cut = %q %v, want a whole character", s, cut)
	}
}
