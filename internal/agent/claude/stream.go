package claude

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lezli01/vincent/internal/agent"
)

// streamLine is the superset of stream-json fields vincent reads (pinned
// against claude 2.1.x). Parsing is tolerant: unknown event types become
// EventUnknown, transcripted verbatim but not normalized (phase 1 decision).
type streamLine struct {
	Type string `json:"type"`
	// SessionID is claude's own identifier for the conversation. Every line
	// carries it, including the `system`/`init` line that precedes any
	// assistant output, which is why sessionIDOf reads it off the raw line
	// rather than off a normalized event (task 063).
	SessionID    string         `json:"session_id"`
	Subtype      string         `json:"subtype"`
	Message      *streamMessage `json:"message"`
	IsError      bool           `json:"is_error"`
	Result       string         `json:"result"`
	TotalCostUSD *float64       `json:"total_cost_usd"`
	Usage        *streamUsage   `json:"usage"`
	// ParentToolUseID is the spawning call a subagent's lines belong to, and
	// is `null` on every line of the main loop (task 066). The call is named
	// `Agent` in every captured run, and nothing here reads the name: the id
	// is the attribution (task 109).
	ParentToolUseID string `json:"parent_tool_use_id"`
	// UUID is the line's own id. An assistant line's is the message's place
	// in the session, which is what --resume-session-at takes (task 167).
	UUID string `json:"uuid"`
	// The rest of the block is the `system` task lines claude writes about
	// the subagents and background shells it runs (task 109). Only
	// `task_started` names its `task_type`; `task_progress` and
	// `task_notification` do not, which is why streamParser remembers the
	// calls it has seen.
	TaskType     string `json:"task_type"`
	ToolUseID    string `json:"tool_use_id"`
	Description  string `json:"description"`
	SubagentType string `json:"subagent_type"`
	Backgrounded bool   `json:"is_backgrounded"`
	Status       string `json:"status"`
	Summary      string `json:"summary"`
	LastToolName string `json:"last_tool_name"`
	// TaskID is the CLI's id for the work, which stop_task and
	// get_task_output take; OwnedBySubagent marks a shell a subagent started
	// (task 175). A shell's end carries its wall clock on DurationMS below.
	TaskID          string `json:"task_id"`
	OwnedBySubagent bool   `json:"owned_by_subagent"`
	// CWD, Tools and Skills are the `system`/`init` line's payload — the run
	// header (tasks 066, 124.16). They appear on no other line type.
	//
	// Skills names the skills that turn's process loaded, bundled ones
	// included and built-in commands excluded (#512). The line also carries
	// `slash_commands`, `terminal_slash_commands`, `agents` and `plugins`,
	// and those are deliberately left undecoded: nothing reads them, and
	// `slash_commands` in particular mixes the built-in commands back in,
	// which is exactly what Skills is here to keep out. A build that sends
	// none of them — every 2.1.226 capture — leaves this nil.
	CWD    string   `json:"cwd"`
	Tools  []string `json:"tools"`
	Skills []string `json:"skills"`
	// The rest are the `result` line's account of the run. claude sends ~20
	// fields there; these are the ones that answer a question the pane could
	// not previously answer at any level.
	DurationMS        int64                       `json:"duration_ms"`
	DurationAPIMS     int64                       `json:"duration_api_ms"`
	NumTurns          int                         `json:"num_turns"`
	StopReason        string                      `json:"stop_reason"`
	TerminalReason    string                      `json:"terminal_reason"`
	ModelUsage        map[string]streamModelUsage `json:"modelUsage"`
	PermissionDenials []streamPermissionDenial    `json:"permission_denials"`
	// APIError and APIErrorParams are the `result` line's structured account
	// of an API refusal (2.1.329, testdata/stream_usage_limit_2.1.329.jsonl).
	// `usage_limit_reached` is the one value read: it is the CLI's own code
	// for a spent quota window, where the sentence beside it has already been
	// reworded once ("usage limit reached" became "You've hit your 5-hour
	// limit") and took the classifier's substring match with it.
	APIError       string                `json:"api_error"`
	APIErrorParams *streamAPIErrorParams `json:"api_error_params"`
	// ToolUseResult and ToolResultMeta ride on a `user` line beside the
	// message, not inside it (task 066). ToolUseResult is raw because claude
	// sends either the structured object or a bare error string — the deny
	// fixture's is `"Error: no user is available; permission denied"` — the
	// same two-shapes problem resultSummary already has.
	ToolUseResult  json.RawMessage        `json:"tool_use_result"`
	ToolResultMeta []streamToolResultMeta `json:"tool_result_meta"`
	// IsSynthetic marks a `user` line claude wrote into the conversation
	// itself rather than one replaying a tool result — a loaded skill's
	// rendered `SKILL.md` among them (task 124.2).
	IsSynthetic bool `json:"isSynthetic"`
	// IsReplay marks a `user` line claude wrote only because the run asked
	// for `--replay-user-messages`: the message vincent sent it, as claude
	// received it, with a resolved `/name` expanded into command tags (task
	// 124.10). Only a chat turn's argv carries the flag, so no other run
	// ever sees one of these.
	IsReplay bool `json:"isReplay"`
}

