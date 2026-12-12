package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// PermissionMode selects how much autonomy the agent CLI gets (spec §9.4).
type PermissionMode string

// Permission modes (spec §9.4).
const (
	FullAuto   PermissionMode = "full-auto"
	Restricted PermissionMode = "restricted"
)

// InputPolicy is the step's reaction to a mid-run input request (spec §7.4).
// Ignored by adapters without input support.
type InputPolicy string

// Input policies (spec §7.4).
const (
	InputWait InputPolicy = "wait"
	InputDeny InputPolicy = "deny"
)

// Option provenance values (spec §9.6).
const (
	SourceCLI     = "cli"     // probed from the installed binary
	SourceCurated = "curated" // catalog shipped with vincent
)

// InputSupport is what an adapter can *ever* do about mid-run input, known
// without probing (spec §9.5, task 013). It is the static half of
// Availability.SupportsInput, which is the same question answered about the
// binary actually installed.
//
// It exists so §8.2 validation — which never spawns a process — can reject a
// workflow that requires interaction on an adapter where interaction is
// impossible, at the moment its author is looking at the file.
type InputSupport string

// Input support levels (task 013). There are two: no adapter supports input
// regardless of version, so an "always" would be a value nothing sets.
const (
	// InputNever is an adapter with no control channel at all — codex and
	// cursor. No version of the CLI can ask a question mid-run.
	InputNever InputSupport = "never"
	// InputDetected is an adapter whose support depends on the installed
	// binary — claude, gated to the fixture-verified version family (§9.3).
	// Only a probe can answer, so §8.2 does not judge it.
	InputDetected InputSupport = "detected"
)

// ErrRestrictedUnsupported is returned by Start when the adapter cannot
// honor PermissionMode Restricted on this platform (spec §9.4). It lives here
// rather than in an adapter package so the engine can recognize the condition
// without depending on any implementation.
//
// Adapters return it instead of silently downgrading to full-auto: running a
// step unrestricted because restricting was unavailable inverts the very
// choice the step made. Cursor on Windows is the one case today (§9.7).
var ErrRestrictedUnsupported = errors.New("restricted permission mode is unsupported on this platform")

// ErrMCPUnsupported is returned by Start when the adapter cannot carry the MCP
// server the step asked for (spec §9.1, §13.4, task 057 decision 8). The
// engine fails the step with `mcp_unsupported`, mirroring
// ErrRestrictedUnsupported.
//
// No shipped adapter returns it, and none checks the installed CLI version
// for MCP support (amended 2026-09-14, issue #375). It is the contract for a
// future adapter with no per-run MCP surface, proven against a stub.
//
// This is a deliberate departure from the standing rule that a capability an
// adapter lacks is stated in §9.x and ignored at run time. The reasoning is
// that a workflow whose prompt depends on the vincent tools should fail loudly
// rather than run an agent that silently has none: the run would burn minutes
// and money producing work premised on a channel that was never there.
var ErrMCPUnsupported = errors.New("this agent CLI cannot be given an MCP server for a single run")

// ErrResumeUnsupported is returned by Start when the adapter cannot resume a
// prior session of its CLI (spec §9.1, §9.3, §9.7, task 063). It is the third
// sentinel of the ErrRestrictedUnsupported shape, and it exists for the same
// reason: a chat that silently started a *fresh* session would answer as if it
// had context it does not have, and no reader could tell that apart from a
// working conversation.
//
// The refusal is normally made long before Start — chat creation consults
// CanResume and refuses the adapter outright (§5.5) — so this is the
// belt-and-braces half, for a caller that built a RunSpec by hand.
var ErrResumeUnsupported = errors.New("this agent CLI cannot resume a previous session")

// ErrResumeAtUnsupported is returned by Start when RunSpec.ResumeAt is set
// and the adapter cannot resume its session at a point inside it (task 167
// decision A). It is the ErrResumeUnsupported shape for the same reason: a
// rewound chat whose next turn quietly resumed the *whole* session would
// answer from turns the human just rewound away, and nothing on the screen
// would say so. The caller's answer is the seeded fallback — Preamble with
// no ResumeSessionID — never a plain resume.
var ErrResumeAtUnsupported = errors.New("this agent CLI cannot resume a session at an earlier message")

// Resumer is the optional capability an adapter implements when its CLI can
// resume its own prior session (spec §9.1, task 063 / §7.3 amended).
//
// It is an optional interface rather than an Adapter method so that "adding an
// agent CLI is one new implementation with zero core changes" stays true: an
// adapter that says nothing cannot resume. All four shipped adapters
// implement it, and since task 138.11 all four return true, each pinned to a
// fixture from a named CLI build. The false leg is exercised against
// agenttest.StubNonResuming — a refusal proven only against whichever CLI
// happens to lack the capability today inverts itself the day that CLI gains
// it, which is exactly what happened here.
type Resumer interface {
	// SupportsResume reports whether Start honors RunSpec.ResumeSessionID.
	SupportsResume() bool
}

// RestrictedResumer is implemented by an adapter that can say whether a
// resumed run honors `restricted` (§9.4). An adapter that does not implement it
// keeps the permission mode on a resumed run the way it does on a fresh one.
type RestrictedResumer interface {
	// SupportsRestrictedResume reports whether a resumed run can be
	// restricted at all.
	SupportsRestrictedResume() bool
}

// CanResumeRestricted reports whether every turn of a restricted chat would
// run restricted on a (task 119). A chat linked to a task whose workflow says
// `restricted` is refused on an adapter that cannot, rather than letting its
// second turn quietly run full-auto.
func CanResumeRestricted(a Adapter) bool {
	r, ok := a.(RestrictedResumer)
	return !ok || r.SupportsRestrictedResume()
}

// ResumeSettingsChanger is implemented by an adapter that can say whether a
// resumed run honours a model or effort different from the one the session
// last ran with (task 162 decision 8, §9.1). Every adapter already passes its
// model and effort flags beside its resume flag; what is not assumed is that
// the CLI acts on a *changed* value rather than keeping the session's own.
//
// It is true only for an adapter with a capture, named by CLI version, of a
// resumed session that ran on a different model — never from `--help`. An
// adapter that does not implement it, or answers false, has a chat whose
// model and effort are fixed once its first turn has run.
type ResumeSettingsChanger interface {
	// SupportsResumeSettingsChange reports whether a resumed run honours a
	// changed RunSpec.Model and RunSpec.Effort.
	SupportsResumeSettingsChange() bool
}

