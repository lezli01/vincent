package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/lezli01/vincent/internal/chatstate"
	"github.com/lezli01/vincent/internal/keymap"
	"github.com/lezli01/vincent/internal/taskstate"
)

// FileName is the name of the daemon configuration file inside the config
// directory.
const FileName = "config.yaml"

// Duration is a time.Duration that unmarshals from YAML strings in Go
// duration syntax (e.g. "60m", "1h30m").
type Duration time.Duration

// Std returns the value as a time.Duration.
func (d Duration) Std() time.Duration { return time.Duration(d) }

// String returns the Go duration string form.
func (d Duration) String() string { return time.Duration(d).String() }

// UnmarshalYAML implements yaml.BytesUnmarshaler.
func (d *Duration) UnmarshalYAML(b []byte) error {
	var s string
	if err := yaml.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"60m\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML implements yaml.BytesMarshaler.
func (d Duration) MarshalYAML() ([]byte, error) {
	return []byte(d.String()), nil
}

// Limit is a bound on how long something may run: a Duration that can also be
// `unlimited` (task 176). The word is the only spelling of no bound, because
// zero already means something else on the keys that use this type: a
// background wait of 0 ends the run at once.
type Limit time.Duration

// Unlimited is no bound. It is the longest duration there is, about 292
// years, so a timer or a deadline armed with it needs no special case.
const Unlimited = Limit(math.MaxInt64)

// unlimitedWord is how Unlimited is written in config.yaml and on the wire.
const unlimitedWord = "unlimited"

// Std returns the value as a time.Duration.
func (l Limit) Std() time.Duration { return time.Duration(l) }

// String returns `unlimited` or the Go duration string form.
func (l Limit) String() string {
	if l == Unlimited {
		return unlimitedWord
	}
	return time.Duration(l).String()
}

// UnmarshalYAML implements yaml.BytesUnmarshaler.
func (l *Limit) UnmarshalYAML(b []byte) error {
	var s string
	if err := yaml.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("limit must be \"unlimited\" or a duration like \"60m\": %w", err)
	}
	if s == unlimitedWord {
		*l = Unlimited
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid limit %q: want \"unlimited\" or a duration like \"60m\": %w", s, err)
	}
	*l = Limit(v)
	return nil
}

// MarshalYAML implements yaml.BytesMarshaler.
func (l Limit) MarshalYAML() ([]byte, error) { return []byte(l.String()), nil }

// ByteSize is a byte count written in YAML as a human string ("512MB").
//
// It is its own type for the same reason Duration is: a bare integer of bytes
// in a config file is unreadable and invites off-by-1024 errors, and the
// alternative — a plain int with the unit baked into the key name — cannot be
// changed later without renaming the key.
type ByteSize int64

// Bytes returns the value as a byte count.
func (b ByteSize) Bytes() int64 { return int64(b) }

// byteUnits are accepted suffixes, longest first so "MB" wins over "B".
// Only binary multiples are offered: a transcript cap is a disk-space
// question, and disk space is quoted in powers of two by every tool that
// reports it.
var byteUnits = []struct {
	suffix string
	mult   int64
}{
	{"KB", 1 << 10}, {"MB", 1 << 20}, {"GB", 1 << 30}, {"TB", 1 << 40}, {"B", 1},
}

// String renders the largest unit that divides the value exactly, so a
// round-trip through the config file preserves how a human wrote it.
func (b ByteSize) String() string {
	n := int64(b)
	if n == 0 {
		return "0B"
	}
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"TB", 1 << 40}, {"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}} {
		if n%u.mult == 0 {
			return strconv.FormatInt(n/u.mult, 10) + u.suffix
		}
	}
	return strconv.FormatInt(n, 10) + "B"
}

// UnmarshalYAML implements yaml.BytesUnmarshaler. A bare number is bytes.
func (b *ByteSize) UnmarshalYAML(raw []byte) error {
	var s string
	if err := yaml.Unmarshal(raw, &s); err != nil {
		// A bare integer is valid YAML but not a string; accept it as bytes
		// rather than rejecting a config that is unambiguous.
		var n int64
		if err2 := yaml.Unmarshal(raw, &n); err2 == nil {
			*b = ByteSize(n)
			return nil
		}
		return fmt.Errorf("size must be a string like \"512MB\": %w", err)
	}
	v, err := ParseByteSize(s)
	if err != nil {
		return err
	}
	*b = v
	return nil
}

// MarshalYAML implements yaml.BytesMarshaler.
func (b ByteSize) MarshalYAML() ([]byte, error) { return []byte(b.String()), nil }

// ParseByteSize parses "512MB", "1GB", "4096" (bytes). It is exported so the
// same spelling works wherever a size is accepted.
func ParseByteSize(s string) (ByteSize, error) {
	trimmed := strings.ToUpper(strings.TrimSpace(s))
	for _, u := range byteUnits {
		if !strings.HasSuffix(trimmed, u.suffix) {
			continue
		}
		num := strings.TrimSpace(strings.TrimSuffix(trimmed, u.suffix))
		n, err := strconv.ParseInt(num, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid size %q: %w", s, err)
		}
		if n < 0 {
			return 0, fmt.Errorf("invalid size %q: must not be negative", s)
		}
		return ByteSize(n * u.mult), nil
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: want a number with an optional KB/MB/GB suffix", s)
	}
	return ByteSize(n), nil
}