// streamModelUsage is one entry of the result line's `modelUsage` map, whose
// key is the model id.
//
// ContextWindow and CanonicalModel are read since task 157 (decision 1),
// which amends task 066's choice to leave every model-describing member
// unread: §9.6's catalog holds aliases (`sonnet`, `""` for the default) and
// cannot tell a 200k model from a 1M one, while the run's own report names
// the window of the model it actually used. They feed RunResult.ContextWindow
// only — ModelUsage still carries what the run spent, not what a model is.
// `maxOutputTokens` and `provider` stay unread.
type streamModelUsage struct {
	InputTokens              int64    `json:"inputTokens"`
	OutputTokens             int64    `json:"outputTokens"`
	CacheReadInputTokens     int64    `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64    `json:"cacheCreationInputTokens"`
	CostUSD                  *float64 `json:"costUSD"`
	ContextWindow            int64    `json:"contextWindow"`
	CanonicalModel           string   `json:"canonicalModel"`
}

// streamPermissionDenial is one entry of the result line's
// `permission_denials`. The refused `tool_input` is not read — it is the
// tool's arguments, and an outcome record carries no bodies (T4.16).
type streamPermissionDenial struct {
	ToolName  string `json:"tool_name"`
	ToolUseID string `json:"tool_use_id"`
}

// streamToolResultMeta annotates one tool result on a `user` line.
// `non_execution_kind` is how a call that never ran announces itself; the one
// value captured so far is `permission-rule`.
type streamToolResultMeta struct {
	ID               string `json:"id"`
	NonExecutionKind string `json:"non_execution_kind"`
}

// streamToolUseResult is the object shape of a `user` line's
// `tool_use_result`. Only `type`, `status` and `structuredPatch` are read:
// the first two are the verb, and the patch is an edit's delta and its
// hunks. Everything else in the payload is the tool's body — an edit's
// `originalFile`, `oldString` and `newString`, a write's `content` — and
// never enters the normalized stream (T4.16).
type streamToolUseResult struct {
	Type string `json:"type"`
	// Status is how a subagent call returned (task 109): `async_launched`
	// for one that went to the background, `completed` for one the main
	// loop waited on.
	Status string `json:"status"`
	// CommandName is the skill a `Skill` call launched (task 124.2). It is
	// what arms the parser for the skill's body on the next line; the tool's
	// name is never consulted.
	CommandName string `json:"commandName"`
	// BackgroundTaskID is set on a `Bash` call that returned while its
	// command runs on (task 175, captured against 2.1.289).
	BackgroundTaskID string `json:"backgroundTaskId"`
	// StructuredPatch is what an `Edit`, or a `Write` of type `update`,
	// changed (task 110). An `Edit`'s payload carries no `type` at all, and a
	// `Write` of type `create` always sends this empty.
	StructuredPatch []streamHunk `json:"structuredPatch"`
}

// streamHunk is one hunk of a `structuredPatch`. Every entry of Lines starts
// with `+`, `-` or a space, as a unified diff's body lines do.
type streamHunk struct {
	OldStart int      `json:"oldStart"`
	OldLines int      `json:"oldLines"`
	NewStart int      `json:"newStart"`
	NewLines int      `json:"newLines"`
	Lines    []string `json:"lines"`
}

// streamMessage is a line's `message`. Its `content` is either an array of
// blocks or a bare string — a replayed message carries the string shape, and
// so does the rendered command an expanded `/name` becomes (task 124.10) —
// so the two are decoded into separate fields rather than one of them
// failing the whole line's unmarshal.
type streamMessage struct {
	Content []streamBlock
	// Text is `content` when it arrived as a string. Every reader of one
	// shape sees nothing in the other, which is what keeps the block readers
	// below unchanged.
	Text string
	// Model and Usage are an assistant line's model id and the usage of the
	// model call it belongs to (task 157). The last top-level pair is the
	// run's context figure: RunResult.ContextTokens and the model whose
	// window RunResult.ContextWindow names.
	Model string
	Usage *streamUsage
}

// UnmarshalJSON decodes `content` in whichever of its two shapes it arrived.
// A third shape is neither, and leaves both fields empty rather than failing:
// the line then falls through to EventUnknown, which is the tolerant-parsing
// rule (phase 1 decision).
func (m *streamMessage) UnmarshalJSON(b []byte) error {
	var raw struct {
		Content json.RawMessage `json:"content"`
		Model   string          `json:"model"`
		Usage   *streamUsage    `json:"usage"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	m.Model, m.Usage = raw.Model, raw.Usage
	switch {
	case len(raw.Content) == 0:
		return nil
	case raw.Content[0] == '"':
		return json.Unmarshal(raw.Content, &m.Text)
	case raw.Content[0] == '[':
		return json.Unmarshal(raw.Content, &m.Content)
	}
	return nil
}

type streamBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
	// Thinking is the reasoning text of a thinking block. The block also
	// carries a `signature` — an opaque attestation blob — which is
	// deliberately not read: it is not text and must never reach a pane.
	Thinking string `json:"thinking"`
	// ToolUseID, Content and IsError describe a tool_result block, which
	// arrives on a `user` line rather than an assistant one (T4.16).
	// Content is raw because claude sends either a string or an array of
	// blocks depending on the tool.
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	// ID and Input describe a tool_use block: the id a later tool_result
	// refers back to, and the tool's arguments — free-form per tool, so they
	// are kept raw and read by agent.ToolSummary (T4.14).
	ID    string          `json:"id"`
	Input json.RawMessage `json:"input"`
}

type streamUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	// The cache counts are not included in InputTokens: a run whose prompt
	// was almost entirely a cache hit reports a handful of input tokens and
	// tens of thousands of cache reads (task 066).
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	// The task lines reuse the key for a different tally (task 109): a
	// subagent's running or final tokens, tool uses and wall clock. No line
	// carries both shapes.
	TotalTokens int64 `json:"total_tokens"`
	ToolUses    int   `json:"tool_uses"`
	DurationMS  int64 `json:"duration_ms"`
}