// CanChangeOnResume reports whether a chat on a may change its model or
// effort between turns (task 162 decision 8). The permission mode is not
// gated here: it is §9.4's question, answered by CanResumeRestricted.
func CanChangeOnResume(a Adapter) bool {
	r, ok := a.(ResumeSettingsChanger)
	return ok && r.SupportsResumeSettingsChange()
}

// ResumeAtPointer is implemented by an adapter that can say whether its CLI
// resumes a session at a given message and forks it there (task 167
// decision A, §9.1) — the half of a rewind that puts the conversation back
// where the code went. Only claude implements it, and claude's answer is
// detected from the installed binary, not declared: the flag it rests on is
// absent from `--help`.
type ResumeAtPointer interface {
	// SupportsResumeAtPoint reports whether Start honours RunSpec.ResumeAt.
	SupportsResumeAtPoint() bool
}

// CanResumeAtPoint reports whether a rewound chat on a can resume at its
// anchor (task 167). false is the seeded fallback: the next turn starts a
// fresh session with the kept turns as RunSpec.Preamble.
func CanResumeAtPoint(a Adapter) bool {
	r, ok := a.(ResumeAtPointer)
	return ok && r.SupportsResumeAtPoint()
}

// CanResume reports whether a can resume a prior session. It is what the API
// consults before creating a chat on an adapter (§5.5).
func CanResume(a Adapter) bool {
	r, ok := a.(Resumer)
	return ok && r.SupportsResume()
}

// CumulativeUsage is implemented by an adapter whose CLI reports a resumed
// run's token figures as the whole session's totals rather than the run's own
// (spec §9.9, task 138.11 decision 1). Copilot is the one: its usage
// checkpoint is a session-wide account (resume_1.0.105.jsonl holds the first
// run's tokens as well as the resumed one's), and no other line carries a
// per-call figure. A chat turn on such an adapter records the difference from
// the same session's previous turn, which internal/chatrun computes.
//
// It is optional for the reason Resumer is: an adapter that says nothing
// reports per-run figures, so claude, codex and cursor are unchanged.
type CumulativeUsage interface {
	// UsageIsSessionTotal reports whether RunResult's token figures are the
	// session's running totals.
	UsageIsSessionTotal() bool
}

// UsageIsSessionTotal reports whether a's RunResult token figures are its
// session's running totals rather than one run's (see CumulativeUsage).
func UsageIsSessionTotal(a Adapter) bool {
	c, ok := a.(CumulativeUsage)
	return ok && c.UsageIsSessionTotal()
}

// CacheInInput is implemented by an adapter whose InputTokens already count
// the cached input its CacheReadTokens report (task 157, §9.3). Codex is the
// one: its `input_tokens` includes `cached_input_tokens`, as OpenAI's usage
// does. A chat turn's heading adds the cache counts to the input to show
// what a turn processed (task 157 decision 3), so on such an adapter the
// turn records no cache counts rather than counting the cache twice.
//
// It is optional for the reason CumulativeUsage is: an adapter that says
// nothing reports its cache apart from its input, which claude and copilot do.
type CacheInInput interface {
	// InputIncludesCache reports whether InputTokens counts the cache reads.
	InputIncludesCache() bool
}

// InputIncludesCache reports whether a's InputTokens already count its cache
// reads (see CacheInInput).
func InputIncludesCache(a Adapter) bool {
	c, ok := a.(CacheInInput)
	return ok && c.InputIncludesCache()
}

// Compactor is implemented by an adapter whose CLI compacts a conversation's
// context when sent a command as the next message (task 157 decision 4,
// §9.1). Claude is the one: `/compact`. The chat's context gauge offers the
// command past its threshold, and only for an adapter that names one —
// compaction is never emulated.
type Compactor interface {
	// CompactCommand is the message that compacts the session, verbatim.
	CompactCommand() string
}

// CompactCommand is a's compact command, or "" when it has none (see
// Compactor).
func CompactCommand(a Adapter) string {
	if c, ok := a.(Compactor); ok {
		return c.CompactCommand()
	}
	return ""
}

// MCPServer is the vincent MCP endpoint a step's agent is wired to (spec
// §9.1, §13.4). Nil — the zero value of RunSpec.MCP — is a run with no
// vincent tools, which is every run before task 057 and every run under
// `mcp.wire_steps: false`.
//
// Each adapter carries it its own way; none of them share a mechanism, which
// is why this is a value rather than a rendered flag (decision 8).
type MCPServer struct {
	// Name is the registration name. It is load-bearing: claude derives a
	// tool's namespaced name from it, so §9.4's restricted allow-list matches
	// `mcp__{Name}__*`.
	Name string
	// URL is the streamable-HTTP endpoint — the daemon's per-step one.
	URL string
	// Token is the bearer token for URL. It is the per-step secret, not the
	// daemon token: it is minted for one step run and dead when the step ends
	// (§13.4).
	Token string
}

// Adapter is the only surface the daemon consumes to run agents (spec §9.1);
// adding an agent CLI is one new implementation with zero core changes.
type Adapter interface {
	// Name returns the adapter name ("claude", "codex").
	Name() string
	// Detect probes the installed CLI: found, path, version, input support.
	// Absence is reported in the Availability, not as an error.
	Detect(ctx context.Context) (Availability, error)
	// Options probes the CLI ad hoc for selectable models/efforts, merged
	// with the curated catalog (spec §9.6). On probe failure it returns the
	// curated catalog alongside the error — degrade, never block.
	Options(ctx context.Context) (Options, error)
	// Path resolves the binary without spawning it (config knob, else PATH),
	// so the catalog cache can key on binary identity cheaply (§9.6; T2.11
	// interface addition).
	Path() (string, error)
	// Curated returns the compiled-in catalog without probing — what §8.2
	// validation reads while the cache is unprimed (T2.11 interface
	// addition).
	Curated() Options
	// NewLineParser returns a parser for this adapter's transcript lines, so
	// a recorded run can be normalized after the fact with exactly the code
	// that normalized it live (§13.2 format=normalized; T3.3 interface
	// addition). One parser handles one file, in order: some dialects carry
	// state across lines.
	NewLineParser() LineParser
	// Start launches one agent run. The returned handle's process is killed
	// (whole tree) when ctx is canceled.
	Start(ctx context.Context, spec RunSpec) (RunHandle, error)
}