// Config is the daemon configuration (spec §12.3, plus the agents section —
// a phase 1 spec addition).
type Config struct {
	Listen           string `yaml:"listen"`
	MaxParallelTasks int    `yaml:"max_parallel_tasks"`
	// MaxParallelChats bounds how many chats may hold a live agent process
	// at once (§11, task 063 decision 1). It is a *separate* cap, not a
	// share of MaxParallelTasks: a chat turn is a foreground reply to a
	// person and must never wait behind batch work.
	//
	// It exists because the §11 amendment of 2026-08-29 (task 057) named the
	// cost of an uncapped agent process verbatim — live-but-uncounted agent
	// CLIs accumulating — and that reasoning does not stop applying because
	// the noun changed. A turn over the cap is refused with 409 immediately;
	// it is never queued, so internal/scheduler's "the only place
	// queued → running happens" invariant is untouched.
	MaxParallelChats int `yaml:"max_parallel_chats"`
	// BranchTemplate is the global branch-naming convention, the level between
	// the built-in `vincent/{id}-{slug}` and a project's own template (task 001,
	// §5.3). Empty means the built-in name.
	//
	// Its *syntax* is not checked here: validating it needs the branch template
	// context, which lives in internal/worktree, and this package is a leaf that
	// imports nothing internal. internal/daemon validates it instead — at startup
	// as a hard failure, and on hot-reload by keeping the previous value with a
	// warning, because a daemon that quietly ignored the configured convention
	// would create every branch under the wrong name.
	BranchTemplate string   `yaml:"branch_template"`
	Defaults       Defaults `yaml:"defaults"`
	// Chat holds a chat's own time limits (task 176). Defaults does not reach
	// a chat.
	Chat Chat `yaml:"chat"`
	// DeleteEmptyBranchOnArchive deletes a task's branch at archive time when
	// it carries no commits past its recorded base (§10, task 008). Default
	// true: a workflow that never writes to the repository leaves a ref behind
	// on every run, and a branch whose tip is an ancestor of its base holds
	// nothing to lose. Anything carrying a commit object is never touched.
	//
	// A plain bool is right here, unlike the pointer a tri-state would need:
	// Load unmarshals into Default(), so an absent key keeps true and an
	// explicit `false` restores the pre-008 behaviour exactly.
	DeleteEmptyBranchOnArchive bool `yaml:"delete_empty_branch_on_archive"`
	// DeleteRemoteBranchOnArchive additionally deletes the upstream
	// counterpart of a branch that qualified. Default **false**, and honoured
	// only by POST /v1/tasks/{id}/archive — a forge is shared with other
	// people and the deletion is unrecoverable, so it happens only when a
	// human asked for this archive and only when they opted in. An unattended
	// archive (task 143) never runs it, and a fan-out cascade inherits its
	// root's mode — taskrun gates the leg on the mode. It has no
	// effect while DeleteEmptyBranchOnArchive is false: the remote leg runs
	// after a local delete that succeeded.
	DeleteRemoteBranchOnArchive bool `yaml:"delete_remote_branch_on_archive"`
	// ArchiveTasksOnIssueClose lets the daemon archive a closed issue's
	// settled tasks once nothing on the issue is still working (task 143,
	// §5.6). Default true. The archive is unattended: it never forces a dirty
	// worktree and never deletes a remote branch. Read per event page, so a
	// hot reload applies to the next close with no restart.
	//
	// A plain bool, as DeleteEmptyBranchOnArchive is: Load unmarshals into
	// Default(), so an absent key keeps true.
	ArchiveTasksOnIssueClose bool `yaml:"archive_tasks_on_issue_close"`
	// ArchiveFinishedTasksAfter lets the daemon archive a root task that has
	// sat in `done` or `aborted` this long (task 155, §6, §10). Default 12h;
	// `0` is off. The clock is finished_at, which every entry into either
	// state restamps, so a follow-up restarts it. The archive is unattended,
	// exactly as the closed-issue one is: it never forces a dirty worktree and
	// never deletes a remote branch. Read on every sweep, so a hot reload
	// applies to the next one with no restart.
	ArchiveFinishedTasksAfter Duration `yaml:"archive_finished_tasks_after"`
	// FetchBaseBranch refreshes a task's base branch from its own configured
	// upstream before the worktree is created, and starts the task branch at
	// the fetched commit (§10, task 056). Default true: without it every task
	// builds on whatever the human's last `git pull` left behind, which on a
	// daemon that runs for days over projects receiving merged pull requests
	// is arbitrarily stale.
	//
	// Nothing local is mutated — the user's base branch keeps its SHA and its
	// working tree — and nothing blocks: no remote, no upstream, an
	// unreachable host or an auth failure all fall back to the local base with
	// a log line. `false` restores the pre-056 behaviour exactly, for a
	// repository where fetching is slow or needs interactive auth.
	//
	// A plain bool for the same reason its Delete* siblings are: Load
	// unmarshals into Default(), so an absent key keeps true and an explicit
	// `false` is honoured.
	FetchBaseBranch         bool `yaml:"fetch_base_branch"`
	TranscriptRetentionDays int  `yaml:"transcript_retention_days"`
	// TranscriptMaxBytes caps one attempt's transcript (§12.3, §18). Past it
	// the step fails `transcript_limit` rather than filling the disk. It sits
	// at the top level beside its retention sibling, not under `defaults:`,
	// which is timeouts only (PR V decision).
	TranscriptMaxBytes ByteSize `yaml:"transcript_max_bytes"`
	// MaxTaskCostUSD caps what **one task** may spend before the engine stops
	// it (§12.3, §17, §18 — task 033). Past it the task blocks `cost_limit` at
	// the next attempt boundary. Zero — the default — is no cap, so nothing
	// changes for anyone who does not ask.
	//
	// It sits at the top level beside TranscriptMaxBytes rather than under
	// `defaults:`, which is timeouts a step may override (PR V decision): a
	// budget is not something a step inherits.
	//
	// A plain float64, unlike Duration and ByteSize: those exist because a
	// bare number of nanoseconds or bytes is unreadable in a file, and USD is
	// already the unit — it is in the key name.
	//
	// Per task, not per daemon and not per tree: a `fan_out` lane is an
	// ordinary task row (task 014 decision 1), so a tree of twenty lanes may
	// spend twenty times this before any single row trips. MaxTreeCostUSD is
	// the cap for that.
	MaxTaskCostUSD float64 `yaml:"max_task_cost_usd"`
	// MaxTreeCostUSD caps what **one fan-out tree** may spend: a root task
	// and every descendant at any depth, over every attempt they ever ran
	// (§12.3, §18 — task 116). Past it, the task whose attempt crossed the
	// line blocks `tree_cost_limit` at that attempt boundary. Zero — the
	// default — is off.
	//
	// Independent of MaxTaskCostUSD rather than folded into its minimum: the
	// two measure different things, and both are checked at the same
	// boundary (decision 2). It is config only, with no create-time or
	// workflow counterpart (decision 1), and it sits beside MaxTaskCostUSD for
	// that key's reasons.
	MaxTreeCostUSD float64 `yaml:"max_tree_cost_usd"`
	// UsageLimitRecheckInterval is how long a task waits before trying again
	// after its agent reported a spent usage quota *without* a reset time
	// (task 003, §11). When the CLI does report one, that timestamp wins and
	// this is unused.
	//
	// 15m bounds a five-hour window at roughly twenty wasted spawns, and a
	// user who knows their plan can tighten or widen it. There is deliberately
	// no exponential backoff: that is per-task state the row would have to
	// carry, and a second retry-ish concept beside §7.2's.
	UsageLimitRecheckInterval Duration `yaml:"usage_limit_recheck_interval"`
	// UsageLimitAutoContinue decides what a recognized usage-limit stop does
	// (task 091, over task 003's hold; §7.2, §11). `always` — the default — holds the task: it returns to
	// the queue with `usage_limit`, waits out the reset and consumes no retry,
	// which is what every version before this key did, so no existing
	// installation changes. `reported_only` holds only when the CLI actually
	// named a reset time, and blocks when the wait would be the
	// UsageLimitRecheckInterval estimate — the case where vincent is guessing
	// rather than repeating what the agent said. `never` always blocks, for an
	// operator who would rather see a misclassified stop than wait on it.
	//
	// The mode is read at the moment of the stop, not when the task was
	// admitted, so a hot reload (§12.3) reaches the next quota stop without a
	// restart.
	//
	// UsageLimitRecheckInterval keeps a meaning in every mode: it is the
	// estimate — the wait vincent guesses at when the CLI named no reset time.
	// Under `reported_only` that guess is exactly what separates a hold from a
	// block; under `never` it times no wait at all.
	//
	// Claude-only in effect. FailureUsageLimit is produced by exactly one
	// adapter (internal/agent/claude); codex, cursor and copilot recognize no
	// quota wording (task 003 decision 2), so this key is inert on them.
	UsageLimitAutoContinue string `yaml:"usage_limit_auto_continue"`
	LogLevel               string `yaml:"log_level"`
	// Debug records, in every step's transcript, the exact conditions the
	// step ran under: the resolved agent/model/effort, the permission mode,
	// the working directory, and the full argv of the process spawned.
	//
	// It exists because none of that was visible when a run misbehaved. A
	// step that asked for permissions gave no way to see it had resolved to
	// `restricted`, and diagnosing it meant reading the stored snapshot out
	// of the database. Off by default: argv can carry a prompt, and a
	// transcript is something people paste into issues.
	Debug bool `yaml:"debug"`
	// Environment decides what child processes inherit (§12.3, T4.23). Its
	// zero value is not the default — Default() sets inherit: all, which is
	// what every version before it did implicitly.
	Environment Environment `yaml:"environment"`
	Agents      Agents      `yaml:"agents"`
	// Parallel bounds a `type: parallel` step group (task 014). It sits in its
	// own block rather than under `defaults:`, which holds timeouts a step may
	// override per-step; this one is not step-overridable in the same sense —
	// a group's `max_parallel:` replaces it outright rather than inheriting
	// from it (task 014 decision 30).
	Parallel Parallel `yaml:"parallel"`
	// FanOut bounds a `type: fan_out` tree (task 014). Both values are read
	// in the task-creation path, so a reload governs the next task rather
	// than anything already running (decision 30).
	FanOut FanOut `yaml:"fan_out"`
	// Loop bounds a `type: loop` step (§7.8, task 016). It sits beside
	// Parallel and FanOut for the same reason they do: it is a ceiling on
	// what one step may do, not a timeout a step inherits.
	Loop Loop `yaml:"loop"`
	// Include bounds a `type: include` expansion (§7.9, task 019). It is read
	// in the task-creation path, like FanOut, so a reload governs the next
	// task rather than anything already running.
	Include Include `yaml:"include"`
	// GitHub governs the GitHub integration (§12.3, task 035, task 069):
	// whether the daemon may talk to GitHub about a project whose `origin` is
	// a github.com repository, so a task can be created from an issue — and,
	// since task 069, so a human can push a task's branch and open its pull
	// request from inside vincent.
	//
	// It is read per use, so a hot reload reaches the next call rather than
	// requiring a restart — the same rule the rest of §12.3 follows.
	GitHub GitHub `yaml:"github"`
	// Jira governs the Jira Cloud issue provider (§12.3, task 142): whether
	// the daemon syncs the issues of a project bound to a Jira site, how
	// often, and which environment variables hold the credential.
	//
	// It is read per use, like GitHub, so a hot reload reaches the next sync
	// pass rather than requiring a restart.
	Jira Jira `yaml:"jira"`
	// Notify is the outward signal: a command the daemon spawns when a task
	// enters one of the listed states (§12.3, task 046). Its zero value is
	// off, so a daemon nobody configured spawns nothing.
	Notify Notify `yaml:"notify"`
	// Triggers is the inward signal's global switch (§12.3, task 096). Its
	// zero value is off, so a daemon nobody configured polls nothing and
	// accepts no pushed event, however many trigger files are enabled.
	Triggers Triggers `yaml:"triggers"`
	// Update governs the release check (§12.3, task 055): whether the daemon
	// asks GitHub for the latest stable release on a timer, and how often.
	//
	// It is read per tick, so a hot reload governs the next one — including
	// a reload that switches the poller off, which takes effect without a
	// restart.
	Update Update `yaml:"update"`
	// Backup governs scheduled daemon backups (§12.3, task 115): the same
	// archive `vincent daemon backup` writes, taken on an interval into a
	// directory, with the timer's own archives pruned past a count. Its zero
	// interval is off, so a daemon nobody configured writes nothing.
	//
	// It is read per check, so a hot reload governs the next one.
	Backup Backup `yaml:"backup"`
	// MCP governs §13.4's Model Context Protocol server (task 057): whether
	// the daemon wires its own agent steps to it, and how deep an agent may
	// create tasks that create tasks.
	MCP MCP `yaml:"mcp"`
	// Container governs §16's container execution mode (task 061): the image
	// a task's steps run in, and how that container is wired. `image: ""` is
	// the default and means today's behaviour — every step on the host.
	Container Container `yaml:"container"`
	// TUI is view preference, not daemon behaviour: the daemon validates it,
	// hot-reloads it and serves it on `GET /v1/config`, and does nothing else
	// with it. It lives in this file rather than one of the TUI's own because
	// the TUI is a pure API client (§15) — it reads no configuration from
	// disk, and a second file would be a second path, a second reload story
	// and a second `vincent doctor` line for one setting.
	TUI TUI `yaml:"tui"`

	// deprecations are what decode stripped from the file it read (task
	// 132.9). Warnings reports them; they are never written back.
	deprecations []string
}

