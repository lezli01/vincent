package keymap

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Op names a rebindable operation. The string is what `tui.keys` is keyed by.
type Op string

// Surface names where a key is answered. The values are the TUI registry's
// context names, so an error can say "on the chats board" in the words `?`
// already uses. Two surfaces are not contexts: Global (the root's chrome, live
// wherever no text field has the keyboard) and Actions (§6's actions, live on
// every surface ActionsLive reports).
type Surface string

// The two surfaces that are not a single registry context.
const (
	Global  Surface = "global"
	Actions Surface = "task actions"
)

// The §15 vocabulary terms.
const (
	Refresh     Op = "refresh"
	Archive     Op = "archive"
	Delete      Op = "delete"
	DraftRemove Op = "draft_remove"
	Add         Op = "add"
	Editor      Op = "editor"
	FreeText    Op = "free_text"
	Browser     Op = "browser"
	OpenRow     Op = "open_row"
	Scope       Op = "scope"
	Filter      Op = "filter"
	Lane        Op = "lane"
	Result      Op = "result"
	NextFailure Op = "next_failure"
	// AttentionFilter narrows the task table to what needs a human (task
	// 129.18). H for "needs a human".
	AttentionFilter Op = "attention_filter"
	// Comment writes a local comment on an issue in $EDITOR (task 130
	// decision 24, 130.16). W for "write": c is §6 cancel and C is fold.
	Comment Op = "comment"
	// Ready marks an idle in-progress issue ready, or a pending hand-off
	// issue not ready (task 137.11 decision 4). `.` for "done here".
	Ready Op = "ready"
	// Handoff hands the selected pending cards, or the cursor's, to one
	// handoff (task 137.11 decisions 1, 4). I for "integrate".
	Handoff Op = "handoff"
	// Return returns a claimed or waiting issue from its handoff, after a
	// y/n prompt (task 137.11 decision 4). `,` beside ready's `.`.
	Return Op = "return"
	// Steer writes a message into a chat's running turn (task 156 decision
	// 5). ctrl+s for "steer": free on the chat surface, and a key the
	// composer would not type. No adapter can steer yet, so on every chat it
	// names why rather than doing anything else under its name.
	Steer Op = "steer"
	// Compact sends the chat agent's compact command (`/compact` on claude)
	// as the next message, after a y/n prompt (task 157 decision 4). alt+k
	// for "kompact": the composer owns every letter, `c` is §6 cancel, and
	// the textarea binds ctrl+k and alt+c to editing.
	Compact Op = "compact"
	// ChatSearch opens the search over every chat from the chats board
	// (task 158 decision 4). S for "search": `/` filters the list in view.
	ChatSearch Op = "chat_search"
	// ExportChat opens the export form for the chat on screen, or the chats
	// board's selected row (task 159). alt+e for "export" until #1157:
	// Option+e is a dead key on a stock macOS terminal, which sends nothing
	// for it, so it is alt+w for "write" — the chat composer owns every
	// printable key, the textarea binds none of alt+w, and no surface
	// answers it.
	ExportChat Op = "export_chat"
	// Rename changes a chat's title (task 161 decision 6). `r` for rename:
	// the chats boards have no retry, which is the task workspace's `r`.
	Rename Op = "rename"
	// ChatModel opens the chat's model-and-effort picker (task 162 decision
	// 9). alt+p for "pick": the composer owns every printable key and the
	// textarea binds no alt+p.
	ChatModel Op = "chat_model"
	// ChatMode toggles the chat's permission mode between §9.4's two, asking
	// first before raising it to full-auto (task 162 decisions 2–4).
	// shift+tab, the conventional mode key, which the composer leaves unbound
	// (tab is the skills list's, task 124 decision 69).
	ChatMode Op = "chat_mode"
	// ComposeEditor opens the chat composer's draft in $EDITOR and puts
	// what the editor leaves back in the composer (task 163 decision 2).
	// ctrl+g, the key most terminal tools give their editor; follow moved
	// to alt+shift+g for it (task 163 decision 1, amending task 071 decision 5).
	ComposeEditor Op = "compose_editor"
	// ChatMarkdown opens the whole conversation, rendered as Markdown by
	// the daemon, read-only in $EDITOR (task 163 decisions 5, 7). alt+v for
	// "view": a bare v would be typed into the composer.
	ChatMarkdown Op = "chat_markdown"
	// ChatDiff swaps the chat's conversation pane for its diff (task 169
	// decision 3): a pane swap on a key, not a tab strip. alt+d for "diff":
	// the composer owns every printable key and nothing answered alt+d.
	ChatDiff Op = "chat_diff"
	// Conversation moves the keyboard from a chat's composer into its
	// conversation, and back (#1078): expanding a tool call, jumping between
	// prompts or attaching a shell card had needed ctrl+f, esc, then j/k.
	// alt+o for "over there" since #1157: alt+i's Option+i is a dead key on
	// macOS, which then accents the next vowel typed.
	Conversation Op = "conversation"
	// RunningWork moves the keyboard from a chat's composer into the strip of
	// running subagents and commands, and back (task 175). alt+j: free on
	// the chat surface, and Option+j types ∆ at once on macOS, so it is not a
	// dead key.
	RunningWork Op = "running_work"
	// Stash sets the composer's draft aside in the chat's one stash slot, or
	// pops the stash back into an empty composer (task 164 decision 2).
	// alt+s, not ctrl+s: that is Steer, which task 156 decision 5 keeps.
	Stash Op = "stash"
	// PromptHistory opens a picker over every prompt the project's chats
	// have sent (task 164 decision 3). alt+h for "history": ctrl+r is the
	// chat's fixed verbosity cycle.
	PromptHistory Op = "prompt_history"
	// NextChat and PrevChat walk the selected project's live chats in the
	// order the chats board draws them, wrapping (task 165). alt rather than
	// a letter: they work from the chat composer, which types every letter.
	// macOS terminals send alt+ only with Option set to act as Meta; the
	// keys stay rebindable through tui.keys for a terminal that cannot.
	// They were alt+n and alt+shift+n until #1157: Option+n is a dead key on
	// a stock macOS terminal, so neither the chord nor its character arrived
	// on the first press. alt+. and alt+, are > and < without the shift, and
	// the Option characters they type (≥, ≤) arrive at once, so #1140's note
	// can say what to set.
	NextChat Op = "next_chat"
	PrevChat Op = "prev_chat"
	// NextItem and PrevItem step to the neighbouring task from inside a
	// task, and to the neighbouring issue from inside an issue, in the
	// board's order (#1077) — the chat switch's keys, on the surfaces the
	// chat switch is not on.
	NextItem Op = "next_item"
	PrevItem Op = "prev_item"
	// ShellCommand opens the chat's shell prompt, which runs a
	// command in the chat's directory and draws it as a card in the
	// conversation (task 170). alt+x for "execute": the composer owns every
	// printable key, so a `!` typed there stays the message it is (task 124
	// decision 9), and the textarea binds no alt+x.
	ShellCommand Op = "shell_command"
	// QuickCopy copies the newest code block without opening the copy picker,
	// and on each further press the one before it (task 173). alt+y beside
	// the picker's ctrl+y: the composer owns every printable key.
	QuickCopy Op = "quick_copy"
	// Rewind opens the chat's turn picker, to rewind its code, its
	// conversation or both to the state before a turn ran (task 167
	// decision 4). Never `esc esc`: esc is the chat's fixed back key, so a
	// double esc would leave on the first press. alt+z for "undo": the
	// composer owns every printable key, alt+r is the queue's resume, and
	// the textarea binds no alt+z.
	Rewind Op = "rewind"
)