// Availability is the result of Detect (spec §9.5).
type Availability struct {
	Found         bool
	Path          string // resolved binary path when found
	Version       string
	SupportsInput bool   // mid-run input requests (spec §7.4)
	LoggedIn      *bool  // nil = unknown (best effort; §9.5 — the probe could not answer, or the CLI has none)
	Error         string // why not found / not probed
	// VersionVerdict is what vincent knows about this *build* (task 041):
	// tested, untested, or a build known to break. It rides here rather than
	// behind a new Adapter method because this is where the version already
	// is, and because claude's SupportsInput gate is computed from the same
	// probe — one Detect answers both version questions.
	//
	// It is advisory: nothing anywhere refuses a run on account of it (§9.5).
	VersionVerdict VersionVerdict
	// TestedVersions is the adapter's verified build list, rendered for a
	// human — what a row saying `untested` is untested *against*. A verdict
	// with nothing to compare it to sends the reader to the source.
	TestedVersions string
}

// RunSpec describes one agent run (spec §9.1).
type RunSpec struct {
	Prompt string // written to stdin, never argv (Windows 8 KB argv limit)
	// Preamble is context for the model that rides ahead of Prompt, and is
	// never part of the human's message: a linked chat's opening context on
	// its first turn (§5.5, task 119). Empty is every other run.
	//
	// It is its own field because claude expands a leading `/name` only when
	// it starts the message's last text block (issue #499, captured against
	// 2.1.277), so claude's input mode sends it as a separate block ahead of
	// Prompt. Every path that takes the prompt as one string sends
	// JoinedPrompt instead.
	Preamble       string
	WorkDir        string // the task worktree
	Model          string // resolved per §8.6; "" = CLI default
	Effort         string // resolved per §8.6; adapter-native; "" = CLI default
	PermissionMode PermissionMode
	OnInput        InputPolicy // ignored when the adapter lacks input support
	// Images are image files the run is given beside its prompt, as absolute
	// paths in the order the human's message names them (task 170, §5.5).
	// Only an adapter that implements ImageAttacher reads it; a caller checks
	// CanAttachImages first, and an adapter without the capability ignores
	// the field rather than emulating it.
	Images []string
	// ReportInvocations asks the CLI to report the commands it expanded from
	// the prompt, so a skill the human named with a leading `/name` reaches
	// the stream as an EventSkill instead of leaving no trace at all (task
	// 124.10, §9.2). It is opt-in and ignorable, like OnInput: an adapter
	// that cannot ask for it runs exactly as it would without it.
	//
	// Only a chat turn sets it. A task step never does: what the CLI adds is
	// an echo of everything vincent wrote to its stdin, which for a step is
	// its rendered prompt — a 200-line failure block among it — and every
	// §7.4 answer, for a feature tasks do not have.
	ReportInvocations bool
	// BackgroundWait is how long the run stays open after the agent ends a
	// turn while work it started in the background is still running (§9.2,
	// task 133), so the CLI can wake the model when that work finishes
	// instead of killing it on exit. The window restarts at each turn the
	// agent ends; when it lapses the run ends on the agent's last answer and
	// the CLI stops what is left. Zero ends the run at the first answer,
	// which is what every run did before. An adapter whose CLI has no
	// background work ignores it.
	BackgroundWait time.Duration
	// MCP is the vincent MCP server this run is wired to (§13.4, task 057).
	// nil is a run with no vincent tools. An adapter that cannot carry one
	// returns ErrMCPUnsupported from Start rather than starting without it.
	MCP *MCPServer
	// ResumeSessionID resumes the agent CLI's own prior session instead of
	// starting a fresh one (§7.3, amended for chats only — task 063). Empty
	// is the fresh session every workflow step gets and always got.
	//
	// Only a chat turn ever sets it. An adapter that cannot resume returns
	// ErrResumeUnsupported from Start rather than starting a fresh session
	// under a spec that promised continuity.
	ResumeSessionID string
	// ResumeAt resumes ResumeSessionID at one of its messages rather than at
	// its end, and forks it there (task 167 decision A): a claude assistant
	// message uuid, the RunResult.ResumeAnchor of the last turn a rewind
	// kept. It means nothing without ResumeSessionID. The run's
	// RunResult.SessionID is the forked session's, never the resumed one's,
	// so the abandoned branch of the conversation stays intact under its
	// own id.
	//
	// An adapter that cannot honour it returns ErrResumeAtUnsupported from
	// Start rather than resuming the whole session.
	ResumeAt string
	// Env is the child's environment, resolved from §12.3 `environment:`
	// (T4.23). nil still means "inherit the daemon's", which is what tests
	// and any other caller get; the engine always populates it, so a running
	// step's environment is a decided value rather than an inherited one.
	Env []string
	// Launcher starts the run's process (task 062.1). nil means the host
	// launcher, which is what tests, chats and any other caller get — the
	// same nil-keeps-today's-behaviour convention Env follows. The adapter
	// builds the Command; the launcher decides where it runs, and Start
	// resolves the binary through it too (task 062.2 decision 2).
	Launcher Launcher
}

// JoinedPrompt is the run's prompt as the one string a single-block path
// sends: Prompt alone with no Preamble, and otherwise the preamble followed
// by the message in `<message>` tags. The message stays verbatim inside the
// tags, never a template (025 decision 5). It is the one place that framing
// is spelled, so claude below the input gate, codex, cursor and copilot send
// the same bytes a linked first turn always sent.
func (s RunSpec) JoinedPrompt() string {
	if s.Preamble == "" {
		return s.Prompt
	}
	return strings.TrimSuffix(s.Preamble, "\n") + "\n\n<message>\n" +
		strings.TrimSuffix(s.Prompt, "\n") + "\n</message>\n"
}