// The modes UsageLimitAutoContinue takes (task 091). A tri-state string
// rather than a bool because the middle value is the interesting one: hold
// when the agent named a reset, block when the wait would be a guess.
const (
	UsageLimitAlways       = "always"
	UsageLimitReportedOnly = "reported_only"
	UsageLimitNever        = "never"
)

// GitHub configures the GitHub integration (spec §12.3 — task 035, task 069).
//
// It was read-only until task 069 gave it pull-request creation, and task
// 068.4 added merge, close, reopen, comment and re-run of failed checks — all
// on a task's pull request, all from a human in vincent. There is
// deliberately no second key gating any write (task 069 decision 2) — the
// consent is the human's own act, not a line in config.yaml nobody would turn
// on — so `enabled: false` turns every write off with everything else, and is
// the one switch there is.
//
// There is deliberately no token key here either. vincent stores no
// credential of its own: it drives `gh`, or reads GITHUB_TOKEN/GH_TOKEN from
// the environment the daemon already inherited, which is what keeps §2's
// "secret management" non-goal intact (decision 1). A credential with no
// write scope is not a misconfiguration — the create falls back to GitHub's
// own compare page, which is what vincent did before task 069, and every
// other write refuses with `no_write_scope`.
type GitHub struct {
	// Enabled turns the integration on. It defaults to **true** and is an
	// opt-*out*: it is inert on every project whose origin is not a
	// github.com repository (decision 6). On a GitHub-based project the
	// reconciler tick imports and refreshes the project's issues (task
	// 130.8) and links pull requests (task 052); this and PollInterval: 0
	// are the two switches that stop it, and with this false the daemon
	// makes no GitHub call at all.
	//
	// It is also the **only** gate on every write (task 069, task 068.4).
	// Nothing is pushed, opened, merged, closed, reopened, commented on or
	// re-run while this is false.
	//
	// A plain bool is right here, as it is for
	// DeleteEmptyBranchOnArchive: Load unmarshals into Default(), so an
	// absent key keeps true and an explicit `false` turns the integration
	// off. There is nothing to validate for it — a bool is either spelling
	// or a parse error the strict decoder already refuses; validate()'s one
	// clause for this block is PollInterval's.
	Enabled bool `yaml:"enabled"`
	// PollInterval paces GitHub issue import and pull-request linking
	// (§12.3): on each interval the daemon imports and refreshes each
	// GitHub-based project's issues (task 130.8) and reconciles
	// task↔pull-request links (task 052), listing open pull requests and
	// linking the ones whose head branch is a task's branch.
	//
	// This is the daemon's **standing outbound network traffic**, which is
	// why it is a key rather than a constant, and why `0` disables the
	// reconciler — no import, no refresh, no link — while leaving the rest of
	// the integration on. A user who wants pull requests on request but no
	// background calls must be able to say so without turning `enabled` off.
	//
	// The default is conservative — an issue or a pull request appearing a
	// few minutes late costs nothing, and `vincent issue sync` asks for an
	// import now.
	//
	// Non-negative, for update.poll_interval's reason: validate() refuses a
	// negative value rather than letting it read as `0`.
	PollInterval Duration `yaml:"poll_interval"`
}

// Polls reports whether the reconciler should run at all.
func (g GitHub) Polls() bool { return g.Enabled && g.PollInterval > 0 }

// Jira configures the Jira Cloud issue provider (spec §12.3 — task 142).
//
// The block is global, and inert on its own: nothing syncs until a project
// is bound to a Jira site, and that binding — site, project key, optional
// JQL narrowing — is per project and daemon-side (task 142 decision 5), not
// here.
//
// There is deliberately no token key here, as there is none under github:
// (task 142 decision 4). vincent stores no Jira credential: it reads the
// user's e-mail address and API token out of the environment the daemon
// inherited, per use, from the variables UserEnv and TokenEnv **name**. The
// keys hold variable names, never values — a value in config.yaml would be
// vincent holding a credential, which is what §2's "secret management"
// non-goal and the credential half of task 096 decision 2 rule out. In
// service mode, where the daemon lacks the login shell's environment,
// `environment.set` in this owner-only file is how the variables get there.
type Jira struct {
	// Enabled turns the provider on. It defaults to **true** and is harmless
	// on: with no project bound to Jira the daemon makes no Jira call at all.
	// This and PollInterval: 0 are the two switches that stop the sync pass.
	//
	// `jira.enabled` is a new key of its own, not a departure from task 069
	// decision 2: that decision is GitHub-scoped — it says there is no second
	// key gating a GitHub write — and says nothing about another provider.
	//
	// A plain bool for the same reason GitHub.Enabled is one: Load
	// unmarshals into Default(), so an absent key keeps true and an explicit
	// `false` turns the provider off.
	Enabled bool `yaml:"enabled"`
	// PollInterval paces Jira issue sync: on each interval the daemon imports
	// and refreshes the issues of every project bound to Jira. `0` stops the
	// pass while leaving the rest of the block legible, mirroring
	// `github.poll_interval`; a negative value is refused by validate().
	//
	// Five minutes, as for GitHub: an issue appearing a few minutes late
	// costs nothing, and `vincent issue sync` asks for an import now.
	PollInterval Duration `yaml:"poll_interval"`
	// UserEnv is the **name** of the environment variable holding the Jira
	// account's e-mail address. Default `JIRA_USER`, the name the trigger
	// poll-script example already uses. validate() holds it to a portable
	// variable name, so a pasted value is refused rather than looked up.
	UserEnv string `yaml:"user_env"`
	// TokenEnv is the **name** of the environment variable holding the Jira
	// API token. Default `JIRA_API_TOKEN`. Never the token itself — see the
	// type comment.
	TokenEnv string `yaml:"token_env"`
}

// Polls reports whether the Jira sync pass should run at all.
func (j Jira) Polls() bool { return j.Enabled && j.PollInterval > 0 }

// envNameRE is what a jira.*_env key must look like: a variable name every
// platform's environment and every shell accepts. It is what tells a name
// from a pasted credential, which nearly always carries a character outside
// the set (an e-mail's `@`, a token's `-` or `=`).
var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (j Jira) validate() error {
	if j.PollInterval < 0 {
		return fmt.Errorf("jira.poll_interval must not be negative, got %s", j.PollInterval)
	}
	for _, k := range []struct{ key, val string }{
		{"jira.user_env", j.UserEnv},
		{"jira.token_env", j.TokenEnv},
	} {
		if !envNameRE.MatchString(k.val) {
			return fmt.Errorf("%s must be an environment variable name (letters, digits and _, not starting with a digit), got %q", k.key, k.val)
		}
	}
	return nil
}

// Update configures the release check (spec §12.3 — task 055).
//
// There is no `auto_apply` here and there never will be: agents already run
// full-auto (§16), and swapping the orchestrator's own binary underneath
// running tasks with no human in the loop is not something vincent does
// quietly. Checking is automatic; `vincent update` is the human act.
type Update struct {
	// Check turns the background poll on. It defaults to **true** and is an
	// opt-*out*, like GitHub.Enabled — but it carries a stronger promise
	// than that one does, because unlike the pull-request reconciler this
	// check fires for **every** install rather than only for projects whose
	// origin is a github.com repository. With `check: false` the daemon
	// makes no outbound request for this feature at all; only an explicit
	// `vincent update` does, and that one is the CLI's own call and never
	// goes through the daemon (decision 3).
	//
	// A plain bool for the same reason GitHub.Enabled is one: Load
	// unmarshals into Default(), so an absent key keeps true and an explicit
	// `false` turns it off.
	Check bool `yaml:"check"`
	// PollInterval is how often the daemon re-asks. `0` stops the poller
	// while leaving the key legible, mirroring `github.poll_interval`.
	//
	// The default is a day. A release is not news that goes stale in
	// minutes, and the endpoint is unauthenticated — a tighter interval buys
	// nothing and spends the shared rate limit.
	PollInterval Duration `yaml:"poll_interval"`
}

// Polls reports whether the release check should run at all.
func (u Update) Polls() bool { return u.Check && u.PollInterval > 0 }

// MinBackupInterval is the shortest `backup.interval` that loads (task 115
// decision 2). Every run holds the store's only connection for the length of
// a `VACUUM INTO` (task 030 decision 7) and then re-tars every transcript;
// below an hour that is a load generator rather than a backup, and cron covers
// anything tighter.
const MinBackupInterval = time.Hour

