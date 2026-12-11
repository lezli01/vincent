package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lezli01/vincent/internal/github"
	"github.com/lezli01/vincent/internal/issuesource"
	"github.com/lezli01/vincent/internal/store"
)

// A project's issue-source binding (task 142.6, issue #902, spec §5.1, §5.6).
// It is daemon state only: stored on the projects row, edited through the
// project routes, and never read from the repository — a checked-in file
// naming a Jira site would let anyone who can merge point the daemon, and
// the user's token, at a host they control (task 142 decision 5.2).

// issueSourceDerive is the wire spelling of the stored "": the source follows
// origin. It is spelled out on the wire so a reader never has to know that an
// empty string means something.
const issueSourceDerive = "derive"

// Bounds on the free-text Jira fields. Nothing finer can be checked without
// asking the site, which #908's probe does.
const (
	maxJiraProjectKey = 255
	maxJiraJQL        = 2000
	maxJiraSite       = 2048
	// maxJiraProjects bounds how many projects one binding syncs (task 146).
	// Every pass reads them in one query, so the bound keeps that query far
	// inside what Jira accepts.
	maxJiraProjects = 50
)

var (
	jiraKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	orderByPattern = regexp.MustCompile(`(?i)\border\s+by\b`)
)

// projectSourceResponse is the binding as the project DTO carries it.
// Effective is the daemon's resolution of "derive" against origin, so no
// client derives it.
type projectSourceResponse struct {
	Provider  string                     `json:"provider"`
	Effective string                     `json:"effective"`
	Jira      *projectSourceJiraResponse `json:"jira"`
}

// projectSourceJiraResponse is the Jira half of the binding as it is read:
// the site and every project it syncs (task 146).
type projectSourceJiraResponse struct {
	Site     string                     `json:"site"`
	Projects []projectSourceJiraProject `json:"projects"`
}

// projectSourceJiraProject is one Jira project of a binding, in and out.
type projectSourceJiraProject struct {
	Key string `json:"key"`
	JQL string `json:"jql"`
}

// projectSourceJira is the Jira half of the binding as create and PATCH
// accept it. Projects is the list (task 146); ProjectKey and JQL are the
// single-project spelling every binding had before it, still accepted as a
// one-entry list so a script written for it keeps working, and never both.
// Mapping is accepted and ignored for one release (sendsJiraMapping).
type projectSourceJira struct {
	Site       string                     `json:"site"`
	Projects   []projectSourceJiraProject `json:"projects"`
	ProjectKey string                     `json:"project_key"`
	JQL        string                     `json:"jql"`
	Mapping    json.RawMessage            `json:"mapping"`
}

// projectSourceRequest is the binding as create and PATCH accept it. It
// replaces the whole binding: a PATCH that changes only the JQL sends the
// site and key again, which is what makes "what is bound" one decision.
type projectSourceRequest struct {
	Provider string             `json:"provider"`
	Jira     *projectSourceJira `json:"jira"`
}

func toProjectSourceResponse(b store.IssueSource, effective string) projectSourceResponse {
	out := projectSourceResponse{Provider: b.Provider, Effective: effective}
	if out.Provider == store.IssueProviderDerive {
		out.Provider = issueSourceDerive
	}
	if b.Provider == store.IssueProviderJira {
		j := &projectSourceJiraResponse{Site: b.JiraSite, Projects: make([]projectSourceJiraProject, len(b.JiraProjects))}
		for i, p := range b.JiraProjects {
			j.Projects[i] = projectSourceJiraProject{Key: p.Key, JQL: p.JQL}
		}
		out.Jira = j
	}
	return out
}