// sessionIDOf reads claude's `session_id` off one verbatim stream line, or ""
// when the line has none or does not parse. It is deliberately separate from
// parseLine: a session id is not an event — it is a property of the run, and
// the run records it (§9.1, §9.2).
func sessionIDOf(raw []byte) string {
	var line struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &line); err != nil {
		return ""
	}
	return line.SessionID
}

// NewLineParser returns a parser for claude transcript lines (§13.2
// format=normalized). Each call hands back a fresh one, because the dialect
// is no longer quite stateless: see streamParser.
func (a *Adapter) NewLineParser() agent.LineParser { return new(streamParser).parse }

// streamParser normalizes claude's stream-json. Every line stands on its own
// except one: a subagent's `task_notification` does not say it is a
// subagent's (task 109). Only `task_started` names its `task_type`, and a
// failed subagent's notification carries no `usage` either, so it is
// indistinguishable on its face from a background shell's. The parser
// therefore remembers every call it has seen acting as a subagent — named by
// a `local_agent` start, a progress line, or a child line's
// `parent_tool_use_id` — and recognizes a notification by its call.
//
// The memory costs one thing, and it is stated rather than hidden: a
// transcript range that opens after every earlier line of a subagent can
// leave that subagent's failed notification as agent.raw. A completed one is
// still recognized by its usage.
//
// A skill the model loads is the second thing that spans lines (task 124.2).
// The `Skill` call names the skill and its arguments, its result carries
// `tool_use_result.commandName`, and the rendered `SKILL.md` follows on an
// `isSynthetic` line that says nothing about which skill it is. So a result
// with a commandName arms its `parent_tool_use_id` scope, and the next line
// in that scope claims the load if it is an `isSynthetic` `user` line and
// disarms it otherwise; a line from another scope — an async subagent's,
// interleaving — does neither (task 124 decision 22). The arguments are
// remembered from the call by its id until its result arrives, which either
// arms the scope with them or drops them, so that memory holds only the calls
// still awaiting a result. It costs what the subagent memory costs,
// stated the same way: a transcript range that opens after a `Skill` call
// yields that skill's load with no Args (decision 21).
//
// A skill the *human* invoked is the third (task 124.10). Under
// `--replay-user-messages` claude echoes the message it received, and an
// expanded `/name` arrives as command tags on that echo. A refusal of a
// command the skill injected arrives as a second replay, `<local-command-stderr>`,
// which names no skill at all — so the parser remembers the last name it
// replayed and pairs the refusal with it, nameless when nothing preceded it
// (decision 65). The memory is per stream and per turn, and it is not scoped
// by `parent_tool_use_id`: a replay belongs to no scope.
//
// The zero value is ready to use. A parser belongs to one stream.
type streamParser struct {
	subagents map[string]bool
	// shells is each background shell or monitor still running, by call id
	// (task 175): its end names neither its task type nor its description,
	// so the start is remembered until then, at the cost subagents states.
	shells map[string]agent.Task
	// armed is the skill each scope's last line launched, with its call's
	// arguments, keyed by `parent_tool_use_id` ("" is the main loop).
	armed map[string]agent.SkillInvocation
	// skillArgs is each `Skill` call's arguments, by call id, until the
	// call's result arrives.
	skillArgs map[string]string
	// replayed is the last `<command-name>` this stream replayed, which is
	// the skill a `<local-command-stderr>` refusal belongs to.
	replayed string
	// mainModel and mainContext are the last top-level assistant line's model
	// and prompt size — input plus cache-read plus cache-write tokens — the
	// fourth thing that spans lines (task 157 decision 2). A subagent's lines
	// carry a `parent_tool_use_id` and never touch them: a subagent's prompt
	// is not the conversation's. The result line reads both.
	mainModel   string
	mainContext int64
	// anchor is the last top-level assistant line's `uuid` — the message a
	// later rewind resumes the session at with --resume-session-at (task
	// 167). A subagent's lines live in its own sidechain, not in the
	// session a resume reloads, so they never move it. The result line
	// carries a uuid of its own and is no message: only assistant lines
	// count.
	anchor string
}

// parse normalizes one verbatim stream-json line into an agent.Event. The raw
// line always rides along for lossless transcripts.
func (p *streamParser) parse(raw []byte) agent.Event {
	var line streamLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return agent.Event{Type: agent.EventUnknown, Raw: raw}
	}
	p.remember(line.ParentToolUseID)
	p.watchContext(&line)
	if line.Type == "assistant" && line.ParentToolUseID == "" && line.UUID != "" {
		p.anchor = line.UUID
	}
	var ev agent.Event
	switch load, ok := p.claim(&line); {
	case ok:
		ev = agent.Event{Type: agent.EventSkill, Skill: &load, Raw: raw}
	case line.Type == "control_response":
		// The answer vincent itself wrote, handed back on stdout because the
		// run asked for its messages to be replayed (task 124.10). Nothing
		// on it is news, and the client already drew the question.
		ev = agent.Event{Type: agent.EventInputEcho, Raw: raw}
	case line.Type == "user" && line.IsReplay:
		ev = p.parseReplay(&line, raw)
	case line.Type == "system" && strings.HasPrefix(line.Subtype, "task_"):
		ev = p.parseTask(&line, raw)
	default:
		ev = parseTyped(&line, raw)
		p.watchSkills(&line, &ev)
	}
	// Every line carries it, so it is attached once here rather than in each
	// of the four arms (task 066).
	ev.ParentCallID = line.ParentToolUseID
	if ev.Type == agent.EventResult && ev.Result != nil {
		ev.Result.ContextTokens = p.mainContext
		ev.Result.ContextWindow = contextWindow(line.ModelUsage, p.mainModel)
	}
	return ev
}

