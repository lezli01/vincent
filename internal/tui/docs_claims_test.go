package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/lezli01/vincent/internal/keymap"
)

// guideKeyContexts are the board and task-workspace surfaces whose keys
// docs/guides/tui.md tabulates (issue #592), and the issue screens'. Task actions are held too: the
// workspace's action bar is one of the guide's tables.
var guideKeyContexts = map[bindingContext]bool{
	ctxTasks:           true,
	ctxTaskOverview:    true,
	ctxTimeline:        true,
	ctxTaskDetails:     true,
	ctxOutput:          true,
	ctxDiff:            true,
	ctxTaskWorkflow:    true,
	ctxTaskStepDetails: true,
	ctxTaskPull:        true,
	// The project picker's keys are tabulated under the board, whose
	// header segment opens it (task 132.4).
	ctxProjectPicker: true,
	// The issues list and the issue detail (task 134.8): their tables sit
	// under the takeover screens' "### Issues".
	ctxIssues: true,
	ctxIssue:  true,
}

// guideFixedSurfaces are the keymap.FixedKeys surfaces whose keys the same
// tables may name: an unregistered alias or a multi-key set is a real key even
// though no registry row carries it.
var guideFixedSurfaces = map[keymap.Surface]bool{
	"task table":        true,
	"task overview":     true,
	"timeline":          true,
	"task details":      true,
	"output":            true,
	"diff":              true,
	"task workflow":     true,
	"task step details": true,
	"task pull request": true,
	"task workspace":    true,
	"lists and panes":   true,
	"global":            true,
	"project picker":    true,
	"issues":            true,
	"issue":             true,
}

// TestGuideKeyTablesMatchRegistry holds the TUI guide's board and workspace
// key tables to the binding registry in both directions (issue #592). The
// redesign under #589 renames tabs and moves keys; without this, the guide
// keeps promising a key after the registry has moved it, which is how it came
// to say "five tabs … 1–5" while the workspace had seven.
//
// It matches on keys, not labels: the guide's "Does" column is prose written
// for readers and deliberately not the registry's label.
func TestGuideKeyTablesMatchRegistry(t *testing.T) {
	guide := guideKeyTables(t)

	var rows []binding
	for _, b := range registry() {
		if b.key == "" {
			continue
		}
		if b.scope == scopeTaskAction || b.scope == scopePanel && guideKeyContexts[b.context] {
			rows = append(rows, b)
		}
	}
	if len(rows) == 0 {
		t.Fatal("no registry row in the board or workspace contexts; the scope is stale")
	}

	t.Run("every registry row is in the guide", func(t *testing.T) {
		for _, b := range rows {
			for _, k := range splitRegistryKey(b.key) {
				if _, ok := guide[k]; !ok {
					t.Errorf("%s: key %q (%q) is in no key table of docs/guides/tui.md's board or task sections",
						contextName(b), k, b.label)
				}
			}
		}
	})

	t.Run("every guide key is in the registry", func(t *testing.T) {
		known := map[string]bool{}
		for _, b := range rows {
			for _, k := range splitRegistryKey(b.key) {
				known[k] = true
			}
			for _, k := range labelAliases(b.label) {
				known[k] = true
			}
		}
		for _, f := range keymap.FixedKeys() {
			if guideFixedSurfaces[f.Surface] {
				known[normalizeKey(f.Key)] = true
			}
		}
		keys := make([]string, 0, len(guide))
		for k := range guide {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !known[k] {
				t.Errorf("docs/guides/tui.md:%d names key %q, which no board or workspace registry row, "+
					"row label or fixed key carries", guide[k], k)
			}
		}
	})
}

