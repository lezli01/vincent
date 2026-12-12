package api

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/lezli01/vincent/internal/mcp"
)

// TestMCPToolSurfaceMatchesRouteTable is the guard task 057 decision 4 is
// worth having: the tool surface is the route table minus five destructive
// admin routes and the two SSE routes, so a route added later cannot be
// silently unexposed *or* silently exposed. Both directions fail here.
func TestMCPToolSurfaceMatchesRouteTable(t *testing.T) {
	t.Parallel()
	srv := New(Deps{Logger: slog.New(slog.DiscardHandler)})

	type key struct{ method, path string }
	registered := map[key]bool{}
	for _, r := range srv.Routes() {
		registered[key{r.Method, r.Path}] = true
	}

	exempt := map[key]bool{}
	for _, r := range append(slices.Clone(mcp.Excluded), mcp.Streaming...) {
		k := key{r.Method, r.Path}
		if !registered[k] {
			t.Errorf("%s %s is listed as not-a-tool but is not a route", r.Method, r.Path)
		}
		exempt[k] = true
	}

	tools := map[key]string{}
	for _, r := range mcp.Routes() {
		k := key{r.Method, r.Path}
		if !registered[k] {
			t.Errorf("tool %q claims route %s %s, which the server does not register",
				r.Tool, r.Method, r.Path)
		}
		if exempt[k] {
			t.Errorf("tool %q exposes %s %s, which is deliberately not a tool", r.Tool, r.Method, r.Path)
		}
		if prev, dup := tools[k]; dup {
			t.Errorf("routes %s %s mapped to both %q and %q", r.Method, r.Path, prev, r.Tool)
		}
		tools[k] = r.Tool
	}

	for k := range registered {
		if exempt[k] || tools[k] != "" {
			continue
		}
		t.Errorf("route %s %s is neither a tool nor listed as not-a-tool; "+
			"add it to internal/mcp's table or to Excluded/Streaming with a reason",
			k.method, k.path)
	}
}

