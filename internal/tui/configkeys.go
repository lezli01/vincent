package tui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/chatstate"
	"github.com/lezli01/vincent/internal/config"
	"github.com/lezli01/vincent/internal/taskstate"
)

// The editable surface of config.yaml, as the daemon view presents it
// (task 060).
//
// One table, because every row needs the same four things and a switch
// statement per column would put them in four places: what the key is called,
// what shape its value has, how to read the current one out of GET /v1/config,
// and how to spell a change as a PATCH body. A key the daemon serves and this
// table omits is a key the TUI shows and cannot edit, which is the state this
// task was opened to end — a test asserts the table covers the served shape.
//
// internal/config is imported for Default() alone. It is a leaf package, so
// the dependency direction stays one-way, and reading the built-in defaults
// from the package that defines them beats copying them into a second list
// that would drift. It is *not* the TUI reading configuration from disk (§15):
// the values shown are the daemon's, off the API; only the defaults compared
// against are compiled in.

// configKind is how a row is edited: a free-text field, a chooser, or a list.
type configKind int

const (
	// kindText is a typed value the daemon parses — a duration, a size, a
	// template, a path. Its rules live in internal/config, so the field
	// accepts anything and the daemon's rejection is what renders.
	kindText configKind = iota
	// kindInt and kindFloat are checked here as well as server-side, so a
	// typo does not cost a round trip.
	kindInt
	kindFloat
	// kindBool and kindEnum are chosen from a fixed vocabulary rather than
	// typed: there is no reason to let someone spell "ture".
	kindBool
	kindEnum
	// kindList is whitespace-separated tokens: argv, variable names, or
	// grouping levels. An argument containing a space cannot be written this
	// way and has to be edited in the file; the modal says so.
	kindList
	// kindMap is whitespace-separated NAME=VALUE pairs (environment.set).
	kindMap
)

// configKey is one editable key.
type configKey struct {
	// path is the dotted path, and is also what the confirmation names: it is
	// the spelling that appears in config.yaml and on the config reference.
	path  string
	label string
	kind  configKind
	// choices is the vocabulary for kindBool, kindEnum and kindList.
	choices []string
	// dangerous marks a key that decides what the daemon executes or exposes.
	// The issue names four — notify.command, environment, agents.*.path and
	// listen — and every one of them is a key where a stray keystroke changes
	// the argv the daemon spawns as you, or the address it binds. Agents run
	// full-auto by default (§16); these ask before they apply.
	dangerous bool
	// restart marks a key the running daemon keeps until it is restarted. Only
	// `listen` is one: the reload path pins it deliberately, so PATCH writes
	// the file and GET keeps reporting the address actually bound.
	restart bool
	// help is the one line the modal prints under the field.
	help string
	// read renders the value in force. write turns edited text into a patch,
	// or refuses it with the message the modal shows against the field.
	read  func(apiclient.Config) string
	write func(string) (apiclient.ConfigPatch, error)
	// show is the block's rendering when the raw value is not the honest one
	// to read: a zero cost cap is "off", not "0", and a retention of 90 is
	// "90 days". It is never what the editor seeds — that is always read, so
	// what you edit is what the file will carry. Nil means read.
	show func(apiclient.Config) string
}

// display is what the config block prints for this key.
func (k configKey) display(c apiclient.Config) string {
	if k.show != nil {
		return k.show(c)
	}
	return k.read(c)
}

// def is the built-in default for this key, rendered the way read renders a
// value, so a row can say what it would be if the file said nothing.
func (k configKey) def() string { return k.read(defaultClientConfig()) }

// boolChoices and the enum vocabularies. group_by and notify.on are lists
// drawn from a vocabulary rather than free text, so the modal can offer them.
var (
	boolChoices     = []string{"false", "true"}
	logLevelChoices = []string{"debug", "info", "warn", "error"}
	// The three modes usage_limit_auto_continue takes (task 091), spelled here
	// rather than imported from config the way every other vocabulary in this
	// file is: the TUI reads its configuration from the API, not from disk.
	usageLimitAutoContinueChoices = []string{"always", "reported_only", "never"}
	// No "project": the board shows one project at a time, and the daemon
	// refuses a write that sets that level (task 132.9). "issue" since task
	// 148.
	groupByChoices = []string{"issue", "workflow"}
	inheritChoices = []string{"all", "none"}
)

// tabViewIDs maps each tui.tabs name (config.TabViews) to the view it opens
// (task 136 decision 10). A test holds its keys equal to config.TabViews, so
// a name added to the vocabulary cannot reach a TUI with nowhere to route it.
// tabsFromConfig routes tab switching (task 136.2) by it.
var tabViewIDs = map[string]viewID{
	"issues": viewIssues,
	"tasks":  viewHome,
	"chats":  viewChats,
}