// ChatN are the jumps to the Nth live chat of the selected project, in the
// chats board's order (task 165): alt+1 … alt+9 by default.
const (
	Chat1 Op = "chat_1"
	Chat2 Op = "chat_2"
	Chat3 Op = "chat_3"
	Chat4 Op = "chat_4"
	Chat5 Op = "chat_5"
	Chat6 Op = "chat_6"
	Chat7 Op = "chat_7"
	Chat8 Op = "chat_8"
	Chat9 Op = "chat_9"
)

// ChatJumps is chat_1 … chat_9 in order: ChatJumps[i] opens the chat at
// position i+1.
var ChatJumps = []Op{Chat1, Chat2, Chat3, Chat4, Chat5, Chat6, Chat7, Chat8, Chat9}

// The §6 actions. Archive is the term above: clause 1 working, not a second
// id. Pause is one id for pause and resume, which have been one key since §15.
const (
	Pause     Op = "pause"
	Approve   Op = "approve"
	Reject    Op = "reject"
	Retry     Op = "retry"
	EditRetry Op = "edit_retry"
	Repair    Op = "repair"
	Skip      Op = "skip"
	Cancel    Op = "cancel"
	FollowUp  Op = "follow_up"
	Chat      Op = "chat"
	// ChatWith is Chat with a choice of agent, model and effort first (task
	// 161 decision 7). `T` stays instant; alt+t is its considered twin.
	ChatWith Op = "chat_with"
	// Diagnose is Chat on a stopped task with the question why already sent,
	// carrying what the failure card shows (#1087).
	Diagnose Op = "diagnose"
)

// The global chrome.
const (
	Palette Op = "palette"
	// GoTo opens the screens menu (#1080): every screen with a letter, so the
	// management screens are named on screen and two keys away.
	GoTo          Op = "go_to"
	PaletteAlt    Op = "palette_alt"
	Help          Op = "help"
	HelpAlt       Op = "help_alt"
	NextAttention Op = "next_attention"
	Mouse         Op = "mouse"
	Quit          Op = "quit"
	New           Op = "new"
	// Project opens the project picker (task 132 decision 3). `@` for "at
	// which project": not ctrl+e, which the m11 gate rebinds to, and not one
	// of the ctrl keys bubbles' text fields edit with.
	Project Op = "project"
	// PauseAll takes or lifts the global pause (task 149). `Z` for sleep: no
	// surface uses it, and a capital keeps it out of reach of a stray press.
	PauseAll Op = "pause_all"
)

// Kind is which of decision 1's three families an operation belongs to.
type Kind int

// The three families.
const (
	KindTerm Kind = iota
	KindAction
	KindGlobal
)

// Info describes one operation.
type Info struct {
	Op      Op
	Default string
	Meaning string
	Kind    Kind
	// Surfaces are where the operation is answered. A term lists its
	// contexts; an action is on Actions; a global is on Global, plus any
	// context that answers it as its own row (`new` on the chats board).
	Surfaces []Surface
	// Typing marks the escape hatches that work while a text field has the
	// keyboard (task 076 decision 7, task 114 decision 1): they may only be
	// bound to a key the field would not type.
	Typing bool
}