// watchContext remembers a top-level assistant line's model and prompt size
// (task 157 decision 2). Claude writes one assistant line per content block,
// each repeating its call's usage, so the last line of the last call wins and
// a repeat changes nothing. A `<synthetic>` line is one claude wrote itself
// — a forked skill's stand-in reply carries all-zero usage — and is no model
// call, so it changes nothing either.
func (p *streamParser) watchContext(line *streamLine) {
	if line.Type != "assistant" || line.ParentToolUseID != "" || line.Message == nil ||
		line.Message.Model == "<synthetic>" {
		return
	}
	if line.Message.Model != "" {
		p.mainModel = line.Message.Model
	}
	if u := line.Message.Usage; u != nil {
		p.mainContext = u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	}
}

// contextWindow is the window `modelUsage` reports for the run's main model
// (task 157 decision 1), or 0 when it reports none. The assistant lines name
// the model without the suffix the map's key may carry (`claude-opus-5`
// against `claude-opus-5[1m]`), so a key matches on itself, on itself with
// its bracketed suffix cut, or on its `canonicalModel`. With no main model to
// match — a stream whose assistant lines were not seen — the entry that
// carried the most tokens is the main loop's: a subagent's haiku is the
// small one.
func contextWindow(m map[string]streamModelUsage, model string) int64 {
	if len(m) == 0 {
		return 0
	}
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	if model != "" {
		for _, name := range names {
			base, _, _ := strings.Cut(name, "[")
			if name == model || base == model || m[name].CanonicalModel == model {
				return m[name].ContextWindow
			}
		}
	}
	var best string
	var most int64 = -1
	for _, name := range names {
		u := m[name]
		if t := u.InputTokens + u.OutputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens; t > most {
			best, most = name, t
		}
	}
	return m[best].ContextWindow
}

// claim disarms the line's scope and reports the skill load the line is, if
// the scope was armed and the line is the skill's `isSynthetic` body. The
// body itself is never read: it is the rendered `SKILL.md`, and an outcome
// record carries no body (T4.16).
//
// The §7.4 control lines are not part of any scope. The live run answers them
// before this parser sees anything, while the transcript route hands them to
// it, and a load must normalize the same way on both paths (task 071). An
// echoed `control_response` and a replayed message join them (task 124.10
// decision 68): a replay is a `user` line that is not `isSynthetic`, so
// without this one interleaved between a `Skill` result and its body would
// silently disarm the scope and turn a model's load back into agent.raw.
func (p *streamParser) claim(line *streamLine) (agent.SkillInvocation, bool) {
	switch {
	case line.Type == "control_request" || line.Type == "control_cancel_request",
		line.Type == "control_response", line.IsReplay:
		return agent.SkillInvocation{}, false
	}
	load, armed := p.armed[line.ParentToolUseID]
	if !armed {
		return agent.SkillInvocation{}, false
	}
	delete(p.armed, line.ParentToolUseID)
	if line.Type != "user" || !line.IsSynthetic {
		return agent.SkillInvocation{}, false
	}
	return load, true
}

// watchSkills remembers what a line says about a skill the model is loading:
// a `Skill` call's arguments, and a result that launched one, which arms the
// line's scope for the body that follows. A result claude flagged as an
// error arms nothing — the refusal is already the call's agent.tool_result
// (task 124 decision 23).
func (p *streamParser) watchSkills(line *streamLine, ev *agent.Event) {
	if line.Type == "assistant" && line.Message != nil {
		for _, b := range line.Message.Content {
			if b.Type != "tool_use" || b.Name != skillTool || b.ID == "" {
				continue
			}
			if args := skillArgs(b.Input); args != "" {
				if p.skillArgs == nil {
					p.skillArgs = map[string]string{}
				}
				p.skillArgs[b.ID] = args
			}
		}
		return
	}
	if ev.Type != agent.EventToolResult {
		return
	}
	// A call's arguments are wanted only until its result, whatever that
	// result is: a refused call is never loaded, and a launched one carries
	// them into the armed load from here.
	var args string
	if len(ev.Results) == 1 {
		args = p.skillArgs[ev.Results[0].CallID]
	}
	for _, r := range ev.Results {
		delete(p.skillArgs, r.CallID)
	}
	if len(ev.Results) != 1 || ev.Results[0].IsError {
		return
	}
	// commandName belongs to the line, not to a block, so it is attributed
	// only to a line reporting exactly one result, as a patch is.
	res := decodeToolUseResult(line.ToolUseResult)
	if res == nil || res.CommandName == "" {
		return
	}
	if p.armed == nil {
		p.armed = map[string]agent.SkillInvocation{}
	}
	p.armed[line.ParentToolUseID] = agent.SkillInvocation{
		Name: res.CommandName, Args: args, By: "agent", CallID: ev.Results[0].CallID,
	}
}

// skillArgs reads a `Skill` call's arguments as one capped line. They are a
// string in every capture; any other shape yields none rather than a guess.
func skillArgs(input json.RawMessage) string {
	var in skillInput
	if err := json.Unmarshal(input, &in); err != nil || len(in.Args) == 0 {
		return ""
	}
	var args string
	if err := json.Unmarshal(in.Args, &args); err != nil {
		return ""
	}
	return agent.OneLine(args, agent.ToolSummaryMax)
}

func (p *streamParser) remember(callID string) {
	if callID == "" {
		return
	}
	if p.subagents == nil {
		p.subagents = map[string]bool{}
	}
	p.subagents[callID] = true
}

