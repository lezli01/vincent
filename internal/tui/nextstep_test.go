package tui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/lezli01/vincent/internal/apiclient"
)

func waitingTask(state string) apiclient.TaskDetail {
	return apiclient.TaskDetail{
		Task: apiclient.Task{
			ID: 4, Title: "waiting task", State: state, CurrentStep: 0, StepTotal: 2, StepName: "review",
			AvailableActions: []string{
				apiclient.ActionApprove, apiclient.ActionReject, apiclient.ActionSkip, apiclient.ActionCancel,
			},
		},
		WorkflowSteps: []apiclient.WorkflowStep{
			{Index: 0, ID: "review", Type: "manual", Instructions: "Check the release notes by hand."},
			{Index: 1, ID: "ship", Type: "command"},
		},
		Steps: []apiclient.StepRun{{ID: 1, StepIndex: 0, StepID: "review", StepType: "manual", Attempt: 1, State: "running", ResultSummary: "Check the release notes by hand."}},
	}
}

// #1068: a task at a gate gets the pinned card on the other tabs, with the
// gate's instructions and its keys.
func TestPinnedCardForAGate(t *testing.T) {
	v := cardView(t, waitingTask(stateAwaitingGate))
	v.tab = taskTabSteps
	got := ansi.Strip(strings.Join(v.taskFailureCard(100), "\n"))
	for _, want := range []string{"Waiting at a gate for your approval", "Check the release notes by hand.", "a approve", "x reject"} {
		if !strings.Contains(got, want) {
			t.Errorf("gate card misses %q:\n%s", want, got)
		}
	}
}

// #1216: approval views show the daemon's recorded render, not the template.
func TestGateApprovalViewsShowRenderedInstructions(t *testing.T) {
	const raw = "Review task #{{.Task.ID}} on branch {{.Task.BranchName}}."
	const rendered = "Review task #4 on branch vincent/4-review."
	task := waitingTask(stateAwaitingGate)
	task.WorkflowSteps[0].Instructions = raw
	task.Steps[0].ResultSummary = rendered
	// The newest manual attempt, rather than an earlier one, is the one being
	// approved.
	task.Steps[0].ID = 3
	task.Steps = append(task.Steps, apiclient.StepRun{
		ID: 2, StepIndex: 0, StepType: "manual", State: "failed", ResultSummary: "stale instructions",
	})
	v := cardView(t, task)
	overview := ansi.Strip(v.render(120, 50))
	v.tab = taskTabSteps
	pinned := ansi.Strip(strings.Join(v.taskFailureCard(120), "\n"))
	for name, got := range map[string]string{"overview": overview, "workspace": pinned} {
		if !strings.Contains(got, rendered) || strings.Contains(got, "{{.Task.ID}}") || strings.Contains(got, "stale instructions") {
			t.Errorf("%s does not show the live gate render:\n%s", name, got)
		}
	}
	snapshot := ansi.Strip(strings.Join(v.detailLines(120), "\n"))
	if !strings.Contains(snapshot, raw) {
		t.Errorf("Task Details lost the workflow template:\n%s", snapshot)
	}
}

