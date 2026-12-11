package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lezli01/vincent/internal/gitx"
	"github.com/lezli01/vincent/internal/pathx"
	"github.com/lezli01/vincent/internal/store"
	"github.com/lezli01/vincent/internal/worktree"
)

// projectResponse is the JSON shape of a project (spec §5.1). Optional fields
// render as null: default_workflow null = none, max_parallel_tasks null =
// unlimited.
type projectResponse struct {
	ID               int64   `json:"id"`
	Name             string  `json:"name"`
	Path             string  `json:"path"`
	DefaultBranch    string  `json:"default_branch"`
	DefaultWorkflow  *string `json:"default_workflow"`
	MaxParallelTasks *int    `json:"max_parallel_tasks"`
	BranchTemplate   *string `json:"branch_template"`
	// IssueSource is the project's issue-source binding and its effective
	// provider (task 142.6, §5.1).
	IssueSource projectSourceResponse `json:"issue_source"`
	// SlotsUsed is how many of this project's tasks hold a concurrency slot
	// right now (§11) — `running` or `awaiting_input`, lanes included. It is
	// non-null and 0 when the project holds none, and it is served here so a
	// client renders "used / max_parallel_tasks" without counting rows itself
	// and getting the definition wrong (issue #324).
	SlotsUsed int    `json:"slots_used"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// projectResponse renders p, resolving its issue source's effective provider
// against origin — a local git call per derived project, reused for
// originTTL so a listing does not spawn one per project per refresh.
func (s *Server) projectResponse(ctx context.Context, p *store.Project, slotsUsed int) projectResponse {
	return toProjectResponse(p, slotsUsed, s.renderedIssueProvider(ctx, p))
}

func toProjectResponse(p *store.Project, slotsUsed int, effective string) projectResponse {
	r := projectResponse{
		IssueSource:      toProjectSourceResponse(p.IssueSource, effective),
		ID:               p.ID,
		Name:             p.Name,
		Path:             p.Path,
		DefaultBranch:    p.DefaultBranch,
		MaxParallelTasks: p.MaxParallelTasks,
		SlotsUsed:        slotsUsed,
		CreatedAt:        p.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:        p.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if p.DefaultWorkflow != "" {
		w := p.DefaultWorkflow
		r.DefaultWorkflow = &w
	}
	if p.BranchTemplate != "" {
		t := p.BranchTemplate
		r.BranchTemplate = &t
	}
	return r
}

func (s *Server) handleProjectList(w http.ResponseWriter, r *http.Request) {
	withStats, ok := parseStatsParam(w, r)
	if !ok {
		return
	}
	projects, err := s.deps.Store.ListProjects(r.Context())
	if err != nil {
		s.internalError(w, "list projects", err)
		return
	}
	// One GROUP BY for the whole list rather than a count per row: this is
	// the endpoint the projects view refreshes, and an N+1 here would grow
	// with the number of registered repositories.
	slots, err := s.deps.Store.SlotCountsByProject(r.Context())
	if err != nil {
		// Degraded to zeros with a log line rather than a 500: the rows
		// themselves are in hand, and slots_used is the live decoration on
		// them, not the answer the caller asked for.
		s.deps.Logger.Warn("count slots by project", "error", err)
	}
	if withStats {
		stats, ok := s.projectStats(r.Context())
		out := make([]projectWithStats, 0, len(projects))
		for i := range projects {
			out = append(out, projectWithStats{
				projectResponse: s.projectResponse(r.Context(), &projects[i], slots[projects[i].ID]),
				Stats:           s.toProjectStats(r.Context(), stats, ok, &projects[i]),
			})
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	out := make([]projectResponse, 0, len(projects))
	for i := range projects {
		out = append(out, s.projectResponse(r.Context(), &projects[i], slots[projects[i].ID]))
	}
	writeJSON(w, http.StatusOK, out)
}

type projectCreateRequest struct {
	Path             string  `json:"path"`
	Name             *string `json:"name"`
	DefaultBranch    *string `json:"default_branch"`
	DefaultWorkflow  *string `json:"default_workflow"`
	MaxParallelTasks *int    `json:"max_parallel_tasks"`
	// BranchTemplate is this project's branch convention (task 001, §5.3). It is
	// parsed here rather than at task creation, so a broken template fails where
	// it was written instead of on every task from then on.
	BranchTemplate *string `json:"branch_template"`
	// IssueSource is the project's issue-source binding (task 142.6);
	// absent or null derives it from origin.
	IssueSource json.RawMessage `json:"issue_source"`
}

func (s *Server) handleProjectCreate(w http.ResponseWriter, r *http.Request) {
	var req projectCreateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	path, msg := s.validateRepoPath(ctx, req.Path)
	if msg != "" {
		writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
		return
	}
	existing, err := s.deps.Store.ListProjects(ctx)
	if err != nil {
		s.internalError(w, "list projects", err)
		return
	}
	if dup := findSameRepo(existing, path, 0); dup != nil {
		writeError(w, http.StatusBadRequest, CodeValidationFailed,
			fmt.Sprintf("repository %s is already registered as project %q (id %d)", path, dup.Name, dup.ID))
		return
	}

	name := filepath.Base(path)
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
	}
	if msg := validateName(existing, name, 0); msg != "" {
		writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
		return
	}

	var branch string
	if req.DefaultBranch != nil {
		branch = *req.DefaultBranch
		if msg := s.validateLocalBranch(ctx, path, branch); msg != "" {
			writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
			return
		}
	} else {
		branch, err = s.detectDefaultBranch(ctx, path)
		if err != nil {
			writeError(w, http.StatusBadRequest, CodeValidationFailed, err.Error())
			return
		}
	}

	p := store.Project{Name: name, Path: path, DefaultBranch: branch}
	if req.DefaultWorkflow != nil {
		p.DefaultWorkflow = *req.DefaultWorkflow
	}
	if req.MaxParallelTasks != nil {
		if msg := validateMaxParallel(*req.MaxParallelTasks); msg != "" {
			writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
			return
		}
		p.MaxParallelTasks = req.MaxParallelTasks
	}
	if req.BranchTemplate != nil {
		tmpl := strings.TrimSpace(*req.BranchTemplate)
		if msg := validateBranchTemplate(tmpl); msg != "" {
			writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
			return
		}
		p.BranchTemplate = tmpl
	}
	src, msg := decodeIssueSource(req.IssueSource)
	if msg == "" {
		s.warnJiraMapping(req.IssueSource)
	}
	if msg != "" {
		writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
		return
	}
	p.IssueSource = src
	if err := s.deps.Store.CreateProject(ctx, &p); err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: projects.name") {
			writeError(w, http.StatusBadRequest, CodeValidationFailed,
				fmt.Sprintf("project name %q is already in use; pass a different name", name))
			return
		}
		s.internalError(w, "create project", err)
		return
	}
	s.projectsChanged()
	// A project registered one statement ago owns no task, so its slot count
	// is 0 by construction — the field is filled here anyway so a client
	// never has to ask which responses carry it.
	writeJSON(w, http.StatusCreated, s.projectResponse(ctx, &p, 0))
}

func (s *Server) handleProjectGet(w http.ResponseWriter, r *http.Request) {
	withStats, ok := parseStatsParam(w, r)
	if !ok {
		return
	}
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	resp := s.projectResponse(r.Context(), p, s.projectSlots(r.Context(), p.ID))
	if withStats {
		stats, ok := s.projectStats(r.Context())
		writeJSON(w, http.StatusOK, projectWithStats{projectResponse: resp, Stats: s.toProjectStats(r.Context(), stats, ok, p)})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// projectSlots counts one project's §11 slot holders for the response field.
// A failed count degrades to 0 with a log line, the same way /v1/info's does:
// the project row is already in hand, and a live decoration on it must not
// turn a successful read into a 500.
func (s *Server) projectSlots(ctx context.Context, id int64) int {
	n, err := s.deps.Store.CountSlotHoldersByProject(ctx, id)
	if err != nil {
		s.deps.Logger.Warn("count project slots", "project", id, "error", err)
		return 0
	}
	return n
}

// projectPatchRequest distinguishes absent, null, and set fields: absent =
// unchanged, null = clear where the field is optional (T1.5 decision).
type projectPatchRequest struct {
	Name             opt[string] `json:"name"`
	Path             opt[string] `json:"path"`
	DefaultBranch    opt[string] `json:"default_branch"`
	DefaultWorkflow  opt[string] `json:"default_workflow"`
	MaxParallelTasks opt[int]    `json:"max_parallel_tasks"`
	BranchTemplate   opt[string] `json:"branch_template"`
	// IssueSource replaces the whole binding; null resets it to derive
	// (task 142.6). It is decoded strictly by decodeIssueSource.
	IssueSource opt[json.RawMessage] `json:"issue_source"`
}

func (s *Server) handleProjectPatch(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	var req projectPatchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	oldSource, oldEff := p.IssueSource, s.effectiveIssueProvider(ctx, p)
	for field, o := range map[string]interface{ isNull() bool }{
		"name": req.Name, "path": req.Path, "default_branch": req.DefaultBranch,
	} {
		if o.isNull() {
			writeError(w, http.StatusBadRequest, CodeValidationFailed, field+" cannot be null")
			return
		}
	}

	existing, err := s.deps.Store.ListProjects(ctx)
	if err != nil {
		s.internalError(w, "list projects", err)
		return
	}
	if req.Name.set {
		name := strings.TrimSpace(req.Name.val)
		if msg := validateName(existing, name, p.ID); msg != "" {
			writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
			return
		}
		p.Name = name
	}
	branchChecked := false
	if req.Path.set {
		path, msg := s.validateRepoPath(ctx, req.Path.val)
		if msg != "" {
			writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
			return
		}
		if dup := findSameRepo(existing, path, p.ID); dup != nil {
			writeError(w, http.StatusBadRequest, CodeValidationFailed,
				fmt.Sprintf("repository %s is already registered as project %q (id %d)", path, dup.Name, dup.ID))
			return
		}
		p.Path = path
		branchChecked = true // repoint must re-prove the branch invariant
	}
	if req.DefaultBranch.set {
		p.DefaultBranch = req.DefaultBranch.val
		branchChecked = true
	}
	if branchChecked {
		if msg := s.validateLocalBranch(ctx, p.Path, p.DefaultBranch); msg != "" {
			if req.Path.set && !req.DefaultBranch.set {
				msg += " (repointing to a repo without the stored default branch; pass default_branch in the same request)"
			}
			writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
			return
		}
	}
	if req.DefaultWorkflow.set {
		if req.DefaultWorkflow.null {
			p.DefaultWorkflow = ""
		} else {
			p.DefaultWorkflow = req.DefaultWorkflow.val
		}
	}
	if req.MaxParallelTasks.set {
		if req.MaxParallelTasks.null {
			p.MaxParallelTasks = nil
		} else {
			if msg := validateMaxParallel(req.MaxParallelTasks.val); msg != "" {
				writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
				return
			}
			v := req.MaxParallelTasks.val
			p.MaxParallelTasks = &v
		}
	}
	if req.BranchTemplate.set {
		// null and "" both mean "inherit config.yaml again", which is how a
		// project's convention is removed without inventing a delete endpoint.
		tmpl := ""
		if !req.BranchTemplate.null {
			tmpl = strings.TrimSpace(req.BranchTemplate.val)
		}
		if msg := validateBranchTemplate(tmpl); msg != "" {
			writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
			return
		}
		p.BranchTemplate = tmpl
	}
	if req.IssueSource.set {
		src, msg := decodeIssueSource(req.IssueSource.val)
		if msg == "" {
			s.warnJiraMapping(req.IssueSource.val)
		}
		if req.IssueSource.null {
			src, msg = store.IssueSource{}, ""
		}
		if msg != "" {
			writeError(w, http.StatusBadRequest, CodeValidationFailed, msg)
			return
		}
		p.IssueSource = src
	}
	// A rebind — the effective provider, the Jira site or the set of Jira
	// projects changed, including by repointing path at a repository with
	// another origin — abandons the old provider's remotes in the update's
	// own transaction (task 142.6 decision 4), but for those of the Jira
	// projects the binding still names (task 146 decision 4).
	var rebind *store.Rebind
	if newEff := s.effectiveIssueProvider(ctx, p); issueSourceRebound(oldEff, newEff, oldSource, p.IssueSource) {
		rebind = rebindFor(oldEff, newEff, oldSource, p.IssueSource)
	}
	if err := s.deps.Store.UpdateProjectRebind(ctx, p, rebind); err != nil {
		s.internalError(w, "update project", err)
		return
	}
	s.projectsChanged()
	writeJSON(w, http.StatusOK, s.projectResponse(ctx, p, s.projectSlots(ctx, p.ID)))
}

// projectsChanged tells the workflow registry to follow the current set of
// project scopes (§5.2). It is a no-op when no callback is wired.
func (s *Server) projectsChanged() {
	if s.deps.OnProjectsChanged != nil {
		s.deps.OnProjectsChanged()
	}
}

func (s *Server) handleProjectDelete(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	force := hasForce(r)
	// ArchivedAll is explicit: this handler classifies archived vs not
	// itself, and must not silently inherit the list default (which excludes
	// archives for the board's benefit, §13.2).
	// ChildrenInclude for the same reason: deleting a project must account
	// for every task in it, lanes included (task 014).
	tasks, err := s.deps.Store.ListTasks(ctx,
		store.TaskFilter{ProjectID: p.ID, Archived: store.ArchivedAll, Children: store.ChildrenInclude})
	if err != nil {
		s.internalError(w, "list tasks", err)
		return
	}
	var nonArchived []store.Task
	for _, t := range tasks {
		if t.State != store.TaskArchived {
			nonArchived = append(nonArchived, t)
		}
	}
	if len(nonArchived) > 0 && !force {
		writeError(w, http.StatusConflict, CodeInvalidState,
			fmt.Sprintf("project has %d non-archived task(s); pass ?force to archive them and delete anyway", len(nonArchived)))
		return
	}
	for _, t := range nonArchived {
		if t.State == store.TaskRunning {
			writeError(w, http.StatusConflict, CodeInvalidState,
				fmt.Sprintf("task %d is running; cancel it before deleting the project", t.ID))
			return
		}
	}
	// force is the dirty-worktree confirmation (T1.5 decision); rows are
	// deleted regardless, so worktree removal is best-effort.
	for _, t := range nonArchived {
		if t.WorktreePath == "" {
			continue
		}
		if err := s.deps.Worktrees.Remove(ctx, p.Path, t.WorktreePath, true); err != nil {
			s.deps.Logger.Warn("force delete: worktree removal failed",
				"task", t.ID, "worktree", t.WorktreePath, "error", err)
		}
	}
	s.deleteEmptyBranches(ctx, p, tasks)
	// The cascade drops the project's chat rows (0022), and the sweep walks
	// only projects that still exist, so after it nothing would ever reach
	// these chats' checkpoint refs (task 167.8, review F5). Their ids are
	// read now, while the rows exist, and pruned once the cascade commits.
	chats, err := s.deps.Store.ListChats(ctx, store.ChatFilter{ProjectID: &p.ID, Archived: store.ArchivedAll})
	if err != nil {
		s.internalError(w, "list chats", err)
		return
	}
	if err := s.deps.Store.DeleteProjectCascade(ctx, p.ID); err != nil {
		s.internalError(w, "delete project", err)
		return
	}
	s.pruneProjectChatRefs(ctx, p, chats)
	// The cascade is the only path that deletes task rows, so it is the only
	// place the snapshot cache can be left holding entries for tasks that no
	// longer exist.
	for i := range tasks {
		s.snaps.forget(tasks[i].ID)
	}
	s.projectsChanged()
	w.WriteHeader(http.StatusNoContent)
}

// pruneProjectChatRefs deletes the checkpoint refs of a deleted project's
// chats from its repository. Best-effort, like pruneChatRefs: a failure is
// logged and the delete stands.
func (s *Server) pruneProjectChatRefs(ctx context.Context, p *store.Project, chats []store.Chat) {
	if s.deps.Chats == nil {
		return
	}
	for i := range chats {
		if err := s.deps.Chats.PruneCheckpointRefs(ctx, p.Path, chats[i].ID); err != nil {
			s.deps.Logger.Warn("project delete: prune chat refs", "chat", chats[i].ID, "error", err)
		}
	}
}

// deleteEmptyBranches applies the §10 empty-branch rule to every task row the
// cascade is about to drop (task 008).
//
// It covers the whole slice, archived rows included, because after the cascade
// the branch names are gone forever — this is the last moment they exist. An
// archived row whose branch survived (the setting was off when it was archived)
// is reachable from nowhere else. Ownership and the emptiness base follow
// archive's rules, issue-main rows included (branchOursForSweep, #961).
//
// Local only: `delete_remote_branch_on_archive` is honoured by
// POST /v1/tasks/{id}/archive alone, since §10's rule is that the unattended
// path never deletes and a forge is further-reaching than a local directory.
// Best-effort, exactly like the worktree removal above it: a failure is logged
// and the cascade proceeds.
func (s *Server) deleteEmptyBranches(ctx context.Context, p *store.Project, tasks []store.Task) {
	if s.deps.Worktrees == nil || s.deps.Config == nil || !s.deps.Config().DeleteEmptyBranchOnArchive {
		return
	}
	for i := range tasks {
		t := &tasks[i]
		if t.BranchName == "" {
			continue
		}
		ours, baseSHA := s.branchOursForSweep(ctx, t), t.BaseSHA
		if issueMainRow(t) {
			// Judged against the issue's base branch, never this row's
			// base_sha, exactly as taskrun's emptinessBase does for archive
			// and task delete: a successor's base_sha is the tip it
			// received, so it would read a branch carrying a predecessor's
			// commits as empty (#961, spec §5.6).
			baseSHA = ""
		}
		out, err := s.deps.Worktrees.DeleteEmptyBranch(ctx, p.Path, t.BaseBranch, baseSHA, t.BranchName, false, &ours)
		if err != nil {
			s.deps.Logger.Warn("project delete: branch kept",
				"task", t.ID, "branch", t.BranchName, "result", out.Result, "error", err)
			continue
		}
		if out.Result == worktree.BranchDeleted {
			s.deps.Logger.Info("project delete: deleted a branch with no commits past its base",
				"task", t.ID, "branch", t.BranchName, "base", t.BaseBranch)
		}
	}
}

// issueMainRow is whether t is one of an issue's main-role tasks, whose
// branch is the issue's line rather than the row's own (task 134).
func issueMainRow(t *store.Task) bool {
	return t.IssueWorktree == store.IssueWorktreeMain && t.IssueID != nil
}

// branchOursForSweep is whether t's branch is vincent's to delete, the same
// answer taskrun's Runner.branchOurs gives — keep the two in step. A pull
// request's head branch is the contributor's (task 064 decision 3). An
// issue-main row asks its line (Store.IssueMainBranchLine, task 134.12): a
// joiner row's adopted flag does not say whose the branch is, the line's
// first main task's does, and a failed read keeps the branch. Any other row
// is ours unless it adopted an existing branch (task 125 decision 6).
// BranchSharedByOther is not consulted: every row of the project is going.
func (s *Server) branchOursForSweep(ctx context.Context, t *store.Task) bool {
	if t.GitHubPull.FromPull() {
		return false
	}
	if issueMainRow(t) {
		_, adopted, err := s.deps.Store.IssueMainBranchLine(ctx, *t.IssueID, t.BranchName)
		if err != nil {
			s.deps.Logger.Warn("project delete: read who started the issue's main branch; keeping it",
				"task", t.ID, "branch", t.BranchName, "error", err)
			return false
		}
		return !adopted
	}
	return !t.AdoptedBranch
}

// projectFromPath resolves the {id} path segment to a project, writing the
// 404/400 response itself when it cannot.
func (s *Server) projectFromPath(w http.ResponseWriter, r *http.Request) (*store.Project, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "project ids are integers")
		return nil, false
	}
	p, err := s.deps.Store.GetProject(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, CodeNotFound, fmt.Sprintf("project %d not found", id))
		return nil, false
	}
	if err != nil {
		s.internalError(w, "get project", err)
		return nil, false
	}
	return p, true
}

// validateRepoPath enforces the strict-toplevel registration rules (T1.5
// decision): absolute existing directory, a non-bare git repository, not a
// subdirectory, not a linked worktree. Returns the cleaned path or a
// validation message.
func (s *Server) validateRepoPath(ctx context.Context, raw string) (path, msg string) {
	if strings.TrimSpace(raw) == "" {
		return "", "path is required"
	}
	if !filepath.IsAbs(raw) {
		return "", fmt.Sprintf("path %q must be absolute (the daemon does not share your working directory)", raw)
	}
	path = filepath.Clean(raw)
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Sprintf("path %s does not exist", path)
	}
	if !fi.IsDir() {
		return "", fmt.Sprintf("path %s is not a directory", path)
	}
	bare, err := s.git(ctx, path, "rev-parse", "--is-bare-repository")
	if err != nil {
		return "", fmt.Sprintf("path %s is not a git repository", path)
	}
	if bare == "true" {
		return "", fmt.Sprintf("path %s is a bare repository; register a checkout with a working tree", path)
	}
	toplevel, err := s.git(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Sprintf("path %s is not a git repository", path)
	}
	toplevel = filepath.FromSlash(toplevel)
	if !sameDir(path, toplevel) {
		return "", fmt.Sprintf("path %s is inside a repository whose toplevel is %s; register the toplevel", path, toplevel)
	}
	gitDir, err1 := s.git(ctx, path, "rev-parse", "--absolute-git-dir")
	commonDir, err2 := s.git(ctx, path, "rev-parse", "--git-common-dir")
	if err1 == nil && err2 == nil {
		if !filepath.IsAbs(commonDir) {
			commonDir = filepath.Join(path, commonDir)
		}
		if !sameDir(filepath.FromSlash(gitDir), filepath.FromSlash(commonDir)) {
			return "", fmt.Sprintf("path %s is a linked git worktree of %s; register the main checkout",
				path, filepath.Dir(filepath.FromSlash(commonDir)))
		}
	}
	return path, ""
}

// detectDefaultBranch walks the phase 1 detection chain — origin/HEAD →
// main → master → current HEAD branch — requiring every candidate to resolve
// to a local branch (T1.5 decision).
func (s *Server) detectDefaultBranch(ctx context.Context, repo string) (string, error) {
	if ref, err := s.git(ctx, repo, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
		if name, ok := strings.CutPrefix(ref, "refs/remotes/origin/"); ok && s.localBranchExists(ctx, repo, name) {
			return name, nil
		}
	}
	for _, name := range []string{"main", "master"} {
		if s.localBranchExists(ctx, repo, name) {
			return name, nil
		}
	}
	if ref, err := s.git(ctx, repo, "symbolic-ref", "--quiet", "HEAD"); err == nil {
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok && s.localBranchExists(ctx, repo, name) {
			return name, nil
		}
	}
	return "", fmt.Errorf("could not detect a default branch in %s (no origin/HEAD, main, or master; HEAD detached or unborn); pass default_branch explicitly", repo)
}

func (s *Server) validateLocalBranch(ctx context.Context, repo, name string) string {
	if strings.TrimSpace(name) == "" {
		return "default_branch cannot be empty"
	}
	if !s.localBranchExists(ctx, repo, name) {
		return fmt.Sprintf("default_branch %q does not resolve to a local branch in %s", name, repo)
	}
	return ""
}

func (s *Server) localBranchExists(ctx context.Context, repo, name string) bool {
	_, err := s.git(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+name)
	return err == nil
}

func (s *Server) git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitx.QueryTimeout)
	defer cancel()
	return s.deps.Git.Run(ctx, dir, args...)
}

func validateName(existing []store.Project, name string, selfID int64) string {
	if name == "" {
		return "name cannot be empty"
	}
	if msg := boundString("name", name, maxNameBytes); msg != "" {
		return msg
	}
	for _, p := range existing {
		if p.ID != selfID && p.Name == name {
			return fmt.Sprintf("project name %q is already in use; pass a different name", name)
		}
	}
	return ""
}

func validateMaxParallel(v int) string {
	if v < 1 {
		return "max_parallel_tasks must be at least 1 (null = unlimited)"
	}
	return ""
}

// findSameRepo returns the first project (excluding selfID) whose path names
// the same directory as path — identity, not string, comparison, so symlink
// and case aliases are caught (T1.5 decision).
func findSameRepo(existing []store.Project, path string, selfID int64) *store.Project {
	for i := range existing {
		if existing[i].ID != selfID && sameDir(existing[i].Path, path) {
			return &existing[i]
		}
	}
	return nil
}

// sameDir reports whether a and b name the same directory: internal/pathx's
// comparison, whose last resort is the os.SameFile check this used to be
// alone (task 132.3).
func sameDir(a, b string) bool { return pathx.SameDir(a, b) }

func hasForce(r *http.Request) bool {
	if !r.URL.Query().Has("force") {
		return false
	}
	v := r.URL.Query().Get("force")
	return v != "false" && v != "0"
}

// opt is a JSON field that distinguishes absent (set=false), null, and a
// concrete value.
type opt[T any] struct {
	set  bool
	null bool
	val  T
}

func (o opt[T]) isNull() bool { return o.set && o.null }

// UnmarshalJSON is only invoked for fields present in the document, which is
// what makes absent-vs-null distinguishable.
func (o *opt[T]) UnmarshalJSON(b []byte) error {
	o.set = true
	if string(b) == "null" {
		o.null = true
		return nil
	}
	if err := json.Unmarshal(b, &o.val); err != nil {
		return err
	}
	return nil
}

// decodeJSON decodes the request body strictly (unknown fields rejected) under
// the ordinary body bound, writing the error response itself on failure.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSONLimit(w, r, v, maxRequestBytes)
}

// decodeJSONLimit decodes exactly one JSON document from at most limit bytes of
// the request body (§13.1, amended 2026-08-25 for issue #140). It is the single
// decode path for the whole API, so each rule it applies is API-wide:
//
//   - The body is labelled JSON, or not labelled at all (checkContentType).
//   - The body is bounded. r.Body is wrapped in an http.MaxBytesReader, so an
//     oversized body stops the read *at* the bound instead of being buffered
//     whole and then measured; over it is 413.
//   - The body is exactly one JSON document. json.Decoder.Decode is a streaming
//     API: it decodes the next value and leaves the reader positioned after it,
//     so a lone Decode cannot see anything that follows and silently discards
//     it. A second Decode that must report io.EOF is what makes trailing
//     content observable — a client framing two documents into one request used
//     to get a 2xx for work the daemon never saw. Trailing whitespace is still
//     a well-formed body: the decoder skips it and reports EOF.
func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if !checkContentType(w, r) {
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return decodeFailed(w, err, limit)
	}
	err := dec.Decode(new(json.RawMessage))
	switch {
	case errors.Is(err, io.EOF):
		return true
	case err == nil:
		writeError(w, http.StatusBadRequest, CodeInvalidJSON,
			"request body must contain exactly one JSON document")
		return false
	default:
		return decodeFailed(w, err, limit)
	}
}

// decodeFailed maps a decode error onto the §13.1 envelope. It always returns
// false, so callers can `return decodeFailed(...)` from the decode path.
//
// The 413 message names the bound and never echoes the body: what broke it is
// by definition too large to quote, and quoting a caller's payload back is not
// this API's job.
func decodeFailed(w http.ResponseWriter, err error, limit int64) bool {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, CodePayloadTooLarge,
			fmt.Sprintf("request body must be at most %d bytes", limit))
		return false
	}
	var syn *json.SyntaxError
	if errors.As(err, &syn) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		writeError(w, http.StatusBadRequest, CodeInvalidJSON, "request body is not valid JSON")
		return false
	}
	writeError(w, http.StatusBadRequest, CodeValidationFailed, "invalid request body: "+err.Error())
	return false
}

func (s *Server) internalError(w http.ResponseWriter, what string, err error) {
	s.deps.Logger.Error(what, "error", err)
	writeError(w, http.StatusInternalServerError, CodeInternal, what+" failed")
}

// validateBranchTemplate parses a project's branch template, returning the 400
// message when it does not compile (task 001). An empty template is valid and
// means "inherit config.yaml".
//
// Parsing here is the point: a template that only failed when a task was created
// would turn one bad edit into a project that cannot start work, with the error
// arriving far from the change that caused it.
func validateBranchTemplate(tmpl string) string {
	if tmpl == "" {
		return ""
	}
	if err := worktree.ValidateBranchTemplate(tmpl); err != nil {
		return fmt.Sprintf("branch_template is not a valid template: %v", err)
	}
	return ""
}