// RunHandle is a live agent run (spec §9.1).
type RunHandle interface {
	// Events streams normalized events; closed when the stream ends. Every
	// event carries the verbatim stream line in Raw for lossless transcripts.
	Events() <-chan Event
	// Respond answers the pending InputRequest (spec §7.4); an error is
	// returned if none is pending or the adapter lacks input support.
	Respond(resp InputResponse) error
	// Wait blocks until process exit and returns the assembled result.
	Wait() (RunResult, error)
	// Terminate asks the run's process tree to exit, the graceful half of
	// spec §6's cancel. On platforms with no such primitive it is the same
	// as Kill; the caller's grace period elapses either way.
	Terminate() error
	// Kill terminates the run's whole process tree.
	Kill() error
	// PID returns the OS process id of the run — recorded on the StepRun
	// (spec §14 pid column) for crash-recovery journaling (§12.4).
	PID() int
	// Argv is the command line the adapter actually spawned, for the §12.3
	// debug record. It exists because "which flags did this run get" was
	// unanswerable from outside the adapter, and that is precisely the
	// question a misbehaving run raises — a step that prompted for
	// permissions could not be shown to have resolved to `restricted`.
	Argv() []string
}

// EventType classifies normalized agent events (spec §9.1).
type EventType string

// Normalized event types. Unknown stream lines are transcripted but not
// normalized (tolerant parsing, phase 1 decision).
const (
	EventOutput  EventType = "output"
	EventToolUse EventType = "tool_use"
	// EventToolResult reports what a tool invocation did (T4.16). It carries
	// an outcome, not the tool's output — see ToolResult.
	EventToolResult EventType = "tool_result"
	// EventThinking carries the model's reasoning text (T4.16). It is
	// emitted only for whole reasoning blocks: a dialect that streams
	// token-level deltas coalesces them itself rather than emitting one
	// event per fragment, so a live tail is never a stream of half-words
	// (spec §9.7, amended).
	EventThinking EventType = "thinking"
	EventUsage    EventType = "usage"
	// EventRunHeader is what the CLI announced about the run *before* any
	// work happened — its working directory and the tool set it was given
	// (task 066). It is emitted at most once, from the CLI's init line, and it
	// is the one event that describes the run rather than something that
	// occurred inside it. The init line is not always the stream's first:
	// claude writes hook lines before it, and a forked skill's kickoff (task
	// 124.2), so nothing may assume the header opens the stream.
	//
	// claude reports one (§9.2), and so does cursor, from its init line's
	// `cwd` with no tool list (task 108, §9.7). codex emits no equivalent line
	// and never produces this event (§9.3).
	EventRunHeader EventType = "run_header"
	// EventPlan carries the agent's running to-do list — the plan it wrote
	// for itself and ticks over as it works (task 070). It is emitted every
	// time the list changes, each event carrying the whole list rather than
	// a delta, because a reader who joins mid-run needs the current state
	// and not the history of one.
	//
	// Only codex reports one today (§9.3); claude's `TodoWrite` and cursor's
	// equivalent are tool calls, not a dedicated stream item, and neither
	// adapter produces this event (§9.2, §9.7). copilot has no to-do tool and
	// never produces one either (§9.9).
	EventPlan EventType = "plan"
	// EventCommandOutput carries what a command a tool ran actually printed
	// — the output body ToolResult refuses to hold (task 070). It is a
	// separate event for that reason: an outcome is two words and always
	// worth showing, while an output body is unbounded and worth showing
	// only to a reader who asked for the machine.
	//
	// codex reports one from `command_execution.aggregated_output` (§9.3), and
	// copilot from a `bash` completion's `result.content` (§9.9). claude and
	// cursor report a tool's output nowhere vincent parses.
	EventCommandOutput EventType = "command_output"
	// EventSubagentStarted, EventSubagentProgress and EventSubagentFinished
	// report a subagent the run spawned — its start, a running tally, and
	// its end — keyed by the call that spawned it (task 109). Every one
	// carries a Subagent. The records a subagent itself produces are
	// ordinary events stamped with ParentCallID; these three are the main
	// loop's own account of the sub-run.
	//
	// claude reports all three, from its `local_agent` task lines (§9.2);
	// copilot reports the start and the finish from its `subagent.*` lines,
	// and no progress (§9.9). codex and cursor have no subagents in their
	// dialects and never produce these events (§9.3, §9.7).
	EventSubagentStarted  EventType = "subagent_started"
	EventSubagentProgress EventType = "subagent_progress"
	EventSubagentFinished EventType = "subagent_finished"
	// EventTask reports a command the CLI runs as a task of its own — a
	// background shell or a monitor — starting or ending (task 175). Like the
	// subagent events it is the main loop's account, keyed by the call that
	// started the work, and it carries a Task.
	//
	// Only claude reports one, from its `local_bash` task lines (§9.2). The
	// other dialects run every command in the foreground and never produce
	// this event.
	EventTask EventType = "task"
	// EventSkill reports that a skill's content entered the conversation —
	// the CLI loaded one the agent asked for, or expanded one the human's
	// message named (task 124.2). It is emitted at most once per load and
	// always carries a Skill. The skill's rendered body never rides on it: an
	// outcome record carries no body (T4.16), and the transcript holds the
	// line verbatim.
	//
	// Only claude reports one, from the `isSynthetic` line that follows a
	// `Skill` result and from a forked skill's kickoff (§9.2). codex, cursor
	// and copilot never produce this event: codex's stream has no skill item,
	// cursor's says nothing about a skill it expanded, and copilot's
	// `skill.invoked` never reaches stdout (§9.3, §9.7, §9.9). Nothing
	// synthesizes one from a tool call.
	EventSkill EventType = "skill"
	// EventInputEcho is a line on which the CLI echoed back the prompt vincent
	// wrote to its stdin (task 124.2). It carries nothing a client renders —
	// the text is already on screen, as a chat's human message or a step's
	// rendered prompt — and exists so the line stops counting as unrecognized.
	//
	// cursor produces one from its `user` line (§9.7), claude on a chat turn
	// (§9.2, task 124.10), and copilot from the root agent's `user.message`
	// (§9.9). codex echoes nothing vincent parses.
	EventInputEcho EventType = "input_echo"
	// EventConversationReset reports that the agent CLI threw away its own
	// conversation and started a new one — what `/clear` does when it passes
	// through a chat verbatim (task 124.20, decision 78). It carries no
	// payload: the whole of the record is its type, as EventInputEcho's is,
	// because what a reader needs is the point in the transcript where the
	// agent's memory restarted and nothing else. The ids the line carries are
	// the CLI's own line shape and stay in format=raw (task 124.3, #498).
	//
	// Unlike EventInputEcho it does publish a live chunk: an echoed prompt is
	// already on screen, and a reset is news.
	//
	// Only claude produces one, from its top-level `conversation_reset` line
	// (§9.2, captured from 2.1.278). codex, cursor and copilot have no
	// comparable line in their dialects and never produce this event (§9.3,
	// §9.7, §9.9); nothing
	// synthesizes one from a session id that changed mid-stream.
	EventConversationReset EventType = "conversation_reset"
	// EventInputRequest carries a mid-run input request (spec §7.4). A nil
	// Request means the adapter received a control message it could not
	// parse or that violates the serial-request contract — the engine fails
	// the attempt with input_protocol_error rather than wait on a request it
	// can't render (spec §18).
	EventInputRequest EventType = "input_request"
	// EventInputCanceled reports that the agent withdrew its pending input
	// request (T2.12 interface addition); the engine resumes the run via the
	// input_closed transition (spec §6).
	EventInputCanceled EventType = "input_canceled"
	EventResult        EventType = "result"
	EventError         EventType = "error"
	EventUnknown       EventType = "unknown"
)

