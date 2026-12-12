package tui

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/keymap"
)

// The editor's keys and its one write path. Every committed row becomes one
// operation and one PATCH, carrying the version the last read handed back —
// so a file that moved underneath answers 409 and the pending edit stays on
// screen with the offer to reload (task 065 decision 4).

// unsetMarker is the row value that means "the file sets nothing here". It is
// the `(unset)` stop task 060's config form uses, and committing it removes
// the key rather than writing an empty string: an absent `model:` inherits
// the workflow default, and `model: ""` does not.
const unsetMarker = "(unset)"

func (w *workflowsView) updateEditorKey(msg tea.KeyPressMsg) (panel, tea.Cmd) {
	e := w.editor
	if e.input != nil {
		return w.updateEditorInput(msg)
	}
	if e.overlay != nil {
		// An overlay owns every key while it is open, its own esc included:
		// what "cancel" and "save" mean belongs to the value being edited —
		// enter is a newline in a pane and a choice in a picker — and the
		// layer has no way to tell which without asking.
		overlay, cmd := e.overlay.Update(msg)
		e.overlay = overlay
		return w, cmd
	}
	switch msg.String() {
	case "up", "k":
		e.cursor = max(0, e.cursor-1)
		return w, nil
	case "down", "j":
		e.cursor = min(len(e.rows)-1, e.cursor+1)
		return w, nil
	case "enter":
		return w, w.editorActivate()
	case opKey(keymap.Add):
		return w, w.editorAdd()
	case opKey(keymap.DraftRemove):
		// The removal itself waits on the confirmation the overlay asks for,
		// so nothing is sent from here.
		w.editorRemove()
		return w, nil
	case "u":
		return w, w.editorUndo()
	case "K":
		return w, w.editorMove(-1)
	case "J":
		return w, w.editorMove(1)
	case opKey(keymap.Refresh):
		// The reload a 409 offers, and the manual one. Both re-read the file
		// and rebuild the rows from what it now says.
		e.err, e.stale = "", false
		e.loading = true
		return w, w.editorLoadCmd(e.key)
	case "esc":
		switch {
		case e.err != "":
			e.err, e.stale = "", false
		case e.path != "":
			// One layer per press (§15): out of the step, then out of the
			// editor, then out of the takeover.
			e.path = parentPath(e.path)
			e.cursor = 0
			e.rebuild()
		default:
			w.editor = nil
		}
		return w, nil
	}
	return w, nil
}

// parentPath drops the last "steps[i]" segment of a breadcrumb.
func parentPath(path string) string {
	if i := strings.LastIndex(path, "."); i >= 0 {
		return path[:i]
	}
	return ""
}

// editorActivate opens the row under the cursor: descend into a nested body,
// cycle an enum, or focus a text field.
func (w *workflowsView) editorActivate() tea.Cmd {
	e := w.editor
	if e.cursor < 0 || e.cursor >= len(e.rows) {
		return nil
	}
	row := e.rows[e.cursor]
	if row.descend != "" {
		e.path = row.descend
		e.cursor = 0
		e.rebuild()
		return nil
	}
	if row.path == "" {
		return nil
	}
	switch row.field.Control {
	case apiclient.WorkflowControlEnum:
		// An enum row opens its members as a list and writes once, on the
		// pick (#1056): cycling wrote every value on the way to the one
		// wanted, possibly into a global workflow. There is nothing to type,
		// so the list takes no free text.
		e.editing = e.cursor
		e.overlay = newWFEditorPicker(row.field.Name, row.field.Control, row.value,
			enumOptions(row.field), false, func(v string) tea.Cmd { return w.commitRow(row, v) })
		return nil
	case apiclient.WorkflowControlBool:
		next := "true"
		if row.value == "true" {
			next = "false"
		}
		return w.commitRow(row, next)
	case apiclient.WorkflowControlText:
		// A block scalar opens in the multi-line pane, never in the one-line
		// field: the field's SetValue flattens newlines by design, and
		// committing the flattened text rewrote a 60-line prompt as one line
		// (issue #320, claim 2).
		e.editing = e.cursor
		pane, cmd := newWFEditorPane(row.value, func(v string) tea.Cmd { return w.commitRow(row, v) })
		e.overlay = pane
		return cmd
	case apiclient.WorkflowControlAgent, apiclient.WorkflowControlModel,
		apiclient.WorkflowControlEffort:
		return w.openValuePicker(row)
	case apiclient.WorkflowControlMap:
		// A mapping row committed as a scalar is a file the daemon refuses;
		// the sub-form is what makes `env:` and a lane's `fields:` editable
		// at all (claim 6).
		e.editing = e.cursor
		e.overlay = newWFEditorMap(row.value, func(v string) tea.Cmd { return w.commitRow(row, v) })
		return nil
	}
	in := newTextField()
	in.SetValue(row.value)
	in.Focus()
	e.input = &in
	e.editing = e.cursor
	return nil
}

