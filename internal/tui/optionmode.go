package tui

import (
	"os"
	"runtime"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
)

// Option as Alt without a terminal setting (task 174). A macOS terminal that
// is not set to send Option as Meta types the layout's character for an
// Option chord, and which character is the layout's business: Option+d is `∂`,
// Option+4 is `$` on a Hungarian keyboard and `¢` on a US one. In the kitty
// keyboard protocol's fullest mode — every key as an escape code, with its
// text — the terminal reports both halves, so the TUI can choose.
//
// The choice (decision 2): off a text field a bound chord is the chord. In
// one, a character that is plain ASCII is typed, because on many layouts
// Option is the only way to type `@`, `[` or `$`; any other character yields
// to the chord, if the surface binds it. `tui.option_shortcuts: false` is for
// a hand that writes with Option — Polish `ą` — and types every character in
// a text field.

// optionShortcuts is `tui.option_shortcuts`, on until a config says no.
var optionShortcuts atomic.Bool

func init() { optionShortcuts.Store(true) }

func setOptionShortcuts(on bool) { optionShortcuts.Store(on) }

// wantsFullKeys is whether to ask for the mode: on a Mac, and over SSH, where
// the keyboard may be a Mac's. Elsewhere Alt already arrives as Alt, and the
// terminal is left in the mode it has always been in.
var wantsFullKeys = runtime.GOOS == "darwin" || os.Getenv("SSH_CONNECTION") != ""

func (m *root) keyEnhancements() tea.KeyboardEnhancements {
	on := wantsFullKeys && !m.refuseFullKeys
	return tea.KeyboardEnhancements{
		ReportAllKeysAsEscapeCodes: on,
		ReportAssociatedText:       on,
	}
}

// reportsOptionText is whether the terminal's answer grants the mode.
func reportsOptionText(msg tea.KeyboardEnhancementsMsg) bool {
	return msg.SupportsAllKeysAsEscapeCodes() && msg.SupportsAssociatedText()
}

// resolveKey turns a key as the full mode reports it into the key the rest of
// the TUI was written against, and answers false for one that is no key at
// all there. A key from a terminal without the mode comes back as it was.
func (m *root) resolveKey(msg tea.KeyPressMsg) (tea.KeyPressMsg, bool) {
	// A modifier pressed on its own is a key in this mode. Routed, it would
	// drop notes and answer anything that takes any key.
	if msg.Code >= tea.KeyLeftShift && msg.Code <= tea.KeyIsoLevel5Shift ||
		msg.Code >= tea.KeyCapsLock && msg.Code <= tea.KeyNumLock {
		return msg, false
	}
	if msg.Text == "" {
		return msg, true
	}
	if msg.Mod&(tea.ModCtrl|tea.ModSuper|tea.ModHyper|tea.ModMeta) != 0 {
		// Composed text carries no key: the terminal sends code 0, which
		// decodes as ctrl+space (a real one has no text).
		if msg.Mod == tea.ModCtrl && msg.Code == tea.KeySpace {
			return typedKey(msg.Text), true
		}
		return msg, true
	}
	if msg.Mod&tea.ModAlt == 0 {
		// shift+space is a chord of its own in this mode, and a space was
		// typed. Every other character already reads as its text.
		if msg.Text == " " {
			return typedKey(" "), true
		}
		return msg, true
	}
	chord := msg
	chord.Text, chord.ShiftedCode = "", 0
	chord.Mod &= tea.ModAlt | tea.ModShift
	if m.capturingBinding() {
		return chord, true
	}
	ctx, popup := m.popupContext()
	if !popup {
		ctx = m.activeContext()
	}
	typing := popup || m.activeCapturesInput()
	if contextBindsKey(ctx, chord.String()) &&
		(!typing || optionShortcuts.Load() && !asciiText(msg.Text)) {
		return chord, true
	}
	return typedKey(msg.Text), true
}

// capturingBinding is whether the next key is being recorded as a binding:
// there a chord is the answer, never its character.
func (m *root) capturingBinding() bool {
	v, ok := m.views[m.active].(*settingsView)
	return ok && !m.popupOpen() && v.bindings != nil && v.bindings.capturing
}

// typedKey is text as a plain key press.
func typedKey(text string) tea.KeyPressMsg {
	code := tea.KeyExtended
	if r := []rune(text); len(r) == 1 {
		code = r[0]
	}
	return tea.KeyPressMsg{Code: code, Text: text}
}

func asciiText(text string) bool {
	for i := range len(text) {
		if text[i] >= 0x80 {
			return false
		}
	}
	return true
}
