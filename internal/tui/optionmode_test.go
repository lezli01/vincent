package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// optionKey is an Option key as the full keyboard mode reports it: the
// layout's key, the modifier, and the character it types. The keys in these
// tests are the ones Ghostty 1.4.0 sent on a Hungarian layout.
func optionKey(code rune, text string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Mod: tea.ModAlt, Text: text}
}

func optionShortcutsFor(t *testing.T, on bool) {
	t.Helper()
	was := optionShortcuts.Load()
	setOptionShortcuts(on)
	t.Cleanup(func() { setOptionShortcuts(was) })
}

// TestOptionKeyWhileTyping is task 174 decision 2 in a composer: a bound
// chord runs unless it types plain ASCII, and the setting types them all.
func TestOptionKeyWhileTyping(t *testing.T) {
	for _, tc := range []struct {
		name     string
		msg      tea.KeyPressMsg
		on, off  string
		offTyped bool
	}{
		{"bound, not ASCII", optionKey('d', "∂"), "alt+d", "∂", true},
		{"bound, a letter", optionKey('w', "ę"), "alt+w", "ę", true},
		{"bound, shifted", tea.KeyPressMsg{Code: 'g', Mod: tea.ModAlt | tea.ModShift, Text: "Ū"}, "alt+shift+g", "Ū", true},
		{"bound, ASCII", optionKey('4', "$"), "$", "$", true},
		{"bound, ASCII punctuation", optionKey('.', ";"), ";", ";", true},
		{"unbound, ASCII", optionKey('q', "@"), "@", "@", true},
		{"unbound, not ASCII", optionKey('j', "∆"), "∆", "∆", true},
		{"no text: Option is Alt already", optionKey('d', ""), "alt+d", "alt+d", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := connectedChatRoot(t)
			if !m.activeCapturesInput() {
				t.Fatal("the chat's composer does not have the keyboard")
			}
			for on, want := range map[bool]string{true: tc.on, false: tc.off} {
				optionShortcutsFor(t, on)
				got, ok := m.resolveKey(tc.msg)
				if !ok || got.String() != want {
					t.Errorf("option_shortcuts %v: %q, want %q", on, got.String(), want)
				}
				if typed := typedText(got); typed == strings.HasPrefix(want, "alt+") {
					t.Errorf("option_shortcuts %v: typed as text = %v for %q", on, typed, want)
				}
			}
		})
	}
}

// TestOptionKeyOffATextField: with nothing to type into, a bound chord runs
// whatever it types and whatever the setting says, and an unbound one is the
// character, so a layout that has `[` on Option still reaches the `[` key.
func TestOptionKeyOffATextField(t *testing.T) {
	m := connectedChatRoot(t)
	m.Update(selectViewMsg{id: viewChats})
	if m.activeCapturesInput() || !contextBindsKey(m.activeContext(), "alt+4") {
		t.Fatalf("the chats board is not in front: context %q", m.activeContext())
	}
	optionShortcutsFor(t, false)
	for _, tc := range []struct {
		msg  tea.KeyPressMsg
		want string
	}{
		{optionKey('4', "$"), "alt+4"},
		{optionKey('w', "ę"), "alt+w"},
		{optionKey('f', "["), "["},
	} {
		if got, ok := m.resolveKey(tc.msg); !ok || got.String() != tc.want {
			t.Errorf("%q typing %q = %q, want %q", tc.msg.Keystroke(), tc.msg.Text, got.String(), tc.want)
		}
	}
}

// TestFullModeKeysReadAsBefore: what only the full mode sends — a modifier
// alone, shift+space, composed text without a key — is dropped or read as
// the key the TUI always had.
func TestFullModeKeysReadAsBefore(t *testing.T) {
	m := connectedChatRoot(t)
	for _, code := range []rune{tea.KeyLeftAlt, tea.KeyRightShift, tea.KeyLeftSuper, tea.KeyCapsLock} {
		if _, ok := m.resolveKey(tea.KeyPressMsg{Code: code}); ok {
			t.Errorf("a lone modifier %U was routed as a key", code)
		}
	}
	for _, tc := range []struct {
		msg  tea.KeyPressMsg
		want tea.KeyPressMsg
	}{
		{tea.KeyPressMsg{Code: ' ', Mod: tea.ModShift, Text: " "}, tea.KeyPressMsg{Code: ' ', Text: " "}},
		{tea.KeyPressMsg{Code: ' ', Mod: tea.ModCtrl, Text: "ő"}, tea.KeyPressMsg{Code: 'ő', Text: "ő"}},
		{tea.KeyPressMsg{Code: ' ', Mod: tea.ModCtrl}, tea.KeyPressMsg{Code: ' ', Mod: tea.ModCtrl}},
		{tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}},
		{tea.KeyPressMsg{Code: 'a', Mod: tea.ModShift, Text: "A"}, tea.KeyPressMsg{Code: 'a', Mod: tea.ModShift, Text: "A"}},
	} {
		if got, ok := m.resolveKey(tc.msg); !ok || got != tc.want {
			t.Errorf("%+v resolved to %+v, want %+v", tc.msg, got, tc.want)
		}
	}
}