// catalog is the operation set, in the order the docs list it.
var catalog = []Info{
	{Op: Refresh, Default: "R", Meaning: "refresh / re-read", Kind: KindTerm, Surfaces: []Surface{
		"settings", "new task", "archived tasks", "archived chats", "chats", "workflows", "workflow editor", "workflow graph",
		"step detail", "pull requests", "daemon", "triggers", "trigger ledger", "trigger form",
		"issues", "issue", "issue form", "compare",
	}},
	{Op: Archive, Default: "A", Meaning: "archive", Kind: KindTerm, Surfaces: []Surface{"chats", Actions}},
	{Op: Rename, Default: "r", Meaning: "rename a chat", Kind: KindTerm, Surfaces: []Surface{"chats", "archived chats"}},
	{Op: Delete, Default: "D", Meaning: "delete a persisted record", Kind: KindTerm, Surfaces: []Surface{
		"archived tasks", "archived chats", "projects", "triggers", "issues", "issue",
	}},
	{Op: DraftRemove, Default: "d", Meaning: "remove a row from an open draft", Kind: KindTerm, Surfaces: []Surface{
		"new task fields", "workflow editor",
	}},
	{Op: Add, Default: "a", Meaning: "add / create", Kind: KindTerm, Surfaces: []Surface{
		"new task fields", "projects", "workflows", "workflow editor", "pull requests", "triggers",
		"issues", "issue",
	}},
	{Op: Editor, Default: "e", Meaning: "edit in $EDITOR", Kind: KindTerm, Surfaces: []Surface{
		"settings", "output", "new task", "workflows", "workflow graph", "step detail", "triggers",
		"repair form", "follow-up form", "open a pull request", "comment on a pull request",
		"issue form",
	}},
	{Op: FreeText, Default: "t", Meaning: "type free text instead of picking", Kind: KindTerm, Surfaces: []Surface{
		"new task", "new chat", "workflow editor", "answer form", "repair form", "follow-up form",
		"issue form", "key bindings",
	}},
	{Op: Browser, Default: "o", Meaning: "open in a browser", Kind: KindTerm, Surfaces: []Surface{
		"task overview", "task details", "task pull request", "pull requests", "issues", "issue",
	}},
	{Op: OpenRow, Default: "enter", Meaning: "open or expand the row under the cursor", Kind: KindTerm, Surfaces: []Surface{
		"task table", "archived tasks", "archived chats", "chats", "task pull request",
		"issues", "issue",
	}},
	{Op: Scope, Default: "s", Meaning: "cycle a listing's scope", Kind: KindTerm, Surfaces: []Surface{
		"archived tasks", "archived chats", "chats", "pull requests", "issues",
	}},
	{Op: Filter, Default: "/", Meaning: "filter", Kind: KindTerm, Surfaces: []Surface{
		"settings", "new task", "task table", "archived tasks", "archived chats", "chats", "projects", "pull requests", "triggers",
		"issues", "chat conversation", "output", "diff", "chat diff", "find in pane", "daemon",
	}},
	{Op: Lane, Default: "l", Meaning: "open a fan-out lane", Kind: KindTerm, Surfaces: []Surface{
		"task overview", "timeline", "task details", "output", "diff", "task workflow", "task step details", "task pull request",
	}},
	{Op: Result, Default: "w", Meaning: "open the output the outcome card's result came from", Kind: KindTerm, Surfaces: []Surface{
		"task overview",
	}},
	{Op: NextFailure, Default: "N", Meaning: "jump to the task's next failure", Kind: KindTerm, Surfaces: []Surface{
		"task overview", "timeline", "task details", "output", "diff", "task workflow", "task step details", "task pull request",
	}},
	{Op: AttentionFilter, Default: "H", Meaning: "show only the tasks that need a human", Kind: KindTerm, Surfaces: []Surface{
		"task table",
	}},
	{Op: Comment, Default: "W", Meaning: "comment on the issue", Kind: KindTerm, Surfaces: []Surface{
		"issue",
	}},
	{Op: Ready, Default: ".", Meaning: "mark the issue ready to hand off, or not ready", Kind: KindTerm, Surfaces: []Surface{
		"issues", "issue",
	}},
	{Op: Handoff, Default: "I", Meaning: "hand the selected issues off", Kind: KindTerm, Surfaces: []Surface{
		"issues",
	}},
	{Op: Return, Default: ",", Meaning: "return the issue from its handoff", Kind: KindTerm, Surfaces: []Surface{
		"issues", "issue",
	}},
	{Op: Steer, Default: "ctrl+s", Meaning: "steer the chat's running turn, where its agent can", Kind: KindTerm, Surfaces: []Surface{
		"chat",
	}},
	// Typing: it is answered while the composer has the keyboard, so it may
	// only ever be bound to a key the composer would not type.
	{Op: Compact, Default: "alt+k", Meaning: "compact the chat agent's context (asks first)", Kind: KindTerm, Surfaces: []Surface{
		"chat",
	}, Typing: true},
	{Op: Stash, Default: "alt+s", Meaning: "stash the draft, or pop the stash into an empty composer; a new stash replaces the old one", Kind: KindTerm, Surfaces: []Surface{
		"chat",
	}, Typing: true},
	{Op: PromptHistory, Default: "alt+h", Meaning: "pick an earlier prompt from any chat of the project to insert", Kind: KindTerm, Surfaces: []Surface{
		"chat",
	}, Typing: true},
	{Op: ChatSearch, Default: "S", Meaning: "search every chat", Kind: KindTerm, Surfaces: []Surface{"chats"}},
	{Op: ExportChat, Default: "alt+w", Meaning: "export the chat as Markdown, HTML or JSON", Kind: KindTerm, Surfaces: []Surface{
		"chats", "archived chats", "chat",
	}},
	{Op: ChatModel, Default: "alt+p", Meaning: "pick the chat's model and effort for its next turns", Kind: KindTerm, Surfaces: []Surface{
		"chat",
	}, Typing: true},
	{Op: ChatMode, Default: "shift+tab", Meaning: "toggle the chat's permission mode (asks before full-auto)", Kind: KindTerm, Surfaces: []Surface{
		"chat",
	}, Typing: true},
	// Typing: the composer has the keyboard whenever the chat is up, so
	// both may only be bound to a key it would not type (task 163).
	{Op: ComposeEditor, Default: "ctrl+g", Meaning: "write the chat message in $EDITOR", Kind: KindTerm, Surfaces: []Surface{
		"chat",
	}, Typing: true},
	{Op: ChatMarkdown, Default: "alt+v", Meaning: "open the whole conversation as Markdown in $EDITOR, read-only", Kind: KindTerm, Surfaces: []Surface{
		"chat",
	}, Typing: true},
	// Typing for the same reason: it is pressed from the composer (task 169
	// decision 3).
	{Op: ChatDiff, Default: "alt+d", Meaning: "show the chat's diff in place of the conversation, to review it hunk by hunk", Kind: KindTerm, Surfaces: []Surface{
		"chat", "chat diff",
	}, Typing: true},
	// Typing too: it is pressed from the composer, and pressed again from the
	// conversation it goes back.
	{Op: Conversation, Default: "alt+o", Meaning: "move the keyboard into the chat's conversation, or back to the composer", Kind: KindTerm, Surfaces: []Surface{
		"chat", "chat conversation",
	}, Typing: true},
	// Typing too, for Conversation's reason (task 175).
	{Op: RunningWork, Default: "alt+j", Meaning: "move the keyboard into the chat's running subagents and commands, or back to the composer", Kind: KindTerm, Surfaces: []Surface{
		"chat", "chat work",
	}, Typing: true},
	// Typing for the same reason: the shell prompt is opened from the
	// composer (task 170).
	{Op: ShellCommand, Default: "alt+x", Meaning: "run a shell command in the chat's directory, shown as a card in the conversation", Kind: KindTerm, Surfaces: []Surface{
		"chat", "copy picker",
	}, Typing: true},
	// Typing too: the composer has the keyboard while a proposal is read.
	{Op: QuickCopy, Default: "alt+y", Meaning: "copy the newest code block; again for the one before it", Kind: KindTerm, Surfaces: []Surface{
		"chat", "chat conversation", "output",
	}, Typing: true},
	// Typing for the same reason: the turn picker is opened from the
	// composer (task 167).
	{Op: Rewind, Default: "alt+z", Meaning: "rewind the chat's code, conversation or both to before a turn", Kind: KindTerm, Surfaces: []Surface{
		"chat",
	}, Typing: true},
	// The chat switch (task 165). Typing: the open chat's composer has the
	// keyboard, and these must work from it — including over a pending
	// question's popup.
	{Op: NextChat, Default: "alt+.", Meaning: "open the next chat of the project", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: PrevChat, Default: "alt+,", Meaning: "open the previous chat of the project", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: NextItem, Default: "alt+.", Meaning: "open the next task, or the next issue, in the board's order", Kind: KindTerm, Surfaces: []Surface{
		"task overview", "timeline", "task details", "output", "diff", "task workflow", "task step details", "task pull request", "issue",
	}},
	{Op: PrevItem, Default: "alt+,", Meaning: "open the previous task, or the previous issue, in the board's order", Kind: KindTerm, Surfaces: []Surface{
		"task overview", "timeline", "task details", "output", "diff", "task workflow", "task step details", "task pull request", "issue",
	}},
	{Op: Chat1, Default: "alt+1", Meaning: "open the project's 1st chat", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: Chat2, Default: "alt+2", Meaning: "open the project's 2nd chat", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: Chat3, Default: "alt+3", Meaning: "open the project's 3rd chat", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: Chat4, Default: "alt+4", Meaning: "open the project's 4th chat", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: Chat5, Default: "alt+5", Meaning: "open the project's 5th chat", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: Chat6, Default: "alt+6", Meaning: "open the project's 6th chat", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: Chat7, Default: "alt+7", Meaning: "open the project's 7th chat", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: Chat8, Default: "alt+8", Meaning: "open the project's 8th chat", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},
	{Op: Chat9, Default: "alt+9", Meaning: "open the project's 9th chat", Kind: KindTerm, Surfaces: []Surface{"chats", "chat"}, Typing: true},

	{Op: Pause, Default: "p", Meaning: "pause or resume the task", Kind: KindAction, Surfaces: []Surface{Actions}},
	{Op: Approve, Default: "a", Meaning: "approve the gate", Kind: KindAction, Surfaces: []Surface{Actions}},
	{Op: Reject, Default: "x", Meaning: "reject the gate", Kind: KindAction, Surfaces: []Surface{Actions}},
	{Op: Retry, Default: "r", Meaning: "retry the blocked step", Kind: KindAction, Surfaces: []Surface{Actions}},
	{Op: EditRetry, Default: "E", Meaning: "edit the step in $EDITOR, then retry", Kind: KindAction, Surfaces: []Surface{Actions}},
	{Op: Repair, Default: "R", Meaning: "repair with an agent", Kind: KindAction, Surfaces: []Surface{Actions}},
	{Op: Skip, Default: "s", Meaning: "skip the current step", Kind: KindAction, Surfaces: []Surface{Actions}},
	{Op: Cancel, Default: "c", Meaning: "cancel the task", Kind: KindAction, Surfaces: []Surface{Actions}},
	{Op: FollowUp, Default: "F", Meaning: "follow up on a finished task", Kind: KindAction, Surfaces: []Surface{Actions}},
	// The issue screens' `T` (task 140.9) is the same gesture on an issue's
	// main worktree — talk about this thing, or reopen the chat already doing
	// so — so it is this operation and moves with it, the way `new` is one
	// operation across the chats board and the issue screens.
	{Op: Chat, Default: "T", Meaning: "chat in the task's worktree or on the issue's main worktree, or reopen its open chat", Kind: KindAction, Surfaces: []Surface{Actions, "issues", "issue"}},
	{Op: Diagnose, Default: "Q", Meaning: "ask an agent why the stopped task stopped, in a chat on its worktree", Kind: KindAction, Surfaces: []Surface{Actions}},
	{Op: ChatWith, Default: "alt+t", Meaning: "chat as chat does, choosing the agent, model and effort first", Kind: KindAction, Surfaces: []Surface{Actions, "issues", "issue"}},

	{Op: Palette, Default: ":", Meaning: "open the command palette", Kind: KindGlobal, Surfaces: []Surface{Global}},
	{Op: GoTo, Default: "`", Meaning: "open the screens menu: every screen, each on a letter", Kind: KindGlobal, Surfaces: []Surface{Global}},
	{Op: PaletteAlt, Default: "ctrl+p", Meaning: "open the command palette from a text field", Kind: KindGlobal, Surfaces: []Surface{Global, "chat", "new chat"}, Typing: true},
	{Op: Help, Default: "?", Meaning: "toggle the help", Kind: KindGlobal, Surfaces: []Surface{Global}},
	{Op: HelpAlt, Default: "f1", Meaning: "toggle the help from a text field", Kind: KindGlobal, Surfaces: []Surface{Global, "chat", "new chat"}, Typing: true},
	{Op: NextAttention, Default: "!", Meaning: "jump to the next task or chat needing a human", Kind: KindGlobal, Surfaces: []Surface{Global}},
	{Op: Mouse, Default: "M", Meaning: "toggle the mouse", Kind: KindGlobal, Surfaces: []Surface{Global}},
	{Op: Quit, Default: "q", Meaning: "quit the TUI", Kind: KindGlobal, Surfaces: []Surface{Global}},
	// `new` is §15's one deliberate two-meaning key, and the meanings are one
	// gesture — "make a new one here" — so the chats board's `n` and the
	// issue screens' (task 130.12) are this operation and move with it
	// (decision 1).
	{Op: New, Default: "n", Meaning: "make a new task, or a new chat on the chats board, or a new issue on the issue screens", Kind: KindGlobal, Surfaces: []Surface{Global, "chats", "issues", "issue"}},
	// Not Typing: a text field types `@` (the chat composer's file mention
	// among them), and ctrl+p's palette row reaches the picker from there.
	{Op: Project, Default: "@", Meaning: "switch project", Kind: KindGlobal, Surfaces: []Surface{Global}},
	{Op: PauseAll, Default: "Z", Meaning: "pause all work, or continue it (asks first)", Kind: KindGlobal, Surfaces: []Surface{Global}},
}