// LineParser normalizes one verbatim stream line into an Event. Parsers are
// stateful for dialects that derive an event from earlier lines (codex's
// result text is the last agent_message it saw), so a parser instance
// belongs to exactly one stream or transcript file and must see its lines in
// order.
type LineParser func(raw []byte) Event

// Event is one normalized agent stream event.
type Event struct {
	Type    EventType
	Text    string        // EventOutput: assistant text; EventThinking: reasoning text
	Tools   []ToolUse     // tools invoked in this event
	Results []ToolResult  // EventToolResult: outcomes reported by this line
	Request *InputRequest // EventInputRequest
	Result  *RunResult    // EventResult
	Header  *RunHeader    // EventRunHeader
	Plan    *Plan         // EventPlan
	// Output is a command's output body. It rides on EventCommandOutput,
	// and also on the EventToolResult of a dialect that reports the outcome
	// and the output on one line — codex's `item.completed` for a
	// `command_execution` is exactly that (task 070). A consumer that
	// renders both must therefore check Output on a result event too; the
	// two are separate *records* precisely because they are shown at
	// different verbosity levels.
	Output *CommandOutput
	// Patch is a file edit's hunks. It rides on the EventToolResult that
	// reports the edit's outcome, the way Output does for codex, because
	// claude reports both on one `user` line (task 110). It gets no event
	// type of its own: no dialect sends a patch on a line of its own.
	Patch *Patch
	// Subagent rides on the three EventSubagent* events.
	Subagent *Subagent
	// Task rides on EventTask.
	Task *Task
	// Skill rides on EventSkill.
	Skill   *SkillInvocation
	Message string // EventError: what went wrong
	// ParentCallID attributes this event to the tool call that spawned the
	// sub-run it came from — claude's `parent_tool_use_id`, which is stamped
	// on every line a subagent produces (task 066). Empty is the main loop,
	// and is also every adapter that does not report the field.
	//
	// §15's pane draws a record carrying it behind a rail, one level quieter
	// than the main loop (task 109). Nothing keys on the spawning tool's
	// name: claude called it `Task` in its tool list and `Agent` in every
	// captured call.
	ParentCallID string
	// Raw is the verbatim stream line, which transcripts write. The one
	// exception is a coalesced EventThinking: its Text was accumulated
	// across earlier delta lines, so Raw is the line that closed the block
	// rather than the line the text came from (spec §9.7). Nothing downstream
	// pairs Text with Raw, and offsets stay correct because the closing line
	// is the one that had just been written.
	Raw []byte
}

// RunHeader is what an agent CLI announced about the run before starting it
// (task 066, §9.2): where it is running and what it was allowed to reach.
// Both fields are empty for an adapter whose dialect has no such line — the
// header simply never arrives, and nothing synthesizes one.
type RunHeader struct {
	// WorkDir is the directory the CLI reported working in. It is the
	// adapter's own report, not vincent's RunSpec.WorkDir: the point of
	// showing it is that the two could disagree.
	WorkDir string
	// Tools is the tool set the run was given, in the order the CLI listed
	// it. "What could this agent actually reach" has no other answer in a
	// transcript.
	Tools []string
	// Skills are the names of the skills the run's process actually loaded,
	// in the CLI's order (task 124.16, #512). It is claude's alone: codex
	// emits no init line at all (§9.3) and cursor's carries no skill list
	// (§9.7), so neither ever fills it and nothing synthesizes one.
	//
	// Names only — no descriptions, no hints — so it is never the list a
	// client is served. It is a classifier: claude's `builtin` flag marks a
	// bundled skill and a built-in command alike, and this array holds the
	// bundled half and not the commands, which is the one machine signal
	// that separates the two (§9.6, SkillCache.ReportBundled).
	Skills []string
}

// Subagent is what the main loop reported about one subagent it spawned
// (task 109, §9.2). Which fields are set depends on the event carrying it:
// a start names the sub-run, a progress event tallies it, and a finish gives
// its status and a one-line summary. Every field is empty for an adapter that
// does not report subagents, and nothing synthesizes one from tool calls.
type Subagent struct {
	// CallID is the tool call that spawned the subagent — the id every record
	// the subagent produces carries as its ParentCallID.
	CallID string
	// Description is the sub-run's short title, and AgentType the kind of
	// agent the run asked for. Background is a sub-run the main loop did not
	// wait on.
	Description string
	AgentType   string
	Background  bool
	// Status is how the sub-run ended, verbatim from the dialect. Summary is
	// its final report reduced to one capped line: the report itself is a
	// body, and the transcript holds it (T4.16).
	Status  string
	Summary string
	// ToolUses, TotalTokens and Duration are the running or final tally, and
	// LastTool the tool the sub-run most recently used. Zero is unreported.
	ToolUses    int
	TotalTokens int64
	Duration    time.Duration
	LastTool    string
	// TaskID is the CLI's own id for the sub-run, which is what stops it
	// (TaskController). Report is the final report whole, where Summary is
	// one line of it. Neither reaches a transcript record: a client that
	// wants the report asks for the call's details (task 175).
	TaskID string
	Report string
}