// cycleEnum steps through the members and then past the end to (unset),
// which an optional row needs and a required one does not get.
// enumOptions are an enum field's members as picker options, with `(unset)`
// when the field is optional.
func enumOptions(f apiclient.WorkflowSchemaField) []pickerOption {
	out := make([]pickerOption, 0, len(f.Values)+1)
	for _, v := range f.Values {
		out = append(out, pickerOption{value: v, label: v})
	}
	if !f.Required {
		out = append(out, pickerOption{value: unsetMarker, label: unsetMarker})
	}
	return out
}

func cycleEnum(f apiclient.WorkflowSchemaField, value string) string {
	values := f.Values
	if !f.Required {
		values = append(append([]string{}, values...), unsetMarker)
	}
	for i, v := range values {
		if v == value || (value == "" && v == unsetMarker) {
			return values[(i+1)%len(values)]
		}
	}
	if len(values) == 0 {
		return value
	}
	return values[0]
}

func (w *workflowsView) updateEditorInput(msg tea.KeyPressMsg) (panel, tea.Cmd) {
	e := w.editor
	switch msg.String() {
	case "esc":
		e.input = nil
		return w, nil
	case "enter":
		value := e.input.Value()
		e.input = nil
		if e.editing < 0 || e.editing >= len(e.rows) {
			return w, nil
		}
		return w, w.commitRow(e.rows[e.editing], value)
	}
	in, cmd := e.input.Update(msg)
	e.input = &in
	return w, cmd
}

// commitRow turns one row into one operation. A row set to the unset marker
// or cleared becomes a remove; everything else is a set, as a block scalar
// where the control says the value is multi-line.
func (w *workflowsView) commitRow(row wfEditRow, value string) tea.Cmd {
	e := w.editor
	if value == row.value {
		return nil
	}
	op, bad := rowOp(row, value)
	// The row shows what was typed until the daemon answers. A rejected value
	// stays visible beside its error, which is what makes the error
	// actionable (§15).
	e.rows[e.cursor].value = value
	if bad != "" {
		e.err = bad
		return nil
	}
	e.saving = true
	e.pending = &wfUndo{row: row}
	return w.editorPatchCmd([]apiclient.WorkflowOp{op})
}

// editorUndo is `u`: the last accepted write's row back to the value it
// replaced (#1056), written the way any edit is. Nothing to undo, or a write
// still in flight, says so.
func (w *workflowsView) editorUndo() tea.Cmd {
	e := w.editor
	switch {
	case e.saving:
		e.err = "a write is still in flight"
		return nil
	case e.undo == nil:
		e.err = "nothing to undo"
		return nil
	}
	u := e.undo
	if u.ops != nil {
		for i, r := range e.rows {
			if r.list != "" && fmt.Sprintf("%s[%d]", r.list, r.index) == u.at {
				e.cursor = i
				break
			}
		}
		e.saving = true
		e.pending = &wfUndo{undoing: true}
		return w.editorPatchCmd(u.ops)
	}
	for i, r := range e.rows {
		if r.path == u.row.path {
			e.cursor = i
			cmd := w.commitRow(r, u.row.value)
			if e.pending != nil {
				e.pending.undoing = true
			}
			return cmd
		}
	}
	e.err = "the row the last write changed is not on screen — esc up to it, or reload"
	return nil
}

// rowOp is the one translation from a committed row to the edit operation
// that writes it, shared by every form that edits a daemon-owned YAML file by
// ops — this editor and the triggers form (task 096.6) — so the two cannot
// disagree about what "(unset)" or a comma-separated list means. bad is a
// refusal this side can already make, prefixed with the field's name.
func rowOp(row wfEditRow, value string) (op apiclient.WorkflowOp, bad string) {
	op = apiclient.WorkflowOp{Op: apiclient.WorkflowOpSet, Path: row.path}
	switch {
	case value == unsetMarker || (value == "" && !row.field.Required):
		op.Op = apiclient.WorkflowOpRemove
	case row.field.Control == apiclient.WorkflowControlText:
		op.Value, op.Block = value, true
	case row.field.Control == apiclient.WorkflowControlList:
		op.Value = renderFlowList(value)
	case row.field.Control == apiclient.WorkflowControlMap:
		op.Value = renderFlowMap(value)
	default:
		if err := validateRowValue(row.field.Control, value); err != "" {
			// An obvious mistake should not need a daemon round trip. The
			// daemon stays the authority — a value that passes here and is
			// still refused lands on the same row beside the same error —
			// but "2 minutes" is not a §12.1 duration and never was.
			return op, row.field.Name + ": " + err
		}
		op.Value = renderYAMLScalar(value)
	}
	return op, ""
}