// Catalog returns every rebindable operation, in documentation order.
func Catalog() []Info {
	out := make([]Info, len(catalog))
	copy(out, catalog)
	return out
}

// Lookup returns one operation's catalog entry.
func Lookup(op Op) (Info, bool) {
	for _, info := range catalog {
		if info.Op == op {
			return info, true
		}
	}
	return Info{}, false
}

// actionsLive is where §6's actions are answered: the task board and every tab
// of the task workspace. A takeover screen, the archived boards and every popup
// offer none — the popups because they own the keyboard, the archived boards
// because an archived task offers no action (the TUI's tests prove that one
// against taskstate).
var actionsLive = map[Surface]bool{
	"task table": true, "task overview": true, "timeline": true, "task details": true, "output": true,
	"diff": true, "task workflow": true, "task step details": true, "task pull request": true,
}

// ActionsLive reports whether §6's action keys are answered on s.
func ActionsLive(s Surface) bool { return actionsLive[s] }

// capturesText is where a text field owns every printable key whenever the
// surface is up: the chat's composer and the new-chat form (decision 5).
var capturesText = map[Surface]bool{"chat": true, "new chat": true, "chat search": true}

// CapturesText reports whether a text field owns the printable keys on s.
func CapturesText(s Surface) bool { return capturesText[s] }