// Task is a command running as a task of the CLI's own: a background shell or
// a monitor (task 175, §9.2). A start and an end are the same event with
// Status telling them apart, because nothing is reported in between.
type Task struct {
	// CallID is the tool call that started the command, and TaskID the CLI's
	// id for the running work, which TaskController takes.
	CallID string
	TaskID string
	// Description is the command's short title. Background is work the main
	// loop does not wait on.
	Description string
	Background  bool
	// Nested is a command a subagent started rather than the main loop.
	Nested bool
	// Status is empty while the command runs and is how it ended, verbatim
	// from the dialect, once it has. Summary is the CLI's sentence about that
	// ending, one capped line.
	Status   string
	Summary  string
	Duration time.Duration
}

// SkillInvocation is one skill load a CLI reported (task 124.2, §9.2). It is
// named apart from Skill, which is an entry of a listing: this is a load that
// happened. Every field is the CLI's own report, and "" means the CLI did not
// report it (task 124 decision 17) — which fields a load fills depends on how
// the dialect announced it, and nothing synthesizes the rest.
type SkillInvocation struct {
	// Name is the skill as the CLI resolved it, namespace included. It is
	// empty only on a refusal that names no skill.
	Name string
	// Args are the arguments the skill was invoked with, flattened to one
	// capped line.
	Args string
	// By is who invoked the skill: "human" for one the human's message named,
	// "agent" for one the model asked for.
	By string
	// CallID is the `Skill` tool call of an agent's invocation, so the load
	// pairs with that call's agent.tool_use and agent.tool_result.
	CallID string
	// Forked is a skill that ran as its own sub-run (claude's `context: fork`).
	Forked bool
	// Error is the CLI's refusal to load the skill, one capped line, when the
	// CLI reported the refusal on a line of its own.
	Error string
}

// Plan is the agent's running to-do list (task 070, §9.3): every item it
// wrote for itself, in the order it wrote them, with the ones it has
// finished marked. An adapter whose dialect has no such item never produces
// one, and nothing synthesizes a plan out of tool calls.
type Plan struct {
	// CallID is the stream item the list belongs to, so successive versions
	// of one plan can be recognized as the same plan rather than as several.
	CallID string
	Items  []PlanItem
}

// PlanItem is one entry of a Plan.
type PlanItem struct {
	// Text is the item as the agent wrote it, flattened to one line: a plan
	// is a list, and an entry that wrapped to a paragraph would stop being
	// one.
	Text      string
	Completed bool
}

// CommandOutput is what a command printed — stdout and stderr as the dialect
// merged them (task 070, §9.3). It exists because ToolResult documents itself
// as an outcome and never the output body; this is the body, carried under
// its own size discipline.
type CommandOutput struct {
	// CallID matches the ToolUse whose command produced this output, and
	// Name is that tool. Both are empty when the dialect gave neither.
	CallID string
	Name   string
	// Text is the output, capped at CommandOutputMax runes.
	Text string
	// Truncated says the cap was hit and Text is a prefix. Truncation that a
	// reader cannot see is indistinguishable from a command that printed
	// exactly that much.
	Truncated bool
}

// Patch is what a file edit changed, as unified hunks (task 110, §9.2). It is
// CommandOutput's counterpart for an edit: ToolResult carries the edit's
// `+N −M` delta as its outcome, and this is the body, carried under its own
// size discipline and shown only to a reader who asked for the machine.
//
// claude reports one from `tool_use_result.structuredPatch` (§9.2), and
// copilot from an edit completion's `diff --git` (§9.9). codex and cursor
// produce none (§9.3, §9.7).
type Patch struct {
	// CallID matches the ToolUse whose edit this is, and Name is that tool.
	// Both are empty when the dialect gave neither.
	CallID string
	Name   string
	// Text is the hunks in unified form, each under its own
	// `@@ -a,b +c,d @@` header, capped at PatchMax runes.
	Text string
	// Truncated says the cap was hit and Text is a prefix, for
	// CommandOutput.Truncated's reason.
	Truncated bool
}

// ToolUse is one tool invocation surfaced by the agent.
type ToolUse struct {
	Name string
	// Summary is the invocation's subject — the command run, the file
	// edited — extracted from the dialect's arguments by ToolSummary
	// (T4.14). Empty when the payload carried nothing recognizable, which
	// is not an error: a name alone is what the pane rendered before.
	Summary string
	// CallID correlates this invocation with the ToolResult that reports its
	// outcome (claude `tool_use_id`, cursor `toolCallId`, codex `item.id`).
	// Position cannot substitute: claude batches parallel tool calls (T4.8),
	// so the result following a call is routinely not that call's.
	CallID string
	// MCPServer and MCPTool split an MCP tool's Name into the server it
	// came from and the tool's own name on that server, when the dialect
	// reports the split (copilot names the call `vincent-health` and says
	// `vincent` and `health` beside it, §9.9). Empty for built-in tools and
	// for dialects that only give the joined name.
	MCPServer string
	MCPTool   string
	// Command is the whole command a shell call runs, and "" for every other
	// tool: the adapter is what knows its CLI's shell tools by name. Prompt
	// is the call's `prompt` argument, which for a call that spawns a
	// subagent is what that subagent was asked. Both are bodies, so a
	// transcript record carries neither (task 175).
	Command string
	Prompt  string
}

