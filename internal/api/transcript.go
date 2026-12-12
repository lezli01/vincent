package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/lezli01/vincent/internal/agent"
)

// transcriptChunkSize bounds one backwards read while locating a line
// boundary. Transcript lines are far smaller than this, so the scan almost
// always ends in its first chunk.
const transcriptChunkSize = 64 * 1024

// lineBoundary reports the offset just past the last newline at or before
// pos: the nearest record boundary that does not overshoot.
//
// It answers both range questions. As an *end* it keeps a read off the middle
// of a record — a transcript is appended to while it is read, so its size is
// regularly mid-line, and handing that position back as a resume cursor would
// make the next fetch start inside a record (spec §13.2). As a *tail start* it
// snaps backwards into the record containing the requested position, so a
// window narrower than the last record still returns that record instead of
// nothing.
func lineBoundary(r io.ReaderAt, pos int64) (int64, error) {
	size := pos
	buf := make([]byte, transcriptChunkSize)
	for end := size; end > 0; {
		start := max(end-transcriptChunkSize, 0)
		n, err := r.ReadAt(buf[:end-start], start)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		for i := n - 1; i >= 0; i-- {
			if buf[i] == '\n' {
				return start + int64(i) + 1, nil
			}
		}
		end = start
	}
	return 0, nil
}

