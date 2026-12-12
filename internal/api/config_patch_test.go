package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/config"
)

// PATCH /v1/config (task 060). The invariants asserted here are the ones the
// endpoint's usefulness rests on: nothing is written when the patch does not
// hold, comments survive when it does, and a GET immediately after a 200 sees
// the new value with no sleep.

// configHarness is a server whose config dir is a real directory holding the
// shipped template, wired to an applier that behaves like the daemon's.
type configHarness struct {
	ts   *httptest.Server
	path string
	cur  atomic.Pointer[config.Config]
	// applied counts synchronous applies, so a test can tell "the daemon put
	// it into force" apart from "the file happens to say so".
	applied atomic.Int64
}

func newConfigHarness(t *testing.T) *configHarness {
	t.Helper()
	dir := t.TempDir()
	if _, err := config.EnsureDefaultFile(dir); err != nil {
		t.Fatalf("seed config.yaml: %v", err)
	}
	h := &configHarness{path: filepath.Join(dir, config.FileName)}
	initial := config.Default()
	h.cur.Store(&initial)
	s := New(Deps{
		Token:       testToken,
		Config:      func() config.Config { return *h.cur.Load() },
		StartedAt:   time.Now().Add(-time.Minute),
		ListenAddr:  "127.0.0.1:12345",
		Dirs:        config.Dirs{Config: dir},
		RequestStop: func() {},
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		ApplyConfig: func(next config.Config) {
			// The daemon pins listen across a reload; so does this.
			next.Listen = h.cur.Load().Listen
			h.cur.Store(&next)
			h.applied.Add(1)
		},
	})
	h.ts = httptest.NewServer(s.Handler())
	t.Cleanup(h.ts.Close)
	return h
}

func (h *configHarness) patch(t *testing.T, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPatch, h.ts.URL+"/v1/config", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	out, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, out
}

func (h *configHarness) bytes(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(h.path)
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	return b
}

// The read-after-write decision 5 exists for: a GET issued the instant a 200
// lands must see the new value, with no retry loop and no sleep.
func TestConfigPatchAppliesBeforeItAnswers(t *testing.T) {
	h := newConfigHarness(t)
	resp, body := h.patch(t, `{"max_parallel_tasks":9,"log_level":"debug"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	var answered configResponse
	if err := json.Unmarshal(body, &answered); err != nil {
		t.Fatalf("parse patch response: %v", err)
	}
	if answered.MaxParallelTasks != 9 || answered.LogLevel != "debug" {
		t.Errorf("the patch response does not carry the new values: %+v", answered)
	}
	if h.applied.Load() == 0 {
		t.Error("the daemon's applier was never called; the change is on disk and not in force")
	}
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	var got configResponse
	if err := json.Unmarshal(getBody, &got); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if got.MaxParallelTasks != 9 || got.LogLevel != "debug" {
		t.Errorf("GET right after the 200 still reads the old config: %+v", got)
	}
}

// The file is documentation as much as it is settings, so an edit that
// flattens it is a regression even when the values are right.
func TestConfigPatchKeepsCommentsAndUncommentsInPlace(t *testing.T) {
	h := newConfigHarness(t)
	before := h.bytes(t)
	resp, body := h.patch(t, `{"notify":{"on":["blocked"],"command":["/bin/echo","hi"]}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	after := string(h.bytes(t))
	if n := strings.Count(after, "\nnotify:"); n != 1 {
		t.Errorf("notify: appears %d times, want 1:\n%s", n, after)
	}
	if !strings.Contains(after, "WARNING: this is arbitrary code the daemon runs as you") {
		t.Error("the notify block's documentation was flattened")
	}
	// Every comment the file had, it still has.
	for _, line := range strings.Split(string(before), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "#") || strings.Contains(trimmed, "notify") ||
			strings.Contains(trimmed, "on:") || strings.Contains(trimmed, "command:") {
			continue
		}
		if !strings.Contains(after, trimmed) {
			t.Errorf("a comment was lost: %q", trimmed)
		}
	}
}

// notify.chat_on (task 165) is reachable the way notify.on is: a patch writes
// it into the commented block, applies it, and GET serves it — and an unset
// chat_on is served as [] rather than null, as on is.
func TestConfigPatchNotifyChatOn(t *testing.T) {
	h := newConfigHarness(t)
	_, initial := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	var before map[string]any
	if err := json.Unmarshal(initial, &before); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if got, ok := before["notify"].(map[string]any)["chat_on"].([]any); !ok || len(got) != 0 {
		t.Errorf("unset chat_on served as %#v, want []", before["notify"].(map[string]any)["chat_on"])
	}

	resp, body := h.patch(t, `{"notify":{"chat_on":["awaiting_input","turn_failed"],"command":["/bin/echo","hi"]}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if !strings.Contains(string(h.bytes(t)), "chat_on: [awaiting_input, turn_failed]") {
		t.Errorf("chat_on was not written to config.yaml:\n%s", h.bytes(t))
	}
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	var got configResponse
	if err := json.Unmarshal(getBody, &got); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if want := []string{"awaiting_input", "turn_failed"}; !slices.Equal(got.Notify.ChatOn, want) {
		t.Errorf("GET notify.chat_on = %q, want %q", got.Notify.ChatOn, want)
	}
	if len(got.Notify.On) != 0 {
		t.Errorf("patching chat_on touched notify.on: %q", got.Notify.On)
	}
}

// "An invalid patch writes nothing" is asserted on the bytes, not on a
// reload: a file that was written and then reverted is still a file that was
// written, and a crash between the two would leave the bad one.
func TestConfigPatchRejectionLeavesTheFileByteIdentical(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"a port that is not a port", `{"listen":"127.0.0.1:notaport"}`},
		{"a host that is not loopback", `{"listen":"0.0.0.0:0"}`},
		{"a cap below one", `{"max_parallel_tasks":0}`},
		{"an unknown log level", `{"log_level":"chatty"}`},
		{"a usage limit mode that is not one", `{"usage_limit_auto_continue":"sometimes"}`},
		{"a duration that will not parse", `{"defaults":{"agent_timeout":"soon"}}`},
		{"a branch template that does not compile", `{"branch_template":"vincent/{{.ID"}`},
		{"a notify state that is not one", `{"notify":{"on":["exploded"]}}`},
		{"a chat notify state that is not one", `{"notify":{"chat_on":["blocked"]}}`},
		{"a chat notify turn_interrupted", `{"notify":{"chat_on":["turn_interrupted"]}}`},
		{"a backup interval under an hour", `{"backup":{"interval":"30m"}}`},
		{"a relative backup dir", `{"backup":{"dir":"backups"}}`},
		{"a keymap giving quit's key to refresh", `{"tui":{"keys":{"refresh":"q"}}}`},
		{"a keymap rebinding a fixed key", `{"tui":{"keys":{"group":"G"}}}`},
		{"a negative tree cost cap", `{"max_tree_cost_usd":-1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newConfigHarness(t)
			before := h.bytes(t)
			resp, body := h.patch(t, tc.body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", resp.StatusCode, body)
			}
			var env errorBody
			if err := json.Unmarshal(body, &env); err != nil || env.Error.Code != CodeValidationFailed {
				t.Errorf("want the snake_case validation envelope, got %s", body)
			}
			if !bytes.Equal(before, h.bytes(t)) {
				t.Error("a rejected patch changed config.yaml")
			}
			if h.applied.Load() != 0 {
				t.Error("a rejected patch was applied")
			}
		})
	}
}

