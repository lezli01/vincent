package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadMissingFileReturnsDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(cfg, Default()) {
		t.Errorf("got %+v, want defaults %+v", cfg, Default())
	}
}

func TestLoadPartialOverridesKeepDefaults(t *testing.T) {
	path := writeConfig(t, "max_parallel_tasks: 5\nlog_level: debug\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MaxParallelTasks != 5 {
		t.Errorf("MaxParallelTasks = %d, want 5", cfg.MaxParallelTasks)
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("LogLevel = %q, want debug", cfg.LogLevel)
	}
	if cfg.Listen != Default().Listen {
		t.Errorf("Listen = %q, want default %q", cfg.Listen, Default().Listen)
	}
	if cfg.Defaults.AgentTimeout != Default().Defaults.AgentTimeout {
		t.Errorf("AgentTimeout = %s, want default %s", cfg.Defaults.AgentTimeout, Default().Defaults.AgentTimeout)
	}
}

func TestLoadFullOverrides(t *testing.T) {
	path := writeConfig(t, strings.TrimSpace(`
listen: localhost:7777
max_parallel_tasks: 9
defaults:
  agent_timeout: 1h30m
  command_timeout: 90s
  input_timeout: 36h
transcript_retention_days: 7
transcript_max_bytes: 32MB
max_task_cost_usd: 12.5
max_tree_cost_usd: 40
usage_limit_recheck_interval: 2m
archive_finished_tasks_after: 30m
log_level: warn
agents:
  claude:
    path: /opt/bin/claude
  codex:
    path: C:\tools\codex.exe
`))
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Config{
		Listen:           "localhost:7777",
		MaxParallelTasks: 9,
		MaxParallelChats: 3,
		Defaults: Defaults{
			AgentTimeout:   Limit(90 * time.Minute),
			CommandTimeout: Limit(90 * time.Second),
			InputTimeout:   Limit(36 * time.Hour),
			// The file's `defaults:` names three keys and not this one, so
			// task 133's wait survives beside them rather than collapsing to
			// zero — which would quietly bring back the killed-work bug.
			BackgroundWait: Unlimited,
		},
		// The file bounds tasks and says nothing about chats, which stay
		// unlimited: `defaults:` does not reach them (task 176).
		Chat: Chat{
			AgentTimeout:   Unlimited,
			InputTimeout:   Unlimited,
			BackgroundWait: Unlimited,
			ShellTimeout:   Unlimited,
		},
		// Same property as `environment:` below: the file names neither branch
		// key nor `fetch_base_branch`, so the §10 defaults survive an otherwise
		// fully-overriding config — on locally, off for the forge (task 008),
		// and fetching the base before a worktree is cut (task 056).
		DeleteEmptyBranchOnArchive: true,
		// Nor archive_tasks_on_issue_close, whose default is on (task 143.3).
		ArchiveTasksOnIssueClose:  true,
		ArchiveFinishedTasksAfter: Duration(30 * time.Minute),
		FetchBaseBranch:           true,
		TranscriptRetentionDays:   7,
		TranscriptMaxBytes:        32 << 20,
		MaxTaskCostUSD:            12.5,
		MaxTreeCostUSD:            40,
		UsageLimitRecheckInterval: Duration(2 * time.Minute),
		// And the same for `usage_limit_auto_continue`: the file names it
		// nowhere, so task 003's hold-and-requeue survives a config that
		// overrides everything else, which is what "no installation changes"
		// has to mean for it to be true.
		UsageLimitAutoContinue: UsageLimitAlways,
		LogLevel:               "warn",
		// The file omits `environment:`, so the §12.3 default survives an
		// otherwise fully-overriding config — which is the property that
		// keeps T4.23 invisible to anyone who does not ask for it.
		Environment: Environment{Inherit: InheritAll()},
		Agents: Agents{
			Claude: Agent{Path: "/opt/bin/claude"},
			Codex:  Agent{Path: `C:\tools\codex.exe`},
		},
		// And the same again for `parallel:` and `tui:`: an unnamed section
		// keeps its default rather than collapsing to a zero value — a
		// max_parallel of 0 would refuse to run any sub-step at all.
		Parallel: Parallel{MaxParallel: 4},
		FanOut:   FanOut{MaxDepth: 3, MaxTasks: 64},
		Loop:     Loop{MaxIterations: 10},
		Include:  Include{MaxDepth: 5},
		// And once more for `github:` — the file names no key, so the task
		// 035 opt-out default survives: enabled, with task 052's reconciler
		// interval.
		GitHub: GitHub{Enabled: true, PollInterval: Duration(5 * time.Minute)},
		// And for `jira:` — on, five minutes, and the two variable names the
		// trigger poll-script example already uses (task 142 decision 4).
		Jira: Jira{Enabled: true, PollInterval: Duration(5 * time.Minute), UserEnv: "JIRA_USER", TokenEnv: "JIRA_API_TOKEN"},
		// And for `update:` — the release check is on by default (task 055)
		// and stays on through a config that overrides everything else, which
		// is what "opt-out" has to mean for it to be true.
		Update: Update{Check: true, PollInterval: Duration(24 * time.Hour)},
		// And for `backup:` — off, because the interval is the switch and the
		// file names none (task 115 decision 1), with retention's count ready
		// for the day somebody sets one.
		Backup: Backup{Keep: DefaultBackupKeep},
		MCP:    MCP{WireSteps: true, MaxDepth: 3, MaxTasks: 32},
		// And for `container:` — the file names no key, so the §16 default
		// survives: no image, which is the whole switch. An installation that
		// overrides everything else still runs every step on the host.
		Container: Container{Runtime: "docker", MountAgentConfig: true, Network: true},
		TUI: TUI{
			Board:           BoardView{GroupBy: []BoardGroup{BoardGroupIssue}},
			Output:          OutputView{Level: "normal"},
			Tabs:            []string{"issues", "tasks", "chats"},
			Icons:           "unicode",
			OptionShortcuts: true,
		},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got %+v, want %+v", cfg, want)
	}
}

