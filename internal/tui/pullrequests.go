package tui

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

// The pull-requests takeover (§15 view 7, task 052.6).
//
// It lists the selected project's pull requests, with the task that claims
// each row (task 132.11, superseding 052.6's cross-project, grouped screen):
// the project is the root (task 132 decision 1), so a switch swaps the list,
// and a project without a usable GitHub integration shows its probe's reason
// in place of rows rather than closing the screen.
//
// It makes no GitHub call of its own: every row here came from the daemon,
// which owns every call it makes on a client's behalf. What the TUI adds is
// the two writes to vincent's own column (link and unlink) and a hand-off to
// a browser.

// eventTaskGitHubPullChanged is the durable event the daemon writes when a
// task's pull-request link is applied or removed (§13.3) — the reconciler
// tick this screen re-renders on rather than leaving a stale list.
const eventTaskGitHubPullChanged = "task.github_pull_changed"

// githubProject pairs a registered project with its §13.2 capability probe.
// There is no stored notion of a "GitHub project": it is derived from the
// origin remote plus a credential probe, which is exactly why the probe is
// its own endpoint rather than three more fields on the project DTO.
type githubProject struct {
	project apiclient.Project
	status  apiclient.GitHubStatus
}

// githubProbeMsg carries the whole fan-out of probes, every project's answer
// whether yes or no: the nav row follows the selected project's (task
// 132.11), the takeover shows a no's reason, and the project overview's
// GitHub cell reads all of them (task 132 decision 44). It is one message
// rather than one per project so the gated rows do not flicker as answers
// trickle in.
type githubProbeMsg struct {
	projects []githubProject
	// err is the project listing failing, which is not the same as every
	// probe saying no — the difference is between "no GitHub projects" and
	// "could not ask".
	err error
	// seq is the root's number for the fan-out (probeSeq): a newer one
	// applied first makes this one stale. Zero is untracked, as a loadStamp.
	seq uint64
}

// githubStatusFor is the probe answer for project id among probes, and
// whether there is one.
func githubStatusFor(probes []githubProject, id int64) (apiclient.GitHubStatus, bool) {
	for _, gp := range probes {
		if gp.project.ID == id {
			return gp.status, true
		}
	}
	return apiclient.GitHubStatus{}, false
}

// probeGitHubCmd asks every registered project whether its GitHub
// integration is usable, concurrently. The daemon's short cache absorbs the
// repeat cost, which is the reason §13.2 gives for the probe being cheap
// enough to ask per project.
func probeGitHubCmd(client *apiclient.Client, seq uint64) tea.Cmd {
	if client == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		projects, err := client.ListProjects(ctx)
		if err != nil {
			return githubProbeMsg{err: err, seq: seq}
		}
		out := make([]githubProject, len(projects))
		var wg sync.WaitGroup
		for i, project := range projects {
			out[i] = githubProject{project: project}
			wg.Add(1)
			go func() {
				defer wg.Done()
				// A probe that fails is "not available": a nav row offered on
				// the strength of a question nobody could answer leads to a
				// screen that then cannot list anything.
				status, err := client.ProjectGitHub(ctx, project.ID)
				if err == nil {
					out[i].status = status
				}
			}()
		}
		wg.Wait()
		return githubProbeMsg{projects: out, seq: seq}
	}
}

// Pull-requests messages.
type (
	prRefreshMsg struct{}
	// prLoadedMsg is one whole screen's worth: the selected project's
	// listing or the reason it failed, plus that project's task rows, which
	// the claiming column and the pickers read from.
	prLoadedMsg struct {
		stamp loadStamp
		pulls []apiclient.GitHubPullRequest
		err   string
		tasks []apiclient.Task
	}
	// prLinkedMsg reports a completed link or unlink.
	prLinkedMsg struct {
		taskID int64
		number int
		unlink bool
		err    error
	}
)

// prRow is one selectable line: a pull request in the selected project.
type prRow struct {
	pull apiclient.GitHubPullRequest
}

