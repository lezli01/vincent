# 174 — Option shortcuts on a Mac

**Status:** ✅ done (5/5) · **Opened:** 2026-12-12

"The alt shortcuts are not working on mac, there is no alt button." Alt is the
Option key there, and a terminal sends Option as the layout's character unless
it is set to do otherwise. Ghostty does so by default only on US layouts, so on
a Hungarian one Option+d typed `∂`. The note from #1061 and #1140 knew the US
layout's characters and two other terminals' settings, so it mostly stayed
silent. The decisions below were settled with the author on 2026-12-12.

Conventions for this file are in [the tasks README](README.md).

## What this changes

- **#1061's "requesting keyboard enhancements would not help"** — **wrong, and
  replaced**. It holds for the protocol's first level, which is what Bubble Tea
  asks for on its own. The all-keys and associated-text levels report the key
  and the character together.

## Tasks

All five land in one pull request, at the author's request.

- [x] **174.1** The full keyboard mode and `resolveKey`
  (`internal/tui/optionmode.go`). ✓ 2026-12-12
- [x] **174.2** `tui.option_shortcuts`: config, API, client, CLI, settings
  screen. ✓ 2026-12-12
- [x] **174.3** `⌥` key names on a Mac (`keyText`, `opName` in
  `internal/tui/keys.go`). ✓ 2026-12-12
- [x] **174.4** The note names the terminal in use and recognises other
  layouts' symbols. ✓ 2026-12-12
- [x] **174.5** Spec §12.3 and §15, the TUI guide, the configuration reference.
  ✓ 2026-12-12

## Decisions

1. **The fix is in the keyboard protocol, not in the keys.** Moving some 35
   chords was the alternative, and most `ctrl+` letters are taken.
2. **While typing, plain ASCII is typed and anything else yields to a bound
   chord.** A chord that always won would make `[` and `$` untypable on layouts
   that have them on Option. The cost is that on such a layout `alt+4` or `alt+.`
   does nothing from the composer.
3. **`tui.option_shortcuts`, on by default.** A terminal does not say which
   layout is in use, so a layout that writes letters with Option cannot be
   detected; it is the case the setting is for.
4. **A terminal without the mode gets a better note**, not a prefix key.
   `ctrl+p` already reaches every command there.
5. **Only Option changes its name.** `⌥D` and `⌥⇧G`, while `ctrl+p` and
   `shift+tab` stay words. `config.yaml` spells `alt+` on every platform, so a
   file moves between machines.
6. **The mode is asked for on macOS and over SSH only.** Elsewhere Alt already
   arrives as Alt, and there is nothing to gain for the risk.

## Verified by hand

A throwaway program using the same mode, 2026-12-12, Ghostty 1.4.0 on macOS with
a Hungarian layout: chords, the ASCII symbols on Option, accented letters in
both cases, key repeat, editing keys and paste all read correctly. `⌥,`, `⌥U`,
`⌥I` and `⌥N` are dead keys there and send nothing.