// TestBranchCleanupDefaults pins the split default the §10 amendment rests on
// (task 008): the local leg is on, the leg that writes to a forge is not.
func TestBranchCleanupDefaults(t *testing.T) {
	d := Default()
	if !d.DeleteEmptyBranchOnArchive {
		t.Error("delete_empty_branch_on_archive defaults to false, want true")
	}
	if d.DeleteRemoteBranchOnArchive {
		t.Error("delete_remote_branch_on_archive defaults to true, want false")
	}
}

// TestArchiveFinishedTasksAfter (task 155): 12h by default, 0 is off and
// loads, a negative age is refused.
func TestArchiveFinishedTasksAfter(t *testing.T) {
	if got := Default().ArchiveFinishedTasksAfter.Std(); got != 12*time.Hour {
		t.Errorf("archive_finished_tasks_after defaults to %s, want 12h", got)
	}
	cfg, err := Load(writeConfig(t, "archive_finished_tasks_after: 0s\n"))
	if err != nil {
		t.Fatalf("Load 0s: %v", err)
	}
	if cfg.ArchiveFinishedTasksAfter != 0 {
		t.Errorf("an explicit 0s loaded as %s", cfg.ArchiveFinishedTasksAfter)
	}
	if _, err := Load(writeConfig(t, "archive_finished_tasks_after: -1h\n")); err == nil ||
		!strings.Contains(err.Error(), "archive_finished_tasks_after") {
		t.Errorf("a negative age loaded, err = %v", err)
	}
}