// unlinkPrompt is the inline confirmation. It says the refusal is sticky
// because that is what DELETE does: the reconciler reads the suppression and
// will not re-apply the link on its next tick. A prompt that said "clear"
// would be lying.
type unlinkPrompt struct {
	taskID int64
	number int
	text   string
}

// pullRequestsView is §15's view 7.
type pullRequestsView struct {
	// projectScope is the root's selected project (task 132.2). A switch
	// reloads, and stamps drops a load issued for the previous project or
	// overtaken by a newer one (task 132.5).
	projectScope
	stamps loadStamps
	// noProjects is a listing that came back empty. A selection of 0 means
	// "no project registered" only then; before the first listing it is a
	// selection not resolved yet (review F9 on the chats board).
	noProjects bool

	client *apiclient.Client
	now    func() time.Time

	// probes is what the root's probe fan-out found, for every project. The
	// view does not probe: the root does, because the nav row that reaches
	// this screen is gated on the same answer. Whether the selected project
	// is in it at all is the difference between "asking" and "no" (github).
	probes []githubProject

	pulls []apiclient.GitHubPullRequest
	// loadErr is the listing's failure, the daemon's sentence for it — the
	// 409 an integration that stopped working answers with.
	loadErr string
	tasks   []apiclient.Task

	loaded   bool
	loading  bool
	lastLoad time.Time

	cursor int
	// sticky is the selected pull request's identity, which a re-list and a
	// filter change keep the cursor on (#1058).
	sticky string

	filter    textField
	filtering bool

	// picker is the link picker, offering the selected project's tasks:
	// POST takes a bare number and the daemon resolves the repo from the
	// task's project, so a task from another project would link that
	// project's repo to a number that means something else there.
	picker     *picker
	pickerPull int
	pickerRepo string
	// pickerCreate distinguishes the two pickers this screen opens. `l`
	// links the selected pull request to a task; `P` picks a task with no
	// pull request and opens the workspace's form for it (task 069). One
	// picker widget, two intents, because they differ only in which tasks
	// they offer and what choosing one does.
	pickerCreate bool
	confirm      *unlinkPrompt
	// state is the listing's `state=` parameter, cycled by `s` (task 064
	// decision 9). It starts at `open` — 052's default and still the answer
	// to the question this screen usually asks.
	state string
	// statusPoster is where the screen's results and notes go (#1164).
	statusPoster
	refreshWait bool

	width, height int
	// termW is the terminal's width, hits the wide layout's cards, checks the
	// checks read for its preview, and checksArmed the read waiting for the
	// selection to rest (mgmtscreens.go).
	termW int
	hits  []mgmtHit
	// laneEdges is where the last wide render put its columns: column c
	// spans [laneEdges[c], laneEdges[c+1]), so the wheel can find the one
	// under the pointer even when it is empty of cards (#1143).
	laneEdges   [pullColumnCount + 1]int
	checks      map[int64]pullChecks
	checksArmed int64
}

func newPullRequestsView() *pullRequestsView {
	fi := newTextField()
	fi.SetPlaceholder("filter by number, title or branch")
	fi.SetPrompt("/")
	v := &pullRequestsView{now: time.Now, filter: fi, state: pullStates[0]}
	v.reload = v.loadCmd
	return v
}

func (v *pullRequestsView) title() string { return "Pull requests" }

// setClient takes the connection as it comes up and again after a reconnect.
// It re-lists rather than waiting for the next probe: a reconnect is exactly
// when what GitHub said last is most likely to be stale.
func (v *pullRequestsView) setClient(c *apiclient.Client) tea.Cmd {
	v.client = c
	return v.loadCmd()
}

// setProjects records whether any project is registered (projectListAware).
// The root hands it only a listing that succeeded.
func (v *pullRequestsView) setProjects(ps []apiclient.Project) { v.noProjects = len(ps) == 0 }

// setProject wraps projectScope's: a switch empties the list before the
// reload goes out (task 132.11), so the rows of the project just left are
// never shown under the name of the one just chosen. The filter text and
// the state stay; a picker or a confirmation about the old rows does not.
func (v *pullRequestsView) setProject(p projectSel) tea.Cmd {
	if p.id != v.project.id {
		v.pulls, v.tasks, v.loadErr, v.loaded = nil, nil, "", false
		v.lastLoad = time.Time{}
		v.cursor = 0
		v.picker, v.confirm = nil, nil
	}
	return v.projectScope.setProject(p)
}

