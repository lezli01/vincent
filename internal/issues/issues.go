package issues

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// Input bounds (task 130 decision 4).
const (
	// MaxTitleBytes is the same bound internal/api/limits.go puts on a task
	// title (maxTitleBytes). This package cannot import internal/api, so the
	// value is repeated here; keep the two equal.
	MaxTitleBytes = 1 << 10
	MaxLabelBytes = 64
	MaxKindBytes  = 32
	// MinPriority..MaxPriority is Linear's scale: 0 none, 1 urgent … 4 low.
	// It is inverted relative to a task's priority (decision 4).
	MinPriority = 0
	MaxPriority = 4
)

// kindPattern is the shape of a non-empty kind: a lowercase token a
// workflow can branch on (decision 4).
var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// ValidationError is a refused input. Field names the offending field
// ("title", "labels", "kind", "priority", "by", "reason", "action", "body");
// the API maps it to a 400.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("invalid %s: %s", e.Field, e.Message)
}

func invalid(field, format string, args ...any) error {
	return &ValidationError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// ErrForgeWriteNeedsHuman refuses an agent's forge write (task 130 decision
// 10, narrowed by task 137 decision 6 and task 172 decision 13): since
// nothing is written to a tracker's issues any more, only a pull-request
// write. A human's act writes to GitHub, and so does a live handoff's task
// under a grant a human gave (ForgeWrite); nothing else does. An agent is an
// MCP tool call, or a request a step or a chat agent sent (the API reads its
// marker header). The API maps it to a 409 with details.reason
// forge_write_needs_human.
var ErrForgeWriteNeedsHuman = errors.New("only a human, or a handoff a human granted it, may write to the forge")

// Imported reports whether iss came from a tracker and is still linked to
// it: it has a remote row. A tombstone never joins an issue. Being imported
// gives the tracker no authority over the issue (task 172 decision 1); it
// is what an upstream note and a re-pull need.
func Imported(iss *store.Issue) bool {
	return iss != nil && iss.Remote != nil && iss.Remote.IssueID != nil
}

// Editable lists the fields a human or an agent may PATCH on iss, in a fixed
// order, so a client renders the rule rather than reimplementing it. Every
// issue's are the same since task 172 decision 3: an imported issue's
// content is a snapshot, its own to edit.
func Editable(*store.Issue) []string {
	return []string{"title", "body", "labels", "kind", "priority"}
}

// Service is the single write path for issues. It is safe for concurrent
// use: it holds nothing but the store.
type Service struct {
	st *store.Store
}

// New returns a Service writing through s.
func New(s *store.Store) *Service {
	return &Service{st: s}
}

// CreateInput is a new issue as a caller asks for it, before validation.
type CreateInput struct {
	ProjectID int64
	Title     string
	Body      string
	Kind      string
	Author    string
	Priority  int
	Labels    []string
	// CreatedByTaskID is the task whose agent step asked, over MCP; nil
	// otherwise.
	CreatedByTaskID *int64
	// Key, when non-nil, is the Idempotency-Key recorded with the issue in
	// its creating transaction (§13.1).
	Key *store.IdempotencyKey
}

// Create validates in and creates the issue, attributed to by.
func (s *Service) Create(ctx context.Context, by issuestate.Actor, in CreateInput) (*store.Issue, error) {
	if err := checkActor(by); err != nil {
		return nil, err
	}
	title, err := cleanTitle(in.Title)
	if err != nil {
		return nil, err
	}
	if err := checkKind(in.Kind); err != nil {
		return nil, err
	}
	if err := checkPriority(in.Priority); err != nil {
		return nil, err
	}
	labels, err := cleanLabels(in.Labels)
	if err != nil {
		return nil, err
	}
	return s.st.CreateIssueWithKey(ctx, store.NewIssue{
		ProjectID:       in.ProjectID,
		Title:           title,
		Body:            in.Body,
		Kind:            in.Kind,
		Author:          in.Author,
		Priority:        in.Priority,
		Labels:          labels,
		CreatedByTaskID: in.CreatedByTaskID,
	}, by, in.Key)
}

// Get reads one issue; store.ErrNotFound when it does not exist.
func (s *Service) Get(ctx context.Context, id int64) (*store.Issue, error) {
	return s.st.GetIssue(ctx, id)
}

// List reads the issues f selects, newest updated first.
func (s *Service) List(ctx context.Context, f store.IssueFilter) ([]*store.Issue, error) {
	return s.st.ListIssues(ctx, f)
}

// Update validates the fields p sets and applies them if the issue is still
// at version; store.ErrIssueChanged when it is not. Fields and labels land
// in one write.
func (s *Service) Update(ctx context.Context, by issuestate.Actor, id, version int64, p store.IssuePatch) (*store.Issue, error) {
	if err := checkActor(by); err != nil {
		return nil, err
	}
	if p.Labels != nil && (len(p.AddLabels) > 0 || len(p.RemoveLabels) > 0) {
		return nil, invalid("labels", "labels replaces the set and cannot be combined with add_labels or remove_labels")
	}
	if p.Labels != nil {
		labels, err := cleanLabels(*p.Labels)
		if err != nil {
			return nil, err
		}
		p.Labels = &labels
	}
	var err error
	if p.AddLabels, err = cleanLabels(p.AddLabels); err != nil {
		return nil, err
	}
	if p.RemoveLabels, err = cleanLabels(p.RemoveLabels); err != nil {
		return nil, err
	}
	if p.Title != nil {
		title, err := cleanTitle(*p.Title)
		if err != nil {
			return nil, err
		}
		p.Title = &title
	}
	if p.Kind != nil {
		if err := checkKind(*p.Kind); err != nil {
			return nil, err
		}
	}
	if p.Priority != nil {
		if err := checkPriority(*p.Priority); err != nil {
			return nil, err
		}
	}
	return s.st.UpdateIssue(ctx, id, version, p, by)
}

// Close closes the issue with reason; "" means completed. duplicateOf, when
// set, names the issue this one duplicates: it needs reason duplicate and
// must be another issue in the same project (task 130.3 decision 3).
func (s *Service) Close(ctx context.Context, by issuestate.Actor, id int64, reason issuestate.Reason, duplicateOf *int64) (*store.Issue, error) {
	if duplicateOf != nil {
		if reason != issuestate.Duplicate {
			return nil, invalid("duplicate_of", "is only allowed with reason %q", issuestate.Duplicate)
		}
		if *duplicateOf == id {
			return nil, invalid("duplicate_of", "an issue cannot duplicate itself")
		}
	}
	if err := checkActor(by); err != nil {
		return nil, err
	}
	resolved, err := issuestate.ResolveReason(issuestate.Close, reason)
	if err != nil {
		return nil, invalid("reason", "%v", err)
	}
	iss, err := s.st.TransitionIssue(ctx, id, issuestate.Close, resolved, duplicateOf, by)
	if errors.Is(err, store.ErrInvalidDuplicateOf) {
		return nil, invalid("duplicate_of", "%v", err)
	}
	return iss, err
}

// Reopen reopens a closed issue.
func (s *Service) Reopen(ctx context.Context, by issuestate.Actor, id int64) (*store.Issue, error) {
	return s.Transition(ctx, by, id, issuestate.Reopen, "")
}

// Transition is the general entry Close and Reopen are spelled with. Whether
// the action is
// legal from the issue's state for by is the store's to decide, inside its
// transaction: store.ErrInvalidIssueAction when it is not.
func (s *Service) Transition(ctx context.Context, by issuestate.Actor, id int64, action issuestate.Action, reason issuestate.Reason) (*store.Issue, error) {
	if err := checkActor(by); err != nil {
		return nil, err
	}
	if !slices.Contains(issuestate.Actions, action) {
		return nil, invalid("action", "unknown action %q", action)
	}
	resolved, err := issuestate.ResolveReason(action, reason)
	if err != nil {
		return nil, invalid("reason", "%v", err)
	}
	return s.st.TransitionIssue(ctx, id, action, resolved, nil, by)
}

// SetLabels replaces the issue's labels with names.
func (s *Service) SetLabels(ctx context.Context, by issuestate.Actor, id int64, names []string) (*store.Issue, error) {
	if err := checkActor(by); err != nil {
		return nil, err
	}
	labels, err := cleanLabels(names)
	if err != nil {
		return nil, err
	}
	return s.st.SetIssueLabels(ctx, id, labels, by)
}

// Comment adds a local comment to the issue. An imported issue's thread is
// its own like the rest of it (task 172 decision 3), and the comment stays
// in vincent.
func (s *Service) Comment(ctx context.Context, by issuestate.Actor, issueID int64, author, body string) (*store.IssueComment, error) {
	if err := checkActor(by); err != nil {
		return nil, err
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return nil, invalid("body", "must not be empty")
	}
	return s.st.AddIssueComment(ctx, issueID, author, body, "", by)
}

// Comments reads the issue's comments, oldest first.
func (s *Service) Comments(ctx context.Context, issueID int64) ([]*store.IssueComment, error) {
	return s.st.ListIssueComments(ctx, issueID)
}

// Delete removes the issue.
func (s *Service) Delete(ctx context.Context, by issuestate.Actor, id int64) error {
	if err := checkActor(by); err != nil {
		return err
	}
	return s.st.DeleteIssue(ctx, id, by)
}

func checkActor(by issuestate.Actor) error {
	if !issuestate.ValidActor(by) {
		return invalid("by", "unknown actor %q", by)
	}
	return nil
}

func cleanTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", invalid("title", "must not be empty")
	}
	if len(title) > MaxTitleBytes {
		return "", invalid("title", "is %d bytes, at most %d allowed", len(title), MaxTitleBytes)
	}
	return title, nil
}

func checkKind(kind string) error {
	if kind == "" {
		return nil
	}
	if len(kind) > MaxKindBytes {
		return invalid("kind", "is %d bytes, at most %d allowed", len(kind), MaxKindBytes)
	}
	if !kindPattern.MatchString(kind) {
		return invalid("kind", "%q is not a lowercase token (%s)", kind, kindPattern)
	}
	return nil
}

func checkPriority(p int) error {
	if p < MinPriority || p > MaxPriority {
		return invalid("priority", "%d is outside %d..%d", p, MinPriority, MaxPriority)
	}
	return nil
}

// cleanLabels trims each name and collapses names differing only by case to
// their first spelling, so the store's NOCASE catalogue sees each label once.
func cleanLabels(names []string) ([]string, error) {
	out := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			return nil, invalid("labels", "a label name must not be empty")
		}
		if len(n) > MaxLabelBytes {
			return nil, invalid("labels", "%q is %d bytes, at most %d allowed", n, len(n), MaxLabelBytes)
		}
		key := strings.ToLower(n)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, n)
	}
	return out, nil
}