// TestArchiveTasksOnIssueClose (task 143.3): on by default, and an explicit
// false survives unmarshalling into Default().
func TestArchiveTasksOnIssueClose(t *testing.T) {
	if !Default().ArchiveTasksOnIssueClose {
		t.Error("archive_tasks_on_issue_close defaults to false, want true")
	}
	cfg, err := Load(writeConfig(t, "archive_tasks_on_issue_close: false\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ArchiveTasksOnIssueClose {
		t.Error("an explicit false was overwritten by the default true")
	}
}

// TestParallelMaxParallel pins the task 014 default and the floor under it: a
// group bounded at zero would deadlock rather than run serially, so the value
// is rejected at load time instead of being quietly clamped.
func TestParallelMaxParallel(t *testing.T) {
	if got := Default().Parallel.MaxParallel; got != 4 {
		t.Errorf("parallel.max_parallel default = %d, want 4", got)
	}
	cfg, err := Load(writeConfig(t, "parallel:\n  max_parallel: 8\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Parallel.MaxParallel != 8 {
		t.Errorf("parallel.max_parallel = %d, want the configured 8", cfg.Parallel.MaxParallel)
	}
	if _, err := Load(writeConfig(t, "parallel:\n  max_parallel: 0\n")); err == nil {
		t.Error("max_parallel: 0 loaded without error, want a validation failure")
	}
}

// TestBranchCleanupExplicitFalse: a plain bool is only correct if an explicit
// `false` in the file survives unmarshalling into Default() — that is the one
// way back to the pre-008 behaviour.
func TestBranchCleanupExplicitFalse(t *testing.T) {
	cfg, err := Load(writeConfig(t, "delete_empty_branch_on_archive: false\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DeleteEmptyBranchOnArchive {
		t.Error("an explicit false was overwritten by the default true")
	}
}

// TestBranchCleanupWarnsOnUnreachableRemoteLeg: the pair still loads — a key
// that is merely unreachable is not an invalid one, and failing the file over
// it would revert every unrelated edit in the same save — but it must not be
// silent.
func TestBranchCleanupWarnsOnUnreachableRemoteLeg(t *testing.T) {
	cfg, err := Load(writeConfig(t, strings.TrimSpace(`
delete_empty_branch_on_archive: false
delete_remote_branch_on_archive: true
`)))
	if err != nil {
		t.Fatalf("Load: %v — an unreachable key must not refuse the file", err)
	}
	warnings := cfg.Warnings()
	if len(warnings) != 1 {
		t.Fatalf("Warnings() = %q, want exactly one", warnings)
	}
	if !strings.Contains(warnings[0], "delete_remote_branch_on_archive") {
		t.Errorf("warning %q does not name the key it is about", warnings[0])
	}
	// Every workable combination stays quiet, or the log stops meaning anything.
	for _, c := range []Config{
		Default(),
		{DeleteEmptyBranchOnArchive: true, DeleteRemoteBranchOnArchive: true},
		{},
	} {
		if w := c.Warnings(); len(w) != 0 {
			t.Errorf("Warnings() = %q for %+v, want none", w, c)
		}
	}
}

// TestTaskCostCapDefaultsOff pins task 033's "nothing changes for anyone who
// does not ask": the built-in default is zero, an explicit zero is the same
// value, and zero is the documented way to say "no cap" — so neither an
// untouched config nor a deliberate `max_task_cost_usd: 0` can be refused.
func TestTaskCostCapDefaultsOff(t *testing.T) {
	if got := Default().MaxTaskCostUSD; got != 0 {
		t.Errorf("max_task_cost_usd default = %v, want 0 (off)", got)
	}
	for content, want := range map[string]float64{
		"max_task_cost_usd: 0\n":   0,
		"max_task_cost_usd: 2.5\n": 2.5,
		"max_task_cost_usd: 5\n":   5, // an integer is a perfectly good budget
	} {
		cfg, err := Load(writeConfig(t, content))
		if err != nil {
			t.Fatalf("Load(%q): %v", content, err)
		}
		if cfg.MaxTaskCostUSD != want {
			t.Errorf("Load(%q) = %v, want %v", content, cfg.MaxTaskCostUSD, want)
		}
	}
}

// TestTreeCostCapDefaultsOff pins the same property for task 116's tree cap:
// zero is the default and the documented "no cap", an explicit zero is that
// value rather than a refusal, and the key is independent of the per-task
// cap — setting one leaves the other where it was.
func TestTreeCostCapDefaultsOff(t *testing.T) {
	if got := Default().MaxTreeCostUSD; got != 0 {
		t.Errorf("max_tree_cost_usd default = %v, want 0 (off)", got)
	}
	for content, want := range map[string]float64{
		"max_tree_cost_usd: 0\n":    0,
		"max_tree_cost_usd: 7.25\n": 7.25,
		"max_tree_cost_usd: 20\n":   20,
	} {
		cfg, err := Load(writeConfig(t, content))
		if err != nil {
			t.Fatalf("Load(%q): %v", content, err)
		}
		if cfg.MaxTreeCostUSD != want {
			t.Errorf("Load(%q) = %v, want %v", content, cfg.MaxTreeCostUSD, want)
		}
		if cfg.MaxTaskCostUSD != 0 {
			t.Errorf("Load(%q) set max_task_cost_usd to %v; the two caps are independent", content, cfg.MaxTaskCostUSD)
		}
	}
}

// TestUsageLimitAutoContinueDefaultsToAlways pins the default task 091's key
// rests on: a recognized usage-limit stop re-queues the task and waits, which
// is what every version before this key did. An installation that never names
// the key must keep it, whether the file is missing entirely or merely silent.
func TestUsageLimitAutoContinueDefaultsToAlways(t *testing.T) {
	if got := Default().UsageLimitAutoContinue; got != UsageLimitAlways {
		t.Errorf("usage_limit_auto_continue default = %q, want %q", got, UsageLimitAlways)
	}
	// A config.yaml that says something else entirely still leaves it alone.
	cfg, err := Load(writeConfig(t, "max_parallel_tasks: 5\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.UsageLimitAutoContinue != UsageLimitAlways {
		t.Errorf("omitted key loaded as %q, want %q", cfg.UsageLimitAutoContinue, UsageLimitAlways)
	}
}

// TestUsageLimitAutoContinueModes walks the tri-state: each accepted value
// survives the round trip through a file, and a fourth is refused with a
// message naming all three — the operator has to be told what to write.
func TestUsageLimitAutoContinueModes(t *testing.T) {
	for _, want := range []string{UsageLimitAlways, UsageLimitReportedOnly, UsageLimitNever} {
		cfg, err := Load(writeConfig(t, "usage_limit_auto_continue: "+want+"\n"))
		if err != nil {
			t.Fatalf("Load(%q): %v", want, err)
		}
		if cfg.UsageLimitAutoContinue != want {
			t.Errorf("Load(%q) = %q, want %q", want, cfg.UsageLimitAutoContinue, want)
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate(%q): %v", want, err)
		}
	}

	_, err := Load(writeConfig(t, "usage_limit_auto_continue: sometimes\n"))
	if err == nil {
		t.Fatal("Load accepted usage_limit_auto_continue: sometimes")
	}
	for _, mode := range []string{UsageLimitAlways, UsageLimitReportedOnly, UsageLimitNever} {
		if !strings.Contains(err.Error(), mode) {
			t.Errorf("error %q does not name the accepted value %q", err, mode)
		}
	}

	// Validate on its own says the same thing: the API's config editor reaches
	// it without going through Load.
	cfg := Default()
	cfg.UsageLimitAutoContinue = "sometimes"
	if err := cfg.Validate(); err == nil {
		t.Error("Validate accepted mode \"sometimes\"")
	}
}

// TestBoardGroupingDefault pins §15's default: the TUI shows one project at a
// time, and within it a board is read by the issue each task belongs to (task
// 148, superseding task 132.9's [workflow] and task 009's [project, workflow]).
// The bootstrapped file says the same, so a fresh installation's file and an
// absent one agree.
func TestBoardGroupingDefault(t *testing.T) {
	want := []BoardGroup{BoardGroupIssue}
	if got := Default().TUI.Board.GroupBy; !reflect.DeepEqual(got, want) {
		t.Errorf("default group_by = %v, want %v", got, want)
	}
	cfg, err := Decode([]byte(defaultConfigYAML))
	if err != nil {
		t.Fatalf("decode the bootstrap template: %v", err)
	}
	if got := cfg.TUI.Board.GroupBy; !reflect.DeepEqual(got, want) {
		t.Errorf("bootstrap template group_by = %v, want %v", got, want)
	}
	if w := cfg.Warnings(); len(w) != 0 {
		t.Errorf("the bootstrap template loads with warnings: %v", w)
	}
}

// TestBoardGroupingProjectIsStrippedOnLoad is task 132.9's lenient half: a
// file that still lists the deprecated project level — every file bootstrapped
// before it — loads, with the level stripped literally and one warning naming
// the key. A reload takes the same path, so it is accepted rather than
// rejected.
func TestBoardGroupingProjectIsStrippedOnLoad(t *testing.T) {
	for _, tc := range []struct {
		file string
		want []BoardGroup
	}{
		{"[project, workflow]", []BoardGroup{BoardGroupWorkflow}},
		{"[workflow, project]", []BoardGroup{BoardGroupWorkflow}},
		{"[project]", []BoardGroup{}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			path := writeConfig(t, "tui:\n  board:\n    group_by: "+tc.file+"\n")
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if !reflect.DeepEqual(cfg.TUI.Board.GroupBy, tc.want) {
				t.Errorf("group_by = %v, want %v", cfg.TUI.Board.GroupBy, tc.want)
			}
			warnings := cfg.Warnings()
			if len(warnings) != 1 || !strings.Contains(warnings[0], "tui.board.group_by") ||
				!strings.Contains(warnings[0], "project") {
				t.Errorf("Warnings = %q, want exactly one naming tui.board.group_by", warnings)
			}
			if kw := cfg.KeyWarnings(); len(kw) != 0 {
				t.Errorf("KeyWarnings = %q, want none", kw)
			}
			// Decode, the write path's check, strips the same way: the file a
			// PATCH edits may carry the level on a line it never touches.
			if _, err := Decode([]byte("tui:\n  board:\n    group_by: " + tc.file + "\n")); err != nil {
				t.Errorf("Decode refused a legacy file: %v", err)
			}
		})
	}

	cfg, err := Load(writeConfig(t, "tui:\n  board:\n    group_by: [workflow]\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w := cfg.Warnings(); len(w) != 0 {
		t.Errorf("a config without project warns: %v", w)
	}
	// Validate holds an in-memory value to the vocabulary: project is not
	// a level, only a load knows to strip it.
	cfg.TUI.Board.GroupBy = []BoardGroup{BoardGroupProject}
	if err := cfg.Validate(); err == nil {
		t.Error("Validate accepted the project level")
	}
}

// TestBoardGroupingVocabulary: issue and workflow, alone or nested in either
// order, and the empty list, are the whole vocabulary (task 148 decision 1).
// Each loads as written, without a warning.
func TestBoardGroupingVocabulary(t *testing.T) {
	for _, tc := range []struct {
		file string
		want []BoardGroup
	}{
		{"[issue]", []BoardGroup{BoardGroupIssue}},
		{"[workflow]", []BoardGroup{BoardGroupWorkflow}},
		{"[issue, workflow]", []BoardGroup{BoardGroupIssue, BoardGroupWorkflow}},
		{"[workflow, issue]", []BoardGroup{BoardGroupWorkflow, BoardGroupIssue}},
		{"[]", []BoardGroup{}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			cfg, err := Load(writeConfig(t, "tui:\n  board:\n    group_by: "+tc.file+"\n"))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if !reflect.DeepEqual(cfg.TUI.Board.GroupBy, tc.want) {
				t.Errorf("group_by = %v, want %v", cfg.TUI.Board.GroupBy, tc.want)
			}
			if w := cfg.Warnings(); len(w) != 0 {
				t.Errorf("Warnings = %q, want none", w)
			}
		})
	}
}

// TestBoardGroupingRefusals: a repeated level and an unknown one are refused,
// the unknown one naming the whole vocabulary. `state` stays out on task 009
// decision 6's own reason (it would fight the band sort).
func TestBoardGroupingRefusals(t *testing.T) {
	for file, want := range map[string]string{
		"[issue, issue]":  `"issue" listed twice`,
		"[state]":         `unknown level "state"; want issue, workflow, or [] for a flat table`,
		"[issue, agent]":  `unknown level "agent"; want issue, workflow, or [] for a flat table`,
		"[workflow, foo]": `unknown level "foo"`,
	} {
		t.Run(file, func(t *testing.T) {
			_, err := Load(writeConfig(t, "tui:\n  board:\n    group_by: "+file+"\n"))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Load error = %v, want one saying %q", err, want)
			}
		})
	}
}

// TestBoardGroupingLiteralMigration is task 148 decisions 4 and 5: a file an
// earlier version bootstrapped says `[workflow]`, and it loads as exactly
// that — no rewrite to the new default and no notice — while a freshly
// bootstrapped one says `[issue]`.
func TestBoardGroupingLiteralMigration(t *testing.T) {
	dir := t.TempDir()
	if _, err := EnsureDefaultFile(dir); err != nil {
		t.Fatalf("EnsureDefaultFile: %v", err)
	}
	path := filepath.Join(dir, "config.yaml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load the bootstrapped file: %v", err)
	}
	if want := []BoardGroup{BoardGroupIssue}; !reflect.DeepEqual(cfg.TUI.Board.GroupBy, want) {
		t.Errorf("bootstrapped group_by = %v, want %v", cfg.TUI.Board.GroupBy, want)
	}

	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(src), "    group_by: [issue]\n", "    group_by: [workflow]\n", 1)
	if old == string(src) {
		t.Fatal("the template has no group_by: [issue] line")
	}
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load the earlier bootstrap: %v", err)
	}
	if want := []BoardGroup{BoardGroupWorkflow}; !reflect.DeepEqual(cfg.TUI.Board.GroupBy, want) {
		t.Errorf("an earlier bootstrap's group_by = %v, want %v as written", cfg.TUI.Board.GroupBy, want)
	}
	if w, kw := cfg.Warnings(), cfg.KeyWarnings(); len(w) != 0 || len(kw) != 0 {
		t.Errorf("an earlier bootstrap warns: %q %q", w, kw)
	}
}