// TestFullModeAnswer: a terminal granting the mode silences the Option note;
// one granting the codes without the text is not asked again.
func TestFullModeAnswer(t *testing.T) {
	was := wantsFullKeys
	wantsFullKeys = true
	t.Cleanup(func() { wantsFullKeys = was })
	m := connectedChatRoot(t)
	if e := m.View().KeyboardEnhancements; !e.ReportAllKeysAsEscapeCodes || !e.ReportAssociatedText {
		t.Fatalf("the view does not ask for the mode: %+v", e)
	}
	all, text := ansi.KittyReportAllKeysAsEscapeCodes, ansi.KittyReportAssociatedKeys
	m.Update(tea.KeyboardEnhancementsMsg{Flags: 1 | all | text})
	if !m.fullKeys || !m.View().KeyboardEnhancements.ReportAssociatedText {
		t.Fatal("a full grant was not adopted")
	}
	m.Update(tea.KeyboardEnhancementsMsg{Flags: 1 | all})
	if m.fullKeys || m.View().KeyboardEnhancements.ReportAllKeysAsEscapeCodes {
		t.Fatal("a terminal that reports no text is still asked for every key as a code")
	}
}

func TestKeyTextOnAMac(t *testing.T) {
	was := macKeyLabels
	t.Cleanup(func() { macKeyLabels = was })
	for in, want := range map[string]string{
		"alt+d":                     "⌥D",
		"alt+shift+g":               "⌥⇧G",
		"alt+.":                     "⌥.",
		"alt+1":                     "⌥1",
		"alt+enter":                 "⌥enter",
		"alt+y copy code":           "⌥Y copy code",
		"one line (alt+↑/alt+↓); x": "one line (⌥↑/⌥↓); x",
		"ctrl+p":                    "ctrl+p",
		"shift+tab":                 "shift+tab",
		"default+x":                 "default+x",
	} {
		macKeyLabels = true
		if got := keyText(in); got != want {
			t.Errorf("keyText(%q) = %q, want %q", in, got, want)
		}
		macKeyLabels = false
		if got := keyText(in); got != in {
			t.Errorf("off a Mac keyText(%q) = %q", in, got)
		}
	}
}

// TestNoAltSpelledOnAMac: the footer, the help and the palette of a chat
// name no key `alt+` on a Mac.
func TestNoAltSpelledOnAMac(t *testing.T) {
	was := macKeyLabels
	macKeyLabels = true
	t.Cleanup(func() { macKeyLabels = was })
	m := connectedChatRoot(t)
	m.Update(tea.WindowSizeMsg{Width: 200, Height: 60})
	m.openPalette()
	for name, text := range map[string]string{
		"footer": m.footerLine(), "help": m.helpSheet(), "palette": m.palette.render(100, 400),
	} {
		plain := ansi.Strip(text)
		if strings.Contains(plain, "alt+") {
			t.Errorf("the %s still spells alt+:\n%s", name, plain)
		}
		if name != "footer" && !strings.Contains(plain, "⌥") {
			t.Errorf("the %s names no ⌥ key", name)
		}
	}
}

func TestOptionAdviceNamesTheTerminal(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"TERM_PROGRAM": "ghostty"}, "macos-option-as-alt = left"},
		{map[string]string{"TERM_PROGRAM": "Apple_Terminal"}, "Use Option as Meta key"},
		{map[string]string{"TERM_PROGRAM": "iTerm.app"}, "Esc+"},
		{map[string]string{"TERM": "xterm-kitty"}, "macos_option_as_alt"},
		{map[string]string{"TERM_PROGRAM": "tmux", "TMUX": "x"}, "iTerm2"},
		{nil, "Ghostty"},
	} {
		if got := optionAdvice(func(k string) string { return tc.env[k] }); !strings.Contains(got, tc.want) {
			t.Errorf("%v: %q does not name %q", tc.env, got, tc.want)
		}
	}
}