// listLayer records the operations a capturesText surface answers from a list
// drawn *over* its rows rather than from the rows themselves.
//
// capturesText is a statement about a form's own rows: on the new-chat form
// every printable key reaches a text field (task 067 decision 8), which is why
// the clause below refuses to bind a printable key to anything offered there.
// An open picker is a layer above those rows and is navigating, not typing —
// its filter and its free-text entry are the two states that type, and both
// are entered from it. `t` is offered only while that list has the keyboard,
// so the blanket clause would refuse a row that is in fact reachable, which is
// how the new-chat form's free-text key went unregistered from issue #281
// until task 125.9.
//
// Keyed by operation and surface together: moving the operation to a surface
// whose rows really do swallow it is not covered.
var listLayer = map[string]bool{
	listLayerKey(FreeText, "new chat"): true,
}

func listLayerKey(op Op, s Surface) string { return string(op) + "\x00" + string(s) }

// modalText is the surfaces that exist only inside a text field that has the
// keyboard: a mode of the field rather than a place of their own (task 170).
// The chat composer's vim normal mode is the one — it is reached from the
// composer, which captures text, and nothing but its own keys is answered
// there. So a printable fixed key of one can never meet an operation: an
// operation answered from the composer is Typing and may not be printable,
// and one that is not is never answered while the composer has the keyboard.
// Check and yield leave such a key out of every clash rather than recording
// an exception per letter — vim's set spans most of the alphabet, and a user
// binding `retry` to `o` must not warn that vim's `o` stopped working.
var modalText = map[Surface]bool{"chat composer, vim normal": true}