// TestBoardGroupingExplicitFlat: an empty list has to survive unmarshalling
// into Default(), or there is no way back to the flat table.
func TestBoardGroupingExplicitFlat(t *testing.T) {
	cfg, err := Load(writeConfig(t, "tui:\n  board:\n    group_by: []\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.TUI.Board.GroupBy) != 0 {
		t.Errorf("group_by = %v, want the empty list the file asked for", cfg.TUI.Board.GroupBy)
	}
}

// TestBoardGroupingOneLevel: a single level is a whole configuration, not a
// half-written default.
func TestBoardGroupingOneLevel(t *testing.T) {
	cfg, err := Load(writeConfig(t, "tui:\n  board:\n    group_by: [workflow]\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []BoardGroup{BoardGroupWorkflow}; !reflect.DeepEqual(cfg.TUI.Board.GroupBy, want) {
		t.Errorf("group_by = %v, want %v", cfg.TUI.Board.GroupBy, want)
	}
}

// TestTUIHyperlinksIsOptIn: OSC 8 links are off unless the file says
// otherwise, because nothing probes the terminal (task 111).
func TestTUIHyperlinksIsOptIn(t *testing.T) {
	if Default().TUI.Hyperlinks {
		t.Error("tui.hyperlinks defaults to true; it must be opt-in")
	}
	cfg, err := Load(writeConfig(t, "tui:\n  hyperlinks: true\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.TUI.Hyperlinks {
		t.Error("tui.hyperlinks: true did not decode")
	}
	if !reflect.DeepEqual(cfg.TUI.Board.GroupBy, Default().TUI.Board.GroupBy) {
		t.Errorf("setting hyperlinks dropped the default grouping: %v", cfg.TUI.Board.GroupBy)
	}
}

// TestTUIOutputLevel: the output pane opens at normal unless the file says
// otherwise (task 129.11), each of the four levels loads, and a value outside
// them is refused with a message naming all four.
func TestTUIOutputLevel(t *testing.T) {
	if got := Default().TUI.Output.Level; got != "normal" {
		t.Errorf("default tui.output.level = %q, want normal", got)
	}
	for _, l := range []string{"quiet", "compact", "normal", "verbose"} {
		cfg, err := Load(writeConfig(t, "tui:\n  output:\n    level: "+l+"\n"))
		if err != nil {
			t.Fatalf("Load level %s: %v", l, err)
		}
		if cfg.TUI.Output.Level != l {
			t.Errorf("tui.output.level = %q, want %q", cfg.TUI.Output.Level, l)
		}
	}
	_, err := Load(writeConfig(t, "tui:\n  output:\n    level: loud\n"))
	if err == nil {
		t.Fatal("Load accepted tui.output.level: loud")
	}
	for _, want := range []string{"tui.output.level", `"loud"`, "quiet, compact, normal, verbose"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
}

// TestTUITabs: tui.tabs defaults to [issues, tasks, chats], loads any ordered list
// of TabViews as written, and refuses an empty, null, repeated, unknown or
// non-list value on Load and on Decode alike, with a message naming the key
// (task 136 decision 4).
func TestTUITabs(t *testing.T) {
	if got, want := Default().TUI.Tabs, []string{"issues", "tasks", "chats"}; !reflect.DeepEqual(got, want) {
		t.Errorf("default tui.tabs = %v, want %v", got, want)
	}
	cfg, err := Load(writeConfig(t, "tui:\n  hyperlinks: false\n"))
	if err != nil {
		t.Fatalf("Load without tui.tabs: %v", err)
	}
	if got, want := cfg.TUI.Tabs, []string{"issues", "tasks", "chats"}; !reflect.DeepEqual(got, want) {
		t.Errorf("absent tui.tabs = %v, want the default %v", got, want)
	}
	for _, want := range [][]string{
		{"tasks", "issues"},
		{"tasks"},
		{"issues", "tasks", "chats"},
	} {
		cfg, err := Load(writeConfig(t, "tui:\n  tabs: ["+strings.Join(want, ", ")+"]\n"))
		if err != nil {
			t.Fatalf("Load tui.tabs %v: %v", want, err)
		}
		if !reflect.DeepEqual(cfg.TUI.Tabs, want) {
			t.Errorf("tui.tabs = %v, want %v as written", cfg.TUI.Tabs, want)
		}
	}
	refused := map[string]struct{ value, says string }{
		"empty":     {"[]", "tui.tabs: list at least one view; want issues, tasks or chats"},
		"null":      {"null", "tui.tabs: list at least one view; want issues, tasks or chats"},
		"bare key":  {"", "tui.tabs: list at least one view; want issues, tasks or chats"},
		"duplicate": {"[issues, tasks, issues]", `tui.tabs: "issues" listed twice`},
		"unknown":   {"[issues, board]", `tui.tabs: unknown view "board"; want issues, tasks or chats`},
		"scalar":    {"tasks", "tui.tabs: must be a list of views"},
		"mapping":   {"{tasks: true}", "tui.tabs: must be a list of views"},
	}
	for name, tc := range refused {
		t.Run(name, func(t *testing.T) {
			raw := "tui:\n  tabs: " + tc.value + "\n"
			if _, err := Load(writeConfig(t, raw)); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("Load error = %v, want one saying %q", err, tc.says)
			}
			if _, err := Decode([]byte(raw)); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("Decode error = %v, want one saying %q", err, tc.says)
			}
		})
	}
	// A refusal holds through Validate too, which the API runs on a struct.
	c := Default()
	c.TUI.Tabs = nil
	if err := c.Validate(); err == nil {
		t.Error("Validate accepted an empty tui.tabs")
	}
}

func TestLoadRejectsInvalid(t *testing.T) {
	cases := map[string]string{
		"unknown key":           "max_parallel_jobs: 5\n",
		"unknown nested key":    "defaults:\n  agent_timeut: 60m\n",
		"bad duration":          "defaults:\n  agent_timeout: sixty minutes\n",
		"duration missing unit": "defaults:\n  agent_timeout: 60\n",
		"negative duration":     "defaults:\n  command_timeout: -5m\n",
		// Zero is the documented opt-out (task 133); below it means nothing.
		"negative background wait": "defaults:\n  background_wait: -1m\n",
		// The word is the only spelling of no limit (tasks 176, 177).
		"zero agent step":               "defaults:\n  agent_timeout: 0s\n",
		"zero command step":             "defaults:\n  command_timeout: 0s\n",
		"zero step input":               "defaults:\n  input_timeout: 0s\n",
		"zero chat turn":                "chat:\n  agent_timeout: 0s\n",
		"zero chat input":               "chat:\n  input_timeout: 0s\n",
		"zero chat shell":               "chat:\n  shell_timeout: 0s\n",
		"negative chat background wait": "chat:\n  background_wait: -1m\n",
		"unknown chat limit word":       "chat:\n  agent_timeout: forever\n",
		"zero cap":                      "max_parallel_tasks: 0\n",
		"bad log level":                 "log_level: verbose\n",
		"non-loopback listen":           "listen: 0.0.0.0:8080\n",
		"listen without port":           "listen: 127.0.0.1\n",
		"bad port":                      "listen: 127.0.0.1:notaport\n",
		"negative retention":            "transcript_retention_days: -1\n",
		// Non-negative, not positive: zero is the documented "no cap"
		// (task 033), so only a budget no run could honour is refused.
		"negative task cost cap":        "max_task_cost_usd: -1\n",
		"task cost cap is not a number": "max_task_cost_usd: five dollars\n",
		// The tree cap has the per-task cap's floor for its reason (task 116).
		"negative tree cost cap":        "max_tree_cost_usd: -0.5\n",
		"tree cost cap is not a number": "max_tree_cost_usd: a lot\n",
		// Zero would re-admit a quota-held task on the very next tick, which
		// is the respawn loop the hold exists to stop (task 003).
		"zero recheck interval":     "usage_limit_recheck_interval: 0s\n",
		"negative recheck interval": "usage_limit_recheck_interval: -1m\n",
		// A mode nobody implements must not be read as `always`: the operator
		// asked for something and would otherwise get the opposite.
		"unknown usage limit mode":        "usage_limit_auto_continue: sometimes\n",
		"usage limit mode as a yaml bool": "usage_limit_auto_continue: true\n",
		"not yaml":                        "{{{\n",
		"wrong type for integer":          "max_parallel_tasks: many\n",
		"unknown grouping level":          "tui:\n  board:\n    group_by: [project, agent]\n",
		"repeated grouping level":         "tui:\n  board:\n    group_by: [project, project]\n",
		"grouping is not a list":          "tui:\n  board:\n    group_by: project\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, content)); err == nil {
				t.Errorf("Load accepted invalid config %q", content)
			}
		})
	}
}

func TestEnsureDefaultFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cfg") // exercise dir creation too
	created, err := EnsureDefaultFile(dir)
	if err != nil {
		t.Fatalf("EnsureDefaultFile: %v", err)
	}
	if !created {
		t.Error("created = false on first call, want true")
	}

	// The generated file must parse strictly and equal the built-in defaults.
	cfg, err := Load(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("Load(generated default): %v", err)
	}
	if !reflect.DeepEqual(cfg, Default()) {
		t.Errorf("generated file loads to %+v, want defaults %+v", cfg, Default())
	}

	// A second call must not touch the existing file.
	custom := "max_parallel_tasks: 42\n"
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	created, err = EnsureDefaultFile(dir)
	if err != nil {
		t.Fatalf("EnsureDefaultFile (second): %v", err)
	}
	if created {
		t.Error("created = true on second call, want false")
	}
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != custom {
		t.Error("EnsureDefaultFile overwrote an existing config file")
	}
}

// The release check is an opt-out with two independent switches, and each
// must work on its own: `check: false` keeps a poll interval a user may want
// back, and `poll_interval: 0` keeps the check legible while stopping it
// (task 055).
func TestUpdateCheckSwitches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		yaml  string
		polls bool
	}{
		{"default", "listen: 127.0.0.1:7777\n", true},
		{"check false", "listen: 127.0.0.1:7777\nupdate:\n  check: false\n", false},
		{"interval zero", "listen: 127.0.0.1:7777\nupdate:\n  poll_interval: 0\n", false},
		{"both", "listen: 127.0.0.1:7777\nupdate:\n  check: false\n  poll_interval: 0\n", false},
		{"explicit interval", "listen: 127.0.0.1:7777\nupdate:\n  poll_interval: 1h\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, tc.yaml)
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.Update.Polls(); got != tc.polls {
				t.Errorf("Update.Polls() = %v, want %v (%+v)", got, tc.polls, cfg.Update)
			}
		})
	}
}