// ToolResult reports the outcome of one ToolUse (T4.16). It carries an
// outcome, never the tool's output body — a single grep result can be
// hundreds of lines, and the transcript already holds it verbatim.
type ToolResult struct {
	// CallID matches the ToolUse this reports on; empty when the dialect
	// gave no id, in which case a client can only render it standalone.
	CallID string
	// Name is the tool, when the dialect repeats it on the result. Empty is
	// normal — claude names the tool only on the call.
	Name string
	// Summary is the outcome in a few words: "exit 0", an edit's `+13 −9`
	// line delta, the first line of the result text. Never the tool's output
	// body — an edit's hunks ride on Event.Patch (task 110).
	Summary string
	// Verb is what the invocation *did*, taken from the dialect's own
	// structured outcome rather than from its prose — claude's
	// `tool_use_result.type` (task 066). Empty is the normal case: most
	// tools report no structured outcome, and a type vincent has not seen in
	// a capture is left unnamed rather than guessed at a past tense for.
	Verb string
	// Blocked reports an invocation that never ran because a permission rule
	// refused it, as opposed to one that ran and failed. Claude says so with
	// `tool_result_meta[].non_execution_kind: "permission-rule"` (task 066).
	//
	// It does not clear IsError — the dialect flags a blocked call as an
	// error too, and that is true as far as the model is concerned. It is
	// the finer verdict, and a client that renders it says "blocked" where
	// it would otherwise say "failed".
	Blocked bool
	// IsError reports a failed invocation. A dialect that says nothing about
	// success reports false — the flag means "known to have failed", never
	// "assumed fine".
	IsError bool
	// Body is the outcome whole — for a shell call, what it printed — where
	// Summary is a line of it. It is never put on a transcript record; a
	// client asks for the call's details (task 175). A dialect that reports
	// the body as an Event.Output leaves this empty.
	Body string
	// ExitCode is the command's, when the dialect reports it as a number.
	ExitCode *int
	// Background is a call that returned while the work it started goes on.
	Background bool
}

// InputRequest is a normalized mid-run input request (spec §7.4, §9.1); at
// most one is pending per run.
type InputRequest struct {
	Kind       string          // "question" | "permission"
	Questions  []Question      // kind=question
	Permission *PermissionReq  // kind=permission
	Raw        json.RawMessage // adapter-native payload, passed through untranslated
}

// Question is one structured question inside an InputRequest.
type Question struct {
	Text        string
	Header      string
	Options     []string // may be empty; free-text answers are always accepted
	MultiSelect bool
}

// PermissionReq describes a permission-kind input request.
type PermissionReq struct {
	Tool    string
	Summary string
}

// InputResponse answers an InputRequest (spec §9.1).
type InputResponse struct {
	Answers map[string][]string // question text → selected/typed answer(s)
	Allow   *bool               // kind=permission: approve or deny
	// Response is a free-text response in place of per-question answers —
	// the §7.4 deny-mode canned answer rides here; for a permission denial
	// it becomes the message the agent reads (T2.12 interface addition).
	Response string
}

// RunResult is the outcome of one agent run (spec §9.1). IsError reports a
// terminal error event — §7.1 success requires exit 0 AND !IsError.
type RunResult struct {
	ExitCode     int
	IsError      bool   // the stream's terminal result was an error, or none arrived
	ErrorMessage string // set when IsError
	ResultText   string // agent's final answer/summary
	// SessionID is the CLI's own identifier for the conversation this run
	// belongs to (§9.1, task 063): claude's `session_id`, codex's
	// `thread_id`, cursor's `session_id`. Empty when the dialect reported
	// none, which is every adapter that has not been taught to read it.
	//
	// A chat stores it and hands it back as RunSpec.ResumeSessionID on the
	// next turn. Nothing in the task path reads it.
	SessionID string
	// ResumeAnchor is the uuid of the last top-level assistant message the
	// run produced (task 167): the point a later rewind resumes the session
	// at through RunSpec.ResumeAt. claude only; "" for every other adapter
	// and for a run that produced no assistant message.
	ResumeAnchor string
	InputTokens  int64 // 0 if unreported
	OutputTokens int64
	CostUSD      *float64 // nil if unreported (e.g. codex)
	// The fields below are the run's own account of itself, as the terminal
	// result line reported it (task 066, §9.2). Each is zero or empty for an
	// adapter that does not report it: codex fills only the cache counts
	// (task 070), cursor the durations and the cache counts (task 108), and
	// a missing capability is stated in §9.x and never emulated. None of them is persisted on a step run: `step_runs` keeps vincent's own
	// timing and token columns, and these reach a reader through the
	// transcript, which §13.2 re-normalizes on every read. A chat turn is
	// the one exception: it persists the cache counts and the two context
	// figures (task 157).
	//
	// Duration is the CLI's, not vincent's, and the two legitimately
	// disagree: claude's excludes the time a §7.4 input wait adds to ours.
	Duration    time.Duration // wall clock the CLI measured; 0 if unreported
	APIDuration time.Duration // of which was spent in API calls
	NumTurns    int           // model turns the run burned; 0 if unreported
	// StopReason is why the model stopped ("end_turn", "max_tokens"), and
	// TerminalReason why the *run* stopped ("completed"). They are what
	// distinguishes "the model finished" from "it hit a limit", which
	// otherwise both read as a bare success.
	StopReason     string
	TerminalReason string
	// CacheReadTokens and CacheCreationTokens split the token spend the two
	// plain counts above do not account for.
	CacheReadTokens     int64
	CacheCreationTokens int64
	// ContextTokens is the prompt size of the run's last top-level model
	// call — its input plus cache-read plus cache-write tokens — which is how
	// full the conversation's context was when the run ended (task 157
	// decision 2). It is never derived from the totals above, which add up
	// every call of the run. ContextWindow is the size of the window that
	// model has, as the run itself reported it (decision 1). 0 is
	// unreported for either: claude reports both; codex, cursor and copilot
	// neither (§9.3, §9.7, §9.9).
	ContextTokens int64
	ContextWindow int64
	// ReasoningOutputTokens is the share of OutputTokens the model spent
	// thinking rather than answering (codex's `reasoning_output_tokens`,
	// task 070; copilot's `modelMetrics[*].usage.reasoningTokens`, summed,
	// §9.9). 0 is unreported, which is claude and cursor.
	ReasoningOutputTokens int64
	// ModelUsage is the per-model breakdown of a run that used more than one
	// model, in the order the adapter reported it. nil is unreported.
	ModelUsage []ModelUsage
	// PermissionDenials lists the tool calls a permission rule refused over
	// the whole run — the run-level counterpart of ToolResult.Blocked. nil
	// is unreported *and* none, which are the same thing to a reader.
	PermissionDenials []PermissionDenial
	// Failure is the adapter's verdict about *why* the run stopped, when it
	// recognized the reason in its own CLI's output (task 003, §9.1). nil —
	// "nothing recognized" — is every run that behaves as it did before this
	// field existed, which is what keeps an unrecognized failure on today's
	// nonzero_exit/agent_error path.
	//
	// It rides here rather than behind a new Adapter method because this is
	// where the material already is: the terminal result and the stderr tail
	// live inside the handle, and the engine never sees either.
	Failure *Failure
}