// decodeIssueSource strictly decodes the issue_source member of a create or
// PATCH body — the outer decode cannot reach inside it — and validates it.
// null is "derive". The message is a 400 validation_failed's, "" on success.
func decodeIssueSource(raw json.RawMessage) (store.IssueSource, string) {
	if len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return store.IssueSource{}, ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var req projectSourceRequest
	if err := dec.Decode(&req); err != nil {
		return store.IssueSource{}, fmt.Sprintf("issue_source: %v", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return store.IssueSource{}, "issue_source: trailing data after the object"
	}
	return validateIssueSource(req)
}

// validateIssueSource is the one validator of a binding (task 142.6 decision
// 2). The API calls it and every other surface reaches it through the API.
// It is pure: it reads no repository, no network and no store.
func validateIssueSource(req projectSourceRequest) (store.IssueSource, string) {
	provider := strings.TrimSpace(req.Provider)
	switch provider {
	case issueSourceDerive, "":
		provider = store.IssueProviderDerive
	case store.IssueProviderNone, store.IssueProviderGitHub, store.IssueProviderJira:
	default:
		return store.IssueSource{}, fmt.Sprintf(
			"issue_source.provider %q is not one of derive, none, github, jira", req.Provider)
	}
	if provider != store.IssueProviderJira {
		// Any other provider clears the Jira fields, so a stale site never
		// lingers beside a GitHub binding. Sending them is refused rather
		// than silently dropped: it is a binding the caller did not get.
		if req.Jira != nil {
			return store.IssueSource{}, "issue_source.jira is only allowed with provider jira"
		}
		return store.IssueSource{Provider: provider}, ""
	}
	if req.Jira == nil {
		return store.IssueSource{}, "issue_source.jira is required with provider jira: it needs a site and at least one project"
	}
	site, msg := normalizeJiraSite(req.Jira.Site)
	if msg != "" {
		return store.IssueSource{}, msg
	}
	projects, msg := validateJiraProjects(req.Jira)
	if msg != "" {
		return store.IssueSource{}, msg
	}
	return store.IssueSource{Provider: provider, JiraSite: site, JiraProjects: projects}, ""
}

// validateJiraProjects checks the binding's projects (task 146): one to
// maxJiraProjects of them, each a well-formed key with optional JQL, no key
// twice. The single-project spelling is read as a one-entry list and
// refused beside the list. A message names the field it is about —
// issue_source.jira.projects[i].key, or project_key for the old spelling —
// so a client can park it on the row it came from.
func validateJiraProjects(j *projectSourceJira) ([]store.JiraProject, string) {
	legacy := strings.TrimSpace(j.ProjectKey) != "" || strings.TrimSpace(j.JQL) != ""
	switch {
	case legacy && len(j.Projects) > 0:
		return nil, "issue_source.jira: send projects, or the single project_key and jql, not both"
	case legacy:
		key, msg := validateJiraKey(j.ProjectKey, "issue_source.jira.project_key")
		if msg != "" {
			return nil, msg
		}
		jql, msg := validateJiraJQL(j.JQL, "issue_source.jira.jql")
		if msg != "" {
			return nil, msg
		}
		return []store.JiraProject{{Key: key, JQL: jql}}, ""
	case len(j.Projects) == 0:
		return nil, "issue_source.jira.projects is required with provider jira: at least one project"
	case len(j.Projects) > maxJiraProjects:
		return nil, fmt.Sprintf("issue_source.jira.projects has %d projects; at most %d", len(j.Projects), maxJiraProjects)
	}
	out := make([]store.JiraProject, 0, len(j.Projects))
	seen := map[string]int{}
	for i, p := range j.Projects {
		field := fmt.Sprintf("issue_source.jira.projects[%d]", i)
		key, msg := validateJiraKey(p.Key, field+".key")
		if msg != "" {
			return nil, msg
		}
		if at, dup := seen[key]; dup {
			return nil, fmt.Sprintf("%s.key %q is already projects[%d]: name each project once, with one JQL", field, key, at)
		}
		seen[key] = i
		jql, msg := validateJiraJQL(p.JQL, field+".jql")
		if msg != "" {
			return nil, msg
		}
		out = append(out, store.JiraProject{Key: key, JQL: jql})
	}
	return out, ""
}

// validateJiraKey checks one project key, field naming it in the message.
func validateJiraKey(raw, field string) (string, string) {
	key := strings.TrimSpace(raw)
	switch {
	case key == "":
		return "", field + " is required with provider jira"
	case len(key) > maxJiraProjectKey:
		return "", fmt.Sprintf("%s is longer than %d characters", field, maxJiraProjectKey)
	case !jiraKeyPattern.MatchString(key):
		return "", fmt.Sprintf(
			"%s %q is not a Jira project key: an uppercase letter, then uppercase letters, digits or underscores", field, key)
	}
	return key, ""
}

// normalizeJiraSite accepts an absolute https:// site base, or http:// on a
// loopback host only (the fake Jira the gates run against). It refuses
// userinfo — no field of a binding may hold a secret — and any path, query
// or fragment, and returns the site with a lower-cased host and no trailing
// slash.
func normalizeJiraSite(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	const field = "issue_source.jira.site"
	switch {
	case raw == "":
		return "", field + " is required with provider jira"
	case len(raw) > maxJiraSite:
		return "", fmt.Sprintf("%s is longer than %d characters", field, maxJiraSite)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Sprintf("%s %q is not a URL: %v", field, raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme == "" || u.Host == "":
		return "", fmt.Sprintf("%s %q must be an absolute https:// URL", field, raw)
	case u.User != nil:
		return "", fmt.Sprintf("%s must not carry a user or password: the credential comes from the variables jira.user_env and jira.token_env name", field)
	case u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "?"):
		return "", fmt.Sprintf("%s %q must not have a query", field, raw)
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return "", fmt.Sprintf("%s %q must not have a fragment", field, raw)
	case u.Opaque != "" || (u.Path != "" && u.Path != "/"):
		return "", fmt.Sprintf("%s %q must be the site's base URL, with no path", field, raw)
	}
	host := strings.ToLower(u.Hostname())
	switch scheme {
	case "https":
	case "http":
		if !loopbackHost(host) {
			return "", fmt.Sprintf("%s %q must use https://; http:// is allowed only on a loopback host", field, raw)
		}
	default:
		return "", fmt.Sprintf("%s %q must be an absolute https:// URL", field, raw)
	}
	return scheme + "://" + strings.ToLower(u.Host), ""
}

// loopbackHost is localhost or a loopback IP (127.0.0.0/8, ::1).
func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validateJiraJQL checks one project's optional narrowing clause, field
// naming it in the message. The client ANDs it, parenthesised, onto
// `project = <id>` (#908, task 146), so it may not reorder the result or
// reach past its project; a single line with no ORDER BY is all that can be
// checked without a site.
func validateJiraJQL(raw, field string) (string, string) {
	jql := strings.TrimSpace(raw)
	switch {
	case jql == "":
		return "", ""
	case !utf8.ValidString(jql):
		return "", field + " is not valid UTF-8"
	case len(jql) > maxJiraJQL:
		return "", fmt.Sprintf("%s is longer than %d characters", field, maxJiraJQL)
	case strings.ContainsAny(jql, "\r\n"):
		return "", field + " must be a single line"
	case orderByPattern.MatchString(jql):
		return "", field + " must not contain ORDER BY: it narrows the project's issues, and the sync orders them itself"
	}
	return jql, ""
}

// sendsJiraMapping reports whether an issue_source body carries a Jira
// `mapping`. It is accepted and ignored for one release (task 172 decision
// 16): it configured the write-back's transitions and the close-reason
// mapping, and neither exists any more. The handler logs a deprecation
// warning when it is sent.
func sendsJiraMapping(raw json.RawMessage) bool {
	var v struct {
		Jira *struct {
			Mapping json.RawMessage `json:"mapping"`
		} `json:"jira"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Jira == nil {
		return false
	}
	m := bytes.TrimSpace(v.Jira.Mapping)
	return len(m) > 0 && string(m) != "null"
}

// warnJiraMapping logs the deprecation of a sent `mapping`.
func (s *Server) warnJiraMapping(raw json.RawMessage) {
	if sendsJiraMapping(raw) {
		s.deps.Logger.Warn("issue_source.jira.mapping is deprecated and ignored: vincent no longer writes to Jira, " +
			"so it has no transitions or close reasons to map (task 172); it will be refused in a later release")
	}
}

// issueResolution resolves a project's issue source against its origin (a
// local git call, never a network one), always afresh — a rebind is decided
// from it — and refreshes the renderings' cache with what it read. The rule
// itself is issuesource.ResolveWith's, so the API, the daemon's tick and
// "sync now" cannot disagree about what a project syncs with (task 142.7).
//
// A server with no git runner cannot read origin at all. Like the daemon's
// importer, which reports no_client rather than not_github then, it does
// not conclude the origin is not GitHub: a derived project is presumed
// GitHub's, with no repository, which is what the API reported before the
// binding existed. The daemon always wires a runner; only tests omit it.
func (s *Server) issueResolution(ctx context.Context, p *store.Project) issuesource.Resolution {
	if s.deps.Git == nil {
		return issuesource.ResolveWith(*p, github.Repo{}, true)
	}
	repo, ok := s.githubRepo(ctx, p)
	s.origins.put(p.Path, repo, ok)
	return issuesource.ResolveWith(*p, repo, ok)
}

// effectiveIssueProvider is issueResolution's provider: none, github or
// jira, never derive.
func (s *Server) effectiveIssueProvider(ctx context.Context, p *store.Project) string {
	return s.issueResolution(ctx, p).Provider
}

// issueSourceRebound reports whether an update rebinds the project (task
// 142.6 decision 4): its effective provider changed, or its Jira site did,
// or the set of Jira projects it names (task 146 decision 4) — one added
// needs an initial import of its own, which only a fresh sync row runs. A
// change to only the JQL, the mapping or the projects' order is not a
// rebind; the sweep handles issues that leave a narrowed set.
func issueSourceRebound(oldEff, newEff string, oldB, newB store.IssueSource) bool {
	return oldEff != newEff || oldB.JiraSite != newB.JiraSite || !sameJiraKeys(oldB.JiraKeys(), newB.JiraKeys())
}

// sameJiraKeys is whether a and b name the same projects, in any order.
func sameJiraKeys(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// rebindFor is the rebind an update that issueSourceRebound says rebinds
// makes. A Jira binding that stays on its site keeps the issues of every
// project it still names live, and abandons only the dropped projects'
// (task 146 decision 4); any other rebind abandons the old provider's
// remotes whole.
func rebindFor(oldEff, newEff string, oldB, newB store.IssueSource) *store.Rebind {
	rb := &store.Rebind{OldProvider: oldEff}
	if oldEff == store.IssueProviderJira && newEff == store.IssueProviderJira && oldB.JiraSite == newB.JiraSite {
		for _, k := range oldB.JiraKeys() {
			if slices.Contains(newB.JiraKeys(), k) {
				rb.KeepRepos = append(rb.KeepRepos, k)
			}
		}
	}
	return rb
}

// originTTL is how long a project rendering may reuse what origin said
// (review F2). A listing renders every project, and the TUI board lists them
// on every debounced refresh, so resolving derive afresh each time cost one
// git process per project per event. A re-pointed origin shows up in a
// listing within this long; a rebind is never decided from the cache.
const originTTL = 10 * time.Second

// originCache remembers, per project path, what origin said — whether it
// was a github.com remote, and which repository — for renderings only.
type originCache struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]originEntry
}

type originEntry struct {
	repo   github.Repo
	github bool
	at     time.Time
}

func newOriginCache() *originCache {
	return &originCache{now: time.Now, m: map[string]originEntry{}}
}

func (c *originCache) get(path string) (originEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[path]
	if !ok || c.now().Sub(e.at) >= originTTL {
		return originEntry{}, false
	}
	return e, true
}

func (c *originCache) put(path string, repo github.Repo, isGitHub bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[path] = originEntry{repo: repo, github: isGitHub, at: c.now()}
}

// renderedIssueResolution is issueResolution for a rendering: it reuses an
// origin read within originTTL instead of running git again.
func (s *Server) renderedIssueResolution(ctx context.Context, p *store.Project) issuesource.Resolution {
	if s.deps.Git != nil {
		if e, ok := s.origins.get(p.Path); ok {
			return issuesource.ResolveWith(*p, e.repo, e.github)
		}
	}
	return s.issueResolution(ctx, p)
}

// renderedIssueProvider is renderedIssueResolution's provider.
func (s *Server) renderedIssueProvider(ctx context.Context, p *store.Project) string {
	return s.renderedIssueResolution(ctx, p).Provider
}