// TestMCPExcludesDestructiveAdminByName asserts the exclusions by name, so
// removing one from Excluded is a test failure rather than a quiet widening of
// what an agent may do to the daemon supervising it.
//
// It covers four families: the six destructive-admin routes (task 057's five,
// plus `PATCH /v1/config` from task 060), task 063's chat routes, task 065's
// workflow writes, and task 069's one write to a forge. The chat family is
// excluded for a different reason —
// starting an agent process that no §11 cap admitted and no scheduler ordered
// — and the list is asserted whole so a new chat route added without a
// decision about it fails here rather than appearing as a tool.
func TestMCPExcludesDestructiveAdminByName(t *testing.T) {
	t.Parallel()
	want := []struct{ method, path string }{
		{http.MethodPost, "/v1/daemon/stop"},
		{http.MethodPost, "/v1/daemon/backup"},
		// Task 117: an import reads a file the caller names and writes rows
		// no agent should be able to create.
		{http.MethodPost, "/v1/tasks/import"},
		// Task 060 decision 4: a step must not rewrite the rules it runs
		// under — the argv the daemon spawns, what its children inherit, or
		// whether steps get MCP at all.
		{http.MethodPatch, "/v1/config"},
		{http.MethodDelete, "/v1/projects/{id}"},
		{http.MethodPost, "/v1/maintenance/gc"},
		{http.MethodPost, "/v1/doctor/fix"},
		{http.MethodGet, "/v1/chats"},
		{http.MethodPost, "/v1/chats"},
		{http.MethodGet, "/v1/chats/{id}"},
		{http.MethodPost, "/v1/chats/{id}/send"},
		{http.MethodPost, "/v1/chats/{id}/answer"},
		{http.MethodGet, "/v1/chats/{id}/queue"},
		{http.MethodPatch, "/v1/chats/{id}/queue/{qid}"},
		{http.MethodDelete, "/v1/chats/{id}/queue/{qid}"},
		{http.MethodPost, "/v1/chats/{id}/queue/resume"},
		{http.MethodPost, "/v1/chats/{id}/queue/clear"},
		{http.MethodPost, "/v1/chats/{id}/cancel"},
		{http.MethodPost, "/v1/chats/{id}/archive"},
		// The two read routes are excluded by the same §13.4 reasoning, not
		// by the Streaming carve-out: a chat's stream and its per-turn
		// transcript are the surface a *human* drives a chat through, and an
		// agent calling either already has a session of its own. Listing them
		// here rather than in Streaming keeps one rule for the whole family.
		{http.MethodGet, "/v1/chats/{id}/events"},
		{http.MethodGet, "/v1/chats/{id}/turns/{seq}/transcript"},
		// Task 175: what a chat's live turn is executing, under the same
		// rule; the stop would let one agent interfere with another's turn.
		{http.MethodGet, "/v1/chats/{id}/work"},
		{http.MethodPost, "/v1/chats/{id}/work/stop"},
		{http.MethodGet, "/v1/chats/{id}/turns/{seq}/call"},
		// Task 124 decision 6: a chat's skill list is a chat read like the
		// two above, and the family stays off the tool surface whole.
		{http.MethodGet, "/v1/chats/{id}/skills"},
		// Task 126.6, under the same rule: a chat's file list is what a
		// human's composer offers behind `@`, and an agent in that worktree
		// can run `ls`.
		{http.MethodGet, "/v1/chats/{id}/files"},
		// Task 159 decision 6: the export is a chat read under the same
		// rule; an MCP tool was not asked for.
		{http.MethodGet, "/v1/chats/{id}/export"},
		// Task 160 decision 2: the chat search scans the transcripts above.
		{http.MethodGet, "/v1/chats/{id}/search"},
		// Task 166 decision 6: the expand preview is a human's draft, and
		// the chat family stays off the tool surface whole.
		{http.MethodPost, "/v1/chats/{id}/expand"},
		// Task 065 decision 5, under the same wording: a workflow file is
		// what the daemon runs, so an agent editing one is an agent
		// rewriting the rules it runs under.
		{http.MethodPost, "/v1/workflows"},
		{http.MethodPatch, "/v1/workflows"},
		// Task 069 decision 3 and task 068.4: the routes that write to a
		// forge. Rows 11 and 27 let a *human* open, merge, close, reopen and
		// comment on a pull request and re-run its checks, and "the keypress
		// is the consent" is only true while a human is the one pressing it.
		// An agent's path to the same outcome — `git push`, `gh pr create`
		// and `gh pr merge` in its own worktree — is untouched. Task 137.7
		// narrows this to "excluded except on a granted handoff's step
		// endpoint": each is in mcp.Granted, asserted below.
		{http.MethodPost, "/v1/tasks/{id}/github/pull/create"},
		{http.MethodPost, "/v1/tasks/{id}/github/pull/merge"},
		{http.MethodPost, "/v1/tasks/{id}/github/pull/close"},
		{http.MethodPost, "/v1/tasks/{id}/github/pull/reopen"},
		{http.MethodPost, "/v1/tasks/{id}/github/pull/comment"},
		{http.MethodPost, "/v1/tasks/{id}/github/pull/checks/rerun"},
		// Task 074 decision 1: handoff creates a task, and that is exactly
		// why it belongs here. `task_create` is bounded by mcp.max_depth and
		// mcp.max_tasks walking `created_by_task_id`; a chat is not in that
		// chain, so an agent that could hand one off would be creating tasks
		// outside the bound. 063 decision 2 is extended, not excepted.
		{http.MethodPost, "/v1/chats/{id}/handoff"},
		// Task 119: a chat linked to a task is still a chat (063 decision 2,
		// extended): opening one starts agent processes outside the
		// created_by_task_id chain, and closing one is its lifecycle.
		{http.MethodPost, "/v1/tasks/{id}/chat"},
		{http.MethodPost, "/v1/chats/{id}/close"},
		// Tasks 161 and 162: the rename and a chat's settings share this
		// route, the chat family's lifecycle, excluded
		// under 063 decision 2 with the rest.
		{http.MethodPatch, "/v1/chats/{id}"},
		// Task 082: the reported-quota push. An agent must not be able to
		// forge a daemon-level fact about the host it runs on — a step
		// reporting its own adapter at 99% would paint every board and status
		// line in the installation with a wall that does not exist.
		{http.MethodPost, "/v1/agents/{name}/quota"},
		// Task 092: the two permanent deletes, on the project delete's line.
		// §13.4's surface is the route table minus destructive admin, and a
		// row a human archived is history nobody else may discard. Archive
		// stays a tool — the row and its transcripts survive it.
		{http.MethodDelete, "/v1/tasks/{id}"},
		{http.MethodDelete, "/v1/chats/{id}"},
		// Task 130.3, on task 092's line: the issue delete is permanent.
		{http.MethodDelete, "/v1/issues/{id}"},
		// Task 130.8: sync now becomes a write-back flush once #669 lands,
		// so it stays a human act; the status GET is a tool.
		{http.MethodPost, "/v1/projects/{id}/issues/sync"},
		// Task 096 decision 22: an agent must not author or arm a trigger
		// that starts agents — enabling is a PATCH — and decision 31G: an
		// agent that can inject an event can start agents.
		{http.MethodPost, "/v1/triggers"},
		{http.MethodPatch, "/v1/triggers/{id}"},
		{http.MethodDelete, "/v1/triggers/{id}"},
		{http.MethodPost, "/v1/triggers/{id}/events"},
		// Task 149: the global pause's writes, on daemon/stop's line — an
		// agent must not halt or restart every task the daemon supervising
		// it runs, its own step included. The read is a tool.
		{http.MethodPost, "/v1/daemon/pause"},
		{http.MethodPost, "/v1/daemon/continue"},
		// Task 152: a preview for PATCH /v1/config's branch_template, with no
		// use outside a form that edits the configuration.
		{http.MethodPost, "/v1/config/branch-preview"},
		// Task 158: chat search, a chat read under decision row 29.
		{http.MethodGet, "/v1/chats/search"},
		// Task 164: a chat's draft and the prompt history, under the same row.
		{http.MethodGet, "/v1/chats/{id}/draft"},
		{http.MethodPut, "/v1/chats/{id}/draft"},
		{http.MethodGet, "/v1/chats/prompts"},
		// Task 165: the last-viewed write, in the chat family (063 decision
		// 2). It records that a person looked at the chat; an agent calling
		// it would forge that fact and clear every client's unread mark.
		{http.MethodPost, "/v1/chats/{id}/viewed"},
		// Task 169 decision 11: a chat's diff and its per-hunk reject,
		// accept and unaccept are a human's review of what the agent wrote
		// (063 decision 2). An agent that could accept its own hunks, or
		// revert files under review, would make the review mean nothing.
		{http.MethodGet, "/v1/chats/{id}/diff"},
		{http.MethodGet, "/v1/chats/{id}/diff/stat"},
		{http.MethodPost, "/v1/chats/{id}/diff/reject"},
		{http.MethodPost, "/v1/chats/{id}/diff/accept"},
		{http.MethodPost, "/v1/chats/{id}/diff/unaccept"},
		// Task 170: a chat's shell passthrough is a human's command in the
		// workspace, and its images are a human's attachments; an agent
		// that could run them would bypass the chat's own permission mode
		// and choose what reaches its next turn.
		{http.MethodPost, "/v1/chats/{id}/shell"},
		{http.MethodGet, "/v1/chats/{id}/shell"},
		{http.MethodGet, "/v1/chats/{id}/shell/{run_id}"},
		{http.MethodGet, "/v1/chats/{id}/shell/{run_id}/output"},
		{http.MethodPost, "/v1/chats/{id}/shell/{run_id}/attach"},
		{http.MethodPost, "/v1/chats/{id}/images"},
		{http.MethodGet, "/v1/chats/{id}/images"},
		// Task 171 decision 6: a compare starts two agent processes outside
		// the created_by_task_id chain, as send and handoff would.
		{http.MethodPost, "/v1/chats/{id}/compare"},
		{http.MethodGet, "/v1/chats/{id}/compare"},
		// Keeping a side archives the other and deletes its branch: a human's
		// choice between two answers, as a hunk review is (task 171 decision 8).
		{http.MethodPost, "/v1/chats/{id}/compare/keep"},
	}
	if len(mcp.Excluded) != len(want) {
		t.Fatalf("mcp.Excluded has %d entries, want %d", len(mcp.Excluded), len(want))
	}
	for _, w := range want {
		if !slices.ContainsFunc(mcp.Excluded, func(r mcp.Route) bool {
			return r.Method == w.method && r.Path == w.path
		}) {
			t.Errorf("%s %s is no longer excluded from the MCP tool surface", w.method, w.path)
		}
	}
	for _, r := range mcp.Excluded {
		if slices.Contains(mcp.Names(), r.Path) {
			t.Errorf("%s is exposed as a tool", r.Path)
		}
	}
	// The granted surface (task 137.7) is exactly the six pull-request
	// writes: each still Excluded from every other endpoint, each named as
	// a tool nowhere else.
	if len(mcp.Granted) != 6 {
		t.Errorf("mcp.Granted has %d entries, want the 6 pull-request writes", len(mcp.Granted))
	}
	for _, g := range mcp.Granted {
		if !strings.HasPrefix(g.Path, "/v1/tasks/{id}/github/pull/") {
			t.Errorf("granted tool %q is not a pull-request write: %s", g.Tool, g.Path)
		}
		if !slices.ContainsFunc(mcp.Excluded, func(r mcp.Route) bool { return r.Method == g.Method && r.Path == g.Path }) {
			t.Errorf("granted %s %s is not in Excluded, so /mcp would list it", g.Method, g.Path)
		}
		if slices.Contains(mcp.Names(), g.Tool) {
			t.Errorf("granted tool %q is on the shared surface", g.Tool)
		}
	}
}

// TestMCPEndpointsAreRegistered proves the two §13.4 endpoints are mounted and
// behind the §13.1 chain: `/mcp` refuses an unauthenticated request, and the
// per-step endpoint refuses an unknown run rather than 404ing into the "no
// such endpoint" fallback.
func TestMCPEndpointsAreRegistered(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t, nil)
	for _, tc := range []struct {
		name, path string
		want       int
	}{
		{"shared endpoint needs the daemon token", "/mcp", http.StatusUnauthorized},
		{"per-step endpoint needs its own secret", mcp.StepPathPrefix + "7", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, body := doRequest(t, ts, http.MethodPost, tc.path, "")
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d (body %s)", resp.StatusCode, tc.want, body)
			}
		})
	}
}