// github is the selected project's probe answer, and whether one has landed.
func (v *pullRequestsView) github() (apiclient.GitHubStatus, bool) {
	return githubStatusFor(v.probes, v.project.id)
}

// usable is whether the selected project may be listed: its probe said yes.
func (v *pullRequestsView) usable() bool {
	st, ok := v.github()
	return ok && st.Available
}

// promptKeys names the unlink question's answers while it is up: the
// question owns the keyboard until answered, and the footer shows only those
// (#790, review F2).
func (v *pullRequestsView) promptKeys() promptAnswers {
	if v.picker == nil && v.confirm != nil {
		return promptHint("y", "unlink", "n", "no")
	}
	return nil
}

// capturesInput is true while the filter is typed into, while the unlink
// question is up — it owns the keyboard until answered (#1162), so `n` must
// answer it and `q` wait, rather than reach the root's New task and quit with
// it still armed (review F2) — and while the picker's filter or free text is being typed into.
func (v *pullRequestsView) capturesInput() bool {
	if v.filtering || v.confirm != nil {
		return true
	}
	// The picker owns the keyboard only while its filter or free-text entry
	// is being typed into; its list is single-key like the confirmations.
	return v.picker != nil && (v.picker.filtering || v.picker.editing)
}

func (v *pullRequestsView) paste(text string) tea.Cmd {
	if v.picker != nil {
		return v.picker.paste(text)
	}
	if !v.filtering {
		return nil
	}
	var cmd tea.Cmd
	v.filter, cmd = v.filter.Update(tea.PasteMsg{Content: text})
	return cmd
}

func (v *pullRequestsView) update(msg tea.Msg) (panel, tea.Cmd) {
	p, cmd := v.route(msg)
	return p, tea.Batch(cmd, v.checksCmd())
}

func (v *pullRequestsView) route(msg tea.Msg) (panel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		v.width, v.height, v.termW = msg.Width, msg.Height, msg.Width
		return v, nil
	case pullChecksDueMsg:
		return v, v.checksDue(msg.taskID)
	case pullChecksMsg:
		v.applyChecks(msg)
		return v, nil
	case tea.MouseClickMsg:
		// Both layouts record where their rows are (#1064): the narrow table
		// as well as the wide cards.
		if i, ok := mgmtHitAt(v.hits, msg); ok && v.confirm == nil && v.picker == nil {
			v.cursor = i
			v.sticky = v.currentKey()
		}
		return v, nil
	case tea.MouseWheelMsg:
		// The wheel moves the selection, as on the other lists (#1064); a
		// question or a picker owns it while it is up.
		if v.confirm == nil && v.picker == nil {
			delta := 1
			if msg.Button == tea.MouseWheelUp {
				delta = -1
			}
			if v.wide() {
				v.wheelPullLane(msg.X, delta)
			} else {
				v.cursor = min(max(v.cursor+delta, 0), max(len(v.rows())-1, 0))
			}
			v.sticky = v.currentKey()
		}
		return v, nil
	case githubProbeMsg:
		return v, v.applyProbe(msg)
	case viewActivatedMsg:
		if msg.id == viewPullRequests {
			// A view that was off-screen through a burst of events opens on
			// what it last fetched; refetching on activation is what keeps
			// "off-screen" from meaning "stale".
			return v, v.loadCmd()
		}
		return v, nil
	case prRefreshMsg:
		v.refreshWait = false
		return v, v.loadCmd()
	case prLoadedMsg:
		v.applyLoaded(msg)
		return v, nil
	case prLinkedMsg:
		return v, v.applyLinked(msg)
	case openedURLMsg:
		v.applyOpened(msg)
		return v, nil
	case noteMsg:
		return v, v.updateNote(msg.note)
	case tea.KeyPressMsg:
		return v.updateKey(msg)
	}
	return v, nil
}