// DefaultBackupKeep is how many timer-written archives are kept when
// `backup.keep` is not set.
const DefaultBackupKeep = 7

// BackupDirName is where `backup.dir: ""` resolves to under the data dir.
const BackupDirName = "backups"

// Backup configures scheduled daemon backups (spec §12.3 — task 115).
type Backup struct {
	// Interval is the one switch. `0` — the default — is off, because every
	// archive carries transcripts that can run to gigabytes and turning it on
	// for every existing install would quietly spend up to Keep times that
	// much disk (decision 1). It is measured from the newest timer-written
	// archive on disk, not from daemon start, so a restart does not reset it.
	Interval Duration `yaml:"interval"`
	// Keep is how many timer-written archives survive a successful run; `0`
	// keeps everything, as `transcript_retention_days: 0` does. Only files
	// named the way the timer names them count or are ever removed — a
	// manual `vincent daemon backup` archive in the same directory is not.
	Keep int `yaml:"keep"`
	// Dir is where archives land; `""` resolves to {data_dir}/backups. That
	// default is on the same disk as the database: it guards against
	// corruption and mistakes, not against losing the disk.
	Dir string `yaml:"dir"`
}

// Enabled reports whether the timer takes backups at all.
func (b Backup) Enabled() bool { return b.Interval > 0 }

// ResolveDir returns the directory archives are written into, given the
// resolved data dir.
func (b Backup) ResolveDir(dataDir string) string {
	if b.Dir == "" {
		return filepath.Join(dataDir, BackupDirName)
	}
	return filepath.Clean(b.Dir)
}

func (b Backup) validate() error {
	// Non-negative for update.poll_interval's reason: a negative value is a
	// typo that would otherwise read as "off" and look like it worked.
	if b.Interval < 0 {
		return fmt.Errorf("backup.interval must not be negative, got %s", b.Interval)
	}
	if b.Interval > 0 && b.Interval.Std() < MinBackupInterval {
		return fmt.Errorf("backup.interval must be 0 (off) or at least %s, got %s",
			Duration(MinBackupInterval), b.Interval)
	}
	if b.Keep < 0 {
		return fmt.Errorf("backup.keep must not be negative (0 keeps everything), got %d", b.Keep)
	}
	// Absolute for the reason POST /v1/daemon/backup refuses a relative path:
	// the daemon would resolve it against its own working directory, which is
	// nobody's choice.
	if b.Dir != "" && !filepath.IsAbs(b.Dir) {
		return fmt.Errorf("backup.dir must be an absolute path, got %q", b.Dir)
	}
	return nil
}

// Triggers configures the daemon's inward signal (spec §12.3 — task 096): the
// definitions under {config_dir}/triggers/ that start work from a system
// rather than from a person.
//
// Enabled is the second of two off-by-default keys, beside each trigger's own
// `enabled:` (task 096, Security). Unlike task 069's single gate, where the
// keypress is the consent, a trigger has no keypress, so this key has to be
// it. A plain bool: Load unmarshals into Default(), whose false is what an
// absent key means, and there is nothing to validate. It is read per poll and
// per pushed event, so a hot reload reaches the next one; turning it on arms
// every enabled trigger with a fresh seed (decision 16).
type Triggers struct {
	Enabled bool `yaml:"enabled"`
}

// Notify configures the daemon's outward signal (spec §12.3 — task 046): a
// command spawned when a task enters one of the listed states, with a JSON
// envelope on its stdin.
//
// It exists because the daemon is designed to run with zero clients attached
// (§2), and the one thing it could not do with zero clients attached was say
// it needed a human: the only alert in the tree is the TUI's terminal bell,
// which rings on `awaiting_input` and only while a board is open.
//
// The selector is target *states*, not event types: §13.3's durable
// vocabulary has one transition event, `task.state_changed`, and this reads
// its `to` field — exactly what the TUI bell keys off. No event type is
// introduced for this.
//
// Global rather than per-project: projects are database rows, not YAML, so a
// per-project override would need a column and API surface for a case nobody
// has asked for.
type Notify struct {
	// On lists the states whose arrival fires Command. Empty — the default —
	// fires nothing.
	On []taskstate.State `yaml:"on"`
	// ChatOn lists the chat moments that fire Command (task 165): a chat
	// parking on a question, or a turn ending done or failed. Empty — the
	// default — fires nothing for chats. It is a second key rather than a
	// widened `on` because §6's state names and a chat's moments are two
	// vocabularies, and `awaiting_input` appears in both: one list could not
	// say "tasks only" or "chats only". This reverses task 063 decision 7,
	// which kept `notify:` silent on chats.
	ChatOn []chatstate.NotifyState `yaml:"chat_on"`
	// Command is argv, never a shell string: there is no portable shell to
	// assume, and a string would invite quoting bugs that differ per platform.
	// Empty means the hook is off.
	Command []string `yaml:"command"`
}

// Enabled reports whether the hook can fire for a task at all. It is the task
// half only, unchanged by task 165; ChatEnabled is the chat half.
func (n Notify) Enabled() bool { return len(n.On) > 0 && len(n.Command) > 0 }

// ChatEnabled reports whether the hook can fire for a chat at all (task 165).
func (n Notify) ChatEnabled() bool { return len(n.ChatOn) > 0 && len(n.Command) > 0 }

// FiresChat reports whether the chat moment s should spawn the command.
func (n Notify) FiresChat(s chatstate.NotifyState) bool {
	if len(n.Command) == 0 {
		return false
	}
	for _, want := range n.ChatOn {
		if want == s {
			return true
		}
	}
	return false
}

// Fires reports whether a transition into s should spawn the command.
func (n Notify) Fires(s taskstate.State) bool {
	if len(n.Command) == 0 {
		return false
	}
	for _, want := range n.On {
		if want == s {
			return true
		}
	}
	return false
}

// validate rejects a state name that is not in §6's vocabulary, so a typo is
// refused at load and the last good configuration stays active (§12.3).
//
// This is why internal/config imports internal/taskstate (task 046 decision
// 4). taskstate is itself a leaf (it imports only `sort`), so there is no
// cycle, and the alternative is a second copy of §6's ten state names
// drifting from the first. Decision 4 made it the one internal import; task
// 118 decision 3 explicitly amends that to two, adding internal/keymap to
// validate `tui.keys` for the same reason — keymap is also a leaf, so the
// dependency direction stays one-way. The
// branch_template precedent of validating in internal/daemon does not apply:
// that one exists because the branch-template context lives in
// internal/worktree, a package with real dependencies.
//
// Task 165 adds internal/chatstate, a third leaf, on the same reasoning:
// `notify.chat_on` is validated against chatstate.NotifyOn rather than a
// second copy of it, so `turn_interrupted` is refused in one place.
func (n Notify) validate() error {
	seen := make(map[taskstate.State]bool, len(n.On))
	for _, s := range n.On {
		if !taskstate.Valid(s) {
			return fmt.Errorf("notify.on: unknown task state %q; want one of %s",
				s, strings.Join(stateNames(), ", "))
		}
		if seen[s] {
			return fmt.Errorf("notify.on: %q listed twice", s)
		}
		seen[s] = true
	}
	seenChat := make(map[chatstate.NotifyState]bool, len(n.ChatOn))
	for _, s := range n.ChatOn {
		if !chatstate.ValidNotify(s) {
			return fmt.Errorf("notify.chat_on: unknown chat state %q; want one of %s",
				s, strings.Join(chatNotifyNames(), ", "))
		}
		if seenChat[s] {
			return fmt.Errorf("notify.chat_on: %q listed twice", s)
		}
		seenChat[s] = true
	}
	for i, arg := range n.Command {
		if strings.TrimSpace(arg) == "" {
			return fmt.Errorf("notify.command: element %d is empty; argv elements must be non-empty", i)
		}
	}
	return nil
}

// stateNames renders §6's vocabulary for an error message.
func stateNames() []string {
	out := make([]string, 0, len(taskstate.All))
	for _, s := range taskstate.All {
		out = append(out, string(s))
	}
	return out
}

// chatNotifyNames renders `notify.chat_on`'s vocabulary for an error message.
func chatNotifyNames() []string {
	out := make([]string, 0, len(chatstate.NotifyOn))
	for _, s := range chatstate.NotifyOn {
		out = append(out, string(s))
	}
	return out
}