// configKeys is the editable table, in the order config.yaml carries the keys
// so the block reads like the file.
func configKeys() []configKey {
	keys := []configKey{
		{
			path: "listen", label: "listen", kind: kindText, dangerous: true, restart: true,
			help:  "loopback address the API binds to; port 0 picks an ephemeral one",
			read:  func(c apiclient.Config) string { return c.Listen },
			write: func(s string) (apiclient.ConfigPatch, error) { return apiclient.ConfigPatch{Listen: &s}, nil },
		},
		{
			path: "max_parallel_tasks", label: "max parallel tasks", kind: kindInt,
			help: "global cap on concurrently running tasks",
			read: func(c apiclient.Config) string { return strconv.Itoa(c.MaxParallelTasks) },
			write: func(s string) (apiclient.ConfigPatch, error) {
				n, err := parseInt(s)
				return apiclient.ConfigPatch{MaxParallelTasks: &n}, err
			},
		},
		{
			path: "max_parallel_chats", label: "max parallel chats", kind: kindInt,
			help: "cap on chats holding a live agent process; separate from the task cap",
			read: func(c apiclient.Config) string { return strconv.Itoa(c.MaxParallelChats) },
			write: func(s string) (apiclient.ConfigPatch, error) {
				n, err := parseInt(s)
				return apiclient.ConfigPatch{MaxParallelChats: &n}, err
			},
		},
		{
			path: "branch_template", label: "branch template", kind: kindText,
			help: "Go template for a task's branch name; empty uses the built-in",
			read: func(c apiclient.Config) string { return c.BranchTemplate },
			write: func(s string) (apiclient.ConfigPatch, error) {
				return apiclient.ConfigPatch{BranchTemplate: &s}, nil
			},
		},
		durationKey("defaults.agent_timeout", "agent timeout", "fallback timeout for an agent step; unlimited is no limit",
			func(c apiclient.Config) string { return c.Defaults.AgentTimeout },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Defaults: &apiclient.ConfigDefaultsPatch{AgentTimeout: &s}}
			}),
		durationKey("defaults.command_timeout", "command timeout", "fallback timeout for a command step; unlimited is no limit",
			func(c apiclient.Config) string { return c.Defaults.CommandTimeout },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Defaults: &apiclient.ConfigDefaultsPatch{CommandTimeout: &s}}
			}),
		durationKey("defaults.input_timeout", "input timeout", "how long a step waits for an answer; unlimited is no limit",
			func(c apiclient.Config) string { return c.Defaults.InputTimeout },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Defaults: &apiclient.ConfigDefaultsPatch{InputTimeout: &s}}
			}),
		durationKey("defaults.background_wait", "background wait",
			"how long a run stays open for background work the agent left running; 0 ends it at the first answer; unlimited is no limit",
			func(c apiclient.Config) string { return c.Defaults.BackgroundWait },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Defaults: &apiclient.ConfigDefaultsPatch{BackgroundWait: &s}}
			}),
		durationKey("chat.agent_timeout", "turn timeout", "how long one chat turn may run; unlimited is no limit",
			func(c apiclient.Config) string { return c.Chat.AgentTimeout },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Chat: &apiclient.ConfigChatLimitsPatch{AgentTimeout: &s}}
			}),
		durationKey("chat.input_timeout", "chat input timeout", "how long a chat waits for an answer; unlimited is no limit",
			func(c apiclient.Config) string { return c.Chat.InputTimeout },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Chat: &apiclient.ConfigChatLimitsPatch{InputTimeout: &s}}
			}),
		durationKey("chat.background_wait", "chat background wait", "how long a chat turn stays open for background work; 0 ends it at the first answer; unlimited is no limit",
			func(c apiclient.Config) string { return c.Chat.BackgroundWait },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Chat: &apiclient.ConfigChatLimitsPatch{BackgroundWait: &s}}
			}),
		durationKey("chat.shell_timeout", "chat shell timeout", "how long a command run from a chat may take; unlimited is no limit",
			func(c apiclient.Config) string { return c.Chat.ShellTimeout },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Chat: &apiclient.ConfigChatLimitsPatch{ShellTimeout: &s}}
			}),
		boolKey("delete_empty_branch_on_archive", "delete empty branch",
			"delete an archived task's branch when it carries no commits",
			func(c apiclient.Config) bool { return c.DeleteEmptyBranchOnArchive },
			func(b bool) apiclient.ConfigPatch { return apiclient.ConfigPatch{DeleteEmptyBranchOnArchive: &b} }),
		boolKey("delete_remote_branch_on_archive", "delete remote branch",
			"also delete its upstream counterpart; inert while the local one is off",
			func(c apiclient.Config) bool { return c.DeleteRemoteBranchOnArchive },
			func(b bool) apiclient.ConfigPatch { return apiclient.ConfigPatch{DeleteRemoteBranchOnArchive: &b} }),
		boolKey("archive_tasks_on_issue_close", "archive on issue close",
			"archive a closed issue's settled tasks unattended; never forces",
			func(c apiclient.Config) bool { return c.ArchiveTasksOnIssueClose },
			func(b bool) apiclient.ConfigPatch { return apiclient.ConfigPatch{ArchiveTasksOnIssueClose: &b} }),
		durationKey("archive_finished_tasks_after", "archive finished after",
			"archive a task done or aborted this long, unattended; never forces; 0 is off",
			func(c apiclient.Config) string { return c.ArchiveFinishedTasksAfter },
			func(s string) apiclient.ConfigPatch { return apiclient.ConfigPatch{ArchiveFinishedTasksAfter: &s} }),
		boolKey("fetch_base_branch", "fetch base branch",
			"refresh a task's base from its remote before the worktree is cut",
			func(c apiclient.Config) bool { return c.FetchBaseBranch },
			func(b bool) apiclient.ConfigPatch { return apiclient.ConfigPatch{FetchBaseBranch: &b} }),
		{
			path: "transcript_retention_days", label: "transcript retention", kind: kindInt,
			help: "days an archived task's transcripts are kept",
			read: func(c apiclient.Config) string { return strconv.Itoa(c.TranscriptRetentionDays) },
			show: func(c apiclient.Config) string { return strconv.Itoa(c.TranscriptRetentionDays) + " days" },
			write: func(s string) (apiclient.ConfigPatch, error) {
				n, err := parseInt(s)
				return apiclient.ConfigPatch{TranscriptRetentionDays: &n}, err
			},
		},
		{
			path: "transcript_max_bytes", label: "transcript cap", kind: kindText,
			help: "per-attempt transcript ceiling, e.g. 512MB",
			read: func(c apiclient.Config) string { return config.ByteSize(c.TranscriptMaxBytes).String() },
			show: func(c apiclient.Config) string { return humanBytes(c.TranscriptMaxBytes) },
			write: func(s string) (apiclient.ConfigPatch, error) {
				// Parsed here as well as server-side so the accepted spellings
				// are one implementation: config.ParseByteSize is exported for
				// exactly this.
				v, err := config.ParseByteSize(strings.TrimSpace(s))
				n := v.Bytes()
				return apiclient.ConfigPatch{TranscriptMaxBytes: &n}, err
			},
		},
		{
			path: "max_task_cost_usd", label: "max task cost", kind: kindFloat,
			help: "per-task spend ceiling in US dollars; 0 is no cap",
			read: func(c apiclient.Config) string { return strconv.FormatFloat(c.MaxTaskCostUSD, 'f', -1, 64) },
			// task 033: an unset cap reads "off", never "$0.00" — that
			// spelling is reserved for a task whose adapters reported nothing.
			show: costCapText,
			write: func(s string) (apiclient.ConfigPatch, error) {
				f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
				if err != nil {
					return apiclient.ConfigPatch{}, fmt.Errorf("want a number, got %q", s)
				}
				return apiclient.ConfigPatch{MaxTaskCostUSD: &f}, nil
			},
		},
		{
			path: "max_tree_cost_usd", label: "max tree cost", kind: kindFloat,
			help: "spend ceiling for a whole fan-out tree in US dollars; 0 is no cap",
			read: func(c apiclient.Config) string { return strconv.FormatFloat(c.MaxTreeCostUSD, 'f', -1, 64) },
			// task 116: "off" for the same reason as max task cost.
			show: treeCostCapText,
			write: func(s string) (apiclient.ConfigPatch, error) {
				f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
				if err != nil {
					return apiclient.ConfigPatch{}, fmt.Errorf("want a number, got %q", s)
				}
				return apiclient.ConfigPatch{MaxTreeCostUSD: &f}, nil
			},
		},
		durationKey("usage_limit_recheck_interval", "usage limit recheck",
			"how long a quota-held task waits when the CLI named no reset time",
			func(c apiclient.Config) string { return c.UsageLimitRecheck },
			func(s string) apiclient.ConfigPatch { return apiclient.ConfigPatch{UsageLimitRecheck: &s} }),
		{
			path: "usage_limit_auto_continue", label: "usage limit auto continue",
			kind: kindEnum, choices: usageLimitAutoContinueChoices,
			help: "what a recognized quota stop does: hold always, only when a reset time was reported, or never",
			read: func(c apiclient.Config) string { return c.UsageLimitAutoContinue },
			write: func(s string) (apiclient.ConfigPatch, error) {
				return apiclient.ConfigPatch{UsageLimitAutoContinue: &s}, nil
			},
		},
		{
			path: "log_level", label: "log level", kind: kindEnum, choices: logLevelChoices,
			help:  "daemon log verbosity",
			read:  func(c apiclient.Config) string { return c.LogLevel },
			write: func(s string) (apiclient.ConfigPatch, error) { return apiclient.ConfigPatch{LogLevel: &s}, nil },
		},
		boolKey("debug", "debug", "record resolved argv and prompt in every transcript",
			func(c apiclient.Config) bool { return c.Debug },
			func(b bool) apiclient.ConfigPatch { return apiclient.ConfigPatch{Debug: &b} }),
		{
			path: "environment.inherit", label: "environment inherit", kind: kindText, dangerous: true,
			choices: inheritChoices,
			help:    "\"all\", \"none\", or whitespace-separated names to inherit",
			read:    func(c apiclient.Config) string { return c.Environment.Inherit.String() },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := parseInherit(s)
				return apiclient.ConfigPatch{Environment: &apiclient.ConfigEnvironmentPatch{Inherit: &v}}, nil
			},
		},
		{
			path: "environment.unset", label: "environment unset", kind: kindList, dangerous: true,
			help: "variable names dropped after inherit",
			read: func(c apiclient.Config) string { return strings.Join(c.Environment.Unset, " ") },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.Fields(s)
				return apiclient.ConfigPatch{Environment: &apiclient.ConfigEnvironmentPatch{Unset: &v}}, nil
			},
		},
		{
			path: "environment.set", label: "environment set", kind: kindMap, dangerous: true,
			help: "NAME=VALUE pairs, applied last; values are literal",
			read: func(c apiclient.Config) string { return joinPairs(c.Environment.Set) },
			write: func(s string) (apiclient.ConfigPatch, error) {
				m, err := parsePairs(s)
				return apiclient.ConfigPatch{Environment: &apiclient.ConfigEnvironmentPatch{Set: &m}}, err
			},
		},
		agentPathKey("claude", func(c apiclient.Config) string { return c.Agents.Claude.Path },
			func(p *string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Agents: &apiclient.ConfigAgentsPatch{Claude: &apiclient.AgentPathPatch{Path: p}}}
			}),
		agentPathKey("codex", func(c apiclient.Config) string { return c.Agents.Codex.Path },
			func(p *string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Agents: &apiclient.ConfigAgentsPatch{Codex: &apiclient.AgentPathPatch{Path: p}}}
			}),
		agentPathKey("cursor", func(c apiclient.Config) string { return c.Agents.Cursor.Path },
			func(p *string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Agents: &apiclient.ConfigAgentsPatch{Cursor: &apiclient.AgentPathPatch{Path: p}}}
			}),
		agentPathKey("copilot", func(c apiclient.Config) string { return c.Agents.Copilot.Path },
			func(p *string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Agents: &apiclient.ConfigAgentsPatch{Copilot: &apiclient.AgentPathPatch{Path: p}}}
			}),
		intKey("parallel.max_parallel", "parallel lanes", "concurrent verifications inside one parallel step",
			func(c apiclient.Config) int { return c.Parallel.MaxParallel },
			func(n int) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Parallel: &apiclient.ConfigParallel{MaxParallel: n}}
			}),
		intKey("fan_out.max_depth", "fan-out depth", "generations a fan_out tree may go deep",
			func(c apiclient.Config) int { return c.FanOut.MaxDepth },
			func(n int) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{FanOut: &apiclient.ConfigFanOut{MaxDepth: n}}
			}),
		intKey("fan_out.max_tasks", "fan-out tasks", "descendants one root may create",
			func(c apiclient.Config) int { return c.FanOut.MaxTasks },
			func(n int) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{FanOut: &apiclient.ConfigFanOut{MaxTasks: n}}
			}),
		intKey("loop.max_iterations", "loop iterations", "ceiling on one loop step's iterations",
			func(c apiclient.Config) int { return c.Loop.MaxIterations },
			func(n int) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Loop: &apiclient.ConfigLoop{MaxIterations: n}}
			}),
		intKey("include.max_depth", "include depth", "levels of include a workflow may nest",
			func(c apiclient.Config) int { return c.Include.MaxDepth },
			func(n int) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Include: &apiclient.ConfigInclude{MaxDepth: n}}
			}),
		boolKey("mcp.wire_steps", "mcp wire steps", "hand agent steps their own /mcp endpoint",
			func(c apiclient.Config) bool { return c.MCP.WireSteps },
			func(b bool) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{MCP: &apiclient.ConfigMCPPatch{WireSteps: &b}}
			}),
		intKey("mcp.max_depth", "mcp depth", "generations of tasks an agent's tools may create",
			func(c apiclient.Config) int { return c.MCP.MaxDepth },
			func(n int) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{MCP: &apiclient.ConfigMCPPatch{MaxDepth: &n}}
			}),
		intKey("mcp.max_tasks", "mcp tasks", "tasks an agent's tools may create in one chain",
			func(c apiclient.Config) int { return c.MCP.MaxTasks },
			func(n int) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{MCP: &apiclient.ConfigMCPPatch{MaxTasks: &n}}
			}),
		boolKey("github.enabled", "github enabled", "let the daemon talk to GitHub at all",
			func(c apiclient.Config) bool { return c.GitHub.Enabled },
			func(b bool) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{GitHub: &apiclient.ConfigGitHubPatch{Enabled: &b}}
			}),
		durationKey("github.poll_interval", "github poll", "how often GitHub issues import and pull requests link; 0 is off",
			func(c apiclient.Config) string { return c.GitHub.PollInterval },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{GitHub: &apiclient.ConfigGitHubPatch{PollInterval: &s}}
			}),
		boolKey("jira.enabled", "jira enabled", "let the daemon sync projects bound to Jira",
			func(c apiclient.Config) bool { return c.Jira.Enabled },
			func(b bool) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Jira: &apiclient.ConfigJiraPatch{Enabled: &b}}
			}),
		durationKey("jira.poll_interval", "jira poll", "how often Jira-bound projects sync their issues; 0 is off",
			func(c apiclient.Config) string { return c.Jira.PollInterval },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Jira: &apiclient.ConfigJiraPatch{PollInterval: &s}}
			}),
		envNameKey("jira.user_env", "jira user env", "variable holding the Jira account e-mail",
			func(c apiclient.Config) string { return c.Jira.UserEnv },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Jira: &apiclient.ConfigJiraPatch{UserEnv: &s}}
			}),
		envNameKey("jira.token_env", "jira token env", "variable holding the Jira API token",
			func(c apiclient.Config) string { return c.Jira.TokenEnv },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Jira: &apiclient.ConfigJiraPatch{TokenEnv: &s}}
			}),
		boolKey("update.check", "update check", "ask GitHub once a day whether a newer vincent exists",
			func(c apiclient.Config) bool { return c.Update.Check },
			func(b bool) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Update: &apiclient.ConfigUpdatePatch{Check: &b}}
			}),
		durationKey("update.poll_interval", "update poll", "how often that check runs; 0 is off",
			func(c apiclient.Config) string { return c.Update.PollInterval },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Update: &apiclient.ConfigUpdatePatch{PollInterval: &s}}
			}),
		// Scheduled backups (task 115). The interval is the one switch, so it
		// is the row whose help has to say what off and the floor are.
		durationKey("backup.interval", "backup interval",
			"how often the daemon takes a backup; 0 is off, otherwise at least 1h",
			func(c apiclient.Config) string { return c.Backup.Interval },
			func(s string) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Backup: &apiclient.ConfigBackupPatch{Interval: &s}}
			}),
		intKey("backup.keep", "backup keep", "scheduled archives kept after each successful backup; 0 keeps all",
			func(c apiclient.Config) int { return c.Backup.Keep },
			func(n int) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Backup: &apiclient.ConfigBackupPatch{Keep: &n}}
			}),
		{
			// Dangerous for what it exposes rather than what it runs (task 115
			// decision 6): every archive holds config.yaml — environment.set
			// values, notify.command — and every transcript, so pointing the
			// directory at a synced or shared folder decides who can read them.
			path: "backup.dir", label: "backup dir", kind: kindText, dangerous: true,
			help: "absolute directory for scheduled archives; empty is <data dir>/backups, on the same disk",
			read: func(c apiclient.Config) string { return c.Backup.Dir },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.TrimSpace(s)
				return apiclient.ConfigPatch{Backup: &apiclient.ConfigBackupPatch{Dir: &v}}, nil
			},
		},
		{
			path: "notify.on", label: "notify on", kind: kindList, choices: stateNames(),
			help: "states that fire the notify hook, whitespace-separated",
			read: func(c apiclient.Config) string { return strings.Join(c.Notify.On, " ") },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.Fields(s)
				return apiclient.ConfigPatch{Notify: &apiclient.ConfigNotifyPatch{On: &v}}, nil
			},
		},
		{
			// The chat half of the hook's selector (task 165): the three chat
			// moments, offered as choices for notify.on's reason.
			path: "notify.chat_on", label: "notify chat on", kind: kindList, choices: chatNotifyNames(),
			help: "chat moments that fire the notify hook, whitespace-separated",
			read: func(c apiclient.Config) string { return strings.Join(c.Notify.ChatOn, " ") },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.Fields(s)
				return apiclient.ConfigPatch{Notify: &apiclient.ConfigNotifyPatch{ChatOn: &v}}, nil
			},
		},
		{
			path: "notify.command", label: "notify command", kind: kindList, dangerous: true,
			help: "argv the daemon runs as you; one argument per whitespace-separated word",
			read: func(c apiclient.Config) string { return strings.Join(c.Notify.Command, " ") },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.Fields(s)
				return apiclient.ConfigPatch{Notify: &apiclient.ConfigNotifyPatch{Command: &v}}, nil
			},
		},
		func() configKey {
			// Task 096 decision 31H: the second of the two off-by-default
			// switches, and the one that lets a third party start agents as
			// you, so it asks before committing like every other key that
			// decides what the daemon executes.
			k := boolKey("triggers.enabled", "triggers enabled",
				"let enabled trigger files poll and act; off, no trigger does anything",
				func(c apiclient.Config) bool { return c.Triggers.Enabled },
				func(b bool) apiclient.ConfigPatch {
					return apiclient.ConfigPatch{Triggers: &apiclient.ConfigTriggersPatch{Enabled: &b}}
				})
			k.dangerous = true
			return k
		}(),
		{
			// §16's container execution mode (task 061). Shown and edited here
			// for the same reason every other key is (task 060): the daemon
			// view is the whole file, and a key it omitted would be one no
			// client could see. Not marked dangerous — whether image and
			// extra_mounts belong in that set is task 060's call to extend,
			// not this one's to assume.
			path: "container.image", label: "container image", kind: kindText,
			help: "image a task's steps run in; empty runs them on this host",
			read: func(c apiclient.Config) string { return c.Container.Image },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.TrimSpace(s)
				return apiclient.ConfigPatch{Container: &apiclient.ConfigContainerPatch{Image: &v}}, nil
			},
		},
		{
			path: "container.runtime", label: "container runtime", kind: kindText,
			help: "docker-CLI-compatible binary; empty uses docker",
			read: func(c apiclient.Config) string { return c.Container.Runtime },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.TrimSpace(s)
				return apiclient.ConfigPatch{Container: &apiclient.ConfigContainerPatch{Runtime: &v}}, nil
			},
		},
		boolKey("container.mount_agent_config", "container agent config",
			"bind-mount the agent CLI's configuration into the container",
			func(c apiclient.Config) bool { return c.Container.MountAgentConfig },
			func(b bool) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Container: &apiclient.ConfigContainerPatch{MountAgentConfig: &b}}
			}),
		boolKey("container.network", "container network",
			"leave the container on the network; false drops it off entirely",
			func(c apiclient.Config) bool { return c.Container.Network },
			func(b bool) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{Container: &apiclient.ConfigContainerPatch{Network: &b}}
			}),
		{
			path: "container.extra_mounts", label: "container mounts", kind: kindList,
			help: "extra host:container[:ro] bind mounts, whitespace-separated",
			read: func(c apiclient.Config) string { return strings.Join(c.Container.ExtraMounts, " ") },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.Fields(s)
				return apiclient.ConfigPatch{Container: &apiclient.ConfigContainerPatch{ExtraMounts: &v}}, nil
			},
		},
		{
			path: "tui.board.group_by", label: "task grouping", kind: kindList, choices: groupByChoices,
			help: "grouping levels for the board, outermost first; empty is a flat table",
			read: func(c apiclient.Config) string { return strings.Join(c.TUI.Board.GroupBy, " ") },
			show: func(c apiclient.Config) string { return groupSummary(c.TUI.Board.GroupBy) },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.Fields(s)
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{Board: &apiclient.ConfigBoardPatch{GroupBy: &v}}}, nil
			},
		},
		// Task 136. Reordering means retyping the list, as for group_by.
		{
			path: "tui.tabs", label: "tabs", kind: kindList, choices: config.TabViews,
			help: "views tab cycles through, in order; the first is where the TUI opens",
			read: func(c apiclient.Config) string { return strings.Join(c.TUI.Tabs, " ") },
			write: func(s string) (apiclient.ConfigPatch, error) {
				v := strings.Fields(s)
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{Tabs: &v}}, nil
			},
		},
		// Task 111. The help names the §16 consequence rather than the
		// feature: what turning it on changes is that agent-supplied URLs
		// reach the terminal inside an escape sequence, sanitized.
		// Task 118. The daemon runs keymap.Build on the PATCH, so a refusal
		// arrives as the field error and names the operation, the key and
		// what it collides with; a success is applied the moment it lands.
		{
			path: "tui.keys", label: "key bindings", kind: kindMap,
			help: "operation=key pairs, e.g. refresh=f5; each replaces that operation's default key everywhere",
			read: func(c apiclient.Config) string { return joinPairs(c.TUI.Keys) },
			write: func(s string) (apiclient.ConfigPatch, error) {
				m, err := parsePairs(s)
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{Keys: &m}}, err
			},
		},
		// Task 129.11. The level the output pane opens at; `v` still cycles
		// it for the session, and a save applies it live.
		{
			path: "tui.output.level", label: "output level", kind: kindEnum, choices: config.OutputLevels,
			help: "the verbosity the output pane opens at; v still cycles it for the session",
			read: func(c apiclient.Config) string { return c.TUI.Output.Level },
			write: func(s string) (apiclient.ConfigPatch, error) {
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{Output: &apiclient.ConfigOutputPatch{Level: &s}}}, nil
			},
		},
		// Task 132.3. Read at startup only, so a save here applies to the
		// next launch; the help says so rather than leaving a human waiting
		// for the selection to move.
		{
			path: "tui.default_project", label: "default project", kind: kindText,
			help: "the project the TUI opens on when --project and the working directory pick none; read at startup",
			read: func(c apiclient.Config) string { return c.TUI.DefaultProject },
			write: func(s string) (apiclient.ConfigPatch, error) {
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{DefaultProject: &s}}, nil
			},
		},
		// Task 150.8. Applied as soon as it is saved.
		{
			path: "tui.icons", label: "icons", kind: kindEnum, choices: config.IconSets,
			help: "unicode works in any font; nerd needs a Nerd Font in your terminal",
			read: func(c apiclient.Config) string { return c.TUI.Icons },
			write: func(s string) (apiclient.ConfigPatch, error) {
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{Icons: &s}}, nil
			},
		},
		boolKey("tui.hyperlinks", "hyperlinks",
			"make sanitized http(s) Markdown links clickable (OSC 8); only if your terminal supports it",
			func(c apiclient.Config) bool { return c.TUI.Hyperlinks },
			func(b bool) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{Hyperlinks: &b}}
			}),
		boolKey("tui.option_shortcuts", "option shortcuts",
			"on a Mac, Option runs its shortcut while you type unless it types plain ASCII (@ [ $); false always types the character",
			func(c apiclient.Config) bool { return c.TUI.OptionShortcutsOn() },
			func(b bool) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{OptionShortcuts: &b}}
			}),
		// Task 170. The daemon parses and executes the template before it
		// writes it, so a misspelled field comes back as the field error.
		{
			path: "tui.chat.status_line", label: "chat status line", kind: kindText,
			help: "a template drawn in a chat's header: {{.Model}} {{.Effort}} {{.Agent}} {{.PermissionMode}} {{.Branch}} {{.State}} {{.Cost}} {{.ContextPercent}} {{.Turns}}; empty for none",
			read: func(c apiclient.Config) string { return c.TUI.Chat.StatusLine },
			write: func(s string) (apiclient.ConfigPatch, error) {
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{Chat: &apiclient.ConfigChatPatch{StatusLine: &s}}}, nil
			},
		},
		boolKey("tui.chat.vim", "chat vim mode",
			"vim's insert and normal modes in the chat composer; enter still sends",
			func(c apiclient.Config) bool { return c.TUI.Chat.Vim },
			func(b bool) apiclient.ConfigPatch {
				return apiclient.ConfigPatch{TUI: &apiclient.ConfigTUIPatch{Chat: &apiclient.ConfigChatPatch{Vim: &b}}}
			}),
	}
	return keys
}

