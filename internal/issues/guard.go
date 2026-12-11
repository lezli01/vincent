package issues

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/lezli01/vincent/internal/issuestate"
	"github.com/lezli01/vincent/internal/store"
)

// The forge-write guard (task 137 decision 6, task 137.7). Every write
// vincent makes to a forge on a caller's behalf — each pull-request write
// route, since task 172 removed every write to a tracker's issues — asks
// ForgeWrite first, so "who may write to GitHub" has one definition. A human may. An
// agent may only as a live handoff's task, under a grant a human gave that
// names the capability, and only on a target in the handoff's scope.
// Everything else is ErrForgeWriteNeedsHuman.
//
// Like the marker it reads, it is best-effort and not a privilege boundary
// (spec §16, task 130 decision 17): a full-auto agent has a shell and its
// own credentials. It keeps the honest path — a step's `vincent issue
// close`, an MCP tool call — inside what a human granted.

// Caller is who asks for a forge write: the actor the request reads as, and
// the task it says it is made by (the MCP creator task or the step marker),
// nil when it says none — a chat agent's marker, a plain MCP call, a human.
type Caller struct {
	By     issuestate.Actor
	TaskID *int64
}

// Target is what a forge write is aimed at: the task whose linked pull
// request is written.
type Target struct {
	TaskID int64
	// Provider is the display name of where the write would go (`GitHub`),
	// so a refusal names it (task 142 decision 11.3); empty keeps the
	// sentinel's neutral "the forge".
	Provider string
}

// Verdict is the guard's answer when it allows a write. By is the actor the
// write is attributed to — the caller's own for a human, issuestate.Handoff
// for a granted agent — and HandoffID the granting handoff, 0 otherwise.
type Verdict struct {
	By        issuestate.Actor
	HandoffID int64
}

// ForgeWrite decides whether c may make a forge write of capability on t.
// A non-agent caller is allowed as itself. An agent is allowed as
// issuestate.Handoff only when all three hold: its task is the task of a
// handoff in store.HandoffLive; that handoff's grant names capability; and
// t is in scope — the handoff task itself or an item's delivering task. Any
// other agent is refused ErrForgeWriteNeedsHuman.
func (s *Service) ForgeWrite(ctx context.Context, c Caller, capability store.Capability, t Target) (Verdict, error) {
	if c.By != issuestate.Agent {
		return Verdict{By: c.By}, nil
	}
	refuse := func(why string) (Verdict, error) {
		return Verdict{}, &forgeWriteError{
			prefix:   fmt.Sprintf("%s on %s: %s", capability, grantee(t), why),
			provider: t.Provider,
		}
	}
	if c.TaskID == nil {
		return refuse("the caller is not a handoff's task")
	}
	h, err := s.st.GetHandoffByTask(ctx, *c.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return refuse(fmt.Sprintf("task %d is not a handoff's task", *c.TaskID))
	}
	if err != nil {
		return Verdict{}, err
	}
	if h.State != store.HandoffLive {
		return refuse(fmt.Sprintf("handoff %d is %s, not live", h.ID, h.State))
	}
	if !slices.Contains(h.Grant(), capability) {
		return refuse(fmt.Sprintf("handoff %d was not granted %s", h.ID, capability))
	}
	items, _, err := s.st.ListHandoffItems(ctx, h.ID)
	if err != nil {
		return Verdict{}, err
	}
	if !inScope(h, items, t) {
		return refuse(fmt.Sprintf("%s is outside handoff %d", grantee(t), h.ID))
	}
	return Verdict{By: issuestate.Handoff, HandoffID: h.ID}, nil
}

// inScope reports whether t is a target handoff h's items cover for
// capability.
func inScope(h *store.Handoff, items []*store.HandoffItem, t Target) bool {
	if t.TaskID == 0 {
		return false
	}
	return t.TaskID == h.TaskID || slices.ContainsFunc(items, func(it *store.HandoffItem) bool {
		return it.DeliveryTaskID != nil && *it.DeliveryTaskID == t.TaskID
	})
}

func grantee(t Target) string {
	return fmt.Sprintf("task %d's pull request", t.TaskID)
}
