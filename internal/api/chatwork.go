package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/lezli01/vincent/internal/agent"
	"github.com/lezli01/vincent/internal/chatrun"
	"github.com/lezli01/vincent/internal/store"
)

// What a chat's live turn is executing (task 175, §5.5, §13.2): the list, the
// whole of one subagent or command, and stopping one. Like the shell family it
// stays off the MCP surface: it is a person watching an agent work.

// chatWorkItem is one running subagent or command on the wire.
type chatWorkItem struct {
	CallID     string    `json:"call_id"`
	Kind       string    `json:"kind"`
	Title      string    `json:"title"`
	AgentType  string    `json:"subagent_type,omitempty"`
	Background bool      `json:"background"`
	StartedAt  time.Time `json:"started_at"`
	LastTool   string    `json:"last_tool,omitempty"`
	ToolUses   int       `json:"tool_uses,omitempty"`
	Tokens     int64     `json:"total_tokens,omitempty"`
	// CanStop says POST …/work/stop can end this one alone.
	CanStop bool `json:"can_stop"`
}

type chatWorkResponse struct {
	// TurnID is the live turn, 0 when the chat has none.
	TurnID int64 `json:"turn_id"`
	// Waiting is a turn whose agent has answered, held open for Items.
	Waiting bool           `json:"waiting"`
	Items   []chatWorkItem `json:"items"`
}

func (s *Server) chatWork(chatID int64) chatWorkResponse {
	out := chatWorkResponse{Items: []chatWorkItem{}}
	if s.deps.Chats == nil {
		return out
	}
	work := s.deps.Chats.Work(chatID)
	out.TurnID, out.Waiting = work.TurnID, work.Waiting
	for _, w := range work.Items {
		out.Items = append(out.Items, chatWorkItem{
			CallID: w.CallID, Kind: w.Kind, Title: w.Title, AgentType: w.AgentType,
			Background: w.Background, StartedAt: w.StartedAt.UTC(),
			LastTool: w.LastTool, ToolUses: w.ToolUses, Tokens: w.TotalTokens,
			CanStop: work.CanStop && w.Background && w.TaskID != "",
		})
	}
	return out
}

// waitingOn is how many pieces of background work an answered turn is held
// open for, 0 for every other chat: what a board says instead of "working".
func (s *Server) waitingOn(chatID int64) int {
	if s.deps.Chats == nil {
		return 0
	}
	if work := s.deps.Chats.Work(chatID); work.Waiting {
		return len(work.Items)
	}
	return 0
}

// handleChatWork is GET /v1/chats/{id}/work. It is a read and legal in every
// chat state; a chat with no live turn answers an empty list.
func (s *Server) handleChatWork(w http.ResponseWriter, r *http.Request) {
	if chat, ok := s.chatFromPath(w, r); ok {
		writeJSON(w, http.StatusOK, s.chatWork(chat.ID))
	}
}

type chatWorkStopRequest struct {
	CallID string `json:"call_id"`
}