// applyProbe records what the root found. The selected project's answer
// turning to yes reloads — a reconnect re-probes, and a project whose
// credentials came back is one this screen could not list before — and
// turning to no drops its rows, which the reason then stands in for.
func (v *pullRequestsView) applyProbe(msg githubProbeMsg) tea.Cmd {
	if msg.err != nil {
		// Could not ask is not "no": the last answer stands (the root's
		// reason for the nav row, applied here).
		return nil
	}
	was := v.usable()
	v.probes = msg.projects
	switch now := v.usable(); {
	case now && !was:
		return v.loadCmd()
	case !now:
		// A listing still in flight is dropped with the rows: it was asked
		// while the answer was yes, and landing now would install rows, and
		// a task list for `P`, behind a reason that says there are none.
		v.stamps.drop(v.project.id)
		v.pulls, v.tasks, v.loadErr, v.loaded, v.loading = nil, nil, "", false, false
		v.picker, v.confirm = nil, nil
		v.clampCursor()
	}
	return nil
}

// loadCmd fetches the selected project's listing and its task rows, which
// the claiming column reads: one ListGitHubPulls and one ListTasks per load
// (task 132.11). With no project selected, or one whose probe has not said
// yes, it fetches nothing — the reason is what the screen shows instead.
func (v *pullRequestsView) loadCmd() tea.Cmd {
	client := v.client
	if client == nil || v.project.id == 0 || !v.usable() {
		v.stamps.drop(v.project.id)
		v.loading = false
		return nil
	}
	v.loading = true
	pid := v.project.id
	state := v.state
	stamp := v.stamps.next(pid)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		msg := prLoadedMsg{stamp: stamp}
		pulls, err := client.ListGitHubPulls(ctx, pid, apiclient.GitHubPullsOptions{State: state})
		if err != nil {
			msg.err = githubReasonMessage(err)
		}
		msg.pulls = pulls
		// The claiming column names a task, and a name is worth more than an
		// id. The listing failing is not a reason to hide the pull requests.
		tasks, err := client.ListTasks(ctx, apiclient.ListTasksOptions{ProjectID: pid})
		if err == nil {
			msg.tasks = cleanTasks(tasks)
		}
		return msg
	}
}

// githubReasonMessage is the sentence a failed listing puts on the screen.
// The daemon's 409 carries its named reason in details and the sentence in
// the message, and the message is what a human reads.
func githubReasonMessage(err error) string {
	var apiErr *apiclient.Error
	if errors.As(err, &apiErr) {
		if apiErr.Message != "" {
			return apiErr.Message
		}
		if reason := apiErr.Details["reason"]; reason != "" {
			return reason
		}
	}
	return errString(err)
}

func (v *pullRequestsView) applyLoaded(msg prLoadedMsg) {
	if !v.stamps.accepts(msg.stamp) {
		return // an older load landing late, or one for the previous project
	}
	v.stamps.apply(msg.stamp)
	v.loadFailed = msg.err != ""
	v.loading = false
	v.loaded = true
	v.lastLoad = v.now()
	// Every task event re-lists: the pull request under the cursor is kept by
	// identity, not by index, so a, l or u act on the one that was selected
	// (#1058).
	sel := v.selectedKey()
	v.pulls, v.loadErr = msg.pulls, msg.err
	if msg.tasks != nil {
		v.tasks = msg.tasks
	}
	v.reselect(sel)
}

func (v *pullRequestsView) scheduleRefresh() tea.Cmd {
	if v.refreshWait {
		return nil
	}
	v.refreshWait = true
	return tea.Tick(refreshDebounce, func(time.Time) tea.Msg { return prRefreshMsg{} })
}

// updateNote re-lists on the events that change what is on screen: a
// reconciler tick that linked or unlinked a pull request, and any task event,
// which moves the claiming column's titles and states.
func (v *pullRequestsView) updateNote(n apiclient.Note) tea.Cmd {
	ev, ok := n.(apiclient.EventNote)
	if !ok || !forProject(ev.Event, v.project.id) {
		return nil
	}
	if ev.Event.Type == eventTaskGitHubPullChanged || isTaskEvent(ev.Event.Type) {
		return v.scheduleRefresh()
	}
	return nil
}