// agentPathKey is the §9 adapter binary rows. All three are dangerous for one
// reason: the path is the program the daemon execs for every agent step.
func agentPathKey(name string, read func(apiclient.Config) string,
	patch func(*string) apiclient.ConfigPatch,
) configKey {
	return configKey{
		path: "agents." + name + ".path", label: name + " path", kind: kindText, dangerous: true,
		help: "binary vincent runs for " + name + "; empty resolves it from PATH",
		read: read,
		write: func(s string) (apiclient.ConfigPatch, error) {
			v := strings.TrimSpace(s)
			return patch(&v), nil
		},
	}
}

func durationKey(path, label, help string, read func(apiclient.Config) string,
	patch func(string) apiclient.ConfigPatch,
) configKey {
	return configKey{
		path: path, label: label, kind: kindText, help: help + " — a duration like 60m or 24h",
		read: read,
		write: func(s string) (apiclient.ConfigPatch, error) {
			return patch(strings.TrimSpace(s)), nil
		},
	}
}

// envNameKey is a row that holds the NAME of an environment variable — the
// jira credential keys (task 142 decision 4). The help says so on the row, so
// nobody pastes the token itself; the daemon refuses anything that is not a
// variable name anyway.
func envNameKey(path, label, help string, read func(apiclient.Config) string,
	patch func(string) apiclient.ConfigPatch,
) configKey {
	return configKey{
		path: path, label: label, kind: kindText, help: help + " — its name, never the value",
		read: read,
		write: func(s string) (apiclient.ConfigPatch, error) {
			return patch(strings.TrimSpace(s)), nil
		},
	}
}

