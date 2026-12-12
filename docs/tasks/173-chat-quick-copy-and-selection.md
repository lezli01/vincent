# 173 — Quick copy and pane selection

**Status:** ✅ done (5/5) · **Opened:** 2026-12-12

Two complaints about reading a chat. Taking a command or a snippet an agent
proposed meant opening the copy picker and finding it, or selecting it by hand;
and selecting by hand took the panes beside the conversation along, because the
terminal selects whole rows of the screen. The decisions below were settled
with the author in one design session on 2026-12-12.

Conventions for this file are in [the tasks README](README.md).

## What this changes

- **Spec §15 Mouse, "No drag, no right-click"** — **amended**: a drag selects
  in two panes (decision 1). There is still no right-click.
- **Task 076 decision 5's row order** — **amended**: code leads, whole
  messages follow, and inline code is a row (decisions 5 and 7).
- **Task 170's one-line shell prompt** — **amended**: it takes several lines
  (decision 9).
- **Task 124 decision 9 is kept**: a composer message starting with `!` is
  sent as typed. A proposed command goes to the shell prompt instead
  (decision 8).

## Tasks

All five land in one pull request, at the author's request.

- [x] **173.1** Selection in the chat's conversation and the task workspace's
  output pane: the wrap's marks (`internal/tui/linesel.go`) and the engine
  (`textsel.go`). ✓ 2026-12-12
- [x] **173.2** `[copy]` and `[run…]` on a finished code block's header.
  ✓ 2026-12-12
- [x] **173.3** `quick_copy` (`alt+y`). ✓ 2026-12-12
- [x] **173.4** The copy picker: code first, inline code, and `alt+x` to the
  shell prompt; the prompt takes several lines. ✓ 2026-12-12
- [x] **173.5** Spec §12.3 and §15 amendments, the TUI guide, the
  configuration reference and troubleshooting. ✓ 2026-12-12

## Decisions

1. **vincent does the selecting.** A terminal cannot know where a pane ends,
   so no setting fixes its selection. A "reading mode" that hid the other
   panes was the alternative, and is a mode to remember before every copy.
   Holding shift (option on some terminals) and `M` still give the terminal's
   own selection, side panes included.
2. **The release copies**, and the status line says so. The highlight stays
   until the next key or press.
3. **What is copied is the source's text, not the cells.** The pane's gutters,
   a card's border and a block's header are left out, and a line the pane
   wrapped is one line. A list item keeps its marker. How a line was broken is
   recorded where it is wrapped, since it cannot be read back off the screen.
   What the pane itself cut short with `…` (a shell card's long line) copies
   cut short, and a tab drawn as spaces copies as spaces; the block's own copy
   has neither limit.
4. **The pane holds still under a drag.** Output that arrives is drawn on
   release. A drag held past the top or bottom edge scrolls. A double click
   takes a word, path or URL; a triple click takes the line. A click on a tool
   call therefore acts when the button comes up.
5. **What is copyable is what Markdown says is code**: fenced blocks and
   inline spans. A marker the agent is told to write was rejected: it depends
   on four CLIs obeying an instruction, and does nothing for a conversation
   that is already over.
6. **Three ways in**: a label on the block, one key for the newest block, and
   the picker. A block still being written has no label and is not `alt+y`'s.
7. **The picker stays grouped by message**, newest first; within one, blocks,
   then inline code with duplicates removed, then the whole message.
8. **A proposed command goes to the shell prompt, never straight to a shell.**
   `[run…]` and the picker's `alt+x` fill it in; the human reads it and
   presses enter. An agent's text never runs on one key or click. `[run…]` is
   drawn on blocks whose language is a shell's; the picker takes any code row.
   Neither is offered where the chat has ended, or in a task, which has no
   prompt.
9. **The prompt shows every line it will run**, or counts the ones it has no
   room for, which is what makes keeping a paste's line breaks safe.
10. **Copy is exact; run is cleaned.** Where a block has lines starting with
    `$ `, running takes those alone, without the `$ `; copying takes the block
    as written.