// TUI holds the settings clients read for themselves (§15).
type TUI struct {
	Board BoardView `yaml:"board"`
	// Hyperlinks wraps the output pane's Markdown links in OSC 8 hyperlinks
	// (task 111). Off by default because nothing probes whether the terminal
	// understands the sequence — a terminal that does not may print it — and
	// because the destination is agent-supplied text inside an escape
	// sequence (§16). Turning it on is the human's statement that their
	// terminal is one that does; the TUI still links only a destination that
	// passes its sanitizer, and keeps printing the destination as text.
	Hyperlinks bool `yaml:"hyperlinks"`
	// Keys rebinds the TUI's operations: operation id → one key, in Bubble
	// Tea's key-string form (`R`, `ctrl+r`, `f5`) — task 118, §12.3, §15.
	// Empty or absent is the shipped keymap. An override replaces the
	// operation's default on every surface that carries it rather than
	// adding an alias (task 118 decision 6).
	//
	// The daemon never reads it; it validates it, so a keymap that breaks
	// §15's vocabulary is refused instead of reaching a TUI that would have
	// to guess. Refused strictly on PATCH /v1/config; on load and hot reload
	// an override that lands on a key a default or fixed key holds wins and
	// is reported by KeyWarnings instead, so an upgrade that adds a default
	// the user already bound cannot stop the daemon (task 128 decision 2,
	// amending task 118 decision 3 in part).
	Keys map[string]string `yaml:"keys"`
	// Output configures the output pane the task and chat workspaces share
	// (§15).
	Output OutputView `yaml:"output"`
	// DefaultProject names the project the TUI opens on when neither
	// `--project` nor the working directory picks one (task 132.3, §15). A
	// pointer because "set to empty" is refused while "absent" is the
	// default. Validated for syntax only — non-empty and within the project
	// name bound — because config is a leaf with no store to look the name
	// up in; a name that is not registered falls through at the TUI, which
	// says so. The TUI adopts it at startup only: a hot reload never moves
	// a session's selection.
	DefaultProject *string `yaml:"default_project"`
	// Tabs lists the TUI's main tabs, in order (task 136, §12.3, §15): each
	// one of TabViews, at least one, none twice. The order is the strip's,
	// the order `tab` cycles in, and the landing order — the first entry is
	// where the TUI opens, so there is no separate landing key (task 136
	// decision 1). One entry is valid and is the opt-out of the strip.
	// Default [issues, tasks]. The daemon never reads it; it validates it.
	Tabs []string `yaml:"tabs"`
	// Icons is the glyph set the TUI draws its icons in (task 150.8): one of
	// IconSets, default unicode, which needs no special font. The TUI applies
	// it from every config it reads. The daemon never reads it; it validates
	// it.
	Icons string `yaml:"icons"`
	// OptionShortcuts lets an Option key run the shortcut it is bound to
	// while a text field has the keyboard (task 174), when the character it
	// types is not plain ASCII. On by default; off is for a layout whose
	// letters are typed with Option, such as Polish. It matters only in a
	// terminal that reports both the key and its character, on a Mac.
	OptionShortcuts bool `yaml:"option_shortcuts"`
	// Chat holds what a client applies to its chat view (task 170). The
	// daemon never reads it; it validates it.
	Chat ChatView `yaml:"chat"`
}

// ChatView is the `tui.chat` block (task 170).
type ChatView struct {
	// StatusLine is a Go text/template over ChatStatusFields, drawn as one
	// line in the chat's header in place of the context gauge and the turn
	// count. Empty, the default, keeps the header as it ships. Validated the
	// way it will be executed, so a template naming a field no chat has is
	// refused here instead of drawing nothing in a client.
	StatusLine string `yaml:"status_line"`
	// Vim puts a modal layer over the chat composer: esc leaves insert mode
	// and the core normal-mode keys move and edit. Off by default, because
	// a composer that swallows a typed letter is a surprise to everyone who
	// did not ask for it.
	Vim bool `yaml:"vim"`
}

// ChatStatusFields is what a `tui.chat.status_line` template may name. Every
// field is one a client already holds for an open chat — its record and the
// usage its turns reported — so the line costs the daemon nothing. A string
// the chat does not carry is empty, and a figure no turn reported is zero.
type ChatStatusFields struct {
	// Model, Effort, Agent and PermissionMode are the chat's settings.
	Model, Effort, Agent, PermissionMode string
	// Branch is the chat's branch; State its chatstate, as the API spells it.
	Branch, State string
	// Cost is the conversation's reported cost, formatted (`$0.42`); empty
	// when no turn reported one, which is not the same as free.
	Cost string
	// ContextPercent is how full the agent's context window is, 0-100 and
	// beyond; 0 when no turn reported a size and a window.
	ContextPercent int
	// Turns is how many turns the conversation has.
	Turns int
}

// ValidateChatStatusLine holds `tui.chat.status_line` to what a client can
// draw: one line, a template that parses, and one that executes against a
// chat's fields. A misspelled field is caught by walking the parse tree —
// text/template resolves a field only when it evaluates it, so executing
// against the zero value alone misses one inside a branch it skips. Empty is
// valid: it is the key's default, and means no status line.
func ValidateChatStatusLine(tmpl string) error {
	if tmpl == "" {
		return nil
	}
	if strings.ContainsAny(tmpl, "\n\r") {
		return errors.New("tui.chat.status_line: must be a single line; the header gives it one")
	}
	t, err := template.New("status_line").Option("missingkey=error").Parse(tmpl)
	if err != nil {
		return fmt.Errorf("tui.chat.status_line: %s", templateDetail(err))
	}
	// Every field the template names, in every branch, then one execution
	// for what a walk cannot see — a function given the wrong argument.
	err = checkStatusLineFields(t.Root)
	if err == nil {
		err = t.Execute(discard{}, ChatStatusFields{})
		if err != nil {
			err = errors.New(templateDetail(err))
		}
	}
	if err != nil {
		return fmt.Errorf("tui.chat.status_line: %w; the fields are %s",
			err, strings.Join(chatStatusFieldNames, ", "))
	}
	return nil
}

// chatStatusFieldNames lists ChatStatusFields for the error a wrong field
// earns. A test holds it equal to the struct.
var chatStatusFieldNames = []string{
	".Model", ".Effort", ".Agent", ".PermissionMode", ".Branch", ".State",
	".Cost", ".ContextPercent", ".Turns",
}

// templateDetail trims text/template's own prefix — "template: status_line:1:9:
// executing ..." — down to what went wrong, since the key is already named.
func templateDetail(err error) string {
	msg := strings.TrimPrefix(err.Error(), "template: ")
	if i := strings.Index(msg, ": "); i >= 0 && strings.HasPrefix(msg, "status_line") {
		msg = msg[i+2:]
	}
	return msg
}

// discard is io.Discard without the import: validation only wants the error.
type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// IconSets is tui.icons' vocabulary.
var IconSets = []string{"unicode", "nerd"}

func validateIcons(set string) error {
	if slices.Contains(IconSets, set) {
		return nil
	}
	return fmt.Errorf("tui.icons: unknown icon set %q; want one of %s", set, strings.Join(IconSets, ", "))
}

// TabViews is tui.tabs' vocabulary (task 136 decision 2): the project-scoped
// boards that each pair with a record view. It starts narrow on purpose —
// strict decoding makes removing a name a breaking change, adding one is not.
var TabViews = []string{"issues", "tasks", "chats"}

// tabViewsWant renders TabViews for an error message: "issues, tasks or
// chats", generated so the message cannot drift from the vocabulary.
func tabViewsWant() string {
	n := len(TabViews)
	if n == 1 {
		return TabViews[0]
	}
	return strings.Join(TabViews[:n-1], ", ") + " or " + TabViews[n-1]
}

// checkTabsShape refuses the two tui.tabs values decoding over Default()
// cannot: `tabs: null` (or a bare `tabs:`), which go-yaml treats as absent and
// so would keep the default where task 136 refuses it like `[]`, and a value
// that is not a list, whose parse error points at the line without naming
// the key. It reads only the shape; everything else — including a `tui` that
// is not a mapping — is left to the strict decode that follows.
func checkTabsShape(raw []byte) error {
	var probe struct {
		TUI map[string]any `yaml:"tui"`
	}
	if yaml.Unmarshal(raw, &probe) != nil {
		return nil
	}
	v, ok := probe.TUI["tabs"]
	if !ok {
		return nil
	}
	switch v.(type) {
	case nil:
		return validateTabs(nil)
	case []any:
		return nil
	default:
		return fmt.Errorf("tui.tabs: must be a list of views, such as [issues, tasks]; want %s", tabViewsWant())
	}
}

func validateTabs(tabs []string) error {
	if len(tabs) == 0 {
		return fmt.Errorf("tui.tabs: list at least one view; want %s", tabViewsWant())
	}
	seen := make(map[string]bool, len(tabs))
	for _, t := range tabs {
		if seen[t] {
			return fmt.Errorf("tui.tabs: %q listed twice", t)
		}
		seen[t] = true
	}
	for _, t := range tabs {
		if !slices.Contains(TabViews, t) {
			return fmt.Errorf("tui.tabs: unknown view %q; want %s", t, tabViewsWant())
		}
	}
	return nil
}

// MaxProjectNameBytes is the project-name bound the API holds a name to
// (internal/api's maxNameBytes), repeated here because config may not
// import api; a test holds the two together.
const MaxProjectNameBytes = 512

func validateDefaultProject(p *string) error {
	if p == nil {
		return nil
	}
	if *p == "" {
		return errors.New("tui.default_project: cannot be empty; name a registered project, or remove the key")
	}
	if len(*p) > MaxProjectNameBytes {
		return fmt.Errorf("tui.default_project: is %d bytes; a project name is at most %d", len(*p), MaxProjectNameBytes)
	}
	return nil
}