// outOfReach reports a fixed key no operation can ever share a press with.
func outOfReach(f Fixed) bool {
	if !modalText[f.Surface] {
		return false
	}
	printable, err := printableKey(f.Key)
	return err == nil && printable
}

// Fixed is a key the TUI answers that no operation owns: a surface-local row,
// a member of a multi-key set, a popup's own key, or an unregistered alias.
type Fixed struct {
	Surface Surface
	Key     string
	Meaning string
}

// FixedKeys returns every fixed key, for the TUI's test that holds the list
// against its registry and its handlers.
func FixedKeys() []Fixed {
	out := make([]Fixed, len(fixed))
	copy(out, fixed)
	return out
}

// exception is a recorded decision that lets a key carry more than one meaning.
// It is tied to the key, not to the operations: move one of the operations and
// the exception no longer covers it, which is what makes the shipped defaults
// the only keymap these were ever decided for.
//
// A pair exception (anyKey) is the one departure from that rule (#1208,
// departing from tasks 118 and 128 for the next/previous pairs only): its ops
// may share whatever key they are bound to, default or override, because the
// reason they may share one is where they are answered — never on the same
// surface — and that holds on any key. Only the ops are excepted from each
// other: a third operation, or a fixed key, on that key still clashes. key
// stays the pair's default, the key the decision was first made on.
type exception struct {
	key string
	// ops may share key with each other.
	ops []Op
	// anyFixed lets ops share key with fixed meanings too.
	anyFixed bool
	// anyKey lets ops share any one key with each other, not only key.
	anyKey bool
	why    string
}

var exceptions = []exception{
	{key: "R", ops: []Op{Refresh, Repair}, why: "task 025: repair is on the task workspace, where no screen that re-reads a registry is"},
	{key: "a", ops: []Op{Add, Approve}, anyFixed: true, why: "§6 approve, gated on available_actions and never offered where add is; task 169 decision 3: a accepts a hunk in the chat's diff pane, which holds the keyboard and offers neither"},
	{key: "s", ops: []Op{Scope, Skip}, anyFixed: true, why: "§6 skip, gated on available_actions; an archived row offers none; task 169 decision 3: s switches the chat diff pane's scope, where no listing and no §6 action is"},
	{key: "x", ops: []Op{Reject}, anyFixed: true, why: "task 169 decision 3: x rejects a hunk in the chat's diff pane, which holds the keyboard on a surface that offers no §6 action"},
	{key: "l", ops: []Op{Lane}, anyFixed: true, why: "task 052.6 link on the pull-request takeover, and l as vim-right where no lane is selected"},
	{key: "e", ops: []Op{Editor}, anyFixed: true, why: "e opens the selected row's form on the project overview, and enter or e on the daemon screen"},
	{key: "d", ops: []Op{DraftRemove}, anyFixed: true, why: "d toggles the output and diff tabs in the task workspace, where no draft is open"},
	{key: "n", ops: []Op{New}, anyFixed: true, why: "n is the popups' no, and the popups own the keyboard"},
	{key: "N", ops: []Op{NextFailure}, anyFixed: true, why: "task 129.18: N is the popups' no too, and the popups own the keyboard"},
	{key: "r", ops: []Op{Retry, Rename}, anyFixed: true, why: "r retries the connection while disconnected, when no task is on screen; task 161: rename is on the chats boards, which offer no §6 action"},
	{key: "enter", ops: []Op{OpenRow}, anyFixed: true, why: "enter activates the focused thing on every surface"},
	{key: "ctrl+s", ops: []Op{Steer}, anyFixed: true, why: "task 156 decision 5: ctrl+s is the forms' save or start, and steer is on the chat surface, which is no form and answers no other ctrl+s"},
	{key: "S", ops: []Op{ChatSearch}, anyFixed: true, why: "task 158: S installs skills on the daemon screen and syncs on the issues list, and neither is the chats board"},
	{key: "T", ops: []Op{Chat}, anyFixed: true, why: "task 119: T dry-runs a trigger on the triggers takeover, which offers no available_actions"},
	{key: "alt+.", ops: []Op{NextChat, NextItem}, anyKey: true, why: "#1077: next chat and next task or issue are one move, the next one, on surfaces that never meet: the chats and a chat, and the task workspace and an issue; #1208: on any key the pair is bound to"},
	{key: "alt+,", ops: []Op{PrevChat, PrevItem}, anyKey: true, why: "#1077: the previous one, as alt+. is the next; #1208: on any key the pair is bound to"},
	{key: "shift+tab", ops: []Op{ChatMode}, anyFixed: true, why: "task 162 decision 9: shift+tab switches main tabs and moves between form rows, and the chat surface captures input, so neither reaches it — tab there is the skills list's (task 124 decision 69)"},
}

