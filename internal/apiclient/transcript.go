package apiclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// DefaultTailBytes is how much of a transcript a fresh view asks for. A few
// thousand lines of output — far more than a screenful of scrollback, small
// enough to decode instantly over loopback — instead of a file that §18
// allows to reach gigabytes.
const DefaultTailBytes = 256 * 1024

// TranscriptRecord is one line of a normalized transcript (§13.2). The
// vocabulary spans two families — the `agent.*`/`command.output` shapes the
// live stream also publishes, and vincent's own `vincent.*` annotations — so
// the fields are a union and Type says which of them mean anything.
type TranscriptRecord struct {
	Type string `json:"type"`
	// Text is the human-readable line of agent.output, command.output and
	// vincent.output.
	Text  string           `json:"text"`
	Tools []TranscriptTool `json:"tools"`
	// Results carries an agent.tool_result record's outcomes.
	Results []TranscriptToolResult `json:"results"`
	// Phase and Stream tag command output: which command produced it (the
	// step's own or its check) and whether it came from stdout or stderr.
	Phase  string `json:"phase"`
	Stream string `json:"stream"`
	// Message carries an error's text; Kind and Summary describe an input
	// request the run stopped for. Summary is also agent.subagent_finished's
	// report, cut to one line.
	Message string `json:"message"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
	// Line is the verbatim source line of an agent.raw record — a line the
	// adapter's dialect did not recognize, kept rather than dropped.
	Line       string `json:"line"`
	ResultText string `json:"result_text"`
	IsError    bool   `json:"is_error"`
	// Usage as the terminal agent.result reported it. Zero means unreported,
	// which is different from zero tokens; CostUSD is nil for the adapters
	// that report no cost at all (codex, cursor).
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	CostUSD      *float64 `json:"cost_usd"`
	// ParentCallID names the subagent call a record was produced inside,
	// empty for the main loop and for every adapter that does not report it.
	ParentCallID string `json:"parent_call_id"`
	// Description, SubagentType, Background, Status, ToolUses, TotalTokens
	// and LastTool are the agent.subagent_started, _progress and _finished
	// records, whose CallID is the spawning call and whose DurationMS is the
	// subagent's own wall clock.
	Description  string `json:"description"`
	SubagentType string `json:"subagent_type"`
	Background   bool   `json:"background"`
	Status       string `json:"status"`
	ToolUses     int    `json:"tool_uses"`
	TotalTokens  int64  `json:"total_tokens"`
	LastTool     string `json:"last_tool"`
	// Nested marks an agent.task record — a shell command running in the
	// background, with Description, Status, Summary and CallID as above —
	// for a command a subagent started.
	Nested bool `json:"nested"`
	// WorkDir and AvailableTools are the agent.run_header record: what the
	// CLI announced about the run before starting it.
	WorkDir        string   `json:"work_dir"`
	AvailableTools []string `json:"available_tools"`
	// The rest is the run's own account of itself, on the terminal
	// agent.result. Zero means unreported, which is every adapter but
	// claude. Durations are milliseconds; the duration is the CLI's own and
	// is not vincent's — claude's excludes the time an input wait adds.
	DurationMS        int64                        `json:"duration_ms"`
	APIDurationMS     int64                        `json:"api_duration_ms"`
	NumTurns          int                          `json:"num_turns"`
	StopReason        string                       `json:"stop_reason"`
	TerminalReason    string                       `json:"terminal_reason"`
	CacheReadTokens   int64                        `json:"cache_read_tokens"`
	CacheWriteTokens  int64                        `json:"cache_write_tokens"`
	ModelUsage        []TranscriptModelUsage       `json:"model_usage"`
	PermissionDenials []TranscriptPermissionDenial `json:"permission_denials"`
	// ReasoningTokens is the share of output_tokens spent thinking; zero is
	// unreported, which is every adapter but codex.
	ReasoningTokens int64 `json:"reasoning_tokens"`
	// Items and PlanCallID are the agent.plan record: the agent's running
	// to-do list, whole on every record, and the stream item successive
	// versions of one plan share.
	Items      []TranscriptPlanItem `json:"items"`
	PlanCallID string               `json:"plan_call_id"`
	// Output and Truncated are the agent.command_output record: what a
	// command printed, and whether the record's cap cut it. It is not
	// `text`, which is the agent's own prose.
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
	// Patch is the agent.patch record: an edit's unified hunks, each under
	// its `@@` header. Truncated says the record's cap cut it, as it does for
	// command output.
	Patch string `json:"patch"`
	// CallID correlates an agent.command_output or agent.patch with the
	// agent.tool_use that produced it, and names the spawning call on an
	// agent.subagent_* record.
	CallID string `json:"call_id"`
	Name   string `json:"name"`
	// Args, By, Forked and Error are the agent.skill record: a skill's
	// arguments on one line, who invoked it ("human" or "agent"), whether it
	// ran as its own sub-run, and the CLI's refusal. Its Name is the skill and
	// its CallID the `Skill` call an agent's load came from. Empty is
	// unreported.
	Args   string `json:"args"`
	By     string `json:"by"`
	Forked bool   `json:"forked"`
	Error  string `json:"error"`
	// Raw is the whole record, for the annotation fields this struct does not
	// name.
	Raw json.RawMessage `json:"-"`
}

// TranscriptPlanItem is one entry of an agent.plan record.
type TranscriptPlanItem struct {
	Text      string `json:"text"`
	Completed bool   `json:"completed"`
}

// TranscriptModelUsage is one model's share of a run. It says what the run
// spent, not what the model is — `GET /v1/agents` answers the latter.
type TranscriptModelUsage struct {
	Model            string   `json:"model"`
	InputTokens      int64    `json:"input_tokens"`
	OutputTokens     int64    `json:"output_tokens"`
	CacheReadTokens  int64    `json:"cache_read_tokens"`
	CacheWriteTokens int64    `json:"cache_write_tokens"`
	CostUSD          *float64 `json:"cost_usd"`
}

// TranscriptPermissionDenial is one tool call a permission rule refused over
// the whole run — the run-level counterpart of a result's Blocked.
type TranscriptPermissionDenial struct {
	ToolName string `json:"tool_name"`
	CallID   string `json:"call_id"`
}

// TranscriptTool is one tool invocation inside an agent.tool_use record.
// Summary is the call's subject — the command run, the file edited — and is
// empty when the dialect's arguments carried nothing recognizable. CallID
// correlates the call with the agent.tool_result reporting its outcome; it
// is what makes that pairing correct when an agent runs tools in parallel.
type TranscriptTool struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	CallID  string `json:"call_id"`
	// Command marks a call that ran a shell command.
	Command bool `json:"command"`
}

// TranscriptToolResult is one tool invocation's outcome. Summary says what
// happened in a few words ("exit 0", "+1 −0"); it is never the tool's output
// body, which stays in the transcript where a reader can page through it.
type TranscriptToolResult struct {
	CallID  string `json:"call_id"`
	Name    string `json:"name"`
	Summary string `json:"summary"`
	// Verb is the dialect's own structured outcome ("created"), empty when
	// it reported none. Blocked is a call a permission rule refused, which a
	// reader wants told apart from one that ran and failed.
	Verb    string `json:"verb"`
	Blocked bool   `json:"blocked"`
	IsError bool   `json:"is_error"`
}

// TranscriptOptions selects a byte range of one attempt's transcript. Offset
// and Tail are mutually exclusive; both resolve to record boundaries
// server-side, so a record is never returned in halves.
type TranscriptOptions struct {
	// Offset resumes at a byte position, normally a previous NextOffset.
	Offset int64
	// Tail asks for roughly the last N bytes instead, opening at the start of
	// the record that position lands in.
	Tail int64
}

func (o TranscriptOptions) query(format string) string {
	q := url.Values{"format": {format}}
	switch {
	case o.Tail > 0:
		q.Set("tail", strconv.FormatInt(o.Tail, 10))
	case o.Offset > 0:
		q.Set("offset", strconv.FormatInt(o.Offset, 10))
	}
	return "?" + q.Encode()
}

// Transcript fetches one attempt's transcript in normalized form, returning
// the records and the offset to resume from. The resume offset is always a
// record boundary, so following a live attempt is: fetch, then keep every
// chunk whose offset is past NextOffset.
func (c *Client) Transcript(
	ctx context.Context, taskID, runID int64, opts TranscriptOptions,
) (records []TranscriptRecord, nextOffset int64, err error) {
	resp, nextOffset, err := c.transcript(ctx, taskID, runID, opts, "normalized")
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	records, err = decodeTranscript(resp.Body)
	return records, nextOffset, err
}

// TranscriptRaw fetches the same byte range in the agent's own dialect,
// returning the file's bytes unaltered plus the offset to resume from.
//
// It deliberately does not go through decodeTranscript, which *drops* a line
// it cannot parse: tolerating a bad record is right for a renderer and wrong
// here, where the caller asked for what the file says.
func (c *Client) TranscriptRaw(
	ctx context.Context, taskID, runID int64, opts TranscriptOptions,
) (data []byte, nextOffset int64, err error) {
	return c.transcriptRawAt(ctx, fmt.Sprintf(
		"/v1/tasks/%d/steps/%d/transcript%s", taskID, runID, opts.query("raw")))
}

// transcript performs the request both forms share and hands back the open
// body; the caller closes it.
func (c *Client) transcript(
	ctx context.Context, taskID, runID int64, opts TranscriptOptions, format string,
) (resp *http.Response, nextOffset int64, err error) {
	return c.transcriptAt(ctx, fmt.Sprintf(
		"/v1/tasks/%d/steps/%d/transcript%s", taskID, runID, opts.query(format)))
}

// transcriptRawAt reads one raw transcript range unparsed, for both routes.
func (c *Client) transcriptRawAt(ctx context.Context, path string) (data []byte, nextOffset int64, err error) {
	resp, nextOffset, err := c.transcriptAt(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err = io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("read transcript: %w", err)
	}
	return data, nextOffset, nil
}

// transcriptAt performs one transcript GET and hands back the open body plus
// the X-Next-Offset resume cursor; the caller closes it. Both the step route
// and the chat-turn route go through here, so their range semantics cannot
// drift apart in the client.
func (c *Client) transcriptAt(ctx context.Context, path string) (resp *http.Response, nextOffset int64, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("build transcript request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err = c.rest.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("GET transcript: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// Closed here rather than deferred: this function's success path
		// hands the open body to its caller, so a deferred close would run
		// against the nil response this path returns.
		apiErr := decodeError(resp)
		_ = resp.Body.Close()
		return nil, 0, apiErr
	}
	if v := resp.Header.Get("X-Next-Offset"); v != "" {
		nextOffset, _ = strconv.ParseInt(v, 10, 64)
	}
	return resp, nextOffset, nil
}

// decodeRecord reads one normalized record, keeping its raw form.
func decodeRecord(line []byte) (TranscriptRecord, bool) {
	var rec TranscriptRecord
	if json.Unmarshal(line, &rec) != nil || rec.Type == "" {
		return rec, false
	}
	rec.Raw = json.RawMessage(line)
	return rec, true
}

// decodeTranscript reads NDJSON records, tolerating a record it cannot parse
// rather than losing the whole fetch to one bad line.
func decodeTranscript(body io.Reader) ([]TranscriptRecord, error) {
	var out []TranscriptRecord
	br := bufio.NewReader(body)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if rec, ok := decodeRecord(line); ok {
				out = append(out, rec)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, fmt.Errorf("read transcript: %w", err)
		}
	}
}