// Two patches that interleave would produce a file holding neither. The mutex
// is what stops it; this is what would notice if it were removed.
func TestConfigPatchesSerialize(t *testing.T) {
	h := newConfigHarness(t)
	const n = 12
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := `{"max_parallel_tasks":` + itoaForTest(i+1) + `}`
			if i%2 == 1 {
				body = `{"transcript_retention_days":` + itoaForTest(i+1) + `}`
			}
			resp, out := h.patch(t, body)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status = %d (body %s)", resp.StatusCode, out)
			}
		}()
	}
	wg.Wait()
	if _, err := config.Decode(h.bytes(t)); err != nil {
		t.Fatalf("the file does not parse after concurrent patches: %v\n%s", err, h.bytes(t))
	}
}

// `listen` is written and does not take effect until a restart. The response
// has to say what is in force, not what was asked for, or a client will show
// an address nothing is bound to.
func TestConfigPatchReportsListenAsPendingUntilRestart(t *testing.T) {
	h := newConfigHarness(t)
	resp, body := h.patch(t, `{"listen":"127.0.0.1:9999"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	var got configResponse
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got.Listen != config.Default().Listen {
		t.Errorf("listen = %q, want the address still in force (%q)", got.Listen, config.Default().Listen)
	}
	if !strings.Contains(string(h.bytes(t)), "listen: 127.0.0.1:9999") {
		t.Error("listen was not written to config.yaml")
	}
}

// An empty patch is the configuration unchanged, not an error and not a write.
func TestConfigPatchWithNoKeysWritesNothing(t *testing.T) {
	h := newConfigHarness(t)
	before := h.bytes(t)
	resp, body := h.patch(t, `{}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if !bytes.Equal(before, h.bytes(t)) {
		t.Error("an empty patch rewrote the file")
	}
}

// The drift this task exists because of: GET /v1/config served eleven of the
// twenty-odd keys config.Config carries, so nine of them were invisible from
// every client. This fails when a field is added to config.Config and not to
// the wire shape.
func TestConfigResponseCoversEveryConfigField(t *testing.T) {
	served := map[string]bool{}
	for _, f := range reflect.VisibleFields(reflect.TypeOf(configResponse{})) {
		if tag := f.Tag.Get("json"); tag != "" {
			served[strings.Split(tag, ",")[0]] = true
		}
	}
	var missing []string
	for _, f := range reflect.VisibleFields(reflect.TypeOf(config.Config{})) {
		tag := f.Tag.Get("yaml")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if !served[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("config.Config carries keys GET /v1/config does not serve, so no client can see them: %v\n"+
			"add them to configResponse, configBody and configPatch", missing)
	}
}

// Every key the read serves has to be reachable by the patch, or the endpoint
// shows something no client can change — which is the read-only state this
// task ended.
func TestConfigPatchCoversEveryServedKey(t *testing.T) {
	patchable := map[string]bool{}
	for _, f := range reflect.VisibleFields(reflect.TypeOf(configPatch{})) {
		if tag := f.Tag.Get("json"); tag != "" {
			patchable[strings.Split(tag, ",")[0]] = true
		}
	}
	var missing []string
	for _, f := range reflect.VisibleFields(reflect.TypeOf(configResponse{})) {
		tag := f.Tag.Get("json")
		if tag == "" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if !patchable[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("GET /v1/config serves keys PATCH cannot change: %v", missing)
	}
}

// usage_limit_auto_continue reaches a client only if it is on all three of
// the served DTO, the response builder and the patch apply (task 091). A field
// wired to two of the three still answers a GET and silently discards the
// PATCH, so the round trip is asserted end to end rather than per field.
func TestConfigPatchRoundTripsUsageLimitAutoContinue(t *testing.T) {
	h := newConfigHarness(t)
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	if !strings.Contains(string(getBody), `"usage_limit_auto_continue"`) {
		t.Fatalf("GET /v1/config does not serve the key at all: %s", getBody)
	}
	var served configResponse
	if err := json.Unmarshal(getBody, &served); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if served.UsageLimitAutoContinue != config.UsageLimitAlways {
		t.Errorf("served default = %q, want %q", served.UsageLimitAutoContinue, config.UsageLimitAlways)
	}
	for _, want := range []string{config.UsageLimitReportedOnly, config.UsageLimitNever, config.UsageLimitAlways} {
		resp, body := h.patch(t, `{"usage_limit_auto_continue":"`+want+`"}`)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("patch %q: status = %d, want 200 (body %s)", want, resp.StatusCode, body)
		}
		var answered configResponse
		if err := json.Unmarshal(body, &answered); err != nil {
			t.Fatalf("parse patch response: %v", err)
		}
		if answered.UsageLimitAutoContinue != want {
			t.Errorf("the patch response says %q, want %q", answered.UsageLimitAutoContinue, want)
		}
		if got := h.cur.Load().UsageLimitAutoContinue; got != want {
			t.Errorf("the applied config says %q, want %q", got, want)
		}
		if !strings.Contains(string(h.bytes(t)), "usage_limit_auto_continue: "+want) {
			t.Errorf("config.yaml does not carry %q:\n%s", want, h.bytes(t))
		}
	}
}

// tui.hyperlinks is served, written and put into force (task 111). The TUI
// reads it from nowhere else, so a key the PATCH dropped would be a setting
// the config editor shows and cannot change.
func TestConfigPatchRoundTripsTUIHyperlinks(t *testing.T) {
	h := newConfigHarness(t)
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	if !strings.Contains(string(getBody), `"hyperlinks":false`) {
		t.Fatalf("GET /v1/config does not serve tui.hyperlinks off by default: %s", getBody)
	}
	for _, want := range []bool{true, false} {
		body := `{"tui":{"hyperlinks":false}}`
		if want {
			body = `{"tui":{"hyperlinks":true}}`
		}
		resp, out := h.patch(t, body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("patch %v: status = %d, want 200 (body %s)", want, resp.StatusCode, out)
		}
		var answered configResponse
		if err := json.Unmarshal(out, &answered); err != nil {
			t.Fatalf("parse patch response: %v", err)
		}
		if answered.TUI.Hyperlinks != want {
			t.Errorf("the patch response says %v, want %v", answered.TUI.Hyperlinks, want)
		}
		if got := h.cur.Load().TUI.Hyperlinks; got != want {
			t.Errorf("the applied config says %v, want %v", got, want)
		}
		line := "hyperlinks: false"
		if want {
			line = "hyperlinks: true"
		}
		if !strings.Contains(string(h.bytes(t)), line) {
			t.Errorf("config.yaml does not carry %q:\n%s", line, h.bytes(t))
		}
		if h.cur.Load().TUI.Board.GroupBy == nil {
			t.Error("patching tui.hyperlinks lost tui.board.group_by")
		}
	}
}

// tui.output.level is served, written and put into force, and a value outside
// the four levels is refused with the validation envelope (task 129.11).
func TestConfigPatchRoundTripsTUIOutputLevel(t *testing.T) {
	h := newConfigHarness(t)
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	if !strings.Contains(string(getBody), `"output":{"level":"normal"}`) {
		t.Fatalf("GET /v1/config does not serve tui.output.level normal by default: %s", getBody)
	}
	resp, out := h.patch(t, `{"tui":{"output":{"level":"quiet"}}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	var answered configResponse
	if err := json.Unmarshal(out, &answered); err != nil {
		t.Fatalf("parse patch response: %v", err)
	}
	if answered.TUI.Output.Level != "quiet" {
		t.Errorf("the patch response says %q, want quiet", answered.TUI.Output.Level)
	}
	if got := h.cur.Load().TUI.Output.Level; got != "quiet" {
		t.Errorf("the applied config says %q, want quiet", got)
	}
	if !strings.Contains(string(h.bytes(t)), "level: quiet") {
		t.Errorf("config.yaml does not carry the level:\n%s", h.bytes(t))
	}

	before := h.bytes(t)
	resp, out = h.patch(t, `{"tui":{"output":{"level":"loud"}}}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", resp.StatusCode, out)
	}
	var env errorBody
	if err := json.Unmarshal(out, &env); err != nil || env.Error.Code != CodeValidationFailed {
		t.Fatalf("want the snake_case validation envelope, got %s", out)
	}
	if !strings.Contains(env.Error.Message, "tui.output.level") {
		t.Errorf("message %q does not name the key", env.Error.Message)
	}
	if !bytes.Equal(before, h.bytes(t)) {
		t.Error("a refused level changed config.yaml")
	}
}

// tui.tabs (task 136) is served as an array, round-trips through PATCH in
// order, and a refused value — empty, repeated or unknown — names the key and
// leaves config.yaml byte-identical. The coverage tests walk top-level keys
// only, so the nested key gets its own.
func TestConfigPatchRoundTripsTUITabs(t *testing.T) {
	h := newConfigHarness(t)
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	if !strings.Contains(string(getBody), `"tabs":["issues","tasks","chats"]`) {
		t.Fatalf("GET /v1/config does not serve tui.tabs [issues, tasks, chats] by default: %s", getBody)
	}
	resp, out := h.patch(t, `{"tui":{"tabs":["tasks","chats","issues"]}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	want := []string{"tasks", "chats", "issues"}
	var answered configResponse
	if err := json.Unmarshal(out, &answered); err != nil {
		t.Fatalf("parse patch response: %v", err)
	}
	if !reflect.DeepEqual(answered.TUI.Tabs, want) {
		t.Errorf("the patch response says %v, want %v", answered.TUI.Tabs, want)
	}
	if got := h.cur.Load().TUI.Tabs; !reflect.DeepEqual(got, want) {
		t.Errorf("the applied config says %v, want %v", got, want)
	}
	if !strings.Contains(string(h.bytes(t)), "tabs: [tasks, chats, issues]") {
		t.Errorf("config.yaml does not carry the tabs:\n%s", h.bytes(t))
	}

	for body, says := range map[string]string{
		`{"tui":{"tabs":[]}}`:                "tui.tabs: list at least one view",
		`{"tui":{"tabs":["tasks","tasks"]}}`: `tui.tabs: "tasks" listed twice`,
		`{"tui":{"tabs":["tasks","board"]}}`: `tui.tabs: unknown view "board"; want issues, tasks or chats`,
	} {
		before := h.bytes(t)
		resp, out := h.patch(t, body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (body %s)", body, resp.StatusCode, out)
		}
		var env errorBody
		if err := json.Unmarshal(out, &env); err != nil || env.Error.Code != CodeValidationFailed {
			t.Fatalf("%s: want the snake_case validation envelope, got %s", body, out)
		}
		if !strings.Contains(env.Error.Message, says) {
			t.Errorf("%s: message %q does not say %q", body, env.Error.Message, says)
		}
		if !bytes.Equal(before, h.bytes(t)) {
			t.Errorf("%s: a refused tui.tabs changed config.yaml", body)
		}
		if got := h.cur.Load().TUI.Tabs; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the tabs in force are %v, want the last good %v", body, got, want)
		}
	}

	// A JSON null is PATCH's "leave unchanged", as for every other field —
	// not a refused value, which only YAML's `tabs: null` is (review F7).
	before := h.bytes(t)
	resp, out = h.patch(t, `{"tui":{"tabs":null}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tabs null: status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	if !bytes.Equal(before, h.bytes(t)) {
		t.Error("tabs null changed config.yaml")
	}
	if got := h.cur.Load().TUI.Tabs; !reflect.DeepEqual(got, want) {
		t.Errorf("tabs null: the tabs in force are %v, want %v unchanged", got, want)
	}
}

// The backup block is served, written into its documented place and put into
// force (task 115). Setting the interval alone is the whole switch, and the
// file keeps one `backup:` block rather than growing a second at the end.
func TestConfigPatchRoundTripsBackup(t *testing.T) {
	h := newConfigHarness(t)
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	if !strings.Contains(string(getBody), `"backup":{"interval":"0s","keep":7,"dir":""}`) {
		t.Fatalf("GET /v1/config does not serve backup off by default: %s", getBody)
	}
	dir := t.TempDir()
	body, err := json.Marshal(map[string]any{"backup": map[string]any{"interval": "24h", "keep": 3, "dir": dir}})
	if err != nil {
		t.Fatal(err)
	}
	resp, out := h.patch(t, string(body))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	var answered configResponse
	if err := json.Unmarshal(out, &answered); err != nil {
		t.Fatalf("parse patch response: %v", err)
	}
	if want := (configBackup{Interval: "24h0m0s", Keep: 3, Dir: dir}); answered.Backup != want {
		t.Errorf("the patch response says %+v, want %+v", answered.Backup, want)
	}
	applied := h.cur.Load().Backup
	if !applied.Enabled() || applied.Keep != 3 || applied.Dir != dir {
		t.Errorf("the applied config says %+v", applied)
	}
	if n := strings.Count(string(h.bytes(t)), "\nbackup:"); n != 1 {
		t.Errorf("backup: appears %d times, want 1:\n%s", n, h.bytes(t))
	}
}

// tui.keys is served, written and put into force (task 118). The TUI applies
// the keymap it reads here and nowhere else, so each of the three halves —
// the served object, the patch, the apply — is asserted end to end.
func TestConfigPatchRoundTripsTUIKeys(t *testing.T) {
	h := newConfigHarness(t)
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	if !strings.Contains(string(getBody), `"keys":{}`) {
		t.Fatalf("GET /v1/config does not serve tui.keys as an empty object by default: %s", getBody)
	}

	resp, out := h.patch(t, `{"tui":{"keys":{"refresh":"ctrl+e","help":"?"}}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	want := map[string]string{"refresh": "ctrl+e", "help": "?"}
	var answered configResponse
	if err := json.Unmarshal(out, &answered); err != nil {
		t.Fatalf("parse patch response: %v", err)
	}
	if !reflect.DeepEqual(answered.TUI.Keys, want) {
		t.Errorf("the patch response says %v, want %v", answered.TUI.Keys, want)
	}
	if got := h.cur.Load().TUI.Keys; !reflect.DeepEqual(got, want) {
		t.Errorf("the applied config says %v, want %v", got, want)
	}
	// Uncommented where the template documents it, as a flow mapping.
	if !strings.Contains(string(h.bytes(t)), "\n  keys: {help: \"?\", refresh: ctrl+e}\n") {
		t.Errorf("config.yaml does not carry the keymap in place:\n%s", h.bytes(t))
	}
	_, getBody = doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	var served configResponse
	if err := json.Unmarshal(getBody, &served); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if !reflect.DeepEqual(served.TUI.Keys, want) {
		t.Errorf("GET after the patch serves %v, want %v", served.TUI.Keys, want)
	}
	if served.TUI.Board.GroupBy == nil || served.TUI.Hyperlinks {
		t.Errorf("patching tui.keys disturbed its siblings: %+v", served.TUI)
	}

	// The map is replaced, not merged: `{}` is the shipped keymap again.
	resp, out = h.patch(t, `{"tui":{"keys":{}}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear: status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	if !strings.Contains(string(out), `"keys":{}`) || len(h.cur.Load().TUI.Keys) != 0 {
		t.Errorf("clearing tui.keys left %v (body %s)", h.cur.Load().TUI.Keys, out)
	}
}

// A refused keymap is refused the way group_by is: 400 with the validation
// envelope, a message naming the key path, the operation and what the key
// already means, nothing written and nothing applied.
func TestConfigPatchRefusesABadKeymap(t *testing.T) {
	h := newConfigHarness(t)
	if resp, out := h.patch(t, `{"tui":{"keys":{"refresh":"f5"}}}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("seed: status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	before := h.bytes(t)
	applied := h.applied.Load()

	resp, out := h.patch(t, `{"tui":{"keys":{"refresh":"q"}}}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", resp.StatusCode, out)
	}
	var env errorBody
	if err := json.Unmarshal(out, &env); err != nil || env.Error.Code != CodeValidationFailed {
		t.Fatalf("want the snake_case validation envelope, got %s", out)
	}
	for _, want := range []string{"tui.keys: ", `refresh: "q" already means quit`} {
		if !strings.Contains(env.Error.Message, want) {
			t.Errorf("message %q does not say %q", env.Error.Message, want)
		}
	}
	if !bytes.Equal(before, h.bytes(t)) {
		t.Error("a refused keymap changed config.yaml")
	}
	if h.applied.Load() != applied {
		t.Error("a refused keymap was applied")
	}
	if got := h.cur.Load().TUI.Keys; !reflect.DeepEqual(got, map[string]string{"refresh": "f5"}) {
		t.Errorf("the keymap in force is %v, want the last good one", got)
	}
}

// The deprecated project level of tui.board.group_by (task 132.9) is refused
// when the patch sets it, with the key named and the file untouched.
func TestConfigPatchRefusesTheProjectGroupLevel(t *testing.T) {
	for _, body := range []string{
		`{"tui":{"board":{"group_by":["project"]}}}`,
		`{"tui":{"board":{"group_by":["project","workflow"]}}}`,
	} {
		h := newConfigHarness(t)
		before := h.bytes(t)
		resp, out := h.patch(t, body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (body %s)", body, resp.StatusCode, out)
		}
		var env errorBody
		if err := json.Unmarshal(out, &env); err != nil || env.Error.Code != CodeValidationFailed {
			t.Fatalf("%s: want the snake_case validation envelope, got %s", body, out)
		}
		for _, want := range []string{"tui.board.group_by", "project", "one project at a time"} {
			if !strings.Contains(env.Error.Message, want) {
				t.Errorf("%s: message %q does not say %q", body, env.Error.Message, want)
			}
		}
		if !bytes.Equal(before, h.bytes(t)) {
			t.Errorf("%s: a refused group_by changed config.yaml", body)
		}
		if h.applied.Load() != 0 {
			t.Errorf("%s: a refused group_by was applied", body)
		}
	}
}

// The issue level (task 148) is a level like workflow: a patch setting it
// lands, is written into config.yaml and put into force, and GET serves it.
func TestConfigPatchSetsTheIssueGroupLevel(t *testing.T) {
	for _, tc := range []struct {
		body string
		want []string
	}{
		{`{"tui":{"board":{"group_by":["issue"]}}}`, []string{"issue"}},
		{`{"tui":{"board":{"group_by":["workflow","issue"]}}}`, []string{"workflow", "issue"}},
	} {
		h := newConfigHarness(t)
		resp, out := h.patch(t, tc.body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200 (body %s)", tc.body, resp.StatusCode, out)
		}
		want := make([]config.BoardGroup, len(tc.want))
		for i, l := range tc.want {
			want[i] = config.BoardGroup(l)
		}
		if got := h.cur.Load().TUI.Board.GroupBy; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the applied config says %v, want %v", tc.body, got, want)
		}
		_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
		var served configResponse
		if err := json.Unmarshal(getBody, &served); err != nil {
			t.Fatalf("parse config: %v", err)
		}
		if !reflect.DeepEqual(served.TUI.Board.GroupBy, tc.want) {
			t.Errorf("%s: GET serves group_by %v, want %v", tc.body, served.TUI.Board.GroupBy, tc.want)
		}
	}
}

// An unknown level is refused naming the whole vocabulary, nothing written.
func TestConfigPatchRefusesAnUnknownGroupLevel(t *testing.T) {
	h := newConfigHarness(t)
	before := h.bytes(t)
	resp, out := h.patch(t, `{"tui":{"board":{"group_by":["state"]}}}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", resp.StatusCode, out)
	}
	var env errorBody
	if err := json.Unmarshal(out, &env); err != nil || env.Error.Code != CodeValidationFailed {
		t.Fatalf("want the snake_case validation envelope, got %s", out)
	}
	if !strings.Contains(env.Error.Message, "want issue, workflow, or []") {
		t.Errorf("message %q does not name the vocabulary", env.Error.Message)
	}
	if !bytes.Equal(before, h.bytes(t)) {
		t.Error("a refused group_by changed config.yaml")
	}
	if h.applied.Load() != 0 {
		t.Error("a refused group_by was applied")
	}
}

// A file bootstrapped before task 132.9 still says `group_by: [project,
// workflow]`. A patch of an unrelated key must land (task 132 decision 50):
// the line it never touched stays as written, and the config served and put
// into force has the level stripped.
func TestConfigPatchLeavesALegacyGroupByLineAlone(t *testing.T) {
	h := newConfigHarness(t)
	const legacy = "    group_by: [project, workflow]\n"
	src := strings.Replace(string(h.bytes(t)), "    group_by: [issue]\n", legacy, 1)
	if !strings.Contains(src, legacy) {
		t.Fatal("the template has no group_by line to make legacy")
	}
	if err := os.WriteFile(h.path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, out := h.patch(t, `{"log_level":"debug"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	if got := string(h.bytes(t)); !strings.Contains(got, legacy) || !strings.Contains(got, "log_level: debug") {
		t.Errorf("config.yaml after the patch:\n%s", got)
	}
	var answered configResponse
	if err := json.Unmarshal(out, &answered); err != nil {
		t.Fatalf("parse patch response: %v", err)
	}
	if got := answered.TUI.Board.GroupBy; !reflect.DeepEqual(got, []string{"workflow"}) {
		t.Errorf("served group_by = %v, want [workflow]", got)
	}
}

// max_tree_cost_usd is served, written into config.yaml and put into force
// (task 116), on all three legs for usage_limit_auto_continue's reason. Zero
// goes through the same path as any other value: it is how a client turns the
// cap back off, so a patch that treated it as "unset" would strand the cap on.
func TestConfigPatchRoundTripsTreeCostCap(t *testing.T) {
	h := newConfigHarness(t)
	for _, c := range []struct {
		body string
		want float64
		line string
	}{
		{`{"max_tree_cost_usd":7.5}`, 7.5, "max_tree_cost_usd: 7.5"},
		{`{"max_tree_cost_usd":0}`, 0, "max_tree_cost_usd: 0"},
	} {
		resp, body := h.patch(t, c.body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("patch %s: status = %d, want 200 (body %s)", c.body, resp.StatusCode, body)
		}
		var answered configResponse
		if err := json.Unmarshal(body, &answered); err != nil {
			t.Fatalf("parse patch response: %v", err)
		}
		if answered.MaxTreeCostUSD != c.want {
			t.Errorf("patch %s: the response says %v, want %v", c.body, answered.MaxTreeCostUSD, c.want)
		}
		if got := h.cur.Load().MaxTreeCostUSD; got != c.want {
			t.Errorf("patch %s: the applied config says %v, want %v", c.body, got, c.want)
		}
		// The per-task cap is a separate key and is not touched by this one.
		if got := h.cur.Load().MaxTaskCostUSD; got != 0 {
			t.Errorf("patch %s: max_task_cost_usd moved to %v", c.body, got)
		}
		file := string(h.bytes(t))
		if !strings.Contains(file, c.line) {
			t.Errorf("config.yaml does not carry %q:\n%s", c.line, file)
		}
		if n := strings.Count(file, "\nmax_tree_cost_usd:"); n != 1 {
			t.Errorf("max_tree_cost_usd: appears %d times, want 1 — the documented key was appended to", n)
		}
	}
}

func itoaForTest(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// The jira block (task 142.7) is served with its defaults, written into its
// documented place — uncommenting the shipped block rather than appending a
// second — and put into force; a negative interval and a value where a
// variable name belongs are refused with the validation envelope and leave
// the file alone.
func TestConfigPatchRoundTripsJira(t *testing.T) {
	h := newConfigHarness(t)
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	if !strings.Contains(string(getBody),
		`"jira":{"enabled":true,"poll_interval":"5m0s","user_env":"JIRA_USER","token_env":"JIRA_API_TOKEN"}`) {
		t.Fatalf("GET /v1/config does not serve the jira defaults: %s", getBody)
	}

	resp, out := h.patch(t, `{"jira":{"enabled":false,"poll_interval":"15m","user_env":"WORK_JIRA_USER","token_env":"WORK_JIRA_TOKEN"}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	var answered configResponse
	if err := json.Unmarshal(out, &answered); err != nil {
		t.Fatalf("parse patch response: %v", err)
	}
	want := configJira{Enabled: false, PollInterval: "15m0s", UserEnv: "WORK_JIRA_USER", TokenEnv: "WORK_JIRA_TOKEN"}
	if answered.Jira != want {
		t.Errorf("the patch response says %+v, want %+v", answered.Jira, want)
	}
	applied := h.cur.Load().Jira
	if applied.Enabled || applied.PollInterval != config.Duration(15*time.Minute) ||
		applied.UserEnv != "WORK_JIRA_USER" || applied.TokenEnv != "WORK_JIRA_TOKEN" {
		t.Errorf("the applied config says %+v", applied)
	}
	if n := strings.Count(string(h.bytes(t)), "\njira:"); n != 1 {
		t.Errorf("jira: appears %d times, want 1:\n%s", n, h.bytes(t))
	}

	for _, tc := range []struct{ body, key string }{
		{`{"jira":{"poll_interval":"-1m"}}`, "jira.poll_interval"},
		{`{"jira":{"token_env":"ATATT3x-secret="}}`, "jira.token_env"},
		{`{"jira":{"user_env":"me@example.com"}}`, "jira.user_env"},
	} {
		before := h.bytes(t)
		resp, out := h.patch(t, tc.body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (body %s)", tc.body, resp.StatusCode, out)
		}
		var env errorBody
		if err := json.Unmarshal(out, &env); err != nil || env.Error.Code != CodeValidationFailed {
			t.Fatalf("%s: want the snake_case validation envelope, got %s", tc.body, out)
		}
		if !strings.Contains(env.Error.Message, tc.key) {
			t.Errorf("%s: message %q does not name %s", tc.body, env.Error.Message, tc.key)
		}
		if !bytes.Equal(before, h.bytes(t)) {
			t.Errorf("%s: a refused value changed config.yaml", tc.body)
		}
	}
}

// A negative github.poll_interval had no validate() clause until task 142.7
// and loaded as "do not poll"; over the API it is refused like jira's.
func TestConfigPatchRefusesANegativeGitHubInterval(t *testing.T) {
	h := newConfigHarness(t)
	resp, out := h.patch(t, `{"github":{"poll_interval":"-5m"}}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", resp.StatusCode, out)
	}
	var env errorBody
	if err := json.Unmarshal(out, &env); err != nil || env.Error.Code != CodeValidationFailed ||
		!strings.Contains(env.Error.Message, "github.poll_interval") {
		t.Fatalf("want the validation envelope naming github.poll_interval, got %s", out)
	}
}

// TestConfigPatchArchiveTasksOnIssueClose: task 143.3's switch is served on
// GET /v1/config, defaults on, and a PATCH both ways is in force before the
// answer and written to config.yaml (review F8).
func TestConfigPatchArchiveTasksOnIssueClose(t *testing.T) {
	h := newConfigHarness(t)
	get := func() bool {
		t.Helper()
		_, body := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
		var cfg configResponse
		if err := json.Unmarshal(body, &cfg); err != nil {
			t.Fatalf("parse config: %v", err)
		}
		return cfg.ArchiveTasksOnIssueClose
	}
	if !get() {
		t.Fatal("archive_tasks_on_issue_close defaults off, want on")
	}
	for _, want := range []bool{false, true} {
		resp, body := h.patch(t, fmt.Sprintf(`{"archive_tasks_on_issue_close":%v}`, want))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("patch %v: status %d: %s", want, resp.StatusCode, body)
		}
		if got := get(); got != want {
			t.Errorf("after patch %v: GET says %v", want, got)
		}
		if got := h.cur.Load().ArchiveTasksOnIssueClose; got != want {
			t.Errorf("after patch %v: config in force says %v", want, got)
		}
		if line := fmt.Sprintf("archive_tasks_on_issue_close: %v", want); !strings.Contains(string(h.bytes(t)), line) {
			t.Errorf("config.yaml lacks %q:\n%s", line, h.bytes(t))
		}
	}
	if resp, body := h.patch(t, `{"archive_tasks_on_issue_close":"yes"}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("non-bool value: status %d, want 400 (%s)", resp.StatusCode, body)
	}
}

// TestConfigPatchArchiveFinishedTasksAfter: task 155's clock is served on
// GET /v1/config as a duration string, defaults to 12h, and a PATCH is in
// force before the answer and written to config.yaml; a negative age is
// refused and changes nothing.
func TestConfigPatchArchiveFinishedTasksAfter(t *testing.T) {
	h := newConfigHarness(t)
	get := func() string {
		t.Helper()
		_, body := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
		var cfg configResponse
		if err := json.Unmarshal(body, &cfg); err != nil {
			t.Fatalf("parse config: %v", err)
		}
		return cfg.ArchiveFinishedTasksAfter
	}
	if got := get(); got != "12h0m0s" {
		t.Fatalf("archive_finished_tasks_after = %q, want 12h0m0s", got)
	}
	for _, c := range []struct{ in, want string }{{"30m", "30m0s"}, {"0s", "0s"}} {
		resp, body := h.patch(t, fmt.Sprintf(`{"archive_finished_tasks_after":%q}`, c.in))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("patch %s: status %d: %s", c.in, resp.StatusCode, body)
		}
		if got := get(); got != c.want {
			t.Errorf("after patch %s: GET says %q, want %q", c.in, got, c.want)
		}
		if got := h.cur.Load().ArchiveFinishedTasksAfter.String(); got != c.want {
			t.Errorf("after patch %s: config in force says %s", c.in, got)
		}
		if line := "archive_finished_tasks_after: " + c.in; !strings.Contains(string(h.bytes(t)), line) {
			t.Errorf("config.yaml lacks %q:\n%s", line, h.bytes(t))
		}
	}
	if resp, body := h.patch(t, `{"archive_finished_tasks_after":"-1h"}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("negative age: status %d, want 400 (%s)", resp.StatusCode, body)
	}
	if got := get(); got != "0s" {
		t.Errorf("a refused patch changed the value to %q", got)
	}
}

// The daemon renders a candidate template with its own renderer, says when one
// does not render, and writes nothing (task 152).
func TestBranchPreviewRendersACandidate(t *testing.T) {
	h := newConfigHarness(t)
	before := string(h.bytes(t))
	for _, tc := range []struct {
		template, branch string
		bad              bool
	}{
		{"feat/{{.ID}}-{{.Slug}}", "feat/128-cap-the-public-api-per-tenant", false},
		{"feat/{{.Nope}}", "", true},
		{"feat/{{", "", true},
	} {
		payload, err := json.Marshal(map[string]string{"template": tc.template})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.ts.URL+"/v1/config/branch-preview", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%q: status %d: %s (%v)", tc.template, resp.StatusCode, body, err)
		}
		var got struct {
			Branch string `json:"branch"`
			Error  string `json:"error"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if got.Branch != tc.branch || (got.Error != "") != tc.bad {
			t.Errorf("%q answered %+v", tc.template, got)
		}
	}
	if string(h.bytes(t)) != before {
		t.Error("a preview wrote config.yaml")
	}
}

// tui.option_shortcuts is served on by default, written and put into force
// (task 174).
func TestConfigPatchRoundTripsOptionShortcuts(t *testing.T) {
	h := newConfigHarness(t)
	_, getBody := doRequest(t, h.ts, http.MethodGet, "/v1/config", testToken)
	if !strings.Contains(string(getBody), `"option_shortcuts":true`) {
		t.Fatalf("GET /v1/config does not serve tui.option_shortcuts on by default: %s", getBody)
	}
	resp, out := h.patch(t, `{"tui":{"option_shortcuts":false}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch: status = %d, want 200 (body %s)", resp.StatusCode, out)
	}
	if !strings.Contains(string(out), `"option_shortcuts":false`) || h.cur.Load().TUI.OptionShortcuts {
		t.Errorf("the patch was not put into force: %s", out)
	}
	if !strings.Contains(string(h.bytes(t)), "option_shortcuts: false") {
		t.Errorf("config.yaml does not carry the key:\n%s", h.bytes(t))
	}
}