func (v *pullRequestsView) updateKey(msg tea.KeyPressMsg) (panel, tea.Cmd) {
	// A key that is not typing into the filter may have moved the cursor:
	// what it rests on is now the selection (#1058). A filter keystroke
	// leaves the selection where it was, so a pull request the filter hid
	// comes back under the cursor when it is cleared.
	if !v.filtering {
		defer func() { v.sticky = v.currentKey() }()
	}
	if v.picker != nil {
		return v.updatePickerKey(msg)
	}
	if v.confirm != nil {
		return v.updateConfirmKey(msg)
	}
	if v.filtering {
		switch msg.String() {
		case "esc":
			sel := v.selectedKey()
			v.filtering = false
			v.filter.SetValue("")
			v.filter.Blur()
			v.reselect(sel)
			return v, nil
		case "enter":
			v.filtering = false
			v.filter.Blur()
			return v, nil
		}
		var cmd tea.Cmd
		sel := v.selectedKey()
		v.filter, cmd = v.filter.Update(msg)
		v.reselect(sel)
		return v, cmd
	}

	if v.wide() {
		switch msg.String() {
		case "up", "k":
			v.movePullCard(-1)
			return v, nil
		case "down", "j":
			v.movePullCard(1)
			return v, nil
		case "left":
			v.movePullColumn(-1)
			return v, nil
		case "right":
			v.movePullColumn(1)
			return v, nil
		}
	}
	switch msg.String() {
	case "up", "k":
		v.cursor = max(v.cursor-1, 0)
		return v, nil
	case "down", "j":
		v.cursor = min(v.cursor+1, max(len(v.rows())-1, 0))
		return v, nil
	// The fixed list keys (#804 PL-9): a long listing's ends are one key
	// away, and a page is the rows the screen shows.
	case "home":
		v.cursor = 0
		return v, nil
	case "end":
		v.cursor = max(len(v.rows())-1, 0)
		return v, nil
	case "pgup":
		v.cursor -= v.pageRows()
		v.clampCursor()
		return v, nil
	case "pgdown":
		v.cursor += v.pageRows()
		v.clampCursor()
		return v, nil
	case opKey(keymap.Filter):
		v.filtering = true
		v.filter.Focus()
		return v, nil
	case "esc":
		// One layer per press (§15): a committed filter clears first; with
		// nothing left, the takeover closes. A note is gone already — the
		// root drops it on any key (#1164).
		if v.filter.Value() != "" {
			sel := v.selectedKey()
			v.filter.SetValue("")
			v.reselect(sel)
			return v, nil
		}
		return v, backToTab
	case opKey(keymap.Refresh):
		v.checks = nil
		return v, v.loadCmd()
	case opKey(keymap.Browser):
		return v, v.openSelected()
	case "enter":
		return v, v.openTask()
	case opKey(keymap.Scope):
		v.cycleState()
		return v, v.loadCmd()
	case opKey(keymap.Add):
		return v, v.createTask()
	case "l":
		v.openLinkPicker()
		return v, nil
	case "P":
		v.openCreatePicker()
		return v, nil
	case "u":
		v.askUnlink()
		return v, nil
	case copyPickKey:
		// The selected pull request's URL, reference, branch and title
		// (#1156), the key every other board copies its row with.
		if row, ok := v.current(); ok {
			return v, openCopyItems(pullCopyItems(row.pull))
		}
		return v, nil
	}
	return v, nil
}

// pullStates is the cycle `s` walks (task 064 decision 9). `open` stays the
// default, so 052's objection — do not pull a repository's whole pull-request
// history to answer one question — is not reopened, only made a choice: acting
// on a merged pull request and redoing a reverted one are real cases, and this
// screen is now where a task is created from.
var pullStates = []string{"open", "closed", "all"}

func (v *pullRequestsView) cycleState() {
	for i, s := range pullStates {
		if s == v.state {
			v.state = pullStates[(i+1)%len(pullStates)]
			v.status().result("listing "+v.state+" pull requests…", false)
			return
		}
	}
	v.state = pullStates[0]
}