// The gate being approved is the newest manual attempt nobody has decided on.
func TestGateInstructionsUsesTheUndecidedManualAttempt(t *testing.T) {
	finished := time.Now()
	for _, tc := range []struct {
		name string
		runs []apiclient.StepRun
		want string
	}{
		{"waiting", []apiclient.StepRun{
			{ID: 5, StepType: "manual", State: "running", ResultSummary: "current"},
			{ID: 4, StepType: "manual", State: "rejected", ResultSummary: "rejected"},
			{ID: 3, StepType: "command", State: "succeeded", ResultSummary: "command output"},
		}, "current"},
		// A daemon restart finalizes the waiting gate's row and leaves the
		// task at the gate (§12.4).
		{"after a daemon restart", []apiclient.StepRun{
			{ID: 4, StepType: "manual", State: "rejected", ResultSummary: "rejected"},
			{ID: 5, StepType: "manual", State: "interrupted", FinishedAt: &finished, ResultSummary: "current"},
		}, "current"},
		// An earlier gate approved after a restart keeps its `interrupted`
		// row, so the newest one has to win.
		{"a later gate", []apiclient.StepRun{
			{ID: 4, StepType: "manual", State: "interrupted", FinishedAt: &finished, ResultSummary: "older gate"},
			{ID: 9, StepIndex: 1, StepType: "manual", State: "running", ResultSummary: "current"},
		}, "current"},
		// A follow-up's rows sit past the snapshot's end, not at
		// current_step (task 027 decision 2).
		{"a second follow-up round", []apiclient.StepRun{
			{ID: 4, StepIndex: 2, StepType: "manual", State: "approved", ResultSummary: "round one"},
			{ID: 6, StepIndex: 3, StepType: "manual", State: "running", ResultSummary: "current"},
		}, "current"},
		{"an empty render", []apiclient.StepRun{
			{ID: 4, StepType: "manual", State: "rejected", ResultSummary: "rejected"},
			{ID: 5, StepType: "manual", State: "running"},
		}, ""},
		{"no gate row", []apiclient.StepRun{
			{ID: 4, StepType: "manual", State: "approved", ResultSummary: "approved"},
			{ID: 8, StepType: "command", State: "running", ResultSummary: "command output"},
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := waitingTask(stateAwaitingGate)
			task.Steps = tc.runs
			if got := gateInstructions(task); got != tc.want {
				t.Errorf("gate instructions = %q, want %q", got, tc.want)
			}
		})
	}
}

// A restarted daemon leaves the task at its gate with the row finalized, and
// both approval views must still say what is being approved.
func TestGateApprovalViewsSurviveADaemonRestart(t *testing.T) {
	task := waitingTask(stateAwaitingGate)
	finished := time.Now()
	task.Steps[0].State, task.Steps[0].FinishedAt = "interrupted", &finished
	v := cardView(t, task)
	overview := ansi.Strip(v.render(120, 50))
	v.tab = taskTabSteps
	pinned := ansi.Strip(strings.Join(v.taskFailureCard(120), "\n"))
	for name, got := range map[string]string{"overview": overview, "workspace": pinned} {
		if !strings.Contains(got, "Check the release notes by hand.") {
			t.Errorf("%s lost the gate's instructions:\n%s", name, got)
		}
	}
}

func TestGateInstructionsSanitizeRenderedText(t *testing.T) {
	task := waitingTask(stateAwaitingGate)
	task.Steps[0].ResultSummary = "  Review the diff.\a\n\nCheck the log.  "
	if got, want := gateInstructions(task), "Review the diff.\n\nCheck the log."; got != want {
		t.Errorf("gate instructions = %q, want %q", got, want)
	}
	v := cardView(t, task)
	if overview := v.render(120, 50); strings.ContainsRune(overview, '\a') {
		t.Error("the Overview emits the rendered instruction's terminal control")
	}
}

// #1068: a task asking a question gets it pinned, with enter to answer.
func TestPinnedCardForAQuestion(t *testing.T) {
	task := waitingTask(stateAwaitingInput)
	task.AvailableActions = []string{apiclient.ActionAnswer, apiclient.ActionCancel}
	req, err := json.Marshal(apiclient.InputRequest{Kind: "question", Questions: []apiclient.InputQuestion{{Text: "Which database?"}}})
	if err != nil {
		t.Fatal(err)
	}
	task.PendingInput = req
	v := cardView(t, task)
	v.tab = taskTabSteps
	got := ansi.Strip(strings.Join(v.taskFailureCard(100), "\n"))
	for _, want := range []string{"A question is waiting for you", "Which database?", "enter answer"} {
		if !strings.Contains(got, want) {
			t.Errorf("question card misses %q:\n%s", want, got)
		}
	}
	// Not on the Overview, which says it at length.
	v.tab = taskTabOverview
	if card := v.taskFailureCard(100); card != nil {
		t.Error("the Overview pins a card of its own")
	}
}