// OutputView configures the output pane.
type OutputView struct {
	// Level is the verbosity the output pane opens at (task 129.11): one of
	// OutputLevels, default normal. The TUI applies it from the first config
	// it fetches and again whenever the configured value changes; `v` still
	// cycles the level for the session and nothing is written back. This
	// supersedes task 071 decision 3's "never persisted" (task 129 decision
	// 6). The daemon never reads it; it validates it.
	Level string `yaml:"level"`
}

// OutputLevels is the output pane's level vocabulary, quietest first — the
// order `v` cycles in (§15, task 085 decision 1).
var OutputLevels = []string{"quiet", "compact", "normal", "verbose"}

func (o OutputView) validate() error {
	for _, l := range OutputLevels {
		if o.Level == l {
			return nil
		}
	}
	return fmt.Errorf("tui.output.level: unknown level %q; want one of %s",
		o.Level, strings.Join(OutputLevels, ", "))
}

// validate holds the whole `tui` block: the board's grouping, and the keymap
// through internal/keymap's checker — the same one the TUI's registry tests run
// over the shipped defaults (task 118 decision 4). lenient selects the load
// paths' keymap build over the write path's (task 128 decision 2).
func (t TUI) validate(lenient bool) error {
	if err := t.Board.validate(); err != nil {
		return err
	}
	if err := t.Output.validate(); err != nil {
		return err
	}
	if err := validateDefaultProject(t.DefaultProject); err != nil {
		return err
	}
	if err := validateTabs(t.Tabs); err != nil {
		return err
	}
	if err := validateIcons(t.Icons); err != nil {
		return err
	}
	if err := ValidateChatStatusLine(t.Chat.StatusLine); err != nil {
		return err
	}
	var err error
	if lenient {
		_, _, err = keymap.BuildLenient(t.Keys)
	} else {
		_, err = keymap.Build(t.Keys)
	}
	if err != nil {
		return fmt.Errorf("tui.keys: %w", err)
	}
	return nil
}

// KeyWarnings are what a lenient load of tui.keys let through (task 128): a
// retired operation id dropped, an operation's default left unbound, a fixed
// key shadowed. The daemon logs them at start and on every reload, and
// `vincent doctor` lists them. Nil for a keymap a strict write would accept.
func (c Config) KeyWarnings() []string {
	_, warnings, err := keymap.BuildLenient(c.TUI.Keys)
	if err != nil {
		return nil
	}
	out := make([]string, len(warnings))
	for i, w := range warnings {
		out[i] = "tui.keys: " + w
	}
	return out
}

// BoardView configures the task table — the board's Tasks panel.
type BoardView struct {
	// GroupBy nests the rows under group headers, outermost level first.
	//
	// The default groups by issue (task 148): the issues pillar (§5.6) is how
	// work is organised, so the issue a task was started from is the first
	// thing that says what it belongs to. Workflow stays a full level — what
	// a task is *doing*, the same reason it is a column the width budget sheds
	// last (boardcols.go) — and the two nest in either order. An empty list —
	// `group_by: []` — is the flat table. An existing file is read literally:
	// a `[workflow]` an earlier version bootstrapped stays `[workflow]` (task
	// 148 decision 4), with no notice (decision 5).
	//
	// Task 009's `[project, workflow]` default, and its "read project by
	// project" rationale, are superseded by task 132 decision 6: on a board
	// scoped to one project the project level has one value, draws no header
	// (task 129 decision 4), and so does nothing. A loaded file that still
	// lists it has it stripped with a warning (stripDeprecatedGroups); a write
	// that sets it is refused.
	GroupBy []BoardGroup `yaml:"group_by"`
}

// BoardGroup is one grouping level of the task table.
type BoardGroup string

// The grouping vocabulary: issue and workflow. Task 148 amends task 009
// decision 6, which kept agent, model and priority out because none of them
// is how anyone reads a board; the issue is how the issues pillar (§5.6)
// organises work, so that argument does not reach it. Still deliberately not
// `state`, for decision 6's own reason: the board's band sort already orders
// by state and pins the tasks waiting on a human above everything (§15), so
// a state grouping would fight the one ordering rule the board is not
// allowed to lose.
const (
	BoardGroupIssue    BoardGroup = "issue"
	BoardGroupWorkflow BoardGroup = "workflow"
	// BoardGroupProject is deprecated (task 132.9): no longer a level, only
	// recognized so a load can strip it with a warning rather than refuse a
	// file every earlier version bootstrapped.
	BoardGroupProject BoardGroup = "project"
)

// GroupByProjectDeprecation is the warning a load reports when it strips the
// deprecated project level from tui.board.group_by, and the reason a write
// that sets it is refused with.
const GroupByProjectDeprecation = "tui.board.group_by: `project` is ignored since the TUI " +
	"shows one project at a time; remove it from config.yaml"

// HasDeprecatedGroup reports whether a group_by list names the deprecated
// project level. PATCH /v1/config refuses a patch whose own group_by does
// (task 132 decision 50), while the file it patches is decoded leniently.
func HasDeprecatedGroup(levels []string) bool {
	for _, l := range levels {
		if BoardGroup(l) == BoardGroupProject {
			return true
		}
	}
	return false
}

// stripDeprecatedGroups removes the project level from a loaded group_by and
// reports whether it did. A literal strip, not a reset to the default:
// `[project]` becomes `[]`, the flat table it already rendered as on a board
// scoped to one project (task 132 decision 51). A level listed twice is left
// alone — that is malformed, not legacy, and validate says so.
func (b *BoardView) stripDeprecatedGroups() bool {
	n := 0
	for _, g := range b.GroupBy {
		if g == BoardGroupProject {
			n++
		}
	}
	if n != 1 {
		return false
	}
	kept := make([]BoardGroup, 0, len(b.GroupBy)-1)
	for _, g := range b.GroupBy {
		if g != BoardGroupProject {
			kept = append(kept, g)
		}
	}
	b.GroupBy = kept
	return true
}

func (b BoardView) validate() error {
	seen := make(map[BoardGroup]bool, len(b.GroupBy))
	for _, g := range b.GroupBy {
		if seen[g] {
			return fmt.Errorf("tui.board.group_by: %q listed twice", g)
		}
		seen[g] = true
	}
	for _, g := range b.GroupBy {
		if g != BoardGroupIssue && g != BoardGroupWorkflow {
			return fmt.Errorf(
				"tui.board.group_by: unknown level %q; want issue, workflow, or [] for a flat table", g)
		}
	}
	return nil
}

// Chat bounds a chat's turns and shell commands (task 176, §11). Every key is
// Unlimited by default: a person is at the other end, and can stop what runs.
// They are separate from Defaults, which bounds unattended task work.
type Chat struct {
	// AgentTimeout bounds one turn's work; it pauses in awaiting_input.
	AgentTimeout Limit `yaml:"agent_timeout"`
	// InputTimeout bounds each wait for an answer in awaiting_input (§7.4).
	InputTimeout Limit `yaml:"input_timeout"`
	// BackgroundWait is Defaults.BackgroundWait for a chat turn. Zero ends
	// every turn at the agent's first answer.
	BackgroundWait Limit `yaml:"background_wait"`
	// ShellTimeout bounds one command run from the chat (task 170).
	ShellTimeout Limit `yaml:"shell_timeout"`
}

// Defaults holds fallback step timeouts, applied when a workflow step does
// not declare its own. They bound tasks only; a chat has Chat.
type Defaults struct {
	AgentTimeout   Duration `yaml:"agent_timeout"`
	CommandTimeout Duration `yaml:"command_timeout"`
	// InputTimeout bounds each wait in awaiting_input (§7.4); overridable
	// in workflow defaults and per step.
	InputTimeout Duration `yaml:"input_timeout"`
	// BackgroundWait is how long an agent run stays open after the agent
	// ends a turn on background work still running, so the work can finish
	// and wake it (§9.2, task 133). It restarts at each turn the agent ends
	// and counts against the agent timeout. Zero ends every run at the
	// agent's first answer, killing the work, which is what vincent did
	// before the key existed.
	BackgroundWait Duration `yaml:"background_wait"`
}

// Parallel configures `type: parallel` step groups (spec §7, §11 — task 014).
//
// MaxParallel is a genuine second concurrency dimension: a group runs its
// sub-steps inside **one** task's slot, and the §11 caps count tasks in
// slot-holding states, so they never see it. One task can therefore keep
// MaxParallel processes busy while the board reads a single running task —
// which is why this has a default at all rather than being unbounded.
type Parallel struct {
	MaxParallel int `yaml:"max_parallel"`
}

// FanOut configures `type: fan_out` step trees (spec §7.6 — task 014).
//
// Both bounds are enforced at task creation, which is possible because the
// whole tree's shape is static there: lane lists live in the snapshot. That
// is what turns a depth-3 explosion into a 400 in front of the person typing
// rather than two hundred worktrees discovered six hours later.
//
// Depth is unlimited by design and bounded by a default: deeper trees are a
// config edit, not a code change.
type FanOut struct {
	// MaxDepth is how many fan-out levels one tree may have.
	MaxDepth int `yaml:"max_depth"`
	// MaxTasks bounds the child tasks one creation may produce, excluding
	// the root itself.
	MaxTasks int `yaml:"max_tasks"`
}