// parseTask normalizes the task lines of a subagent (task 109), and the
// kickoff of a forked skill, which is a subagent start no call spawned (task
// 124.2). A shell's (`local_bash`, a monitor's included) become EventTask
// (task 175, amending task 109's "background shells are out of scope"). Every
// subtype not named here stays unknown, which is the phase 1 tolerant-parsing
// rule; `task_updated` carries a patch rather than a state.
func (p *streamParser) parseTask(line *streamLine, raw []byte) agent.Event {
	unknown := agent.Event{Type: agent.EventUnknown, Raw: raw}
	if line.ToolUseID == "" {
		if load, ok := forkedSkill(line); ok {
			return agent.Event{Type: agent.EventSkill, Skill: &load, Raw: raw}
		}
		return unknown
	}
	sub := &agent.Subagent{CallID: line.ToolUseID, TaskID: line.TaskID}
	if u := line.Usage; u != nil {
		sub.ToolUses = u.ToolUses
		sub.TotalTokens = u.TotalTokens
		sub.Duration = time.Duration(u.DurationMS) * time.Millisecond
	}
	switch line.Subtype {
	case "task_started":
		if line.TaskType == "local_bash" {
			task := agent.Task{
				CallID: line.ToolUseID, TaskID: line.TaskID, Description: line.Description,
				Background: line.Backgrounded, Nested: line.OwnedBySubagent,
			}
			if p.shells == nil {
				p.shells = map[string]agent.Task{}
			}
			p.shells[line.ToolUseID] = task
			return agent.Event{Type: agent.EventTask, Task: &task, Raw: raw}
		}
		if line.TaskType != "local_agent" {
			return unknown
		}
		p.remember(line.ToolUseID)
		sub.Description = line.Description
		sub.AgentType = line.SubagentType
		sub.Background = line.Backgrounded
		return agent.Event{Type: agent.EventSubagentStarted, Subagent: sub, Raw: raw}
	case "task_progress":
		// Every captured progress line is a subagent's and names its
		// subagent_type; a shell reports none, so one without it is left
		// alone rather than guessed at.
		if line.SubagentType == "" && !p.subagents[line.ToolUseID] {
			return unknown
		}
		p.remember(line.ToolUseID)
		sub.Description = line.Description
		sub.AgentType = line.SubagentType
		sub.LastTool = line.LastToolName
		return agent.Event{Type: agent.EventSubagentProgress, Subagent: sub, Raw: raw}
	case "task_notification":
		if task, ok := p.shells[line.ToolUseID]; ok {
			delete(p.shells, line.ToolUseID)
			task.Status = line.Status
			task.Summary = agent.OneLine(line.Summary, agent.ToolSummaryMax)
			task.Duration = time.Duration(line.DurationMS) * time.Millisecond
			return agent.Event{Type: agent.EventTask, Task: &task, Raw: raw}
		}
		if !p.subagents[line.ToolUseID] && line.Usage == nil {
			return unknown
		}
		sub.Status = line.Status
		sub.Summary = agent.OneLine(line.Summary, resultSummaryMax)
		sub.Report = line.Summary
		return agent.Event{Type: agent.EventSubagentFinished, Subagent: sub, Raw: raw}
	}
	return unknown
}

// forkedSkill recognizes the kickoff of a `context: fork` skill the human's
// message invoked (task 124 decision 20): a `local_agent` start that no tool
// call spawned, titled with the invocation. The name is the title's first
// word. Args stays empty: the title is `/name` alone on 2.1.277 even when the
// message passed arguments, which appear only substituted into the rendered
// body under `prompt` — and that body is never read (T4.16). The kickoff
// arrives before the run's init line.
//
// Any other start without a tool_use_id stays unknown.
func forkedSkill(line *streamLine) (agent.SkillInvocation, bool) {
	if line.Subtype != "task_started" || line.TaskType != "local_agent" ||
		!strings.HasPrefix(line.Description, "/") {
		return agent.SkillInvocation{}, false
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(line.Description, "/"), " ")
	if name == "" {
		return agent.SkillInvocation{}, false
	}
	return agent.SkillInvocation{Name: name, By: "human", Forked: true}, true
}

// The elements claude renders into a replayed message. A resolved `/name`
// becomes `<command-name>` with the arguments beside it in `<command-args>`;
// a command the skill injected and that the permission check refused becomes
// `<local-command-stderr>` on a replay of its own. They are the whole of what
// a replay says about a skill — the expanded body never reaches stdout.
const (
	commandNameTag   = "command-name"
	commandArgsTag   = "command-args"
	commandStderrTag = "local-command-stderr"
)