// normalizeTranscript rewrites a raw JSONL range into the §13.3 live-output
// shapes so a client renders scrollback and the live tail with one code path
// (spec §13.2 format=normalized). parse is the owning adapter's line parser,
// or nil for a step that never ran an agent.
//
// The mapping is lossless by construction: vincent's own annotations pass
// through under their own names, and any line the parser does not recognize
// is emitted as agent.raw rather than dropped — a transcript that silently
// omits lines is not the durable record §12.2 promises.
func normalizeTranscript(w io.Writer, src io.Reader, parse agent.LineParser) error {
	br := bufio.NewReader(src)
	enc := json.NewEncoder(w)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if trimmed := trimLine(line); len(trimmed) > 0 {
				for _, rec := range normalizeLine(trimmed, parse) {
					if encErr := enc.Encode(rec); encErr != nil {
						return encErr
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func trimLine(line []byte) []byte {
	return []byte(strings.TrimRight(string(line), "\r\n"))
}

// normalizedLine is one line of a normalized transcript. Every field is
// omitempty so each type carries only what it means; `type` is always set.
type normalizedLine struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// Tools was `[]string` through M4 and became objects with T4.14: a bare
	// name renders as a keyword, and the subject a reader wants — the
	// command run, the file edited — has nowhere else to ride. Nothing
	// durable broke in the change: normalized transcripts are computed from
	// the raw file on every read and never stored (§13.2).
	Tools []toolLine `json:"tools,omitempty"`
	// Results carries an agent.tool_result record's outcomes (T4.16).
	Results      []resultLine `json:"results,omitempty"`
	Message      string       `json:"message,omitempty"`
	Raw          string       `json:"raw,omitempty"`
	Line         string       `json:"line,omitempty"`
	ResultText   string       `json:"result_text,omitempty"`
	IsError      bool         `json:"is_error,omitempty"`
	InputTokens  int64        `json:"input_tokens,omitempty"`
	OutputTokens int64        `json:"output_tokens,omitempty"`
	CostUSD      *float64     `json:"cost_usd,omitempty"`
	// ParentCallID rides on any record produced inside a subagent call
	// (task 066), and the pane draws such a record behind its rail (task
	// 109). A transcript recorded before the renderer existed renders nested
	// too, because §13.2 re-normalizes on every read.
	ParentCallID string `json:"parent_call_id,omitempty"`
	// The agent.subagent_* records (task 109): a subagent's start, running
	// tally and finish, keyed by the spawning call on `call_id`. `summary`
	// is the finished report cut to one line; the report is in the
	// transcript. `duration_ms` is the subagent's own wall clock.
	Description  string `json:"description,omitempty"`
	SubagentType string `json:"subagent_type,omitempty"`
	Background   bool   `json:"background,omitempty"`
	Status       string `json:"status,omitempty"`
	Summary      string `json:"summary,omitempty"`
	ToolUses     int    `json:"tool_uses,omitempty"`
	TotalTokens  int64  `json:"total_tokens,omitempty"`
	LastTool     string `json:"last_tool,omitempty"`
	// Nested marks an agent.task record for a command a subagent started
	// (task 175). The record's other fields are the subagent records' own.
	Nested bool `json:"nested,omitempty"`
	// WorkDir and AvailableTools are the agent.run_header record (task 066):
	// where the CLI said it was running and what it said it could reach.
	// The tool list cannot ride on `tools` — that is agent.tool_use's
	// objects, and a bare name list is a different shape.
	WorkDir        string   `json:"work_dir,omitempty"`
	AvailableTools []string `json:"available_tools,omitempty"`
	// The rest enrich agent.result with the run's own account of itself
	// (task 066). Durations are milliseconds, matching the dialect they came
	// from and needing no unit in the name a reader has to remember.
	DurationMS        int64                `json:"duration_ms,omitempty"`
	APIDurationMS     int64                `json:"api_duration_ms,omitempty"`
	NumTurns          int                  `json:"num_turns,omitempty"`
	StopReason        string               `json:"stop_reason,omitempty"`
	TerminalReason    string               `json:"terminal_reason,omitempty"`
	CacheReadTokens   int64                `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens  int64                `json:"cache_write_tokens,omitempty"`
	ModelUsage        []modelUsageLine     `json:"model_usage,omitempty"`
	PermissionDenials []permissionDenyLine `json:"permission_denials,omitempty"`
	// ReasoningTokens is the share of output_tokens the model spent
	// thinking (task 070). Absent is unreported, which is every adapter but
	// codex.
	ReasoningTokens int64 `json:"reasoning_tokens,omitempty"`
	// Items is an agent.plan record's to-do list, whole on every record
	// (task 070). PlanCallID ties successive versions of one plan together.
	Items      []planItemLine `json:"items,omitempty"`
	PlanCallID string         `json:"plan_call_id,omitempty"`
	// Output and Truncated are the agent.command_output record: what a
	// command printed, and whether the cap cut it. `text` is taken by
	// agent.output's prose, and a reader must be able to tell the two apart
	// (§13.2).
	Output    string `json:"output,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// Patch is the agent.patch record: an edit's unified hunks, under the
	// same `truncated` flag (task 110). It is not `output` — a reader must be
	// able to tell what an edit changed from what a command printed.
	Patch string `json:"patch,omitempty"`
	// CallID correlates an agent.command_output or agent.patch with the
	// agent.tool_use that produced it. Name repeats that tool, when the
	// dialect named it on the outcome.
	CallID string `json:"call_id,omitempty"`
	Name   string `json:"name,omitempty"`
	// Args, By, Forked and Error are the agent.skill record (task 124.2),
	// whose Name is the skill and whose CallID is the `Skill` call an agent's
	// load came from. The skill's body is never on it (T4.16).
	Args   string `json:"args,omitempty"`
	By     string `json:"by,omitempty"`
	Forked bool   `json:"forked,omitempty"`
	Error  string `json:"error,omitempty"`
}

// planItemLine is one entry of an agent.plan record (§13.2, task 070).
type planItemLine struct {
	Text      string `json:"text"`
	Completed bool   `json:"completed,omitempty"`
}

// modelUsageLine is one model's share of a run. It carries what the agent
// reported spending, never what the model is — §9.6's catalog answers that
// (§13.2). That is the run's spend, except on an agent.CumulativeUsage adapter
// (copilot) resuming a session, where it is the session's running total: the
// turn row holds the turn's own share, the transcript the totals (§9.9).
type modelUsageLine struct {
	Model            string   `json:"model"`
	InputTokens      int64    `json:"input_tokens,omitempty"`
	OutputTokens     int64    `json:"output_tokens,omitempty"`
	CacheReadTokens  int64    `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64    `json:"cache_write_tokens,omitempty"`
	CostUSD          *float64 `json:"cost_usd,omitempty"`
}

// permissionDenyLine is one tool call a permission rule refused over the
// whole run — the run-level counterpart of a result's `blocked` (§13.2).
type permissionDenyLine struct {
	ToolName string `json:"tool_name,omitempty"`
	CallID   string `json:"call_id,omitempty"`
}

// resultLine reports one tool invocation's outcome. It never carries the
// tool's output body — that is in the transcript, and a single grep result
// would otherwise drown the pane (§13.2, T4.16).
type resultLine struct {
	CallID  string `json:"call_id,omitempty"`
	Name    string `json:"name,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Verb is the dialect's structured outcome ("created"), absent when it
	// reported none; Blocked marks a call a permission rule refused, which
	// is a different thing from one that ran and failed (task 066).
	Verb    string `json:"verb,omitempty"`
	Blocked bool   `json:"blocked,omitempty"`
	IsError bool   `json:"is_error,omitempty"`
}

// toolLine names one tool invocation inside an agent.tool_use record.
// Summary is the call's subject and is absent when the dialect's arguments
// carried nothing recognizable; call_id correlates the invocation with the
// agent.tool_result that reports its outcome (§13.2, T4.14).
type toolLine struct {
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"`
	CallID  string `json:"call_id,omitempty"`
	// Command marks a call that ran a shell command (task 175), so a client
	// can tell one from another tool without knowing each CLI's tool names.
	Command bool `json:"command,omitempty"`
}

// toolLines maps normalized tool uses onto their wire shape.
func toolLines(tools []agent.ToolUse) []toolLine {
	out := make([]toolLine, 0, len(tools))
	for _, t := range tools {
		out = append(out, toolLine{Name: t.Name, Summary: t.Summary, CallID: t.CallID, Command: t.Command != ""})
	}
	return out
}

// resultLines maps normalized tool results onto their wire shape.
func resultLines(results []agent.ToolResult) []resultLine {
	out := make([]resultLine, 0, len(results))
	for _, r := range results {
		out = append(out, resultLine{
			CallID: r.CallID, Name: r.Name, Summary: r.Summary,
			Verb: r.Verb, Blocked: r.Blocked, IsError: r.IsError,
		})
	}
	return out
}

// modelUsageLines maps a run's per-model breakdown onto its wire shape.
func modelUsageLines(usage []agent.ModelUsage) []modelUsageLine {
	if len(usage) == 0 {
		return nil
	}
	out := make([]modelUsageLine, 0, len(usage))
	for _, u := range usage {
		out = append(out, modelUsageLine{
			Model:            u.Model,
			InputTokens:      u.InputTokens,
			OutputTokens:     u.OutputTokens,
			CacheReadTokens:  u.CacheReadTokens,
			CacheWriteTokens: u.CacheCreationTokens,
			CostUSD:          u.CostUSD,
		})
	}
	return out
}

// permissionDenyLines maps the run-level denial list onto its wire shape.
func permissionDenyLines(denials []agent.PermissionDenial) []permissionDenyLine {
	if len(denials) == 0 {
		return nil
	}
	out := make([]permissionDenyLine, 0, len(denials))
	for _, d := range denials {
		out = append(out, permissionDenyLine{ToolName: d.ToolName, CallID: d.CallID})
	}
	return out
}

// vincentLine sniffs vincent's own annotations, which are already normalized
// — they are what the engine chose to record about its own run.
func vincentLine(raw []byte) (json.RawMessage, bool) {
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, false
	}
	if !strings.HasPrefix(probe.Type, "vincent.") {
		return nil, false
	}
	return json.RawMessage(raw), true
}

// normalizeLine maps one transcript line to its normalized form. It returns
// a slice because one stream line can carry two records: codex reports a
// command's outcome and the body it printed on the same `item.completed`,
// claude an edit's outcome and its hunks on the same `user` line (task 110),
// and each pair is two records because they are shown at different
// verbosity levels (task 070 decision 2). Every other line yields exactly
// one, which is what it yielded before.
func normalizeLine(raw []byte, parse agent.LineParser) []any {
	if passthrough, ok := vincentLine(raw); ok {
		return []any{passthrough}
	}
	if parse == nil {
		// A step with no agent: nothing but vincent's own lines is expected,
		// so anything else is surfaced verbatim rather than guessed at.
		return []any{normalizedLine{Type: "agent.raw", Line: string(raw)}}
	}
	return normalizedEvent(parse(raw), raw)
}

// normalizedEvent maps one parsed event onto its wire record. It is split
// from normalizeLine so that ParentCallID — which rides on any record, of any
// type — is attached in one place rather than in each arm (task 066).
func normalizedEvent(ev agent.Event, raw []byte) []any {
	out := normalizedRecord(ev, raw)
	out.ParentCallID = ev.ParentCallID
	recs := []any{out}
	// An output body that arrived on an event of another type becomes its
	// own record, after the one the line's own type produced: a reader sees
	// the command's outcome and then what it printed, which is the order
	// they happened in.
	if ev.Type != agent.EventCommandOutput && ev.Output != nil {
		extra := commandOutputLine(ev.Output)
		extra.ParentCallID = ev.ParentCallID
		recs = append(recs, extra)
	}
	// An edit's hunks follow its outcome the same way (task 110). claude
	// reports both on one `user` line, and no line carries a patch alone.
	if ev.Patch != nil {
		recs = append(recs, normalizedLine{
			Type:         "agent.patch",
			Name:         ev.Patch.Name,
			CallID:       ev.Patch.CallID,
			Patch:        ev.Patch.Text,
			Truncated:    ev.Patch.Truncated,
			ParentCallID: ev.ParentCallID,
		})
	}
	return recs
}

// commandOutputLine maps a command's output body onto its wire record.
func commandOutputLine(out *agent.CommandOutput) normalizedLine {
	return normalizedLine{
		Type:      "agent.command_output",
		Name:      out.Name,
		CallID:    out.CallID,
		Output:    out.Text,
		Truncated: out.Truncated,
	}
}

// planItemLines maps a plan's entries onto their wire shape.
func planItemLines(items []agent.PlanItem) []planItemLine {
	out := make([]planItemLine, 0, len(items))
	for _, it := range items {
		out = append(out, planItemLine{Text: it.Text, Completed: it.Completed})
	}
	return out
}

func normalizedRecord(ev agent.Event, raw []byte) normalizedLine {
	switch ev.Type {
	case agent.EventOutput:
		return normalizedLine{Type: "agent.output", Text: ev.Text}
	case agent.EventToolUse:
		return normalizedLine{Type: "agent.tool_use", Tools: toolLines(ev.Tools)}
	case agent.EventToolResult:
		return normalizedLine{Type: "agent.tool_result", Results: resultLines(ev.Results)}
	case agent.EventThinking:
		return normalizedLine{Type: "agent.thinking", Text: ev.Text}
	case agent.EventUsage:
		return normalizedLine{Type: "agent.usage", Raw: string(ev.Raw)}
	case agent.EventRunHeader:
		out := normalizedLine{Type: "agent.run_header"}
		if ev.Header != nil {
			out.WorkDir = ev.Header.WorkDir
			out.AvailableTools = ev.Header.Tools
		}
		return out
	case agent.EventPlan:
		out := normalizedLine{Type: "agent.plan"}
		if ev.Plan != nil {
			out.PlanCallID = ev.Plan.CallID
			out.Items = planItemLines(ev.Plan.Items)
		}
		return out
	case agent.EventCommandOutput:
		if ev.Output == nil {
			return normalizedLine{Type: "agent.command_output"}
		}
		return commandOutputLine(ev.Output)
	case agent.EventSubagentStarted, agent.EventSubagentProgress, agent.EventSubagentFinished:
		out := normalizedLine{Type: "agent." + string(ev.Type)}
		if s := ev.Subagent; s != nil {
			out.CallID = s.CallID
			out.Description = s.Description
			out.SubagentType = s.AgentType
			out.Background = s.Background
			out.Status = s.Status
			out.Summary = s.Summary
			out.ToolUses = s.ToolUses
			out.TotalTokens = s.TotalTokens
			out.DurationMS = s.Duration.Milliseconds()
			out.LastTool = s.LastTool
		}
		return out
	case agent.EventTask:
		out := normalizedLine{Type: "agent.task"}
		if t := ev.Task; t != nil {
			out.CallID = t.CallID
			out.Description = t.Description
			out.Background = t.Background
			out.Nested = t.Nested
			out.Status = t.Status
			out.Summary = t.Summary
			out.DurationMS = t.Duration.Milliseconds()
		}
		return out
	case agent.EventSkill:
		out := normalizedLine{Type: "agent.skill"}
		if s := ev.Skill; s != nil {
			out.Name = s.Name
			out.Args = s.Args
			out.By = s.By
			out.CallID = s.CallID
			out.Forked = s.Forked
			out.Error = s.Error
		}
		return out
	case agent.EventInputEcho:
		// The CLI's echo of vincent's own stdin (task 124.2): a record with no
		// payload, so the line stops reading as unrecognized. The echoed text
		// is still in format=raw.
		return normalizedLine{Type: "agent.input_echo"}
	case agent.EventConversationReset:
		// The point at which the agent CLI threw away its own conversation
		// (task 124.20): a record with no payload, because the mark is the
		// whole of it. The ids claude's line carries are still in format=raw.
		return normalizedLine{Type: "agent.conversation_reset"}
	case agent.EventError:
		return normalizedLine{Type: "agent.error", Message: ev.Message}
	case agent.EventResult:
		out := normalizedLine{Type: "agent.result"}
		if ev.Result != nil {
			out.ResultText = ev.Result.ResultText
			out.IsError = ev.Result.IsError
			out.Message = ev.Result.ErrorMessage
			out.InputTokens = ev.Result.InputTokens
			out.OutputTokens = ev.Result.OutputTokens
			out.CostUSD = ev.Result.CostUSD
			out.DurationMS = ev.Result.Duration.Milliseconds()
			out.APIDurationMS = ev.Result.APIDuration.Milliseconds()
			out.NumTurns = ev.Result.NumTurns
			out.StopReason = ev.Result.StopReason
			out.TerminalReason = ev.Result.TerminalReason
			out.CacheReadTokens = ev.Result.CacheReadTokens
			out.CacheWriteTokens = ev.Result.CacheCreationTokens
			out.ReasoningTokens = ev.Result.ReasoningOutputTokens
			out.ModelUsage = modelUsageLines(ev.Result.ModelUsage)
			out.PermissionDenials = permissionDenyLines(ev.Result.PermissionDenials)
		}
		return out
	case agent.EventInputRequest, agent.EventInputCanceled, agent.EventUnknown:
		// Input control messages are recorded readably by the engine as
		// vincent.input_* annotations; their wire lines fall through here with
		// everything else the dialect does not normalize.
		return normalizedLine{Type: "agent.raw", Line: string(raw)}
	default:
		return normalizedLine{Type: "agent.raw", Line: string(raw)}
	}
}

// transcriptParser returns the line parser for a step run's agent, or nil for
// a step that ran no agent (command, check, manual gate).
func (s *Server) transcriptParser(agentName string) agent.LineParser {
	if agentName == "" || s.deps.Agents == nil {
		return nil
	}
	a, ok := s.deps.Agents.Get(agentName)
	if !ok {
		return nil
	}
	return a.NewLineParser()
}