// Keymap is an effective keymap: every operation's key, defaults with
// overrides applied. The zero value is the shipped keymap.
type Keymap struct {
	keys map[Op]string
	// unbound are operations whose default a user override took on a lenient
	// load (task 128 decision 2): they answer no key until tui.keys gives them
	// one.
	unbound map[Op]bool
	// shadowed are fixed keys a user override took on a lenient load, keyed by
	// fixedKey: the fixed meaning yields on its surface (task 128 decision 3).
	shadowed map[string]bool
}

// Default returns the shipped keymap.
func Default() Keymap { return Keymap{} }

// Key returns the key op is bound to, or "" when op is unbound — a default a
// user override took on a lenient load (task 128 decision 2). Every reader
// treats "" as "no key".
func (k Keymap) Key(op Op) string {
	if key, ok := k.keys[op]; ok {
		return key
	}
	if k.unbound[op] {
		return ""
	}
	if info, ok := Lookup(op); ok {
		return info.Default
	}
	return ""
}

// Overridden reports whether op is bound to something other than its default.
func (k Keymap) Overridden(op Op) bool {
	info, ok := Lookup(op)
	return ok && k.Key(op) != info.Default
}

// Shadowed reports whether the fixed key on s yields to a user-bound
// operation (task 128 decision 3). A handler that answers a fixed key asks
// this first, and `?`, the palette and the footer show a shadowed row as
// unbound.
func (k Keymap) Shadowed(s Surface, key string) bool { return k.shadowed[fixedKey(s, key)] }

func fixedKey(s Surface, key string) string { return string(s) + "\x00" + key }

// retiredOps are operation ids a release removed, each with a note for the
// human whose tui.keys still names one (task 128 decision 1). Build drops such
// an id with a warning rather than refusing the file, so a config.yaml that was
// valid on the release before keeps the daemon starting. A retired id is never
// aliased onto another operation — an override replaces, it does not alias
// (task 118 decision 6) — so the note says what to bind instead.
var retiredOps = map[string]string{}

// fixedNames are names a reader might reasonably try in tui.keys for keys that
// are deliberately not rebindable. Refusing them by name says why, rather than
// "unknown operation" (decision 1).
var fixedNames = map[string]string{
	"group":     "g is a surface-local row of the task table",
	"lanes":     "L is a surface-local row of the task table",
	"merge":     "m is a surface-local row of the Pull Request tab",
	"fold":      "fold is a set of keys (←/→, C/O, space), not one",
	"fold_all":  "fold is a set of keys (←/→, C/O, space), not one",
	"page":      "page is a pair of keys (</>), not one",
	"select":    "selection moves on ↑/↓ everywhere",
	"views":     "the task workspace's tabs move on tab and [/], and the main tabs on tab and shift+tab",
	"back":      "esc is the layer stack, and every layer is closed by it",
	"esc":       "esc is the layer stack, and every layer is closed by it",
	"close":     "esc is the layer stack, and every layer is closed by it",
	"interrupt": "ctrl+c must always kill the TUI",
	"paste":     "ctrl+v is the terminal's paste fallback",
	"tab":       "tab and shift+tab switch the main tabs, and move focus or complete on every other surface",
	"confirm":   "a popup's y/n answer the question the popup prints",
	"decline":   "a popup's y/n answer the question the popup prints",
	"yes":       "a popup's y/n answer the question the popup prints",
	"no":        "a popup's y/n answer the question the popup prints",
	"resume":    "resume is the pause operation: one key for both",
	"follow":    "f is a surface-local row of the output and daemon panes",
}

// Build applies overrides — `tui.keys` as written — to the defaults and checks
// the result strictly. Every problem is reported, sorted, so one edit can fix
// them all. It is the write path's check (PATCH /v1/config): an override that
// lands on a key another operation's default or a fixed key holds is refused
// (task 118 decision 3). A retired id is dropped rather than refused.
func Build(overrides map[string]string) (Keymap, error) {
	km, _, err := build(overrides, false)
	return km, err
}

// BuildLenient is Build for the load paths — daemon start, hot reload and the
// TUI applying a fetched config (task 128 decision 2). An override that lands
// on a key a non-overridden operation's default or a fixed key holds wins: the
// default becomes unbound, the fixed key is shadowed, and a warning says so.
// That is the clash an upgrade introduces when it adds a default the user had
// already bound. A retired id is dropped with a warning. Everything else is
// still an error: an unknown id, bad key syntax, two overrides on one key, and
// the text-field rules (task 118 decision 5).
func BuildLenient(overrides map[string]string) (Keymap, []string, error) {
	return build(overrides, true)
}