// parseReplay normalizes one `isReplay` `user` line — the message vincent
// sent, handed back because the run asked for it (task 124.10, §9.2).
// Captured against 2.1.277 in four shapes, and every one of them is mapped:
//
//   - a resolved `/name`, as a string holding the command elements, is the
//     human's skill invocation;
//   - a refused injected command, as a string holding
//     `<local-command-stderr>`, is that invocation's failure, named from the
//     last replay (decision 65);
//   - an ordinary message, echoed as a block array, and a `/name` claude
//     could not resolve, echoed as a string with no elements at all, are
//     both agent.input_echo. The second is deliberately not a failed skill:
//     nothing on the line names a failure, and filling Error with a phrase
//     vincent wrote would break that field's contract — it holds the CLI's
//     own refusal (decision 64, §9.1).
//
// A forked skill produces no replay at all: it is reported by its
// `task_started` kickoff alone (decision 20), so the two mappings never
// report one invocation twice.
func (p *streamParser) parseReplay(line *streamLine, raw []byte) agent.Event {
	echo := agent.Event{Type: agent.EventInputEcho, Raw: raw}
	if line.Message == nil || line.Message.Text == "" {
		return echo
	}
	text := line.Message.Text
	if name, ok := tagged(text, commandNameTag); ok {
		name = strings.TrimPrefix(strings.TrimSpace(name), "/")
		if name == "" {
			return echo
		}
		p.replayed = name
		// The arguments are taken verbatim: they are *not* escaped on the
		// wire, so unescaping them would corrupt a message that typed a
		// literal `&amp;` (decision 67). Capped as decision 21 caps an
		// agent invocation's.
		args, _ := tagged(text, commandArgsTag)
		return agent.Event{Type: agent.EventSkill, Raw: raw, Skill: &agent.SkillInvocation{
			By: "human", Name: name, Args: agent.OneLine(args, agent.ToolSummaryMax),
		}}
	}
	if body, ok := tagged(text, commandStderrTag); ok {
		return agent.Event{Type: agent.EventSkill, Raw: raw, Skill: &agent.SkillInvocation{
			By: "human", Name: p.replayed,
			Error: agent.OneLine(xmlUnescaper.Replace(body), agent.ToolSummaryMax),
		}}
	}
	return echo
}

// tagged reads the body of one `<name>…</name>` element out of a replayed
// message. The closing delimiter is matched from the end because a body is
// verbatim: `<command-args>` holds whatever the human typed, delimiters
// included.
func tagged(text, name string) (string, bool) {
	openTag, closeTag := "<"+name+">", "</"+name+">"
	i := strings.Index(text, openTag)
	if i < 0 {
		return "", false
	}
	rest := text[i+len(openTag):]
	j := strings.LastIndex(rest, closeTag)
	if j < 0 {
		return "", false
	}
	return rest[:j], true
}

// xmlUnescaper reverses the escaping claude applies to a
// `<local-command-stderr>` body, which quotes the refused command — and to
// nothing else on a replay, for the reason parseReplay states. One pass, so
// an escape whose text decodes into another is not decoded twice.
var xmlUnescaper = strings.NewReplacer(
	"&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&amp;", "&",
)

func parseTyped(line *streamLine, raw []byte) agent.Event {
	switch line.Type {
	case "assistant":
		return parseAssistant(line, raw)
	case "user":
		// A `user` line is claude replaying tool results back to the model.
		// It is the only place an invocation's outcome is reported, so it is
		// normalized rather than left to fall through as raw (T4.16).
		return parseToolResults(line, raw)
	case "result":
		return parseResult(line, raw)
	case "conversation_reset":
		// claude threw away its own conversation and started a new one —
		// what a `/clear` passed through a chat does (task 124.20, decision
		// 78). The line is a *top-level type*, not a `system` subtype, and
		// carries `new_conversation_id` beside the session id it is leaving;
		// captured from 2.1.278 in testdata/stream_conversation_reset_*.jsonl.
		//
		// None of those ids rides on the record. Resume already works off the
		// session id every later line stamps, last-wins (§9.2), so the ids
		// here would be a second, redundant account of continuity — and the
		// 124.3 normalization rule is that a record says what happened, not
		// what the CLI's line looked like. The verbatim line stays in
		// format=raw.
		return agent.Event{Type: agent.EventConversationReset, Raw: raw}
	case "system":
		// `init` is the run header; claude sends other subtypes here
		// (compact boundaries among them) and an unmodelled one stays raw,
		// which is the phase 1 tolerant-parsing rule (task 066).
		//
		// `commands_changed` is one of those, and deliberately so (task
		// 124.16, #512): it re-sends the full list when claude discovers
		// skills mid-turn, but a turn's ending already invalidates its
		// directory unconditionally (task 124.9), and a *bundled* skill is
		// shipped with the binary and never appears part-way through a
		// session. There is nothing left for it to signal.
		if line.Subtype == "init" {
			return parseInit(line, raw)
		}
		return agent.Event{Type: agent.EventUnknown, Raw: raw}
	default:
		return agent.Event{Type: agent.EventUnknown, Raw: raw}
	}
}

// parseInit normalizes the `system`/`init` line claude writes before any of
// the model's work: the directory it is working in, the tools it was given
// (task 066) and the skills its process loaded (task 124.16). Hook lines and
// a forked skill's kickoff can precede it (task 124.2).
func parseInit(line *streamLine, raw []byte) agent.Event {
	return agent.Event{
		Type: agent.EventRunHeader,
		Header: &agent.RunHeader{
			WorkDir: line.CWD,
			Tools:   line.Tools,
			Skills:  line.Skills,
		},
		Raw: raw,
	}
}

func parseAssistant(line *streamLine, raw []byte) agent.Event {
	ev := agent.Event{Type: agent.EventUnknown, Raw: raw}
	if line.Message == nil {
		return ev
	}
	var texts, thoughts []string
	for _, b := range line.Message.Content {
		switch b.Type {
		case "text":
			if b.Text != "" {
				texts = append(texts, b.Text)
			}
		case "thinking":
			if b.Thinking != "" {
				thoughts = append(thoughts, b.Thinking)
			}
		case "tool_use":
			ev.Tools = append(ev.Tools, agent.ToolUse{
				Name:    b.Name,
				Summary: agent.ToolSummary(b.Input),
				CallID:  b.ID,
				Command: commandOf(b.Name, b.Input),
				Prompt:  stringField(b.Input, "prompt"),
			})
		}
	}
	ev.Text = strings.Join(texts, "\n")
	// Order is precedence, not preference: one line can hold reasoning, text
	// and tool calls at once, and it normalizes to a single event. Assistant
	// text wins because it is what the run is for, tool calls next, and
	// thinking last — a line that is *only* thinking is the case worth
	// surfacing, and claude delivers those blocks whole, so nothing has to be
	// coalesced the way cursor's deltas do (§9.7).
	switch {
	case ev.Text != "":
		ev.Type = agent.EventOutput
	case len(ev.Tools) > 0:
		ev.Type = agent.EventToolUse
	case len(thoughts) > 0:
		ev.Type = agent.EventThinking
		ev.Text = strings.Join(thoughts, "\n")
	}
	return ev
}