// createTask opens the new-task form seeded with the selected pull request
// (task 064). The TUI computes no prefill and makes no GitHub call: it hands
// the form a project and a number, and the form asks the daemon for the
// prefill against the workflow it ends up on — 035 decision 2, unchanged.
//
// A row another task already claims is refused here rather than at the create
// call. Two live tasks cannot hold one branch (decision 4), and saying so on
// the row that shows the claim is more use than a 400 three screens later.
func (v *pullRequestsView) createTask() tea.Cmd {
	row, ok := v.current()
	if !ok {
		return nil
	}
	if row.pull.TaskID != nil {
		v.status().note("pull request #"+strconv.Itoa(row.pull.Number)+
			" is already claimed by task "+strconv.FormatInt(*row.pull.TaskID, 10)+
			" — press enter to open it", true)
		return nil
	}
	if strings.TrimSpace(row.pull.HeadBranch) == "" {
		v.status().note("pull request #"+strconv.Itoa(row.pull.Number)+
			" names no head branch, so there is no branch to run a task on", true)
		return nil
	}
	pull, pid := row.pull, v.project.id
	return func() tea.Msg {
		return newTaskFromPullMsg{projectID: pid, pull: &pull}
	}
}

// openSelected hands the row's URL to a browser. The URL is GitHub's own,
// served on the row; nothing is constructed here.
func (v *pullRequestsView) openSelected() tea.Cmd {
	row, ok := v.current()
	if !ok {
		return nil
	}
	v.status().result("opening "+row.pull.URL+"…", false)
	return openURLCmd(row.pull.URL)
}

func (v *pullRequestsView) applyOpened(msg openedURLMsg) {
	if msg.err != nil {
		v.status().result(openFailure(msg), true)
		return
	}
	v.status().clear()
}

// openTask jumps to the workspace of the task that claims the row. A row no
// task claims has nowhere to go, and enter is deliberately not overloaded
// into "link this one": the link key is its own, and a key that means two
// unrelated things depending on the row is worse than one that sometimes
// does nothing.
func (v *pullRequestsView) openTask() tea.Cmd {
	row, ok := v.current()
	if !ok {
		return nil
	}
	if row.pull.TaskID == nil {
		// Nothing to open: say which keys give it a task (#1064).
		v.status().note("no task claims this pull request — "+opName(keymap.Add)+" creates one from it, l links an existing one", false)
		return nil
	}
	id := *row.pull.TaskID
	state := ""
	if t, found := v.taskByID(id); found {
		state = t.State
	}
	pid := v.project.id
	return func() tea.Msg { return selectTaskMsg{id: id, state: state, projectID: pid} }
}

// openLinkPicker offers the selected project's tasks (decision 5), which is
// the row's project.
func (v *pullRequestsView) openLinkPicker() {
	row, ok := v.current()
	if !ok {
		return
	}
	v.pickerCreate = false
	v.pickerPull = row.pull.Number
	v.pickerRepo = row.pull.Repo
	v.picker = newPicker(0, "task in "+v.project.name, v.taskOptions(), false, "")
}

// openCreatePicker is `P`: the tasks that could have a pull request and do
// not (task 069).
//
// This screen has no task rows and is not given any: its question is "what is
// open in this project", and a task with no pull request is not an open pull
// request. So the offer arrives as a picker, and choosing a task
// opens that task's workspace with the form up — the workspace is still where
// the offer to create lives (052 decision 6), widened rather than reversed.
//
// Eligibility is branch-and-no-live-link and nothing more (decision 4). A
// task whose push will be refused, or whose branch is somebody else's head,
// is offered and told by the push or the create failing with a named reason,
// rather than filtered out here on a guess.
func (v *pullRequestsView) openCreatePicker() {
	options := v.createOptions()
	if len(options) == 0 {
		v.status().note("no task here has a branch without a pull request", true)
		return
	}
	v.pickerCreate = true
	v.picker = newPicker(0, "task to open a pull request for", options, false, "")
}