// ModelUsage is one model's share of a run (task 066, §9.2). A run that used
// a single model still reports one entry.
//
// It carries what the *run* spent, not what the model *is*: claude's payload
// also names the model's context window, its max output tokens and its
// provider, and those describe the model rather than this run — §9.6's option
// catalog is where a fact about a model belongs.
type ModelUsage struct {
	Model               string
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	CostUSD             *float64 // nil if unreported
}

// PermissionDenial is one tool call a permission rule refused, as the
// terminal result reported it (task 066).
type PermissionDenial struct {
	ToolName string
	// CallID is the refused invocation's id, so a client can correlate the
	// run-level list with the ToolResult that carried Blocked.
	CallID string
}

// FailureKind names a condition an adapter recognized in its CLI's output
// (task 003, §9.1).
//
// It is deliberately *not* a block_reason. That vocabulary belongs to
// internal/taskrun and internal/worktree (T1.5/T1.6 decision), and the engine
// does the kind → reason mapping, so a reason string has exactly one source of
// truth and internal/agent owns no entry in it.
type FailureKind string

// Recognized failure kinds (task 003).
const (
	// FailureUsageLimit is a run the CLI stopped because the account's usage
	// quota for the current window is spent. It is not a failure of the work:
	// the window reopens on its own, so the engine re-queues the task with an
	// admission hold instead of spending a retry (§7.2, §11).
	FailureUsageLimit FailureKind = "usage_limit"
	// FailureUnauthenticated is a run the CLI refused because it is not
	// logged in. Waiting cannot fix it — re-authenticating is a human action —
	// so it stays an ordinary failure under the §7.2 budget (§18).
	FailureUnauthenticated FailureKind = "unauthenticated"
	// FailureStreamError is a run whose stream the adapter could not read to
	// the end: its line reader stopped on an error, so normalization ended
	// early and the transcript is missing lines the CLI wrote (#139).
	//
	// It is the adapter naming its *own* reader, which is why it is not
	// folded into the generic agent_error bucket: the CLI may have behaved
	// perfectly, and sending a user to look at it wastes their time. The
	// engine maps it to `agent_protocol_error` (§18).
	FailureStreamError FailureKind = "stream_error"
	// FailureSessionLost is a resume the CLI refused because the session id
	// it was given is gone or expired (task 063 decision 4). Only a chat
	// turn can produce it — nothing else sets RunSpec.ResumeSessionID.
	//
	// claude and codex report it, and copilot on a resumed run (§9.9); cursor
	// cannot, and that is the CLI's doing
	// rather than a gap in its adapter — handed an id it has never seen,
	// cursor-agent starts a fresh chat under that id and answers (§9.7, task
	// 070 decision 2). So a cursor chat is the one place the reading below
	// actually happens, and it is stated rather than emulated.
	//
	// The engine fails the turn with `session_lost` rather than falling back
	// to a fresh session: the human asked to continue a conversation, and an
	// agent answering with none of it in context reads exactly like one that
	// has it. The chat stays usable; starting over is a decision a person
	// makes explicitly.
	FailureSessionLost FailureKind = "session_lost"
)

// Failure is an adapter's verdict about a stopped run (task 003, §9.1).
type Failure struct {
	Kind FailureKind
	// RetryAfter is when the CLI said the limit resets — absolute, UTC. nil
	// means the CLI reported no usable reset time, and is what an unparseable
	// or implausible one becomes: a guessed timestamp would park a task for a
	// window nobody promised. The engine falls back to
	// `usage_limit_recheck_interval` (§12.3) when it is nil.
	RetryAfter *time.Time
}

// Options are the selectable models/efforts of an adapter (spec §9.1, §9.6).
type Options struct {
	Models        []Option // known model ids/aliases; never exhaustive — free text is always accepted
	Efforts       []Option // adapter-native effort levels
	DefaultModel  string   // "" = the CLI decides
	DefaultEffort string   // "" = the CLI decides
	// InputSupport is the adapter's static mid-run input capability (task
	// 013). It rides in the catalog rather than behind a new Adapter method
	// because §8.2 validation already reads Curated() and must not probe.
	// The zero value is deliberately not a level: an adapter that says
	// nothing is treated as InputDetected — unjudged — so a catalog built by
	// a test or a future adapter never gates a workflow by accident.
	InputSupport InputSupport
	// RestrictedSupport is the adapter's static `permission_mode:
	// restricted` capability on this host (task 041). It rides in the
	// catalog for the reason InputSupport does — §8.2 validation and the
	// creation-time gate read Curated() and must not probe — and it is
	// static for a stronger reason: it depends on adapter identity and GOOS,
	// never on the installed binary.
	RestrictedSupport RestrictedSupport
}

// InputEverPossible reports whether an adapter with these options could ever
// take mid-run input. Only InputNever answers false; an unset level is
// unjudged, which is what keeps validation from gating on silence.
func (o Options) InputEverPossible() bool { return o.InputSupport != InputNever }

// Option is one selectable value with provenance (spec §9.6).
type Option struct {
	Value  string `json:"value"`
	Source string `json:"source"` // SourceCLI | SourceCurated
}

// Registry holds the configured adapters by name, in registration order.
type Registry struct {
	names    []string
	adapters map[string]Adapter
}

// NewRegistry builds a registry from adapters; order is preserved.
func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{adapters: make(map[string]Adapter, len(adapters))}
	for _, a := range adapters {
		r.names = append(r.names, a.Name())
		r.adapters[a.Name()] = a
	}
	return r
}

// Get returns the adapter with the given name.
func (r *Registry) Get(name string) (Adapter, bool) {
	a, ok := r.adapters[name]
	return a, ok
}

// Names returns the registered adapter names in registration order.
func (r *Registry) Names() []string { return r.names }

// All returns the adapters in registration order.
func (r *Registry) All() []Adapter {
	out := make([]Adapter, 0, len(r.names))
	for _, n := range r.names {
		out = append(out, r.adapters[n])
	}
	return out
}
