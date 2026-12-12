package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lezli01/vincent/internal/agent"
	"github.com/lezli01/vincent/internal/agent/claude"
	"github.com/lezli01/vincent/internal/agent/codex"
	"github.com/lezli01/vincent/internal/agent/copilot"
	"github.com/lezli01/vincent/internal/agent/cursor"
)

// readCall reads one call from an adapter's capture, with extra lines after it.
func readCall(t *testing.T, parse agent.LineParser, fixture, callID string, extra ...string) *chatCallResponse {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "agent", filepath.FromSlash(fixture)))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "1.jsonl")
	text := strings.TrimRight(string(data), "\n") + "\n"
	for _, l := range extra {
		text += l + "\n"
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := readChatCall(path, parse, callID)
	if err != nil {
		t.Fatalf("readChatCall: %v", err)
	}
	return out
}

const claudeControl = "claude/testdata/stream_task_control_2.1.346.jsonl"

func newClaudeParser() agent.LineParser {
	return claude.New(func() string { return "" }).NewLineParser()
}

// TestChatCallBackgroundCommand: the whole command, how it ended in the CLI's
// words, and — from vincent's own note, since no dialect streams it — what it
// printed.
func TestChatCallBackgroundCommand(t *testing.T) {
	const id = "toolu_01N5JrDrQibzAC1r1TuXmD51"
	got := readCall(t, newClaudeParser(), claudeControl, id,
		`{"type":"vincent.work_finished","call_id":"`+id+`","duration_ms":12100,"output":"hello\nbye\n","truncated":true}`,
		`{"type":"vincent.work_finished","call_id":"toolu_other","duration_ms":1,"output":"not this one"}`)
	if got == nil || got.Kind != agent.WorkCommand || got.Command != "echo hello; sleep 12; echo bye; exit 3" ||
		!got.Background || got.State != "failed" || !strings.Contains(got.Summary, "exit code 3") || got.DurationMS != 12017 {
		t.Fatalf("call = %+v", got)
	}
	if got.Output != "hello\nbye\n" || !got.OutputTruncated {
		t.Errorf("output = %q, truncated %v", got.Output, got.OutputTruncated)
	}
	if strings.Contains(got.Output+got.Summary+got.Report, "Output is being written to") {
		t.Error("the CLI's note to its own model is shown to the reader")
	}
}

// TestChatCallSubagent: the prompt it was given, its own records and no one
// else's, its tally and its whole report.
func TestChatCallSubagent(t *testing.T) {
	got := readCall(t, newClaudeParser(), claudeControl, "toolu_012fKsb8mjTMQpGx713rsGDM")
	if got == nil || got.Kind != agent.WorkSubagent || got.Title != "Sleeper" || got.AgentType != "general-purpose" ||
		got.Prompt != "Run the Bash command: sleep 40, then say done" || got.State != "completed" || got.ToolUses != 2 {
		t.Fatalf("call = %+v", got)
	}
	if !strings.HasPrefix(got.Report, "The 40-second sleep is running") || len(got.Records) < 5 {
		t.Errorf("report %q with %d records", got.Report, len(got.Records))
	}
	for _, r := range got.Records {
		if l, ok := r.(normalizedLine); ok && l.ParentCallID != "toolu_012fKsb8mjTMQpGx713rsGDM" {
			t.Errorf("record of another call: %+v", l)
		}
	}
}

// TestChatCallStillRunning: the monitor never ends in the capture; the file
// alone says running, and the handler settles it against the live list.
func TestChatCallStillRunning(t *testing.T) {
	const id = "toolu_01JMj6VheWAsHxD2hwbH4AQs"
	got := readCall(t, newClaudeParser(), claudeControl, id)
	if got == nil || got.State != "running" || !got.Background {
		t.Fatalf("call = %+v", got)
	}
	(&Server{}).fillLiveCall(t.Context(), nil, got, chatWorkResponse{})
	if got.State != "stopped" {
		t.Errorf("state with no live turn = %q, want stopped", got.State)
	}
	if got := readCall(t, newClaudeParser(), claudeControl, "toolu_nope"); got != nil {
		t.Errorf("an unknown call = %+v", got)
	}
}

// TestChatCallOtherAgents: each dialect shows what it reports — a command with
// its output and exit code wherever the stream has them.
func TestChatCallOtherAgents(t *testing.T) {
	none := func() string { return "" }
	for _, tc := range []struct {
		fixture string
		parse   agent.LineParser
	}{
		{"codex/testdata/tooluse.jsonl", codex.New(none).NewLineParser()},
		{"cursor/testdata/tools_2026.08.25.jsonl", cursor.New(none).NewLineParser()},
		{"copilot/testdata/shell_1.0.105.jsonl", copilot.New(none).NewLineParser()},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "agent", filepath.FromSlash(tc.fixture)))
			if err != nil {
				t.Fatal(err)
			}
			id := ""
			for line := range strings.Lines(string(data)) {
				for _, u := range tc.parse([]byte(strings.TrimSpace(line))).Tools {
					if u.Command != "" && id == "" {
						id = u.CallID
					}
				}
			}
			if id == "" {
				t.Fatal("the capture has no command call")
			}
			got := readCall(t, tc.parse, tc.fixture, id)
			if got == nil || got.Kind != agent.WorkCommand || got.Command == "" || got.State == "running" || got.ExitCode == nil {
				t.Fatalf("call = %+v", got)
			}
		})
	}
}