// renderFlowList splits a comma-separated row into a YAML flow sequence.
func renderFlowList(value string) string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, renderYAMLScalar(p))
		}
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// renderFlowMap turns a `k=v, k=v` row into a YAML flow mapping. It is
// [wfMap]'s inverse, so a mapping row shows what a commit would send.
func renderFlowMap(value string) string {
	pairs := parseMapRow(value)
	out := make([]string, 0, len(pairs))
	for _, p := range pairs {
		if p.key == "" {
			continue
		}
		out = append(out, renderYAMLScalar(p.key)+": "+renderYAMLScalar(p.value))
	}
	return "{" + strings.Join(out, ", ") + "}"
}

// validateRowValue is the check a typed row runs before the PATCH, and it
// covers exactly the two controls whose shape a person gets wrong by typing:
// an int and a §12.1 Go duration string. Everything else is the daemon's to
// judge, and it judges all of them anyway.
func validateRowValue(control, value string) string {
	switch control {
	case apiclient.WorkflowControlInt:
		if _, err := strconv.Atoi(strings.TrimSpace(value)); err != nil {
			return "must be a whole number, got " + strconv.Quote(value)
		}
	case apiclient.WorkflowControlDuration:
		if _, err := time.ParseDuration(strings.TrimSpace(value)); err != nil {
			return "must be a duration such as 30s, 5m or 1h30m, got " + strconv.Quote(value)
		}
	}
	return ""
}

// renderYAMLScalar quotes a value YAML would otherwise read back as something
// other than the string that was typed. The daemon re-validates whatever
// arrives, so this is about fidelity rather than about safety.
func renderYAMLScalar(value string) string {
	if value == "" {
		return `""`
	}
	if strings.ContainsAny(value, `:#{}[],&*?|<>=!%@\"'`+"\n\t") || strings.HasPrefix(value, " ") ||
		strings.HasSuffix(value, " ") {
		return fmt.Sprintf("%q", value)
	}
	switch strings.ToLower(value) {
	case "true", "false", "yes", "no", "on", "off", "null", "~":
		return fmt.Sprintf("%q", value)
	}
	return value
}

func (w *workflowsView) editorPatchCmd(ops []apiclient.WorkflowOp) tea.Cmd {
	client, e := w.client, w.editor
	if client == nil || e == nil {
		return nil
	}
	key, version := e.key, e.version
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		res, err := client.PatchWorkflow(ctx, key.name, key.projectID, version, ops)
		return wfEditorSavedMsg{result: res, err: err}
	}
}

// updateEditorMsg handles the editor's own messages.
func (w *workflowsView) updateEditorMsg(msg tea.Msg) (panel, tea.Cmd, bool) {
	e := w.editor
	if e == nil {
		return w, nil, false
	}
	switch msg := msg.(type) {
	case wfEditorLoadedMsg:
		if msg.key != e.key {
			return w, nil, true
		}
		e.loading = false
		if msg.err != nil {
			e.err = msg.err.Error()
			return w, nil, true
		}
		e.schema, e.def, e.version = msg.schema, msg.def.Definition, msg.def.Version
		if e.def == nil {
			// The file broke between the list load and this fetch. $EDITOR is
			// the escape hatch for a file the forms cannot load, which is why
			// `e` is still on the list behind this layer.
			e.err = "this file does not parse; press esc and use " + opName(keymap.Editor) + " to open it in $EDITOR"
			return w, nil, true
		}
		e.rebuild()
		return w, nil, true
	case wfEditorAgentsMsg:
		if msg.key != e.key {
			return w, nil, true
		}
		// The catalog is only ever the answer to the picker that asked for
		// it: a row the user has already left keeps whatever it had.
		if pick, ok := e.overlay.(*wfEditorPicker); ok && pick.control == msg.control {
			pick.setOptions(wfPickerOptions(msg.control, msg.agent, msg.agents))
		}
		return w, nil, true
	case wfEditorSavedMsg:
		e.saving = false
		if msg.err != nil {
			e.pending = nil
			var apiErr *apiclient.Error
			if errors.As(msg.err, &apiErr) && apiErr.Status == 409 {
				e.stale = true
				e.version = apiErr.Details["version"]
				e.err = msg.err.Error() + " — press " + opName(keymap.Refresh) + " to re-read it"
				return w, nil, true
			}
			e.err = msg.err.Error()
			return w, nil, true
		}
		e.err, e.stale = "", false
		e.version = msg.result.Version
		// The accepted write is what `u` takes back; an undo clears it.
		if p := e.pending; p != nil && !p.undoing {
			e.undo = p
		} else {
			e.undo = nil
		}
		e.pending = nil
		// The registry reload the write triggered brings the new definition
		// back through the same path an external edit takes.
		return w, w.editorLoadCmd(e.key), true
	}
	return w, nil, false
}