// commandTools are the tools whose `command` argument a shell runs: `Bash`,
// its Windows counterpart, and `Monitor`, which watches one (task 175).
var commandTools = map[string]bool{"Bash": true, "PowerShell": true, "Monitor": true}

func commandOf(tool string, input json.RawMessage) string {
	if !commandTools[tool] {
		return ""
	}
	return stringField(input, "command")
}

// stringField reads one string argument of a tool call, "" when it is absent
// or of another shape.
func stringField(input json.RawMessage, key string) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(input, &fields); err != nil {
		return ""
	}
	var s string
	if err := json.Unmarshal(fields[key], &s); err != nil {
		return ""
	}
	return s
}

// parseToolResults normalizes the tool_result blocks of a `user` line. A line
// with none — claude also replays the original prompt this way, and writes a
// loaded skill's body so — stays unknown rather than becoming an empty result
// event; streamParser.claim is what recognizes the skill body (task 124.2).
func parseToolResults(line *streamLine, raw []byte) agent.Event {
	ev := agent.Event{Type: agent.EventUnknown, Raw: raw}
	if line.Message == nil {
		return ev
	}
	res := decodeToolUseResult(line.ToolUseResult)
	verb, launched := resultVerb(res)
	for _, b := range line.Message.Content {
		if b.Type != "tool_result" {
			continue
		}
		body := resultText(b.Content, "\n")
		summary := resultSummary(b.Content)
		if launched {
			// The text beside a background launch is claude's instruction
			// to its own model — internal metadata it asks never be quoted
			// — and the verb already says what happened (task 109).
			summary, body = "", ""
		}
		ev.Results = append(ev.Results, agent.ToolResult{
			CallID:     b.ToolUseID,
			Summary:    summary,
			Verb:       verb,
			Blocked:    blockedByRule(line.ToolResultMeta, b.ToolUseID),
			IsError:    b.IsError,
			Body:       body,
			Background: launched,
		})
	}
	// An edit's patch replaces the prose outcome with its delta and rides
	// along as the body (task 110). `tool_use_result` belongs to the line,
	// not to a block, so it is attributed only when the line reports exactly
	// one result — every recorded line with a patch does — rather than
	// guessed onto one of several.
	if len(ev.Results) == 1 && !ev.Results[0].IsError && res != nil && len(res.StructuredPatch) > 0 {
		r := &ev.Results[0]
		text, added, removed := unifiedPatch(res.StructuredPatch)
		r.Summary = fmt.Sprintf("+%d −%d", added, removed)
		text, truncated := agent.TruncatePatch(text)
		ev.Patch = &agent.Patch{CallID: r.CallID, Name: r.Name, Text: text, Truncated: truncated}
	}
	if len(ev.Results) > 0 {
		ev.Type = agent.EventToolResult
	}
	return ev
}

// unifiedPatch renders a `structuredPatch` as unified hunks and counts the
// lines it adds and removes. The counts are the `+` and `-` body lines across
// every hunk — a hunk header's oldLines and newLines include context — and
// they are taken from the whole patch, before any cap, so a truncated patch
// still reports its true delta.
func unifiedPatch(hunks []streamHunk) (text string, added, removed int) {
	var b strings.Builder
	for i, h := range hunks {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@", h.OldStart, h.OldLines, h.NewStart, h.NewLines)
		for _, l := range h.Lines {
			switch {
			case strings.HasPrefix(l, "+"):
				added++
			case strings.HasPrefix(l, "-"):
				removed++
			}
			b.WriteByte('\n')
			b.WriteString(l)
		}
	}
	return b.String(), added, removed
}

// resultVerbs maps claude's structured `tool_use_result.type` onto the verb a
// reader sees. It holds exactly the types a captured run has shown, and an
// unmapped one yields no verb rather than a guessed past tense: a wrong guess
// fails silently — the verb is simply wrong, and nothing distinguishes that
// from a tool that reported no type at all (the T4.17 rule).
//
// `update` is a `Write` that overwrote an existing file (task 110). An `Edit`
// sends no `type` at all, and is left without a verb rather than given one
// inferred from its payload's keys.
var resultVerbs = map[string]string{
	"create": "created",
	"update": "updated",
}

// resultStatusVerbs maps a subagent call's `tool_use_result.status` onto its
// verb (task 109), under resultVerbs' rule. `completed` is observed too and
// deliberately absent: a call the main loop waited on returns the report, and
// its first line says more than a verb would.
var resultStatusVerbs = map[string]string{
	"async_launched": "started in background",
}

// decodeToolUseResult probes a `user` line's `tool_use_result` for the
// structured object. The payload is either that object or a bare string, so
// a failed decode is not an error — a string there is claude's other shape,
// and it simply carries no verb and no patch. nil is either that or no
// payload at all.
func decodeToolUseResult(payload json.RawMessage) *streamToolUseResult {
	if len(payload) == 0 {
		return nil
	}
	var res streamToolUseResult
	if err := json.Unmarshal(payload, &res); err != nil {
		return nil
	}
	return &res
}