// TestGuideOperationsTableMatchesCatalog holds docs/guides/tui.md's "The
// operations" table to keymap.Catalog() — every operation, in catalog order,
// with its default key — and the sentence above it to the three families'
// sizes, so adding an operation fails here until the guide's count moves too
// (task 132.4).
func TestGuideOperationsTableMatchesCatalog(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "guides", "tui.md"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	start := -1
	for i, line := range lines {
		if line == "### The operations" {
			start = i
		}
	}
	if start < 0 {
		t.Fatal("docs/guides/tui.md lost its \"### The operations\" heading")
	}

	var prose strings.Builder
	type row struct{ op, key string }
	var rows []row
	inTable := false
	for _, line := range lines[start+1:] {
		if headingLevel(line) > 0 {
			break
		}
		if !strings.HasPrefix(line, "|") {
			if inTable {
				break
			}
			prose.WriteString(line + " ")
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		first := strings.TrimSpace(cells[1])
		if !inTable {
			inTable = first == "Operation"
			continue
		}
		if strings.Trim(first, "-: ") == "" {
			continue
		}
		// A key that is itself a backtick is spelled as a double-backtick
		// span (`` ` ``), whose inner spaces Markdown drops.
		key := strings.TrimSpace(strings.Trim(strings.TrimSpace(cells[2]), "`"))
		rows = append(rows, row{op: strings.Trim(first, "`"), key: key})
	}

	catalog := keymap.Catalog()
	if len(rows) != len(catalog) {
		t.Errorf("the guide's table has %d operations, the catalog %d", len(rows), len(catalog))
	}
	for i := range min(len(rows), len(catalog)) {
		if rows[i].op != string(catalog[i].Op) || rows[i].key != catalog[i].Default {
			t.Errorf("row %d is %s/%s, the catalog's is %s/%s", i+1, rows[i].op, rows[i].key, catalog[i].Op, catalog[i].Default)
		}
	}

	counts := map[keymap.Kind]int{}
	for _, info := range catalog {
		counts[info.Kind]++
	}
	words := []string{
		"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten",
		"eleven", "twelve", "thirteen", "fourteen", "fifteen", "sixteen", "seventeen", "eighteen", "nineteen", "twenty",
		"twenty-one", "twenty-two", "twenty-three", "twenty-four", "twenty-five",
		"twenty-six", "twenty-seven", "twenty-eight", "twenty-nine", "thirty",
		"thirty-one", "thirty-two", "thirty-three", "thirty-four", "thirty-five", "thirty-six", "thirty-seven", "thirty-eight", "thirty-nine",
		"forty", "forty-one", "forty-two", "forty-three", "forty-four", "forty-five",
		"forty-six", "forty-seven", "forty-eight", "forty-nine", "fifty",
	}
	text := strings.Join(strings.Fields(prose.String()), " ")
	for _, c := range []struct {
		kind   keymap.Kind
		phrase string
	}{
		{keymap.KindTerm, "The first %s are the operations screens share"},
		{keymap.KindAction, "the next %s are the"},
		{keymap.KindGlobal, "the last %s are the global keys"},
	} {
		n := counts[c.kind]
		if n >= len(words) {
			t.Fatalf("%d operations of one kind; extend the number words", n)
		}
		if want := fmt.Sprintf(c.phrase, words[n]); !strings.Contains(text, want) {
			t.Errorf("the guide does not say %q above the operations table:\n%s", want, text)
		}
	}
}

func contextName(b binding) string {
	if b.scope == scopeTaskAction {
		return "task action"
	}
	return string(b.context)
}

// guideKeyTables reads the key tables of the guide's board and task sections —
// from "## The board" up to "## Repairing a blocked task" — and of the
// Workflow tab's subsection, which lives under the takeover screens. It
// returns each normalized key with the first guide line naming it. Only tables
// whose first header cell is "Key" count, which leaves out the clipboard's Row
// table and the verbosity Level table.
func guideKeyTables(t *testing.T) map[string]int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "guides", "tui.md"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")

	keys := map[string]int{}
	// The board span runs across headings of every level; the Workflow tab's
	// subsection ends at the next heading of level four or less, and the
	// issue screens' at the next of level three or less.
	inScope, inWorkflowTab, inIssues, inTable := false, false, false, false
	sawBoard, sawWorkflowTab, sawIssues := false, false, false
	for i, line := range lines {
		if level := headingLevel(line); level > 0 {
			switch {
			case line == "## The board":
				inScope, sawBoard = true, true
			case line == "## Repairing a blocked task":
				inScope = false
			case strings.HasPrefix(line, "#### The same picture for a running task"):
				inScope, inWorkflowTab, sawWorkflowTab = true, true, true
			case inWorkflowTab && level <= 4:
				inScope, inWorkflowTab = false, false
			case line == "### Issues":
				inScope, inIssues, sawIssues = true, true, true
			case inIssues && level <= 3:
				inScope, inIssues = false, false
			}
			inTable = false
			continue
		}
		if !strings.HasPrefix(line, "|") {
			inTable = false
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 3 {
			continue
		}
		first := strings.TrimSpace(cells[1])
		if !inTable {
			inTable = inScope && first == "Key"
			continue
		}
		if strings.Trim(first, "-: ") == "" {
			continue
		}
		for _, k := range guideCellKeys(first) {
			if _, ok := keys[k]; !ok {
				keys[k] = i + 1
			}
		}
	}
	if !sawBoard || !sawWorkflowTab || !sawIssues {
		t.Fatalf("docs/guides/tui.md lost a heading this test scopes by (board %v, Workflow tab %v, Issues %v)",
			sawBoard, sawWorkflowTab, sawIssues)
	}
	if len(keys) == 0 {
		t.Fatal("no key table found in docs/guides/tui.md's board and task sections")
	}
	return keys
}

func headingLevel(line string) int {
	n := 0
	for n < len(line) && line[n] == '#' {
		n++
	}
	if n == 0 || n >= len(line) || line[n] != ' ' {
		return 0
	}
	return n
}

var (
	backticked = regexp.MustCompile("`([^`]+)`")
	digitRange = regexp.MustCompile("`(\\d)`\\s*[–-]\\s*`(\\d)`")
)

// guideCellKeys is the keys a table row's first cell names: every backticked
// span, with a `1`–`5` range expanded, `hjkl` split into its four keys, and
// "`shift` + arrows" read as the four shift+arrow presses.
func guideCellKeys(cell string) []string {
	var out []string
	if m := digitRange.FindStringSubmatch(cell); m != nil {
		for d := m[1][0]; d <= m[2][0]; d++ {
			out = append(out, string(d))
		}
		cell = digitRange.ReplaceAllString(cell, "")
	}
	if strings.Contains(cell, "`shift` + arrows") {
		for _, a := range []string{"up", "down", "left", "right"} {
			out = append(out, "shift+"+a)
		}
		cell = strings.ReplaceAll(cell, "`shift` + arrows", "")
	}
	for _, m := range backticked.FindAllStringSubmatch(cell, -1) {
		if m[1] == "hjkl" {
			out = append(out, "h", "j", "k", "l")
			continue
		}
		out = append(out, normalizeKey(m[1]))
	}
	return out
}

// normalizeKey spells a key the way the registry does: the guide's arrow
// glyphs are the registry's names, and pgdn is pgdown, behind any modifier.
func normalizeKey(k string) string {
	if i := strings.LastIndex(k, "+"); i > 0 && i < len(k)-1 {
		return k[:i+1] + normalizeKey(k[i+1:])
	}
	switch k {
	case "↑":
		return "up"
	case "↓":
		return "down"
	case "←":
		return "left"
	case "→":
		return "right"
	case "pgdn":
		return "pgdown"
	}
	return k
}

// splitRegistryKey reads a registry key naming more than one press, such as
// an O/C pair, as its parts.
func splitRegistryKey(k string) []string {
	if k == "/" || !strings.Contains(k, "/") {
		return []string{normalizeKey(k)}
	}
	var out []string
	for _, p := range strings.Split(k, "/") {
		if p != "" {
			out = append(out, normalizeKey(p))
		}
	}
	return out
}

var namedKeys = map[string]bool{
	"tab": true, "enter": true, "space": true, "esc": true, "pgup": true, "pgdn": true, "pgdown": true,
}

// labelAliases is the keys a registry label names as aliases of its own:
// "shift+tab goes back", "[ goes back", "1–4 jump directly", "f/G",
// "←/→ or h/l", "or hjkl", "enter and →/← too", "ctrl+s posts".
func labelAliases(label string) []string {
	fields := strings.Fields(label)
	var out []string
	for i, f := range fields {
		f = strings.Trim(f, "(),;:")
		if f == "" {
			continue
		}
		switch {
		case f == "hjkl":
			out = append(out, "h", "j", "k", "l")
		case len([]rune(f)) == 3 && strings.ContainsRune(f, '–'):
			r := []rune(f)
			for d := r[0]; d <= r[2]; d++ {
				out = append(out, string(d))
			}
		case strings.Contains(f, "/") && f != "/":
			// "shift+↑/↓/←/→": the first press's modifier holds for the rest.
			mod := ""
			for _, p := range strings.Split(f, "/") {
				if p == "" {
					continue
				}
				if i := strings.LastIndex(p, "+"); i > 0 {
					mod = p[:i+1]
				} else {
					p = mod + p
				}
				out = append(out, normalizeKey(p))
			}
		case strings.Contains(f, "+") || namedKeys[f]:
			out = append(out, normalizeKey(f))
		case i+1 < len(fields) && fields[i+1] == "goes":
			out = append(out, normalizeKey(f))
		}
	}
	return out
}

var (
	pngReference = regexp.MustCompile(`tui-[a-z0-9-]+\.png`)
	shotTarget   = regexp.MustCompile(`Screenshot "[^\n]*?(tui-[a-z0-9-]+\.png)"`)
	tapeCall     = regexp.MustCompile(`(?m)^\s*tape (tui-[a-z0-9-]+) `)
)

// TestScreenshotReferencesMatchTapes holds the docs' TUI screenshots to
// scripts/screenshots.sh, the only thing allowed to produce them (issue
// #592): every referenced PNG exists and some tape's Screenshot writes it,
// every Screenshot is referenced somewhere, and every tape writes the PNG
// named after it, which is the file tape() itself fails without. A tape may
// write more than one (tui-chat-skills also takes tui-chat-skills-inline).
func TestScreenshotReferencesMatchTapes(t *testing.T) {
	root := filepath.Join("..", "..")

	referenced := map[string]string{}
	note := func(path string) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, path)
		for _, png := range pngReference.FindAllString(string(raw), -1) {
			if _, ok := referenced[png]; !ok {
				referenced[png] = filepath.ToSlash(rel)
			}
		}
	}
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".md") {
			note(path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	note(filepath.Join(root, "README.md"))
	data, err := filepath.Glob(filepath.Join(root, "_data", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range data {
		note(path)
	}

	raw, err := os.ReadFile(filepath.Join(root, "scripts", "screenshots.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(string(raw), "\r\n", "\n")
	shots := map[string]bool{}
	for _, m := range shotTarget.FindAllStringSubmatch(script, -1) {
		shots[m[1]] = true
	}
	if len(referenced) == 0 || len(shots) == 0 {
		t.Fatalf("found %d referenced screenshots and %d Screenshot lines; the patterns are stale",
			len(referenced), len(shots))
	}

	for _, png := range sortedKeys(referenced) {
		if _, err := os.Stat(filepath.Join(root, "docs", "assets", png)); err != nil {
			t.Errorf("%s references docs/assets/%s, which does not exist", referenced[png], png)
		}
		if !shots[png] {
			t.Errorf("%s references %s, which no Screenshot in scripts/screenshots.sh writes", referenced[png], png)
		}
	}
	for _, png := range sortedKeys(shots) {
		if _, ok := referenced[png]; !ok {
			t.Errorf("scripts/screenshots.sh captures %s, which nothing under docs/, README.md or _data/ references", png)
		}
	}

	calls := tapeCall.FindAllStringSubmatchIndex(script, -1)
	if len(calls) == 0 {
		t.Fatal("no tape call found in scripts/screenshots.sh; the pattern is stale")
	}
	for i, c := range calls {
		name := script[c[2]:c[3]]
		end := len(script)
		if i+1 < len(calls) {
			end = calls[i+1][0]
		}
		wrote := false
		for _, m := range shotTarget.FindAllStringSubmatch(script[c[0]:end], -1) {
			if m[1] == name+".png" {
				wrote = true
			}
		}
		if !wrote {
			t.Errorf("tape %s never takes a Screenshot of %s.png, which tape() requires", name, name)
		}
	}
}

// TestIssuesTapeShowsTheDoneLane holds the tui-issues tape to the screen its
// alt text describes, an issue closed as not planned among the rows (review
// F3 on #769). `s` on the issues board toggles the `done` column, hidden
// by default (task 150 decision 10 as amended), so it takes an odd number of
// presses to show it.
func TestIssuesTapeShowsTheDoneLane(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "screenshots.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(string(raw), "\r\n", "\n")
	start := strings.Index(script, "\n  tape tui-issues ")
	if start < 0 {
		t.Fatal("no tui-issues tape in scripts/screenshots.sh; the pattern is stale")
	}
	body := script[start+1:]
	if eol := strings.IndexByte(body, '\n'); eol >= 0 {
		if next := tapeCall.FindStringIndex(body[eol:]); next != nil {
			body = body[:eol+next[0]]
		}
	}
	before, _, ok := strings.Cut(body, `/tui-issues.png"`)
	if !ok {
		t.Fatal("the tui-issues tape takes no Screenshot of tui-issues.png")
	}
	if presses := strings.Count(before, "\nType \"s\"\n"); presses%2 == 0 {
		t.Errorf("the tui-issues tape presses s %d times before its Screenshot; `s` toggles the done column, so an even count photographs it hidden", presses)
	}
}

// TestBoardTapesSwitchToTasksFirst holds scripts/screenshots.sh to the
// landing (#789): the TUI opens on the issues list, so a tape whose first
// key is not one that works from anywhere — the palette's `:`, the
// picker's `@` — must press a visible Tab to reach the task board before
// it sends a board key or photographs the board. Only the issue tapes,
// which start where the TUI lands, are exempt.
func TestBoardTapesSwitchToTasksFirst(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "screenshots.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(string(raw), "\r\n", "\n")
	onLanding := map[string]bool{
		"tui-issues": true, "tui-issue": true, "tui-issue-form": true,
		"tui-handoff-form": true, "tui-issue-handoff": true, "tui-issue-work": true,
		"tui-issue-jira": true,
	}
	calls := tapeCall.FindAllStringSubmatchIndex(script, -1)
	if len(calls) == 0 {
		t.Fatal("no tape call found in scripts/screenshots.sh; the pattern is stale")
	}
	for _, c := range calls {
		name := script[c[2]:c[3]]
		body := script[c[1]:]
		_, body, _ = strings.Cut(body, "\n")
		first := ""
		for line := range strings.SplitSeq(body, "\n") {
			if line == "" || strings.HasPrefix(line, "Sleep ") || strings.HasPrefix(line, "#") {
				continue
			}
			first = line
			break
		}
		switch {
		case first == "Tab", first == `Type ":"`, first == `Type "@"`:
		case onLanding[name]:
		default:
			t.Errorf("tape %s starts with %q on the issues list it lands on; press a visible Tab to reach the board first", name, first)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestQuickstartStartupOrderMatchesChain holds the quickstart's one-sentence
// startup order to resolveStartupProject's chain (review F2 on #742): it once
// went from the working directory straight to the last-used project, so a
// reader with tui.default_project set was promised the wrong board. --project
// is left out on purpose — the sentence describes a plain `vincent`.
func TestQuickstartStartupOrderMatchesChain(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "getting-started", "quickstart.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(raw)), " ")
	start := strings.Index(text, "the one you ran it in")
	if start < 0 {
		t.Fatal("quickstart no longer says which project the board opens on; update this test with it")
	}
	sentence := text[start:]
	if end := strings.Index(sentence, ";"); end >= 0 {
		sentence = sentence[:end]
	}
	// One phrase per rule after --project, in the chain's order.
	rules := []string{"ran it in", "`" + whyConfig + "`", "used last", "first by name"}
	at := 0
	for _, r := range rules {
		i := strings.Index(sentence[at:], r)
		if i < 0 {
			t.Fatalf("quickstart's startup order %q does not name %q after the rules before it", sentence, r)
		}
		at += i + len(r)
	}
}

// TestIssueGuideNamesTheFormsWorktreeRows holds docs/guides/issues.md to the
// new-task form's issue rows (review F1 on #773): the guide was written
// before 134.16 gave the form a worktree choice and went on saying a task
// started in the TUI is always a main task.
func TestIssueGuideNamesTheFormsWorktreeRows(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "guides", "issues.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(raw)), " ")
	for _, row := range []ntRow{ntWorktree, ntMergeBack} {
		if want := "**" + ntLabels[row] + "** row"; !strings.Contains(text, want) {
			t.Errorf("the issue guide does not describe the new-task form's %q", want)
		}
	}
	if strings.Contains(text, "In the TUI, a task started from an issue is a main task") {
		t.Error("the issue guide still says the TUI cannot start a side task")
	}
}

// TestGuideIssueSyncProseIsProviderNeutral holds docs/guides/tui.md's
// paragraph on the issues list's R and S to the row it explains (review F1 of
// 787's train): S became the request to the project's issue source, GitHub or
// Jira alike, and the key table said so while the prose under it went on
// calling S "the request to GitHub".
func TestGuideIssueSyncProseIsProviderNeutral(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "guides", "tui.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(raw)), " ")
	start := strings.Index(text, "`R` only re-reads what vincent already holds.")
	if start < 0 {
		t.Fatal("the TUI guide no longer explains the issues list's R and S; update this test with it")
	}
	paragraph := text[start:]
	if end := strings.Index(paragraph, "`enter` opens the **issue detail**"); end >= 0 {
		paragraph = paragraph[:end]
	}
	if !strings.Contains(paragraph, "GitHub or Jira") {
		t.Errorf("the guide's R/S paragraph does not say S asks either issue source: %q", paragraph)
	}
	for _, stale := range []string{"never asks GitHub", "request to GitHub", "GitHub no longer lists"} {
		if strings.Contains(paragraph, stale) {
			t.Errorf("the guide's R/S paragraph still says %q", stale)
		}
	}
}

// TestConfigReferenceNamesEveryOperation holds docs/reference/configuration.md's
// tui.keys operation table — "the ones a reader names, and nothing else" — to
// keymap.Catalog(): every operation config validates against must be named
// there, so a new operation fails here until the reference moves (review F3).
func TestConfigReferenceNamesEveryOperation(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	inTable := false
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if !inTable {
			inTable = strings.HasPrefix(line, "| Kind | Operation ids |")
			continue
		}
		if !strings.HasPrefix(line, "|") {
			break
		}
		for _, m := range regexp.MustCompile("`([a-z0-9_]+)`").FindAllStringSubmatch(line, -1) {
			named[m[1]] = true
		}
	}
	if len(named) == 0 {
		t.Fatal("docs/reference/configuration.md lost its \"| Kind | Operation ids |\" table")
	}
	for _, info := range keymap.Catalog() {
		if !named[string(info.Op)] {
			t.Errorf("docs/reference/configuration.md's operation table does not name %q", info.Op)
		}
	}
}