// A negative interval is a typo that would otherwise round to "do not poll"
// and look like it worked, so it refuses the file.
func TestUpdateNegativePollIntervalRefused(t *testing.T) {
	path := writeConfig(t, "listen: 127.0.0.1:7777\nupdate:\n  poll_interval: -1h\n")
	if _, err := Load(path); err == nil {
		t.Fatal("a negative update.poll_interval loaded")
	}
}

// GitHub's interval had no clause of its own until task 142.7, so a negative
// one loaded and read as "do not poll" — the typo update.poll_interval's
// clause exists to catch.
func TestGitHubNegativePollIntervalRefused(t *testing.T) {
	path := writeConfig(t, "listen: 127.0.0.1:7777\ngithub:\n  poll_interval: -1m\n")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "github.poll_interval") {
		t.Fatalf("a negative github.poll_interval: err = %v, want one naming the key", err)
	}
}

// The Jira block mirrors GitHub's two switches (task 142.7): enabled and a
// zero interval each stop the pass on their own.
func TestJiraSwitches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		yaml  string
		polls bool
	}{
		{"default", "listen: 127.0.0.1:7777\n", true},
		{"enabled false", "listen: 127.0.0.1:7777\njira:\n  enabled: false\n", false},
		{"interval zero", "listen: 127.0.0.1:7777\njira:\n  poll_interval: 0\n", false},
		{"explicit interval", "listen: 127.0.0.1:7777\njira:\n  poll_interval: 1h\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfig(t, tc.yaml))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.Jira.Polls(); got != tc.polls {
				t.Errorf("Jira.Polls() = %v, want %v (%+v)", got, tc.polls, cfg.Jira)
			}
		})
	}
}

