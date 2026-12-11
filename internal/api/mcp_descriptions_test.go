package api

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/lezli01/vincent/internal/mcp"
)

// TestMCPToolBodyHintsMatchRequestStructs keeps every `Body:` hint in the MCP
// tool descriptions honest: JSON decoding is DisallowUnknownFields API-wide,
// so a hint that names a key the handler does not decode turns a call that
// follows the description into a 400.
func TestMCPToolBodyHintsMatchRequestStructs(t *testing.T) {
	t.Parallel()

	structs := map[string]reflect.Type{
		"project_create":         reflect.TypeOf(projectCreateRequest{}),
		"workflow_validate":      reflect.TypeOf(validateRequest{}),
		"trigger_validate":       reflect.TypeOf(triggerValidateRequest{}),
		"trigger_test":           reflect.TypeOf(triggerTestRequest{}),
		"task_create":            reflect.TypeOf(taskCreateRequest{}),
		"task_retry":             reflect.TypeOf(retryRequest{}),
		"task_repair":            reflect.TypeOf(repairRequest{}),
		"task_answer":            reflect.TypeOf(answerRequest{}),
		"task_follow_up":         reflect.TypeOf(followUpRequest{}),
		"chat_rewind":            reflect.TypeOf(rewindChatRequest{}),
		"chat_fork":              reflect.TypeOf(forkChatRequest{}),
		"step_status":            reflect.TypeOf(stepStatusRequest{}),
		"task_deliver":           reflect.TypeOf(deliveryRequest{}),
		"task_github_pull_link":  reflect.TypeOf(githubPullLinkRequest{}),
		"issue_create":           reflect.TypeOf(issueCreateRequest{}),
		"issue_patch":            reflect.TypeOf(issuePatchRequest{}),
		"issue_close":            reflect.TypeOf(issueCloseRequest{}),
		"issue_reopen":           reflect.TypeOf(struct{}{}),
		"issue_ready":            reflect.TypeOf(struct{}{}),
		"issue_unready":          reflect.TypeOf(struct{}{}),
		"issue_refresh":          reflect.TypeOf(struct{}{}),
		"issue_upstream_dismiss": reflect.TypeOf(struct{}{}),
		"issue_comment":          reflect.TypeOf(issueCommentRequest{}),
		"handoff_start":          reflect.TypeOf(handoffCreateRequest{}),
		"handoff_deliver":        reflect.TypeOf(handoffItemRequest{}),
		"handoff_return":         reflect.TypeOf(handoffItemRequest{}),
		"handoff_wait":           reflect.TypeOf(handoffItemRequest{}),
		"handoff_release":        reflect.TypeOf(handoffItemRequest{}),
	}

	// The hint marker is "Body:", not "Body: {": task_follow_up's hint reads
	// "Body: exactly one of {prompt, run, workflow}, ...", so gating on the
	// brace would miss it. The {…} groups are extracted below regardless.
	const marker = "Body:"
	braces := regexp.MustCompile(`\{([^{}]*)\}`)

	tagsOf := func(typ reflect.Type) map[string]bool {
		tags := make(map[string]bool, typ.NumField())
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			tags[name] = true
		}
		return tags
	}

	hinted := map[string]bool{}
	for _, r := range mcp.Routes() {
		if !strings.Contains(r.Description, marker) {
			continue
		}
		hinted[r.Tool] = true
		typ, ok := structs[r.Tool]
		if !ok {
			t.Errorf("tool %q names a body but has no request struct in this test: add it to structs", r.Tool)
			continue
		}
		tags := tagsOf(typ)
		for _, m := range braces.FindAllStringSubmatch(r.Description, -1) {
			for _, part := range strings.FieldsFunc(m[1], func(c rune) bool { return c == ',' || c == '|' }) {
				key := strings.TrimSpace(part)
				key = strings.TrimSuffix(key, "?")
				key = strings.TrimSuffix(key, "...")
				if key == "" {
					continue
				}
				if !tags[key] {
					t.Errorf("tool %q names body key %q, but %s decodes no such field (no %q json tag): fix the description in internal/mcp/tools.go — the handler's struct is the contract, the description is what changes",
						r.Tool, key, typ, key)
				}
			}
		}
	}

	for tool := range structs {
		if !hinted[tool] {
			t.Errorf("stale structs entry %q: no tool description names a body for it anymore — remove the entry, or fix the description in internal/mcp/tools.go", tool)
		}
	}
}

// TestMCPProjectJiraNamesEveryProbeReason keeps project_jira's reason list
// closed over what the probe can answer (review F4 on #943): every reason
// jiraMessages renders is one the description must name, or an agent reads
// the vocabulary as closed without it.
func TestMCPProjectJiraNamesEveryProbeReason(t *testing.T) {
	t.Parallel()
	var desc string
	for _, r := range mcp.Routes() {
		if r.Tool == "project_jira" {
			desc = r.Description
		}
	}
	if desc == "" {
		t.Fatal("no project_jira tool")
	}
	for reason := range jiraMessages {
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(reason) + `\b`).MatchString(desc) {
			t.Errorf("project_jira's description does not name reason %q", reason)
		}
	}
}
