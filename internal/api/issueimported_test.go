package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// An imported issue is vincent's own (task 172 decisions 1, 3, 13): every
// write an agent may make to a local issue it may make to an imported one,
// and none of them reaches the tracker.

func (h *issueHarness) imported(t *testing.T, key string, number int) *store.Issue {
	t.Helper()
	iss, _, err := h.st.UpsertRemoteIssue(t.Context(), h.remoteIn(key, number), issuestate.Sync)
	if err != nil {
		t.Fatalf("UpsertRemoteIssue: %v", err)
	}
	return iss
}

// remoteIn is the GitHub issue #number keyed key as the poll reports it.
func (h *issueHarness) remoteIn(key string, number int) store.RemoteIssue {
	return store.RemoteIssue{
		ProjectID: h.pid, Provider: "github", RemoteKey: key, Repo: "o/r", Number: number,
		URL: fmt.Sprintf("https://github.com/o/r/issues/%d", number), Title: key, State: issuestate.Open,
	}
}

func TestAgentWritesToAnImportedIssueAreLocal(t *testing.T) {
	t.Parallel()
	h := newIssueHarness(t)
	iss := h.imported(t, "I_1", 1)
	id := iss.ID
	for _, hdr := range [][]string{{headerTaskMarker, "12"}, {headerChatMarker, "3"}} {
		for _, step := range []struct{ method, path string }{
			{http.MethodPost, fmt.Sprintf("/v1/issues/%d/close", id)},
			{http.MethodPost, fmt.Sprintf("/v1/issues/%d/reopen", id)},
		} {
			if resp, out := h.do(t, step.method, step.path, nil, hdr...); resp.StatusCode != http.StatusOK {
				t.Errorf("%s %s with %s = %d: %s", step.method, step.path, hdr[0], resp.StatusCode, out)
			}
		}
		resp, out := h.do(t, http.MethodPost, fmt.Sprintf("/v1/issues/%d/comments", id), map[string]any{"body": "hi"}, hdr...)
		if resp.StatusCode != http.StatusCreated {
			t.Errorf("comment with %s = %d: %s", hdr[0], resp.StatusCode, out)
		}
	}
	got := h.must(t, http.StatusOK, http.MethodGet, fmt.Sprintf("/v1/issues/%d", id), nil)
	if len(got.Editable) != 5 {
		t.Errorf("editable = %v, want every field", got.Editable)
	}
	patched := h.must(t, http.StatusOK, http.MethodPatch, fmt.Sprintf("/v1/issues/%d", id),
		map[string]any{"version": got.Version, "title": "mine", "labels": []string{"local"}})
	if patched.Title != "mine" || len(patched.Labels) != 1 || patched.Source == nil {
		t.Errorf("patched = %+v", patched)
	}
	// The poll's view did not move, so there is nothing to note.
	if patched.Source.Note != nil || patched.Source.RemoteState != "open" {
		t.Errorf("source after local writes = %+v", patched.Source)
	}
}

// TestIssueSourceRendersTheUpstreamNote: a change upstream leaves the issue
// as it was and renders as source.note, remote_state and remote_status, and
// raises attention; an unbound remote renders status unbound.
func TestIssueSourceRendersTheUpstreamNote(t *testing.T) {
	t.Parallel()
	h := newIssueHarness(t)
	iss := h.imported(t, "I_1", 1)
	in := h.remoteIn("I_1", 1)
	in.Title, in.State, in.Status = "renamed upstream", issuestate.Closed, "not_planned"
	if _, _, err := h.st.UpsertRemoteIssue(t.Context(), in, issuestate.Sync); err != nil {
		t.Fatal(err)
	}
	got := h.must(t, http.StatusOK, http.MethodGet, fmt.Sprintf("/v1/issues/%d", iss.ID), nil)
	src := got.Source
	if got.Title != "I_1" || got.State != "open" || !got.Attention || src == nil {
		t.Fatalf("issue = %+v", got)
	}
	if src.RemoteState != "closed" || src.RemoteStatus != "not_planned" || src.Status != "" {
		t.Errorf("source = %+v", src)
	}
	if n := src.Note; n == nil || n.State != "closed" || n.Status != "not_planned" || !n.Changed || n.At == nil {
		t.Errorf("note = %+v", n)
	}

	p, err := h.st.GetProject(t.Context(), h.pid)
	if err != nil {
		t.Fatal(err)
	}
	p.IssueSource = store.IssueSource{Provider: store.IssueProviderNone}
	if err := h.st.UpdateProjectRebind(t.Context(), p, &store.Rebind{OldProvider: store.IssueProviderGitHub}); err != nil {
		t.Fatal(err)
	}
	got = h.must(t, http.StatusOK, http.MethodGet, fmt.Sprintf("/v1/issues/%d", iss.ID), nil)
	if got.Source == nil || got.Source.Status != store.RemoteStatusUnbound {
		t.Errorf("source after a rebind = %+v, want unbound", got.Source)
	}
	// The raw shape: note is null, not absent, on an issue with none.
	local := h.create(t, map[string]any{"title": "local"})
	if local.Source != nil {
		t.Errorf("a local issue has a source: %+v", local.Source)
	}
	fresh := h.imported(t, "I_2", 2)
	_, out := h.do(t, http.MethodGet, fmt.Sprintf("/v1/issues/%d", fresh.ID), nil)
	var raw struct {
		Source map[string]json.RawMessage `json:"source"`
	}
	if err := json.Unmarshal(out, &raw); err != nil || string(raw.Source["note"]) != "null" {
		t.Errorf("fresh import source = %s (%v), want note null", out, err)
	}
}

func TestIssueCloseOverMCPOfAnImportedIssueIsLocal(t *testing.T) {
	t.Parallel()
	h := newIssueHarness(t)
	creator := &store.Task{
		ProjectID: h.pid, Title: "creator", WorkflowName: "w", WorkflowSnapshot: "x",
		BaseBranch: "main", BranchName: "b", State: store.TaskRunning,
	}
	if err := h.st.CreateTask(t.Context(), creator, nil); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	sess, err := h.srv.MCP().OpenStep(1, creator.ID, "plan")
	if err != nil {
		t.Fatalf("OpenStep: %v", err)
	}
	call := func(endpoint, token string, id int64) (string, bool) {
		t.Helper()
		hc := &http.Client{Transport: bearerRoundTripper{base: http.DefaultTransport, token: token}}
		client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil)
		cs, err := client.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: h.ts.URL + endpoint, HTTPClient: hc}, nil)
		if err != nil {
			t.Fatalf("connect %s: %v", endpoint, err)
		}
		defer func() { _ = cs.Close() }()
		res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "issue_close", Arguments: map[string]any{"id": id}})
		if err != nil {
			t.Fatalf("issue_close: %v", err)
		}
		return res.Content[0].(*sdk.TextContent).Text, res.IsError
	}
	for i, ep := range [][2]string{{"/mcp", testToken}, {sess.URLPath(), sess.Secret}} {
		iss := h.imported(t, fmt.Sprintf("I_%d", i+1), i+1)
		text, isErr := call(ep[0], ep[1], iss.ID)
		var out map[string]any
		if isErr || json.Unmarshal([]byte(text), &out) != nil || out["state"] != "closed" {
			t.Errorf("%s issue_close of an imported issue = %v %s", ep[0], isErr, text)
		}
	}
}