// user_env and token_env hold variable names, never values (task 142
// decision 4): anything that is not a portable name — a pasted e-mail or
// token included — refuses the file, and a negative interval does too.
func TestJiraValidation(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, key string
	}{
		{"negative interval", "jira:\n  poll_interval: -5m\n", "jira.poll_interval"},
		{"empty user_env", "jira:\n  user_env: \"\"\n", "jira.user_env"},
		{"pasted e-mail", "jira:\n  user_env: me@example.com\n", "jira.user_env"},
		{"leading digit", "jira:\n  token_env: 1TOKEN\n", "jira.token_env"},
		{"pasted token", "jira:\n  token_env: ATATT3x-abc=\n", "jira.token_env"},
		{"empty token_env", "jira:\n  token_env: \"\"\n", "jira.token_env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, "listen: 127.0.0.1:7777\n"+tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("err = %v, want one naming %s", err, tc.key)
			}
		})
	}
	cfg, err := Load(writeConfig(t, "listen: 127.0.0.1:7777\njira:\n  user_env: _MY_JIRA_USER2\n  token_env: work_jira_token\n"))
	if err != nil {
		t.Fatalf("valid names refused: %v", err)
	}
	if cfg.Jira.UserEnv != "_MY_JIRA_USER2" || cfg.Jira.TokenEnv != "work_jira_token" {
		t.Errorf("Jira = %+v", cfg.Jira)
	}
}