func boolKey(path, label, help string, read func(apiclient.Config) bool,
	patch func(bool) apiclient.ConfigPatch,
) configKey {
	return configKey{
		path: path, label: label, kind: kindBool, choices: boolChoices, help: help,
		read: func(c apiclient.Config) string { return strconv.FormatBool(read(c)) },
		write: func(s string) (apiclient.ConfigPatch, error) {
			return patch(s == "true"), nil
		},
	}
}

func intKey(path, label, help string, read func(apiclient.Config) int,
	patch func(int) apiclient.ConfigPatch,
) configKey {
	return configKey{
		path: path, label: label, kind: kindInt, help: help,
		read: func(c apiclient.Config) string { return strconv.Itoa(read(c)) },
		write: func(s string) (apiclient.ConfigPatch, error) {
			n, err := parseInt(s)
			if err != nil {
				return apiclient.ConfigPatch{}, err
			}
			return patch(n), nil
		},
	}
}

func parseInt(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("want a whole number, got %q", s)
	}
	return n, nil
}

// parseInherit reads the union the way config.yaml spells it: the two words,
// or a list of names. A bare list is accepted with or without brackets, since
// the row renders the bracketed form and someone editing it will leave them.
func parseInherit(s string) apiclient.ConfigInherit {
	t := strings.TrimSpace(s)
	switch strings.ToLower(t) {
	case "all", "none":
		return apiclient.ConfigInherit{Mode: strings.ToLower(t)}
	}
	t = strings.TrimSuffix(strings.TrimPrefix(t, "["), "]")
	names := strings.FieldsFunc(t, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	return apiclient.ConfigInherit{Mode: "list", Names: names}
}

// joinPairs and parsePairs are environment.set's one-line form. A value
// containing a space cannot be written here and has to be edited in the file;
// the modal's help line says so rather than silently truncating one.
func joinPairs(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, " ")
}