// #1068: a done task names follow-up and archive on its Overview and in the
// footer.
func TestDoneTaskNamesItsNextSteps(t *testing.T) {
	task := apiclient.TaskDetail{
		Task: apiclient.Task{
			ID: 4, Title: "done task", State: stateDone, CurrentStep: 1, StepTotal: 1,
			AvailableActions: []string{apiclient.ActionFollowUp, apiclient.ActionArchive, apiclient.ActionChat},
		},
		Steps: []apiclient.StepRun{{ID: 1, StepIndex: 0, StepName: "build", Attempt: 1, State: stepSucceeded, ResultSummary: "all green"}},
	}
	got := ansi.Strip(cardView(t, task).render(100, 50))
	for _, want := range []string{"next  F follow up · T chat · A archive", "all green"} {
		if !strings.Contains(got, want) {
			t.Errorf("done Overview misses %q:\n%s", want, got)
		}
	}
	target := taskActions{id: 4, state: stateDone, actions: task.AvailableActions}
	_, hits := buildFooter(160, nil, &actionBar{}, target, attentionTally{}, false, false)
	keys := map[string]bool{}
	for _, h := range hits {
		keys[h.key] = true
	}
	if !keys["F"] {
		t.Error("the footer does not offer F follow up on a done task")
	}
}

// #1068: a P refusal on the Overview lands on the status line.
func TestPullRefusalOnTheOverviewIsOnTheStatusLine(t *testing.T) {
	v := cardView(t, apiclient.TaskDetail{Task: apiclient.Task{ID: 4, State: stateDone, StepTotal: 1}})
	v.openPullCmd()
	if v.detail.actions.status().text != "no pull request is linked to this task" || !v.detail.actions.status().bad {
		t.Fatalf("status = %q", v.detail.actions.status().text)
	}
}

// conditionEndedTask is task 841's shape: survey reported, has-candidates
// exited 1 (allowed), and the any-candidates condition ended the task.
func conditionEndedTask() apiclient.TaskDetail {
	reason := "nonzero_exit"
	guard := "false"
	return apiclient.TaskDetail{
		Task: apiclient.Task{ID: 4, Title: "triage", State: stateDone, CurrentStep: 2, StepTotal: 4},
		Steps: []apiclient.StepRun{
			{
				ID: 1, StepIndex: 0, StepID: "survey", StepName: "survey", Attempt: 1, State: stepSucceeded,
				StatusMessage: ptr("0 of 11 open issue(s) ready for triage"),
			},
			{
				ID: 2, StepIndex: 1, StepID: "has-candidates", StepName: "has-candidates", Attempt: 1, State: "failed",
				FailureReason: &reason, ExitCode: ptr(1),
			},
			{
				ID: 3, StepIndex: 2, StepID: "any-candidates", StepName: "any-candidates", StepType: "condition",
				Attempt: 1, State: stepStateStopped, RenderedIf: &guard,
			},
		},
	}
}

// #1068: the outcome card says a condition ended the task, which, and the
// last status before it; the command the condition read is not a failure.
func TestOutcomeCardSaysAConditionEndedTheTask(t *testing.T) {
	got := ansi.Strip(cardView(t, conditionEndedTask()).render(120, 50))
	for _, want := range []string{
		"■ ended early at step 3 any-candidates — its condition was false",
		"step 2 has-candidates exited 1, which the condition read — not a failure",
		"last status before it  “0 of 11 open issue(s) ready for triage”",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("outcome misses %q:\n%s", want, got)
		}
	}
}

// #1068: an allowed failure is drawn as passed in the pips and the rail.
func TestAllowedFailureIsNotDrawnAsAFailure(t *testing.T) {
	task := conditionEndedTask()
	if pips := ansi.Strip(renderStepPips(task.Task, task.Steps)); strings.Contains(pips, ic("×")) {
		t.Errorf("pips draw the allowed failure as failed: %q", pips)
	}
	if !allowedFailure(task.Task, 1, "failed") {
		t.Error("a done task's failed step is not allowed")
	}
	running := apiclient.Task{State: stateBlocked, CurrentStep: 1, StepTotal: 3}
	if allowedFailure(running, 1, "failed") {
		t.Error("the step a task is blocked on reads as allowed")
	}
}