func build(overrides map[string]string, lenient bool) (Keymap, []string, error) {
	var errs, warnings []string
	keys := make(map[Op]string, len(overrides))
	for name, key := range overrides {
		op := Op(name)
		info, ok := Lookup(op)
		if !ok {
			if note, retired := retiredOps[name]; retired {
				warnings = append(warnings, fmt.Sprintf("%s: retired operation, override ignored — %s", name, note))
			} else if why, fixedName := fixedNames[name]; fixedName {
				errs = append(errs, fmt.Sprintf("%s: not rebindable — %s", name, why))
			} else {
				errs = append(errs, fmt.Sprintf("%s: unknown operation; want one of %s", name, strings.Join(opNames(), ", ")))
			}
			continue
		}
		norm, err := ParseKey(key)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		if norm != info.Default {
			keys[op] = norm
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return Keymap{}, nil, errors.New(strings.Join(errs, "; "))
	}
	km := Keymap{keys: keys}
	if lenient {
		warnings = append(warnings, km.yield()...)
	}
	if err := Check(km); err != nil {
		return Keymap{}, nil, err
	}
	sort.Strings(warnings)
	return km, dedupe(warnings), nil
}

// yield lets every override win over what an upgrade may have put on its key:
// a non-overridden operation's default becomes unbound and a fixed key is
// shadowed. What two overrides do to each other is left to Check, which still
// refuses it — that clash is the user's own.
func (k *Keymap) yield() []string {
	var warnings []string
	for _, info := range catalog {
		key, ok := k.keys[info.Op]
		if !ok {
			continue
		}
		for _, other := range catalog {
			if _, moved := k.keys[other.Op]; moved || other.Op == info.Op || other.Default != key {
				continue
			}
			if excepted(key, info.Op, use{op: other.Op}) {
				continue
			}
			if k.unbound == nil {
				k.unbound = map[Op]bool{}
			}
			k.unbound[other.Op] = true
			warnings = append(warnings, fmt.Sprintf(
				"%s: %q is %s's default (%s); %s is unbound until tui.keys gives it a key",
				info.Op, key, other.Op, other.Meaning, other.Op))
		}
		for _, f := range fixed {
			// The root's own fixed keys — tab, esc, ctrl+c, ctrl+v — never
			// yield: the layer stack and the way out of the TUI must work on
			// every surface, so a clash with one stays a hard error.
			if f.Key != key || f.Surface == Global || outOfReach(f) || excepted(key, info.Op, use{surface: f.Surface}) {
				continue
			}
			if k.shadowed == nil {
				k.shadowed = map[string]bool{}
			}
			k.shadowed[fixedKey(f.Surface, f.Key)] = true
			warnings = append(warnings, fmt.Sprintf(
				"%s: %q no longer does %q on %s", info.Op, key, f.Meaning, f.Surface))
		}
	}
	return warnings
}

// use is one meaning a key carries somewhere.
type use struct {
	op      Op // empty for a fixed key
	surface Surface
	meaning string
}

func (u use) String() string {
	if u.op != "" {
		return fmt.Sprintf("%s (%s)", u.op, u.meaning)
	}
	return fmt.Sprintf("%q on %s", u.meaning, u.surface)
}

// Check holds a keymap to §15's three clauses and to decision 5's text-field
// rule. It is the function the TUI's registry tests run over the defaults and
// config runs over an override, so it reports a problem in the words a user
// can act on: the operation, the key, and what the key already means.
func Check(k Keymap) error {
	byKey := map[string][]use{}
	for _, info := range catalog {
		key := k.Key(info.Op)
		if key == "" {
			continue
		}
		byKey[key] = append(byKey[key], use{op: info.Op, meaning: info.Meaning})
	}
	for _, f := range fixed {
		if k.Shadowed(f.Surface, f.Key) || outOfReach(f) {
			continue
		}
		byKey[f.Key] = append(byKey[f.Key], use{surface: f.Surface, meaning: f.Meaning})
	}

	var errs []string
	for _, info := range catalog {
		key := k.Key(info.Op)
		if key == "" {
			// Unbound on a lenient load (task 128): it carries no key to check.
			continue
		}
		printable, err := printableKey(key)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", info.Op, err))
			continue
		}
		if printable {
			if info.Typing {
				errs = append(errs, fmt.Sprintf(
					"%s: %q is a key a text field types; this operation exists to work while one has the keyboard, so bind it to a ctrl, alt or function key",
					info.Op, key))
			}
			for _, s := range info.Surfaces {
				if CapturesText(s) && !info.Typing && !listLayer[listLayerKey(info.Op, s)] {
					errs = append(errs, fmt.Sprintf(
						"%s: %q would be typed into the text field on %s; bind it to a ctrl, alt or function key",
						info.Op, key, s))
				}
			}
		}
		for _, other := range byKey[key] {
			if other.op == info.Op {
				continue
			}
			if excepted(key, info.Op, other) {
				continue
			}
			// Report an op-vs-op clash once, from the side listed first.
			if other.op != "" && opIndex(other.op) < opIndex(info.Op) {
				continue
			}
			errs = append(errs, fmt.Sprintf("%s: %q already means %s — one key, one meaning (§15)",
				info.Op, key, other))
		}
	}
	if len(errs) == 0 {
		return nil
	}
	sort.Strings(errs)
	return errors.New(strings.Join(dedupe(errs), "; "))
}

// excepted reports whether a recorded exception lets op share key with other.
// A pair exception (anyKey, #1208) covers its ops on whatever key both are
// bound to; the caller only asks when both are on key. It never sets
// anyFixed, so a fixed key on another key is not shared (a test holds that).
func excepted(key string, op Op, other use) bool {
	for _, e := range exceptions {
		if (e.key != key && !e.anyKey) || !hasOp(e.ops, op) {
			continue
		}
		if other.op == "" && e.anyFixed {
			return true
		}
		if other.op != "" && hasOp(e.ops, other.op) {
			return true
		}
	}
	return false
}

func hasOp(ops []Op, op Op) bool {
	for _, o := range ops {
		if o == op {
			return true
		}
	}
	return false
}

func opIndex(op Op) int {
	for i, info := range catalog {
		if info.Op == op {
			return i
		}
	}
	return len(catalog)
}

func opNames() []string {
	out := make([]string, 0, len(catalog))
	for _, info := range catalog {
		out = append(out, string(info.Op))
	}
	return out
}

func dedupe(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}