// MCP configures the daemon's Model Context Protocol server (spec §13.4 —
// task 057).
//
// There is no `enabled` key. The endpoint is part of the API surface the way
// `/v1` is, behind the same bearer token on the same loopback listener, so
// "serving MCP" is not a mode the daemon is in — what a user can meaningfully
// turn off is vincent wiring the server into its *own* agent steps, which is
// what WireSteps is.
type MCP struct {
	// WireSteps registers the per-step endpoint with the agent CLI the daemon
	// spawns for an agent step, so a step's agent gets the tool list with no
	// user configuration (decision 10).
	//
	// It defaults to **true** and is an opt-*out*, the way github.enabled is
	// (task 035 decision 6): the acceptance criterion this work exists for is
	// that a step's agent has the tools by default, and one line turns it
	// off. A plain bool is right here for the reason it is there — Load
	// unmarshals into Default(), so an absent key keeps true and an explicit
	// `false` restores the pre-057 behaviour exactly.
	WireSteps bool `yaml:"wire_steps"`
	// MaxDepth bounds a chain of tasks created through MCP: a step's agent
	// creates a task, whose step's agent creates a task, and so on. The depth
	// is discovered at run time, so neither §7.6's fan_out bounds nor §7.9's
	// include bound covers it — both are creation-time checks over a static
	// snapshot (decision 7).
	MaxDepth int `yaml:"max_depth"`
	// MaxTasks bounds how many tasks one MCP-created ancestry chain may
	// contain in total. It is the count bound beside the depth bound, for the
	// same reason fan_out has both: a shallow chain that is wide is the same
	// runaway as a deep one.
	MaxTasks int `yaml:"max_tasks"`
}

// Loop configures `type: loop` steps (spec §7.8 — task 016).
//
// MaxIterations is both the default for a step that declares no
// `max_iterations:` and the ceiling `count:` is validated against at load, so
// `count: 5000` is refused in front of the person typing rather than
// discovered on iteration 300. It is deliberately low: an agent step is
// minutes and dollars, and ten iterations of a three-step body is already
// thirty agent runs (decision 5).
//
// It is read per loop rather than cached, so a hot reload (§12.3) governs
// the next loop — including one already running, which blocks with
// `loop_limit` if the lowered ceiling is already behind it.
type Loop struct {
	MaxIterations int `yaml:"max_iterations"`
}

// Include configures `type: include` expansion (spec §7.9 — task 019).
//
// MaxDepth is enforced at task creation, which is possible for the reason
// FanOut's bounds are: the callee is resolved into the snapshot there, so the
// whole expanded shape is static in the insert path (task 019 decision 2).
//
// There is deliberately no bound on the expanded *step count*. Step ids are
// unique across an expansion (decision 5), so a callee reached twice is a 400
// rather than a doubling, and an expansion cannot multiply silently — depth is
// the only dimension left to bound.
type Include struct {
	// MaxDepth is how many include levels one expansion may have. A root
	// including a workflow is depth 1; that workflow's own include is depth 2.
	MaxDepth int `yaml:"max_depth"`
}

// Agents configures how agent CLIs are located.
type Agents struct {
	Claude Agent `yaml:"claude"`
	Codex  Agent `yaml:"codex"`
	// Cursor's empty path resolves the `cursor-agent` binary, never `cursor`
	// — that one is the editor launcher (spec §9.7).
	Cursor Agent `yaml:"cursor"`
	// Copilot's empty path resolves the standalone `copilot` CLI, never the
	// retired `gh copilot` extension (spec §9.9).
	Copilot Agent `yaml:"copilot"`
}

// Agent is the per-adapter configuration. An empty Path means the binary is
// resolved from PATH.
type Agent struct {
	Path string `yaml:"path"`
}

// Default returns the built-in configuration defaults (spec §12.3).
func Default() Config {
	return Config{
		Listen:           "127.0.0.1:0",
		MaxParallelTasks: 3,
		MaxParallelChats: 3,
		Defaults: Defaults{
			AgentTimeout:   Duration(60 * time.Minute),
			CommandTimeout: Duration(15 * time.Minute),
			InputTimeout:   Duration(24 * time.Hour),
			BackgroundWait: Duration(30 * time.Minute),
		},
		Chat: Chat{
			AgentTimeout:   Unlimited,
			InputTimeout:   Unlimited,
			BackgroundWait: Unlimited,
			ShellTimeout:   Unlimited,
		},
		DeleteEmptyBranchOnArchive: true,
		// Deliberately not defaulted true beside its local sibling: this one
		// writes to a forge (§10, task 008).
		DeleteRemoteBranchOnArchive: false,
		ArchiveTasksOnIssueClose:    true,
		ArchiveFinishedTasksAfter:   Duration(12 * time.Hour),
		// Default-on outbound traffic needs no separate argument: github.enabled
		// already defaults true and §26 settled that posture. A fetch reads.
		FetchBaseBranch:           true,
		TranscriptRetentionDays:   90,
		TranscriptMaxBytes:        512 << 20, // 512MB (§12.3)
		UsageLimitRecheckInterval: Duration(15 * time.Minute),
		UsageLimitAutoContinue:    UsageLimitAlways,
		LogLevel:                  "info",
		// Inherit everything: exactly what the daemon did before the policy
		// existed, so nothing changes for anyone who does not ask.
		Environment: Environment{Inherit: InheritAll()},
		// Four independent verifications is the shape this feature was
		// designed around (test, lint, typecheck, build); past that a group
		// is competing with the task caps for the same cores.
		Parallel: Parallel{MaxParallel: 4},
		// Three levels is deep enough to compose real workflows and shallow
		// enough that a mistake is visible; 64 descendants is more than the
		// caps will run concurrently anyway, so it bounds the explosion
		// rather than the throughput.
		FanOut: FanOut{MaxDepth: 3, MaxTasks: 64},
		Loop:   Loop{MaxIterations: 10},
		// Three levels and 32 tasks, a little tighter than fan_out's tree:
		// this chain is discovered at run time, so a mistake is only visible
		// once it has already spawned, and the bound is what stops it.
		MCP: MCP{WireSteps: true, MaxDepth: 3, MaxTasks: 32},
		// Five levels, where fan-out gets three: an include costs a splice
		// rather than a worktree, so the bound is about keeping a mistake
		// legible rather than about what the machine can afford.
		Include: Include{MaxDepth: 5},
		// On by default: an opt-out, per task 035 decision 6.
		GitHub: GitHub{Enabled: true, PollInterval: Duration(5 * time.Minute)},
		// On by default and inert until a project is bound to Jira (task 142).
		//nolint:gosec // G101: the names of env vars, not credentials.
		Jira: Jira{
			Enabled:      true,
			PollInterval: Duration(5 * time.Minute),
			UserEnv:      "JIRA_USER",
			TokenEnv:     "JIRA_API_TOKEN",
		},
		// On by default with a day between calls (task 055 decision 3).
		Update: Update{Check: true, PollInterval: Duration(24 * time.Hour)},
		// Off: the interval is the switch (task 115 decision 1).
		Backup: Backup{Keep: DefaultBackupKeep},
		// Runtime named, mounts and network on: inert until an image is set,
		// and the shape a container user wants when they set one (§16). The
		// mounts were off while only commands ran in the container (issue
		// #366); task 062.2 moved the agent in, and back on they came.
		Container: Container{Runtime: "docker", MountAgentConfig: true, Network: true},
		TUI: TUI{
			Board: BoardView{
				GroupBy: []BoardGroup{BoardGroupIssue},
			},
			// normal is the level every version before task 129.11 opened
			// at, so an absent key changes nothing.
			Output:          OutputView{Level: "normal"},
			Tabs:            []string{"issues", "tasks", "chats"},
			Icons:           "unicode",
			OptionShortcuts: true,
		},
	}
}