// resultVerb reads the verb off a decoded `tool_use_result`, and whether it
// reports a background launch.
func resultVerb(res *streamToolUseResult) (verb string, launched bool) {
	if res == nil {
		return "", false
	}
	if v, ok := resultStatusVerbs[res.Status]; ok {
		return v, true
	}
	if res.BackgroundTaskID != "" {
		return resultStatusVerbs["async_launched"], true
	}
	return resultVerbs[res.Type], false
}

// blockedByRule reports whether a permission rule refused this call, from the
// line's `tool_result_meta`. A meta entry with any other
// `non_execution_kind` is not treated as blocked: only `permission-rule` has
// been captured, and the others are unknown conditions rather than known ones.
func blockedByRule(meta []streamToolResultMeta, callID string) bool {
	for _, m := range meta {
		if m.ID == callID && m.NonExecutionKind == "permission-rule" {
			return true
		}
	}
	return false
}

// resultSummaryMax caps a tool result at roughly one pane line. The outcome
// is the point — "did that work" — and the tool's full output is in the
// transcript, where a reader who wants 500 lines of grep hits can find it.
const resultSummaryMax = 120

// resultSummary reduces a tool_result's content to one line. Claude sends
// either a bare string or an array of content blocks depending on the tool,
// so both are decoded and anything else yields nothing rather than a guess.
func resultSummary(content json.RawMessage) string {
	return agent.OneLine(resultText(content, " "), resultSummaryMax)
}

// resultText is a tool_result's content whole, its text blocks joined by sep.
func resultText(content json.RawMessage, sep string) string {
	if len(content) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(content, &text); err == nil {
		return text
	}
	var blocks []streamBlock
	if err := json.Unmarshal(content, &blocks); err != nil {
		return ""
	}
	var texts []string
	for _, b := range blocks {
		if b.Text != "" {
			texts = append(texts, b.Text)
		}
	}
	return strings.Join(texts, sep)
}

// streamAPIErrorParams is the detail a `result` line attaches to an API
// refusal. Only the rate-limit block is decoded.
type streamAPIErrorParams struct {
	RateLimitInfo *streamRateLimitInfo `json:"rate_limit_info"`
}

// streamRateLimitInfo is the window a quota refusal names. ResetsAt is unix
// seconds — the reset the CLI also prints in local wall-clock form, which
// nothing here tries to parse.
type streamRateLimitInfo struct {
	ResetsAt int64 `json:"resetsAt"`
}

// apiErrorUsageLimit is the `api_error` code of a spent quota window.
const apiErrorUsageLimit = "usage_limit_reached"

func parseResult(line *streamLine, raw []byte) agent.Event {
	res := agent.RunResult{
		IsError:    line.IsError || (line.Subtype != "" && line.Subtype != "success"),
		ResultText: line.Result,
		CostUSD:    line.TotalCostUSD,
	}
	if res.IsError {
		res.ErrorMessage = line.Result
		if res.ErrorMessage == "" {
			res.ErrorMessage = line.Subtype
		}
	}
	if line.Usage != nil {
		res.InputTokens = line.Usage.InputTokens
		res.OutputTokens = line.Usage.OutputTokens
		res.CacheReadTokens = line.Usage.CacheReadInputTokens
		res.CacheCreationTokens = line.Usage.CacheCreationInputTokens
	}
	// The structured verdict, read here because this is the only place that
	// sees the result line's fields; Wait prefers it over the text match in
	// classify. It is bound to an *error* result for the reason classify is
	// (2026-09-08): a run that finished cleanly is never a quota stop.
	if res.IsError && line.APIError == apiErrorUsageLimit {
		f := &agent.Failure{Kind: agent.FailureUsageLimit}
		if p := line.APIErrorParams; p != nil && p.RateLimitInfo != nil {
			f.RetryAfter = plausibleReset(p.RateLimitInfo.ResetsAt, time.Now())
		}
		res.Failure = f
	}
	res.Duration = time.Duration(line.DurationMS) * time.Millisecond
	res.APIDuration = time.Duration(line.DurationAPIMS) * time.Millisecond
	res.NumTurns = line.NumTurns
	res.StopReason = line.StopReason
	res.TerminalReason = line.TerminalReason
	res.ModelUsage = modelUsage(line.ModelUsage)
	for _, d := range line.PermissionDenials {
		res.PermissionDenials = append(res.PermissionDenials,
			agent.PermissionDenial{ToolName: d.ToolName, CallID: d.ToolUseID})
	}
	return agent.Event{Type: agent.EventResult, Result: &res, Raw: raw}
}

// modelUsage flattens claude's `modelUsage` map into the normalized slice.
// The keys are sorted rather than ranged over: Go randomizes map iteration,
// and a pane whose per-model lines reorder between two reads of the same
// transcript is a bug a reader would blame on the run.
func modelUsage(m map[string]streamModelUsage) []agent.ModelUsage {
	if len(m) == 0 {
		return nil
	}
	models := make([]string, 0, len(m))
	for name := range m {
		models = append(models, name)
	}
	slices.Sort(models)
	out := make([]agent.ModelUsage, 0, len(models))
	for _, name := range models {
		u := m[name]
		out = append(out, agent.ModelUsage{
			Model:               name,
			InputTokens:         u.InputTokens,
			OutputTokens:        u.OutputTokens,
			CacheReadTokens:     u.CacheReadInputTokens,
			CacheCreationTokens: u.CacheCreationInputTokens,
			CostUSD:             u.CostUSD,
		})
	}
	return out
}