// createOptions is `P`'s rows: every task in the selected project that has a
// branch and no live link. It is not about a row — there may be no row at
// all — and the project is the only one on screen (task 132.11).
func (v *pullRequestsView) createOptions() []pickerOption {
	claimed := map[int64]bool{}
	for _, row := range v.pulls {
		if row.TaskID != nil {
			claimed[*row.TaskID] = true
		}
	}
	rows := make([]apiclient.Task, 0, len(v.tasks))
	for _, t := range v.tasks {
		if t.BranchName != "" && !claimed[t.ID] && t.ProjectID == v.project.id {
			rows = append(rows, t)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID > rows[j].ID })
	out := make([]pickerOption, 0, len(rows))
	for _, t := range rows {
		out = append(out, pickerOption{
			value: strconv.FormatInt(t.ID, 10),
			label: "#" + strconv.FormatInt(t.ID, 10) + "  " + t.Title,
			note:  stateWords(t.State) + " · " + t.BranchName,
		})
	}
	return out
}

// taskOptions is the picker's rows: this project's tasks, newest first, with
// the branch beside each — the branch is what a pull request's head is
// matched against, so it is the field that makes the right task obvious.
func (v *pullRequestsView) taskOptions() []pickerOption {
	rows := make([]apiclient.Task, 0, len(v.tasks))
	for _, t := range v.tasks {
		if t.ProjectID == v.project.id {
			rows = append(rows, t)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID > rows[j].ID })
	out := make([]pickerOption, 0, len(rows))
	for _, t := range rows {
		note := t.State
		if t.BranchName != "" {
			note += " · " + t.BranchName
		}
		out = append(out, pickerOption{
			value: strconv.FormatInt(t.ID, 10),
			label: "#" + strconv.FormatInt(t.ID, 10) + "  " + t.Title,
			note:  note,
		})
	}
	return out
}

func (v *pullRequestsView) updatePickerKey(msg tea.KeyPressMsg) (panel, tea.Cmd) {
	res := v.picker.update(msg)
	var cmd tea.Cmd
	if res.chosen {
		if id, err := strconv.ParseInt(res.value, 10, 64); err == nil {
			if v.pickerCreate {
				cmd = v.openTaskWithPRForm(id)
			} else {
				cmd = v.linkCmd(id, v.pickerPull)
			}
		}
	}
	if res.closed {
		v.picker = nil
	}
	return v, tea.Batch(res.cmd, cmd)
}

// openTaskWithPRForm navigates to a task's workspace and asks it to open the
// pull-request form. The form is not rebuilt here: it needs the daemon's
// prefill for that task, which the workspace fetches on open anyway, and a
// second copy of it on this screen would be a second thing to keep correct.
func (v *pullRequestsView) openTaskWithPRForm(taskID int64) tea.Cmd {
	state, pid := "", int64(0)
	if t, found := v.taskByID(taskID); found {
		state, pid = t.State, t.ProjectID
	}
	return func() tea.Msg { return selectTaskMsg{id: taskID, state: state, openPR: true, projectID: pid} }
}

func (v *pullRequestsView) linkCmd(taskID int64, number int) tea.Cmd {
	client := v.client
	if client == nil {
		v.status().result("not connected", true)
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		defer cancel()
		_, err := client.LinkGitHubPull(ctx, taskID, number)
		return prLinkedMsg{taskID: taskID, number: number, err: err}
	}
}

// askUnlink opens the confirmation. It names the stickiness because that is
// the part a human cannot see: the row disappears either way, and only one
// of the two outcomes survives the next reconciler tick.
func (v *pullRequestsView) askUnlink() {
	row, ok := v.current()
	if !ok || row.pull.TaskID == nil {
		v.status().note("no task claims this pull request", true)
		return
	}
	v.confirm = &unlinkPrompt{
		taskID: *row.pull.TaskID,
		number: row.pull.Number,
		text: "unlink #" + strconv.Itoa(row.pull.Number) + " from task #" +
			strconv.FormatInt(*row.pull.TaskID, 10) +
			"? the refusal sticks — vincent will not link it again",
	}
}