// Load reads and validates the config file at path. A missing file is not an
// error: the built-in defaults apply. Keys omitted from the file keep their
// default values; unknown keys are rejected (strict decoding).
func Load(path string) (Config, error) {
	cfg := Default()
	// G304: Load is called with ConfigPath(), or with a path a test chose. The
	// config file belongs to the invoking user, so reading it crosses no
	// boundary (§16); the file is what says who the user is, not the reverse.
	raw, err := os.ReadFile(path) //nolint:gosec // G304: see above
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	cfg, err = decode(raw, true)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Decode parses and validates config.yaml bytes that are not (yet) on disk.
// It is what lets PATCH /v1/config reject an edit before anything is written
// (task 060): the candidate file is decoded through exactly the path Load
// takes, so a patch that would not survive a restart is refused now. It is
// stricter than Load in one place: tui.keys is held to the write path's
// keymap check, which refuses an override on a key another meaning holds
// where Load lets it win with a warning (task 128 decision 2).
func Decode(raw []byte) (Config, error) { return decode(raw, false) }

func decode(raw []byte, lenient bool) (Config, error) {
	if err := checkTabsShape(raw); err != nil {
		return Config{}, fmt.Errorf("invalid config: %w", err)
	}
	cfg := Default()
	if err := yaml.UnmarshalWithOptions(raw, &cfg, yaml.DisallowUnknownField()); err != nil {
		return Config{}, fmt.Errorf("parse: %w", err)
	}
	// Stripped on every path, Decode's included: almost every upgraded
	// installation's file still carries the bootstrapped `[project,
	// workflow]`, and refusing the whole candidate would block every
	// unrelated PATCH. A write that sets the level itself is refused by the
	// API instead (task 132 decision 50).
	if cfg.TUI.Board.stripDeprecatedGroups() {
		cfg.deprecations = append(cfg.deprecations, GroupByProjectDeprecation)
	}
	if err := cfg.validate(lenient); err != nil {
		return Config{}, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

// Validate is validate() for callers outside the package. The API needs to
// reject a configuration before writing it, and the rule it applies has to be
// the same one Load applies on the next start.
func (c Config) Validate() error { return c.validate(false) }

func (c Config) validate(lenient bool) error {
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("listen %q: %w", c.Listen, err)
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("listen %q: host must be loopback (127.0.0.1, ::1, or localhost)", c.Listen)
	}
	if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
		return fmt.Errorf("listen %q: invalid port %q", c.Listen, port)
	}
	if c.MaxParallelTasks < 1 {
		return fmt.Errorf("max_parallel_tasks must be at least 1, got %d", c.MaxParallelTasks)
	}
	if c.MaxParallelChats < 1 {
		return fmt.Errorf("max_parallel_chats must be at least 1, got %d", c.MaxParallelChats)
	}
	if c.Defaults.AgentTimeout <= 0 {
		return fmt.Errorf("defaults.agent_timeout must be positive, got %s", c.Defaults.AgentTimeout)
	}
	if c.Defaults.CommandTimeout <= 0 {
		return fmt.Errorf("defaults.command_timeout must be positive, got %s", c.Defaults.CommandTimeout)
	}
	if c.Defaults.InputTimeout <= 0 {
		return fmt.Errorf("defaults.input_timeout must be positive, got %s", c.Defaults.InputTimeout)
	}
	if c.Defaults.BackgroundWait < 0 {
		return fmt.Errorf("defaults.background_wait must not be negative, got %s", c.Defaults.BackgroundWait)
	}
	for _, k := range []struct {
		key string
		val Limit
	}{
		{"chat.agent_timeout", c.Chat.AgentTimeout},
		{"chat.input_timeout", c.Chat.InputTimeout},
		{"chat.shell_timeout", c.Chat.ShellTimeout},
	} {
		if k.val <= 0 {
			return fmt.Errorf("%s must be positive or \"unlimited\", got %s", k.key, k.val)
		}
	}
	if c.Chat.BackgroundWait < 0 {
		return fmt.Errorf("chat.background_wait must not be negative, got %s", c.Chat.BackgroundWait)
	}
	if c.Parallel.MaxParallel < 1 {
		return fmt.Errorf("parallel.max_parallel must be at least 1, got %d", c.Parallel.MaxParallel)
	}
	if c.FanOut.MaxDepth < 1 {
		return fmt.Errorf("fan_out.max_depth must be at least 1, got %d", c.FanOut.MaxDepth)
	}
	if c.FanOut.MaxTasks < 1 {
		return fmt.Errorf("fan_out.max_tasks must be at least 1, got %d", c.FanOut.MaxTasks)
	}
	if c.MCP.MaxDepth < 1 {
		return fmt.Errorf("mcp.max_depth must be at least 1, got %d", c.MCP.MaxDepth)
	}
	if c.MCP.MaxTasks < 1 {
		return fmt.Errorf("mcp.max_tasks must be at least 1, got %d", c.MCP.MaxTasks)
	}
	if c.Include.MaxDepth < 1 {
		return fmt.Errorf("include.max_depth must be at least 1, got %d", c.Include.MaxDepth)
	}
	if c.Loop.MaxIterations < 1 {
		return fmt.Errorf("loop.max_iterations must be at least 1, got %d", c.Loop.MaxIterations)
	}
	if c.TranscriptRetentionDays < 0 {
		return fmt.Errorf("transcript_retention_days must not be negative, got %d", c.TranscriptRetentionDays)
	}
	// Non-negative, not positive: zero is the documented "no cap" (task 033),
	// unlike usage_limit_recheck_interval below where zero would mean a
	// respawn loop. A negative budget cannot be honoured by any run.
	if c.MaxTaskCostUSD < 0 {
		return fmt.Errorf("max_task_cost_usd must not be negative, got %v", c.MaxTaskCostUSD)
	}
	if c.MaxTreeCostUSD < 0 {
		return fmt.Errorf("max_tree_cost_usd must not be negative, got %v", c.MaxTreeCostUSD)
	}
	// Non-negative: zero is the documented "off" (task 155). A negative age
	// would archive a task the moment it finished, which is not what anyone
	// writing a minus sign meant.
	if c.ArchiveFinishedTasksAfter < 0 {
		return fmt.Errorf("archive_finished_tasks_after must not be negative, got %s", c.ArchiveFinishedTasksAfter)
	}
	// Positive, not merely non-negative: zero would re-admit a quota-held task
	// on the very next tick, which is the tight respawn loop the hold exists
	// to stop (task 003).
	if c.UsageLimitRecheckInterval <= 0 {
		return fmt.Errorf("usage_limit_recheck_interval must be positive, got %s", c.UsageLimitRecheckInterval)
	}
	// An enum, checked the way log_level's is: an unrecognized mode is a typo,
	// and quietly reading it as `always` would leave a switch the operator
	// believes they turned off still holding their tasks.
	switch c.UsageLimitAutoContinue {
	case UsageLimitAlways, UsageLimitReportedOnly, UsageLimitNever:
	default:
		return fmt.Errorf("usage_limit_auto_continue must be one of always, reported_only, never; got %q", c.UsageLimitAutoContinue)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log_level must be one of debug, info, warn, error; got %q", c.LogLevel)
	}
	if err := c.TUI.validate(lenient); err != nil {
		return err
	}
	if err := c.Notify.validate(); err != nil {
		return err
	}
	// Non-negative, not positive: `0` is the documented "do not poll", and a
	// negative interval is a typo that would otherwise round to it silently
	// and look like it worked.
	if c.Update.PollInterval < 0 {
		return fmt.Errorf("update.poll_interval must not be negative, got %s", c.Update.PollInterval)
	}
	if c.GitHub.PollInterval < 0 {
		return fmt.Errorf("github.poll_interval must not be negative, got %s", c.GitHub.PollInterval)
	}
	if err := c.Jira.validate(); err != nil {
		return err
	}
	if err := c.Backup.validate(); err != nil {
		return err
	}
	if err := c.Container.Validate(); err != nil {
		return err
	}
	return c.Environment.validate()
}

// Warnings are settings that parse, load and take effect, but do not do what
// they look like they ask for. The daemon logs them at startup and on any
// reload that changes them.
//
// They are separate from validate() on purpose: none of these refuses the file.
// A key that is merely unreachable is not an invalid one, and failing the load
// over it would revert every unrelated edit in the same save (§12.3).
func (c Config) Warnings() []string {
	// What decode stripped from the file (task 132.9): it loaded, but the
	// bytes still ask for something no longer offered.
	out := append([]string(nil), c.deprecations...)
	// A silent no-op key is worse than a line in the log: the remote leg runs
	// only after a local delete that succeeded (§10, task 008), so this pair
	// asks for something that cannot happen.
	if c.DeleteRemoteBranchOnArchive && !c.DeleteEmptyBranchOnArchive {
		out = append(out, "delete_remote_branch_on_archive is true while "+
			"delete_empty_branch_on_archive is false: the remote counterpart is only "+
			"deleted after the local branch, so no remote branch will ever be deleted")
	}
	// Both halves of `notify:` are required for it to fire, and a half-written
	// block looks exactly like a working one until a task blocks at 3am and
	// nothing happens (task 046 decision 10). Neither refuses the file: a user
	// commenting `command` out for an afternoon should not have the same save
	// revert an unrelated log_level edit.
	//
	// `chat_on` is the other selector (task 165): a command with either list
	// set is not half-written, and a chat_on with no command is the same
	// mistake as an `on` with none, so it gets the same warning.
	if len(c.Notify.Command) > 0 && len(c.Notify.On) == 0 && len(c.Notify.ChatOn) == 0 {
		out = append(out, "notify.command is set while notify.on and notify.chat_on are empty: "+
			"no state fires the hook, so the command will never run")
	}
	if len(c.Notify.On) > 0 && len(c.Notify.Command) == 0 {
		out = append(out, "notify.on lists states while notify.command is empty: "+
			"there is nothing to run, so no notification will be delivered")
	}
	if len(c.Notify.ChatOn) > 0 && len(c.Notify.Command) == 0 {
		out = append(out, "notify.chat_on lists states while notify.command is empty: "+
			"there is nothing to run, so no chat notification will be delivered")
	}
	return out
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