// Scheduled backups are off until somebody sets an interval (task 115
// decision 1): every archive carries every transcript, so a default that took
// them would quietly spend disk on every existing install.
func TestBackupDefaultsOff(t *testing.T) {
	cfg, err := Load(writeConfig(t, "listen: 127.0.0.1:7777\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Backup.Interval != 0 || cfg.Backup.Enabled() {
		t.Errorf("backup.interval = %s (enabled %v), want 0 and off", cfg.Backup.Interval, cfg.Backup.Enabled())
	}
	if cfg.Backup.Keep != DefaultBackupKeep || DefaultBackupKeep != 7 {
		t.Errorf("backup.keep = %d, want 7", cfg.Backup.Keep)
	}
	if cfg.Backup.Dir != "" {
		t.Errorf("backup.dir = %q, want empty", cfg.Backup.Dir)
	}
	// Naming only the interval keeps the other two defaults: the one key is
	// the whole switch.
	cfg, err = Load(writeConfig(t, "backup:\n  interval: 24h\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Backup.Enabled() || cfg.Backup.Keep != DefaultBackupKeep || cfg.Backup.Dir != "" {
		t.Errorf("interval alone = %+v, want enabled with keep 7 and dir \"\"", cfg.Backup)
	}
}

// The interval is 0 or at least an hour; keep and the interval are never
// negative; the directory is absolute or empty (task 115 decision 2).
func TestBackupValidation(t *testing.T) {
	abs := t.TempDir()
	for _, tc := range []struct {
		name string
		yaml string
		ok   bool
	}{
		{"interval zero is off", "backup:\n  interval: 0s\n", true},
		{"one hour is the floor", "backup:\n  interval: 1h\n", true},
		{"a day", "backup:\n  interval: 24h\n", true},
		{"keep zero keeps everything", "backup:\n  interval: 24h\n  keep: 0\n", true},
		{"an absolute dir", "backup:\n  interval: 24h\n  dir: " + RenderString(abs) + "\n", true},
		{"negative interval", "backup:\n  interval: -1h\n", false},
		// Every run holds the store's only connection for a VACUUM INTO;
		// below an hour that is load, not a backup.
		{"interval under an hour", "backup:\n  interval: 30m\n", false},
		{"interval just under an hour", "backup:\n  interval: 59m59s\n", false},
		{"negative keep", "backup:\n  keep: -1\n", false},
		// Relative to the daemon's working directory, which nobody chose.
		{"relative dir", "backup:\n  dir: backups\n", false},
		{"dot-relative dir", "backup:\n  dir: ./backups\n", false},
		{"unknown key", "backup:\n  keep_days: 7\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tc.yaml))
			if tc.ok && err != nil {
				t.Errorf("Load refused %q: %v", tc.yaml, err)
			}
			if !tc.ok && err == nil {
				t.Errorf("Load accepted %q", tc.yaml)
			}
		})
	}
}

// `backup.dir: ""` is {data_dir}/backups; anything else is itself.
func TestBackupResolveDir(t *testing.T) {
	data := t.TempDir()
	if got, want := (Backup{}).ResolveDir(data), filepath.Join(data, "backups"); got != want {
		t.Errorf("empty dir resolves to %q, want %q", got, want)
	}
	elsewhere := filepath.Join(t.TempDir(), "offsite")
	if got := (Backup{Dir: elsewhere}).ResolveDir(data); got != elsewhere {
		t.Errorf("absolute dir resolves to %q, want itself (%q)", got, elsewhere)
	}
}

// TestTUIDefaultProject is task 132.3's key: unset by default, a name taken
// as written, and syntax-only refusals — empty, or past the project-name
// bound. Whether the name is registered is the TUI's question, not config's.
func TestTUIDefaultProject(t *testing.T) {
	cfg, err := Load(writeConfig(t, "log_level: info\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TUI.DefaultProject != nil {
		t.Errorf("default tui.default_project = %q, want unset", *cfg.TUI.DefaultProject)
	}
	cfg, err = Load(writeConfig(t, "tui:\n  default_project: \"3\"\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TUI.DefaultProject == nil || *cfg.TUI.DefaultProject != "3" {
		t.Errorf("tui.default_project = %v, want 3", cfg.TUI.DefaultProject)
	}
	for _, bad := range []string{`""`, strings.Repeat("n", MaxProjectNameBytes+1)} {
		_, err := Load(writeConfig(t, "tui:\n  default_project: "+bad+"\n"))
		if err == nil || !strings.Contains(err.Error(), "tui.default_project") {
			t.Errorf("Load accepted tui.default_project %.10q…: %v", bad, err)
		}
	}
	if _, err := Load(writeConfig(t, "tui:\n  default_project: "+strings.Repeat("n", MaxProjectNameBytes)+"\n")); err != nil {
		t.Errorf("a name at the bound was refused: %v", err)
	}
}

func TestTUIIcons(t *testing.T) {
	if got := Default().TUI.Icons; got != "unicode" {
		t.Errorf("default tui.icons = %q, want unicode", got)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("tui:\n  icons: nerd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TUI.Icons != "nerd" {
		t.Errorf("tui.icons = %q, want nerd", cfg.TUI.Icons)
	}
	if err := os.WriteFile(path, []byte("tui:\n  icons: emoji\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(path)
	if err == nil {
		t.Fatal("Load accepted tui.icons: emoji")
	}
	for _, want := range []string{"tui.icons", `"emoji"`, "unicode, nerd"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not say %q", err, want)
		}
	}
}

// TestStepLimits: a step's fallback limits are unlimited until the file sets
// one, and the one it sets leaves the others alone (task 177).
func TestStepLimits(t *testing.T) {
	unlimited := Defaults{
		AgentTimeout: Unlimited, CommandTimeout: Unlimited, InputTimeout: Unlimited, BackgroundWait: Unlimited,
	}
	if got := Default().Defaults; got != unlimited {
		t.Errorf("defaults = %+v, want every limit unlimited", got)
	}
	cfg, err := Load(writeConfig(t, "defaults:\n  command_timeout: 15m\n  input_timeout: unlimited\n  background_wait: 0s\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Defaults{AgentTimeout: Unlimited, CommandTimeout: Limit(15 * time.Minute), InputTimeout: Unlimited}
	if cfg.Defaults != want {
		t.Errorf("defaults = %+v, want %+v", cfg.Defaults, want)
	}
}