// handleChatWorkStop is POST /v1/chats/{id}/work/stop: end one background
// item and leave the turn running. The call id is in the body because it is
// the agent CLI's own string — cursor's holds a newline — and not a path
// segment. Work that is not running, and an agent that cannot stop one task,
// are 409 invalid_state.
func (s *Server) handleChatWorkStop(w http.ResponseWriter, r *http.Request) {
	chat, ok := s.chatFromPath(w, r)
	if !ok {
		return
	}
	var req chatWorkStopRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.CallID == "" {
		writeError(w, http.StatusUnprocessableEntity, CodeValidationFailed, "call_id is required")
		return
	}
	if s.deps.Chats == nil {
		writeError(w, http.StatusInternalServerError, CodeInternal, "no chat runner is wired")
		return
	}
	details := map[string]string{"state": string(chat.State), "action": "stop_work"}
	err := s.deps.Chats.StopWork(r.Context(), chat.ID, req.CallID)
	switch {
	case errors.Is(err, chatrun.ErrNoLiveTurn), errors.Is(err, chatrun.ErrNoSuchWork):
		writeConflict(w, "that work is not running any more", details)
	case errors.Is(err, agent.ErrTaskControl):
		writeConflict(w, fmt.Sprintf("%s cannot stop this on its own; cancel the turn to stop everything", chat.Agent), details)
	case err != nil:
		writeError(w, http.StatusInternalServerError, CodeInternal, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// chatCallRecordsMax bounds the activity one details read carries: the last
// records are the ones a reader of a running subagent wants, and the rest are
// in the turn's transcript.
const chatCallRecordsMax = 2000

// chatCallResponse is one tool call of a turn, whole: what a transcript
// record only summarizes (T4.16).
type chatCallResponse struct {
	CallID  string `json:"call_id"`
	TurnSeq int    `json:"turn_seq"`
	// Kind is "subagent", "command", or "tool" for any other call.
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Title      string `json:"title"`
	Background bool   `json:"background"`
	// State is `running`, `completed`, `failed`, `blocked` (a permission rule
	// refused the call) or `stopped`, which is also what work still running
	// when its turn ended reads as.
	State string `json:"state"`
	// Summary is the CLI's own sentence about a background command's end.
	Summary    string     `json:"summary,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	DurationMS int64      `json:"duration_ms,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	Command    string     `json:"command,omitempty"`
	// Output is the last chatrun.WorkOutputMax bytes of what a command
	// printed — so far, for a background one still running.
	Output          string `json:"output,omitempty"`
	OutputTruncated bool   `json:"output_truncated,omitempty"`
	// The rest describe a subagent: what it was asked, its final report, its
	// tally, and its own normalized records (§13.2).
	Prompt           string `json:"prompt,omitempty"`
	AgentType        string `json:"subagent_type,omitempty"`
	Report           string `json:"report,omitempty"`
	LastTool         string `json:"last_tool,omitempty"`
	ToolUses         int    `json:"tool_uses,omitempty"`
	Tokens           int64  `json:"total_tokens,omitempty"`
	Records          []any  `json:"records"`
	RecordsTruncated bool   `json:"records_truncated,omitempty"`
	CanStop          bool   `json:"can_stop"`
}

// handleChatCall is GET /v1/chats/{id}/turns/{seq}/call?call_id=…: one
// subagent or command whole, read from the turn's transcript, so a call that
// ended long ago answers as fully as one still running.
func (s *Server) handleChatCall(w http.ResponseWriter, r *http.Request) {
	chat, ok := s.chatFromPath(w, r)
	if !ok {
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq <= 0 {
		writeError(w, http.StatusNotFound, CodeNotFound, "chat turn sequence numbers are positive integers")
		return
	}
	callID := r.URL.Query().Get("call_id")
	if callID == "" {
		writeError(w, http.StatusBadRequest, CodeValidationFailed, "call_id is required")
		return
	}
	// The list is read before the file: work that ends in between is then in
	// the file as ended, never missing from both.
	work := s.chatWork(chat.ID)
	out, err := readChatCall(s.chatTurnTranscriptPath(chat.ID, seq), s.transcriptParser(chat.Agent), callID)
	if err != nil {
		if errors.Is(err, errNoTranscript) {
			writeError(w, http.StatusNotFound, CodeNotFound, "transcript file is gone (pruned or removed)")
			return
		}
		s.internalError(w, "read chat transcript", err)
		return
	}
	if out == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, fmt.Sprintf("turn %d has no such call", seq))
		return
	}
	out.TurnSeq = seq
	s.fillLiveCall(r.Context(), chat, out, work)
	writeJSON(w, http.StatusOK, out)
}

// fillLiveCall adds what only the live turn knows, and settles a call the
// transcript never saw end.
func (s *Server) fillLiveCall(ctx context.Context, chat *store.Chat, out *chatCallResponse, work chatWorkResponse) {
	if out.State != "running" {
		return
	}
	for _, it := range work.Items {
		if it.CallID != out.CallID {
			continue
		}
		started := it.StartedAt
		out.StartedAt, out.Background, out.CanStop = &started, it.Background, it.CanStop
		if it.Kind == agent.WorkCommand && it.CanStop {
			if text, cut, err := s.deps.Chats.WorkOutput(ctx, chat.ID, it.CallID); err == nil {
				out.Output, out.OutputTruncated = text, cut
			}
		}
		return
	}
	if out.Kind == "tool" && work.TurnID != 0 {
		return // not tracked, so not known to have ended
	}
	out.State = "stopped"
}

// readChatCall assembles one call from the transcript at path, nil when the
// turn made no such call.
func readChatCall(path string, parse agent.LineParser, callID string) (*chatCallResponse, error) {
	//nolint:gosec // G304: the path is derived from ids the daemon owns, never request input
	f, err := os.Open(path)
	if err != nil {
		return nil, errNoTranscript
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, errNoTranscript
	}
	end, err := lineBoundary(f, fi.Size())
	if err != nil {
		return nil, errNoTranscript
	}
	b := callBuilder{out: chatCallResponse{CallID: callID, Kind: "tool", State: "running", Records: []any{}}}
	br := bufio.NewReaderSize(io.NewSectionReader(f, 0, end), 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		if line = trimLine(line); len(line) > 0 {
			b.line(line, parse)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if !b.seen {
		return nil, nil
	}
	return &b.out, nil
}

// callBuilder folds a transcript's lines into one call.
type callBuilder struct {
	out  chatCallResponse
	seen bool
	// task is a call whose work outlives it: its own result is then only the
	// launch, and the ending is the task's.
	task bool
}

func (b *callBuilder) line(raw []byte, parse agent.LineParser) {
	if _, ours := vincentLine(raw); ours {
		b.note(raw)
		return
	}
	if parse == nil {
		return
	}
	ev := parse(raw)
	if ev.ParentCallID == b.out.CallID {
		if ev.Type == agent.EventInputEcho || ev.Type == agent.EventUnknown {
			return
		}
		b.out.Records = append(b.out.Records, normalizedEvent(ev, raw)...)
		if over := len(b.out.Records) - chatCallRecordsMax; over > 0 {
			b.out.Records, b.out.RecordsTruncated = b.out.Records[over:], true
		}
		return
	}
	for _, t := range ev.Tools {
		if t.CallID != b.out.CallID {
			continue
		}
		b.seen = true
		b.out.Name, b.out.Title = t.Name, t.Summary
		b.out.Command, b.out.Prompt = t.Command, t.Prompt
		if t.Command != "" {
			b.out.Kind = agent.WorkCommand
		}
	}
	if sub := ev.Subagent; sub != nil && sub.CallID == b.out.CallID {
		b.subagent(ev.Type, sub)
	}
	if t := ev.Task; t != nil && t.CallID == b.out.CallID {
		b.seen, b.out.Kind = true, agent.WorkCommand
		b.out.Background = b.out.Background || t.Background
		if t.Description != "" {
			b.out.Title = t.Description
		}
		if t.Status == "" {
			b.task = true
		} else {
			b.end(t.Status, t.Duration)
			b.out.Summary = t.Summary
		}
	}
	for _, res := range ev.Results {
		if res.CallID == b.out.CallID {
			b.result(res)
		}
	}
	if o := ev.Output; o != nil && o.CallID == b.out.CallID {
		b.out.Output, b.out.OutputTruncated = o.Text, o.Truncated
	}
}

func (b *callBuilder) subagent(kind agent.EventType, sub *agent.Subagent) {
	b.seen, b.out.Kind = true, agent.WorkSubagent
	if sub.Description != "" && kind == agent.EventSubagentStarted {
		b.out.Title = sub.Description
	}
	if sub.AgentType != "" {
		b.out.AgentType = sub.AgentType
	}
	if sub.LastTool != "" {
		b.out.LastTool = sub.LastTool
	}
	if sub.ToolUses > 0 {
		b.out.ToolUses = sub.ToolUses
	}
	if sub.TotalTokens > 0 {
		b.out.Tokens = sub.TotalTokens
	}
	switch kind {
	case agent.EventSubagentStarted:
		b.task = true
		b.out.Background = sub.Background
	case agent.EventSubagentFinished:
		// A dialect with no status on the finish reports a failure as the
		// call's own result (§9.9).
		b.end(sub.Status, sub.Duration)
		b.out.Report = sub.Report
	}
}

func (b *callBuilder) result(res agent.ToolResult) {
	if res.Background {
		b.out.Background = true
		return
	}
	if res.ExitCode != nil {
		b.out.ExitCode = res.ExitCode
	}
	if b.out.Kind == agent.WorkSubagent {
		if b.out.Report == "" {
			b.out.Report = res.Body
		}
	} else if res.Body != "" && !b.out.Background {
		b.out.Output, b.out.OutputTruncated = chatrun.TailBytes(res.Body, chatrun.WorkOutputMax)
	}
	switch {
	case res.Blocked:
		b.out.State = "blocked"
	case res.IsError:
		b.out.State = "failed"
	case b.out.State == "running" && (!b.task || !b.out.Background):
		b.out.State = "completed"
	}
}

// end records how a task ended: the dialect's own word, with the ones that
// mean a person or the CLI killed it read as one.
func (b *callBuilder) end(status string, ran time.Duration) {
	switch status {
	case "":
		status = "completed"
	case "killed":
		status = "stopped"
	}
	b.out.State = status
	if ran > 0 {
		b.out.DurationMS = ran.Milliseconds()
	}
}

// note reads the annotation the runner left when the work ended.
func (b *callBuilder) note(raw []byte) {
	var n struct {
		Type       string `json:"type"`
		CallID     string `json:"call_id"`
		DurationMS int64  `json:"duration_ms"`
		Output     string `json:"output"`
		Truncated  bool   `json:"truncated"`
	}
	if json.Unmarshal(raw, &n) != nil || n.Type != "vincent."+chatrun.WorkNote || n.CallID != b.out.CallID {
		return
	}
	if b.out.DurationMS == 0 {
		b.out.DurationMS = n.DurationMS
	}
	if n.Output != "" {
		b.out.Output, b.out.OutputTruncated = n.Output, n.Truncated
	}
}