func (v *pullRequestsView) updateConfirmKey(msg tea.KeyPressMsg) (panel, tea.Cmd) {
	c := v.confirm
	// The shared rule (#1162): a stray key leaves the question up.
	yes, no := confirmAnswer(msg.String())
	if !yes {
		if no {
			v.confirm = nil
		}
		return v, nil
	}
	v.confirm = nil
	client := v.client
	if client == nil {
		v.status().result("not connected", true)
		return v, nil
	}
	return v, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		defer cancel()
		_, err := client.UnlinkGitHubPull(ctx, c.taskID)
		return prLinkedMsg{taskID: c.taskID, number: c.number, unlink: true, err: err}
	}
}

// applyLinked reports the write and re-lists. The daemon publishes
// task.github_pull_changed too, so the refresh is belt and braces — but a
// human who pressed a key is owed an answer that does not depend on a
// stream being up.
func (v *pullRequestsView) applyLinked(msg prLinkedMsg) tea.Cmd {
	verb := "linked"
	if msg.unlink {
		verb = "unlinked"
	}
	if msg.err != nil {
		v.status().result("could not "+strings.TrimSuffix(verb, "ed")+" #"+
			strconv.Itoa(msg.number)+": "+githubReasonMessage(msg.err), true)
		return nil
	}
	v.status().result("#"+strconv.Itoa(msg.number)+" "+verb+" "+
		linkPreposition(msg.unlink)+" task #"+strconv.FormatInt(msg.taskID, 10), false)
	return v.loadCmd()
}

func linkPreposition(unlink bool) string {
	if unlink {
		return "from"
	}
	return "to"
}

// rows is the filtered selection order, the daemon's order within it.
func (v *pullRequestsView) rows() []prRow {
	q := strings.ToLower(strings.TrimSpace(v.filter.Value()))
	out := make([]prRow, 0, len(v.pulls))
	for _, p := range v.pulls {
		if q != "" && !pullMatches(p, q) {
			continue
		}
		out = append(out, prRow{pull: p})
	}
	return out
}

// pullMatches is `/`'s client-side match. The project's name is no longer a
// term (task 132.11): every row is in it.
func pullMatches(p apiclient.GitHubPullRequest, q string) bool {
	hay := strings.ToLower(strings.Join([]string{
		"#" + strconv.Itoa(p.Number), p.Title, p.HeadBranch, p.Repo,
		p.Status(), p.Author,
	}, " "))
	return strings.Contains(hay, q)
}

func (v *pullRequestsView) current() (prRow, bool) {
	rows := v.rows()
	if v.cursor < 0 || v.cursor >= len(rows) {
		return prRow{}, false
	}
	return rows[v.cursor], true
}

// pageRows is how far pgup/pgdown move: the rows the last size leaves
// under the header and above a footer, never less than one.
func (v *pullRequestsView) pageRows() int {
	return max(v.height-4, 1)
}

// prKey is a pull request's identity across re-lists.
func prKey(p apiclient.GitHubPullRequest) string {
	return p.Repo + "#" + strconv.Itoa(p.Number)
}

// selectedKey is the selection's identity: the sticky one, else the row
// under the cursor, "" for none.
func (v *pullRequestsView) selectedKey() string {
	if v.sticky != "" {
		return v.sticky
	}
	return v.currentKey()
}

// currentKey is the identity of the row under the cursor, "" for none.
func (v *pullRequestsView) currentKey() string {
	if r, ok := v.current(); ok {
		return prKey(r.pull)
	}
	return ""
}

// reselect puts the cursor back on key's row when it is still listed, and
// otherwise clamps it where it was (#1058).
func (v *pullRequestsView) reselect(key string) {
	if key != "" {
		for i, r := range v.rows() {
			if prKey(r.pull) == key {
				v.cursor, v.sticky = i, key
				return
			}
		}
	}
	v.clampCursor()
}

func (v *pullRequestsView) clampCursor() {
	v.cursor = min(max(v.cursor, 0), max(len(v.rows())-1, 0))
}

func (v *pullRequestsView) taskByID(id int64) (apiclient.Task, bool) {
	for _, t := range v.tasks {
		if t.ID == id {
			return t, true
		}
	}
	return apiclient.Task{}, false
}