func parsePairs(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, tok := range strings.Fields(s) {
		name, value, ok := strings.Cut(tok, "=")
		if !ok || name == "" {
			return nil, fmt.Errorf("want NAME=VALUE pairs, got %q", tok)
		}
		out[name] = value
	}
	return out, nil
}

// stateNames is the §6 vocabulary notify.on draws from, offered as choices so
// the modal can list them rather than making someone remember them.
func stateNames() []string {
	states := taskstate.All
	out := make([]string, 0, len(states))
	for _, s := range states {
		out = append(out, string(s))
	}
	return out
}

// chatNotifyNames is chatstate's notify.chat_on vocabulary (task 165).
func chatNotifyNames() []string {
	out := make([]string, 0, len(chatstate.NotifyOn))
	for _, s := range chatstate.NotifyOn {
		out = append(out, string(s))
	}
	return out
}

// defaultClientConfig renders config.Default() in the wire shape, so a row can
// print what a key would be if the file said nothing about it.
//
// GET /v1/config serves effective values and carries no provenance: it cannot
// say whether a value came from the file or from the built-in. So the block
// says "differs from the default", which is what it actually knows, rather
// than "set in the file", which it does not.
func defaultClientConfig() apiclient.Config {
	d := config.Default()
	return apiclient.Config{
		Listen:           d.Listen,
		MaxParallelTasks: d.MaxParallelTasks,
		MaxParallelChats: d.MaxParallelChats,
		BranchTemplate:   d.BranchTemplate,
		Defaults: apiclient.ConfigDefaults{
			AgentTimeout:   d.Defaults.AgentTimeout.String(),
			CommandTimeout: d.Defaults.CommandTimeout.String(),
			InputTimeout:   d.Defaults.InputTimeout.String(),
			BackgroundWait: d.Defaults.BackgroundWait.String(),
		},
		Chat: apiclient.ConfigChatLimits{
			AgentTimeout:   d.Chat.AgentTimeout.String(),
			InputTimeout:   d.Chat.InputTimeout.String(),
			BackgroundWait: d.Chat.BackgroundWait.String(),
			ShellTimeout:   d.Chat.ShellTimeout.String(),
		},
		DeleteEmptyBranchOnArchive:  d.DeleteEmptyBranchOnArchive,
		DeleteRemoteBranchOnArchive: d.DeleteRemoteBranchOnArchive,
		ArchiveTasksOnIssueClose:    d.ArchiveTasksOnIssueClose,
		ArchiveFinishedTasksAfter:   d.ArchiveFinishedTasksAfter.String(),
		FetchBaseBranch:             d.FetchBaseBranch,
		TranscriptRetentionDays:     d.TranscriptRetentionDays,
		TranscriptMaxBytes:          d.TranscriptMaxBytes.Bytes(),
		MaxTaskCostUSD:              d.MaxTaskCostUSD,
		MaxTreeCostUSD:              d.MaxTreeCostUSD,
		UsageLimitRecheck:           d.UsageLimitRecheckInterval.String(),
		UsageLimitAutoContinue:      d.UsageLimitAutoContinue,
		LogLevel:                    d.LogLevel,
		Debug:                       d.Debug,
		Environment: apiclient.ConfigEnvironment{
			Inherit: apiclient.ConfigInherit{Mode: inheritMode(d.Environment.Inherit), Names: d.Environment.Inherit.Names},
			Unset:   d.Environment.Unset,
			Set:     d.Environment.Set,
		},
		Agents: apiclient.ConfigAgents{
			Claude:  apiclient.AgentPath{Path: d.Agents.Claude.Path},
			Codex:   apiclient.AgentPath{Path: d.Agents.Codex.Path},
			Cursor:  apiclient.AgentPath{Path: d.Agents.Cursor.Path},
			Copilot: apiclient.AgentPath{Path: d.Agents.Copilot.Path},
		},
		Parallel: apiclient.ConfigParallel{MaxParallel: d.Parallel.MaxParallel},
		FanOut:   apiclient.ConfigFanOut{MaxDepth: d.FanOut.MaxDepth, MaxTasks: d.FanOut.MaxTasks},
		Loop:     apiclient.ConfigLoop{MaxIterations: d.Loop.MaxIterations},
		Include:  apiclient.ConfigInclude{MaxDepth: d.Include.MaxDepth},
		MCP: apiclient.ConfigMCP{
			WireSteps: d.MCP.WireSteps, MaxDepth: d.MCP.MaxDepth, MaxTasks: d.MCP.MaxTasks,
		},
		GitHub: apiclient.ConfigGitHub{Enabled: d.GitHub.Enabled, PollInterval: d.GitHub.PollInterval.String()},
		Jira: apiclient.ConfigJira{
			Enabled: d.Jira.Enabled, PollInterval: d.Jira.PollInterval.String(),
			UserEnv: d.Jira.UserEnv, TokenEnv: d.Jira.TokenEnv,
		},
		Update: apiclient.ConfigUpdate{Check: d.Update.Check, PollInterval: d.Update.PollInterval.String()},
		Backup: apiclient.ConfigBackup{Interval: d.Backup.Interval.String(), Keep: d.Backup.Keep, Dir: d.Backup.Dir},
		Notify: apiclient.ConfigNotify{On: notifyStateNames(d), ChatOn: chatNotifyStateNames(d), Command: d.Notify.Command},
		Container: apiclient.ConfigContainer{
			Image:            d.Container.Image,
			Runtime:          d.Container.Runtime,
			MountAgentConfig: d.Container.MountAgentConfig,
			Network:          d.Container.Network,
			ExtraMounts:      d.Container.ExtraMounts,
		},
		TUI: apiclient.ConfigTUI{
			Board:           apiclient.ConfigBoard{GroupBy: boardGroupNames(d)},
			Output:          apiclient.ConfigOutput{Level: d.TUI.Output.Level},
			Tabs:            d.TUI.Tabs,
			Icons:           d.TUI.Icons,
			OptionShortcuts: &d.TUI.OptionShortcuts,
			Chat:            apiclient.ConfigChat{StatusLine: d.TUI.Chat.StatusLine, Vim: d.TUI.Chat.Vim},
		},
	}
}

func inheritMode(i config.Inherit) string {
	switch i.Mode {
	case config.InheritNoneMode:
		return "none"
	case config.InheritListMode:
		return "list"
	default:
		return "all"
	}
}

func notifyStateNames(c config.Config) []string {
	out := make([]string, 0, len(c.Notify.On))
	for _, s := range c.Notify.On {
		out = append(out, string(s))
	}
	return out
}

func chatNotifyStateNames(c config.Config) []string {
	out := make([]string, 0, len(c.Notify.ChatOn))
	for _, s := range c.Notify.ChatOn {
		out = append(out, string(s))
	}
	return out
}

func boardGroupNames(c config.Config) []string {
	out := make([]string, 0, len(c.TUI.Board.GroupBy))
	for _, g := range c.TUI.Board.GroupBy {
		out = append(out, string(g))
	}
	return out
}
