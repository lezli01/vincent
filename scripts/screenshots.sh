#!/usr/bin/env bash
# Documentation screenshots — the real TUI, captured from a real terminal.
#
# Every image under docs/assets/tui-*.png is produced by this script and
# nothing else. It seeds a throwaway vincent installation (its own config and
# data dirs, its own git repos, its own daemon), drives the workload into the
# states the docs talk about, and then photographs the actual program with
# VHS — a real pty, a real terminal emulator, a real frame. Nothing here is
# drawn by hand: if a panel changes, the next run of this script shows the
# change, and a screenshot that no longer matches the code is a bug this
# script fixes rather than a picture someone has to redraw.
#
#   scripts/screenshots.sh          seed, capture every shot, clean up
#   scripts/screenshots.sh seed     seed and leave the daemon running
#   scripts/screenshots.sh capture  capture against an already-seeded tree
#   scripts/screenshots.sh clean    stop the daemon and remove the tree
#
#   VINCENT_SHOTS_DIR=<path>   where to seed (default: /tmp/vincent-demo — short
#                              on purpose: three of the shots show a repo path)
#   VINCENT_SHOTS_ONLY=<name>  capture one tape (e.g. `tui-project-overview`)
#
# Unlike the acceptance gates this is **not** cross-platform and CI does not
# run it: VHS needs ttyd and ffmpeg, and the seeded workflows use a POSIX
# shell rather than the sh∩pwsh intersection the gates are held to. It is a
# maintainer tool, run on demand when the UI it photographs has moved.
#
# Requirements: bash, go, git, curl, jq, vhs (`brew install vhs`) — but **not
# vhs 0.12.0**, which renders nothing at all. It cancels the context its own
# ffmpeg step then runs under, so `exec.CommandContext` refuses to start the
# process: every tape exits 0, prints "Creating …", and writes neither the GIF
# nor the Screenshot. 0.11.0 renders. The `[[ -f … ]]` check after each tape is
# what turns that silence into a failure instead of an empty success.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SHOTS="${VINCENT_SHOTS_DIR:-/tmp/vincent-demo}"
SHOTS="${SHOTS%/}"

BIN="$SHOTS/bin"
CONFIG_DIR="$SHOTS/config"
DATA_DIR="$SHOTS/data"
HOME_DIR="$SHOTS/home"
REPOS="$SHOTS/repos"
TAPES="$SHOTS/tapes"
GIFS="$SHOTS/gifs"
SESSIONS="$SHOTS/sessions"
OUT="$ROOT/docs/assets"

VINCENT="$BIN/vincent"
FAKEAGENT="$BIN/fakeagent"
FAKEGH="$BIN/fakegh"
FAKEJIRA="$BIN/fakejira"

# The fake Jira site's throwaway credentials (task 142.20). The daemon reads
# Jira credentials only from its environment — jira.user_env/jira.token_env,
# JIRA_USER/JIRA_API_TOKEN by default — so daemon_up sets these two there and
# nowhere else: the maintainer's own Jira token never reaches the seed.
JIRA_SHOTS_USER="docs@example.invalid"
JIRA_SHOTS_TOKEN="shots-jira-token"

export VINCENT_CONFIG_DIR="$CONFIG_DIR"
export VINCENT_DATA_DIR="$DATA_DIR"

# The frame. 2400×1400 at font size 28 is ~140×40 cells — comfortably past
# the 128×24 threshold where New task, Projects and Workflows switch to their
# guided two-pane layouts (§15), which is the form the docs describe.
COLS_PX=2400
ROWS_PX=1400
FONT_PX=28

fail() { echo "SHOTS FAIL: $*" >&2; exit 1; }
say() { printf '\n== %s\n' "$*"; }

# ---------------------------------------------------------------------------
# API plumbing, borrowed from the gates: the daemon writes its port and token
# under the data dir, and everything the seed does afterwards goes over the
# same localhost API a client would use.
# ---------------------------------------------------------------------------
PORT="" TOKEN="" BASE=""
api() { # api METHOD PATH [JSON_BODY]
  local method="$1" path="$2" body="${3:-}" out status
  local args=(-sS -X "$method" -H "Authorization: Bearer $TOKEN" -w $'\n%{http_code}')
  [[ -n "$body" ]] && args+=(-H "Content-Type: application/json" -d "$body")
  out="$(curl "${args[@]}" "$BASE$path")" || fail "curl $method $path failed"
  status="${out##*$'\n'}"
  out="${out%$'\n'*}"
  [[ "$status" == 2* ]] || fail "$method $path -> $status: $out"
  printf '%s' "$out"
}

wait_state() { # wait_state ID STATE [TIMEOUT_S]
  local id="$1" want="$2" limit="${3:-90}" state
  for (( i = 0; i < limit * 2; i++ )); do
    state="$(api GET "/tasks/$id" | jq -r .state)"
    [[ "$state" == "$want" ]] && return 0
    sleep 0.5
  done
  fail "task $id never reached $want (last: ${state:-unknown})"
}

wait_hold() { # wait_hold ID [TIMEOUT_S] — queued on an agent's usage window
  local id="$1" limit="${2:-90}" reason
  for (( i = 0; i < limit * 2; i++ )); do
    reason="$(api GET "/tasks/$id" | jq -r '.queued_reason // "null"')"
    [[ "$reason" == "usage_limit" ]] && return 0
    sleep 0.5
  done
  fail "task $id never parked on a usage-limit hold (last: ${reason:-unknown})"
}

wait_chat() { # wait_chat ID STATE [TIMEOUT_S]
  local id="$1" want="$2" limit="${3:-90}" state
  for (( i = 0; i < limit * 2; i++ )); do
    # GET /v1/chats/{id} answers {chat, turns}: the state is the chat's.
    state="$(api GET "/chats/$id" | jq -r .chat.state)"
    [[ "$state" == "$want" ]] && return 0
    sleep 0.5
  done
  fail "chat $id never reached $want (last: ${state:-unknown})"
}

daemon_up() {
  # $BIN leads the daemon's PATH so the `gh` it resolves is the wrapper around
  # cmd/fakegh, and no token reaches it: a `gh` that failed to answer would
  # otherwise fall back to a REST call against api.github.com.
  #
  # $HOME is the seeded one (see seed_home), so the skills the daemon view
  # reports are the seed's and not the maintainer's. Go's caches are pinned
  # to the real ones first: the soak step runs `go test` under this HOME, and
  # a cold build cache would spend the first minute of it compiling the
  # standard library.
  local gocache gomodcache gopath
  gocache="$(go env GOCACHE)"
  gomodcache="$(go env GOMODCACHE)"
  gopath="$(go env GOPATH)"
  env -u GITHUB_TOKEN -u GH_TOKEN HOME="$HOME_DIR" GOCACHE="$gocache" \
    GOMODCACHE="$gomodcache" GOPATH="$gopath" PATH="$BIN:$PATH" \
    JIRA_USER="$JIRA_SHOTS_USER" JIRA_API_TOKEN="$JIRA_SHOTS_TOKEN" \
    "$VINCENT" daemon start >/dev/null
  PORT="$(jq -r .port "$DATA_DIR/daemon.json")"
  TOKEN="$(cat "$DATA_DIR/token")"
  BASE="http://127.0.0.1:$PORT/v1"
}

daemon_attach() {
  [[ -f "$DATA_DIR/daemon.json" ]] || fail "nothing seeded at $SHOTS — run 'scripts/screenshots.sh seed' first"
  PORT="$(jq -r .port "$DATA_DIR/daemon.json")"
  TOKEN="$(cat "$DATA_DIR/token")"
  BASE="http://127.0.0.1:$PORT/v1"
  curl -sS -f -H "Authorization: Bearer $TOKEN" "$BASE/health" >/dev/null \
    || fail "the seeded daemon is not answering on $BASE — re-seed"
}

# jira_up starts cmd/fakejira on a loopback port of its own choosing — the
# one Jira site the mobile-app project is bound to (task 142.20). It runs
# beside the daemon rather than under it, so `seed` leaves it up for
# `capture` the way it leaves the daemon up; its pid and port are kept under
# $SHOTS for jira_down. http:// is accepted for a binding only on a loopback
# host (§5.6), which this is.
JBASE=""
jira_up() {
  local portfile="$SHOTS/jira-port"
  rm -f "$portfile"
  # Every descriptor is the fake's own (review F2): in `seed` mode it
  # outlives this script, and an inherited stdout would hold a pipe the
  # seed was run into — `screenshots.sh seed | tee log` — open until `clean`.
  "$FAKEJIRA" serve --addr 127.0.0.1:0 --port-file "$portfile" \
    --corpus "$SHOTS/jira-corpus.json" \
    --user "$JIRA_SHOTS_USER" --token "$JIRA_SHOTS_TOKEN" \
    < /dev/null > "$SHOTS/fakejira.out" 2> "$SHOTS/fakejira.err" &
  echo $! > "$SHOTS/fakejira.pid"
  for (( i = 0; i < 40; i++ )); do
    [[ -s "$portfile" ]] && break
    kill -0 "$(cat "$SHOTS/fakejira.pid")" 2>/dev/null || fail "fakejira exited: $(cat "$SHOTS/fakejira.err")"
    sleep 0.5
  done
  [[ -s "$portfile" ]] || fail "fakejira wrote no port file"
  JBASE="http://127.0.0.1:$(tr -d '\r\n' < "$portfile")"
}

# jira_is_ours says whether pid $1 is still the fake jira_up started for
# this $SHOTS: a fakejira whose argv names this installation's port file.
jira_is_ours() {
  local args
  args="$(ps -p "$1" -o args= 2>/dev/null)" || return 1
  [[ "$args" == *fakejira* && "$args" == *"$SHOTS/jira-port"* ]]
}

# jira_down stops the fake the way scripts/142-gate.sh does: the shutdown
# endpoint first, then a kill for a survivor, so `clean` leaves no process.
# Unlike the gate's $!, this pid crosses invocations through a file that can
# outlive its process — a crashed fake, a reboot over a persistent /tmp — so
# it is signalled only while it is provably still the fake (review F1), the
# PID-reuse guard recovery applies to agent processes.
jira_down() {
  local pid=""
  [[ -f "$SHOTS/fakejira.pid" ]] && pid="$(cat "$SHOTS/fakejira.pid")"
  [[ -n "$pid" ]] || return 0
  if ! jira_is_ours "$pid"; then
    rm -f "$SHOTS/fakejira.pid"
    return 0
  fi
  if [[ -s "$SHOTS/jira-port" ]]; then
    curl -sS -X POST --max-time 5 "http://127.0.0.1:$(tr -d '\r\n' < "$SHOTS/jira-port")/_fake/shutdown" >/dev/null 2>&1 || true
  fi
  for (( i = 0; i < 20; i++ )); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.5
  done
  if jira_is_ours "$pid"; then
    kill -9 "$pid" 2>/dev/null || true
  fi
  rm -f "$SHOTS/fakejira.pid"
}

do_clean() {
  if [[ -x "$VINCENT" ]]; then
    "$VINCENT" daemon stop --force >/dev/null 2>&1 || true
  fi
  jira_down
  rm -rf "$SHOTS"
  echo "removed $SHOTS"
}

# ---------------------------------------------------------------------------
# Seeding
# ---------------------------------------------------------------------------

# make_repo NAME — a small, real repository with enough files that a diff of
# it is worth a picture.
make_repo() {
  local name="$1" dir="$REPOS/$1"
  mkdir -p "$dir/internal" "$dir/docs"
  git init -q -b main "$dir"
  git -C "$dir" config user.name "vincent docs"
  git -C "$dir" config user.email docs@example.invalid
  git -C "$dir" config commit.gpgsign false
  cat > "$dir/README.md" <<EOF
# $name

Demo repository seeded by scripts/screenshots.sh.
EOF
  printf 'package server\n\nfunc Handle() {}\n' > "$dir/internal/server.go"
  printf 'package server\n\nfunc Limit() int { return 100 }\n' > "$dir/internal/limits.go"
  printf 'package server\n\nfunc Cache() {}\n' > "$dir/internal/cache.go"
  printf '# %s\n\nHow this service is operated.\n' "$name" > "$dir/docs/runbook.md"
  cat > "$dir/internal/limits_test.go" <<'GOTEST'
package server

import "testing"

func TestLimitDefault(t *testing.T) {
	if Limit() != 100 {
		t.Fatalf("Limit() = %d, want 100", Limit())
	}
}

func TestLimitIsPositive(t *testing.T) {
	if Limit() <= 0 {
		t.Fatal("the limit must be positive")
	}
}

func TestHandleDoesNotPanic(t *testing.T) {
	Handle()
}

func TestCacheDoesNotPanic(t *testing.T) {
	Cache()
}
GOTEST
  printf 'module example.com/%s\n\ngo 1.24\n' "$name" > "$dir/go.mod"
  git -C "$dir" add -A
  git -C "$dir" commit -qm "initial commit"
  git init -q --bare "$REPOS/$name.git"
  git -C "$dir" remote add origin "$REPOS/$name.git"
  git -C "$dir" push -q origin main
}

# seed_home — the $HOME the daemon and every tape's TUI run under (issue
# #415). Two things vincent reads hang off it: the published-skill store the
# daemon view's skills line reports on (§9.8, task 095), and claude's
# settings.json, whose status line the same view offers to set up (task 082).
# Without it those two lines would photograph the maintainer's own machine.
# One skill is installed a version behind and linked into claude, and the
# other is not installed at all, so the offer has both kinds of row.
seed_home() {
  local store="$HOME_DIR/.agents/skills/vincent-workflows"
  mkdir -p "$store" "$HOME_DIR/.claude/skills"
  sed 's/^  version: .*/  version: 1.0.0/' "$ROOT/skills/vincent-workflows/SKILL.md" > "$store/SKILL.md"
  grep -qx '  version: 1.0.0' "$store/SKILL.md" \
    || fail "seed_home: skills/vincent-workflows/SKILL.md carries no metadata.version to wind back"
  ln -s ../../.agents/skills/vincent-workflows "$HOME_DIR/.claude/skills/vincent-workflows"
}

# agent_wrapper NAME ENV... — the config points each adapter at its own
# wrapper so one daemon can run three different fake CLIs at once: a slow one
# whose tasks stay `running` for the camera, a fast one that drives tasks
# through to a gate, and one that asks a question. The alternative — one
# FAKEAGENT_SCENARIO for the whole process — cannot hold a board in more than
# one state at a time.
agent_wrapper() {
  local name="$1"; shift
  wrap "$FAKEAGENT" "$name" "$@"
}

# wrap TARGET NAME ENV... — $BIN/NAME runs TARGET with ENV added. Each
# assignment is single-quoted, so a value may carry spaces.
wrap() {
  local target="$1" name="$2"; shift 2
  {
    printf '#!/bin/sh\n'
    printf 'exec env'
    for kv in "$@"; do printf " '%s'" "$kv"; done
    printf ' "%s" "$@"\n' "$target"
  } > "$BIN/$name"
  chmod +x "$BIN/$name"
}

# write_config CLAUDE_WRAPPER — the claude adapter is swapped three times
# mid-seed, because one process-wide FAKEAGENT_SCENARIO cannot hold a
# conversation, ask two different questions and run out of quota at once. The
# daemon hot-reloads config.yaml (§12.3), so this needs no restart.
#
# The order is fixed and one-way: chat, then the two that ask (triage for the
# task, ask for the chat), then walled. An observed
# usage window is recorded against the **adapter** and outlives the swap (§11,
# task 026), so anything that needs claude to answer has to be seeded before
# `agent-walled` has ever run — after it, every claude task parks on the hold
# and every claude chat turn fails.
write_config() {
  cat > "$CONFIG_DIR/config.yaml" <<EOF
# Seeded by scripts/screenshots.sh. Each adapter points at a wrapper around
# cmd/fakeagent so no real agent CLI — and no real spend — is involved.
max_parallel_tasks: 4
# Four, not the default three: the seed holds two chats live for the whole
# capture (C_INFRA running, C_ASK asking), and the compare needs two more.
max_parallel_chats: 4
branch_template: "feat/{{.ID}}{{with .Slug}}-{{.}}{{end}}"
agents:
  claude:
    path: "$BIN/$1"
  codex:
    path: "$BIN/agent-slow"
  cursor:
    path: "$BIN/agent-fast"
  copilot:
    path: "$BIN/agent-copilot"
# On, so the triggers shot shows an armed trigger rather than the global-off
# banner. The seeded triggers only ever seed, so no task comes of it.
triggers:
  enabled: true
# The pull-request reconciler on a short tick, so the web project's pull
# request is linked to its task seconds after the seed pushes the branch
# rather than on the five-minute default. Every call it makes is to
# cmd/fakegh (see daemon_up).
github:
  poll_interval: 5s
# Off, so closing an issue (paged, the delivered train issue, the
# handoff-train workflow's deliver --close) leaves its done tasks on the board
# and off the archived board, as the committed pictures show them. The key
# is on no captured screen, so its value changes no picture.
archive_tasks_on_issue_close: false
# On, for the one Jira-bound project (task 142.20), answered by cmd/fakejira
# (see jira_up). A short tick, so a close made in the fake reaches vincent
# seconds later rather than on the five-minute default.
jira:
  enabled: true
  poll_interval: 5s
EOF
}

do_seed() {
  command -v vhs >/dev/null 2>&1 || fail "vhs is not on PATH — brew install vhs"
  command -v jq >/dev/null 2>&1 || fail "jq is not on PATH"

  do_clean >/dev/null 2>&1 || true
  mkdir -p "$BIN" "$CONFIG_DIR/workflows" "$CONFIG_DIR/triggers" "$DATA_DIR" "$HOME_DIR" "$REPOS" "$TAPES" "$GIFS" "$SESSIONS"
  seed_home

  # Built with the release ldflags rather than plain `go build`: the TUI
  # header prints its own version, and an uninjected build prints the module
  # pseudo-version (`v0.5.1-0.2026…+dirty`), which is noise in a screenshot.
  say "build vincent + fakeagent + fakegh + fakejira"
  local vpkg="github.com/lezli01/vincent/internal/version" vtag
  # Matched to release tags only, as master-build.yml does: since task 147
  # the rolling `master-latest` prerelease tag is the nearest tag on any
  # branch cut from master, and an unmatched describe stamps every frame
  # `vincent master-latest` (review F1).
  vtag="$(git -C "$ROOT" describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' 2>/dev/null || echo v0.0.0)"
  (cd "$ROOT" && go build -trimpath \
    -ldflags "-X $vpkg.version=${vtag#v} -X $vpkg.commit=$(git -C "$ROOT" rev-parse --short HEAD) -X $vpkg.date=$(date -u +%Y-%m-%d)" \
    -o "$BIN/" ./cmd/vincent ./cmd/fakeagent ./cmd/fakegh ./cmd/fakejira)

  agent_wrapper agent-slow FAKEAGENT_DIALECT=codex FAKEAGENT_SCENARIO_CODEX=success FAKEAGENT_DELAY_MS=3600000
  agent_wrapper agent-fast FAKEAGENT_DIALECT=cursor FAKEAGENT_SCENARIO_CURSOR=success FAKEAGENT_DELAY_MS=1500
  # copilot is registered on every daemon (task 138), so the adapter rows
  # photograph it too. Pointed at the fake like the other three: unset, the
  # daemon would probe whatever real `copilot` is on the operator's PATH and
  # the pictures would carry that build. FAKEAGENT_DIALECT makes the version
  # and help probes answer as copilot 1.0.105 does.
  agent_wrapper agent-copilot FAKEAGENT_DIALECT=copilot FAKEAGENT_SCENARIO_COPILOT=success FAKEAGENT_DELAY_MS=1500
  agent_wrapper agent-ask FAKEAGENT_SCENARIO=ask-question FAKEAGENT_ASK_MULTI=1
  # The question the answer-form shot is of (issue #414), asked in the terms
  # of the task it parks — a replica restore — rather than the fake's built-in
  # colours and toppings. One single-choice question and one multi-select, so
  # the picture has both kinds of row. No apostrophes: wrap single-quotes it.
  agent_wrapper agent-triage FAKEAGENT_SCENARIO=ask-question "FAKEAGENT_ASK_QUESTIONS=$(jq -cn '[
    {header: "Restore from",
     question: "The eu-west replica is 40 minutes behind the primary. What should I rebuild it from?",
     multiSelect: false,
     options: [
       {label: "The 02:00 snapshot", description: "Faster, then replays nine hours of WAL"},
       {label: "A fresh base backup", description: "Slower, and loads the primary while it runs"}]},
    {header: "Before cutover",
     question: "What should happen before it takes read traffic again?",
     multiSelect: true,
     options: [
       {label: "Pause the reporting jobs", description: "They are its heaviest readers"},
       {label: "Page the on-call DBA", description: "A second pair of eyes on the lag"}]}]')"
  # A CLI that answers a chat turn with a markdown document — a heading, a
  # fenced code block, two links — because the chat shots are of prose and of
  # what the reader actions (task 076) can take out of it. The session store
  # is what makes turn 2 a different answer from turn 1: the fake CLI resumes
  # its own conversation exactly as the real one does.
  agent_wrapper agent-chat FAKEAGENT_SCENARIO=chat-reply "FAKEAGENT_SESSION_DIR=$SESSIONS"
  # A CLI whose account has run out, naming its own reset 90 minutes out. It
  # is what leaves one adapter observed-spent for the board header badge and
  # the daemon view's quota line (task 026) — without it those two shots
  # photograph a state no seeded daemon is ever in.
  #
  # It also carries the skill listing the chat-skills shots are of (task
  # 124.19), because this — not agent-chat — is where `claude` points when
  # do_capture runs: the swaps below are one-way, so agent-walled is the last
  # thing write_config wrote, and a listing probe is a fresh run of the
  # *configured* binary rather than anything the seed warmed (skillTTL is five
  # minutes and the chat tapes are taken half an hour later). The version goes
  # with it because claude.skillListingFloor is 2.1.277 and cmd/fakeagent
  # reports 2.1.224 by default, which lists as a positive no with no rows at
  # all — the trap scripts/m14-gate.sh pins the same version against. Neither
  # variable disturbs the quota: `initialize` is answered ahead of any
  # scenario dispatch, so this wrapper still walls every task it is given.
  #
  # Ten skills in the seeded repositories' own terms, one of each kind the row
  # line draws differently — a project skill with an argument hint, a user
  # skill, a long namespaced plugin skill — with each scope written into the
  # description text, since claude reports scope nowhere else. Three names
  # share the `re` prefix the inline shot types, and `review-pr` is found
  # under it by its bare name. The one `builtin` row does not appear: no chat
  # turn runs on this binary, so the cache withholds it until one does (§9.6,
  # task 124.16). No apostrophes: wrap single-quotes every assignment.
  agent_wrapper agent-walled FAKEAGENT_SCENARIO=usage-limit FAKEAGENT_USAGE_LIMIT_RESET=5400 \
    FAKEAGENT_VERSION=2.1.277 "FAKEAGENT_CLAUDE_COMMANDS=$(jq -cn '[
    {name: "replay-request", argumentHint: "[capture-file]",
     description: "Replay a captured HTTP call against a local build. (project)"},
    {name: "rehearse-limits", argumentHint: "",
     description: "Dry run a bucket change over last week traffic. (user)"},
    {name: "retune-buckets", argumentHint: "[plan]",
     description: "Propose per-plan token bucket sizes from the hit rate. (project)"},
    {name: "vincent-workflows:review-pr", argumentHint: "[number]",
     description: "Walk a pull request and leave one comment per finding. (plugin vincent-workflows)"},
    {name: "rate-limit-audit", argumentHint: "",
     description: "Find every path that skips the token bucket. (project)"},
    {name: "bump-quota", argumentHint: "[account]",
     description: "Lift a customer plan limit and log who did it. (project)"},
    {name: "trace-call", argumentHint: "",
     description: "Follow one API call through all of its hops. (user)"},
    {name: "bench-buckets", argumentHint: "",
     description: "Time the limiter hot path at 10k calls a second. (project)"},
    {name: "docs-sync", argumentHint: "[page]",
     description: "Align the API guide with the handler it talks about. (user)"},
    {name: "tidy-imports", argumentHint: "[package]",
     description: "Sort and group Go imports in a package. (project)"},
    {name: "compact", argumentHint: "", builtin: true,
     description: "Free up context by summarizing the conversation so far"}]')"
  # The GitHub half (issue #414): cmd/fakegh as `gh`, which daemon_up puts
  # first on the daemon's PATH. The web project's origin names acme/web, so the
  # fake answers as that repository, and its open pull request #412 — with a
  # check rollup of a failed Actions build, a running test, a passing
  # third-party check and a legacy commit status — is pointed at the branch
  # the design-tokens task is given. That task is created second, which is how
  # its branch can be spelled here before it exists; the seed checks it.
  #
  # Its issues (issue #677) are a corpus file rather than the fake's built-in
  # two, so the issue shots read in the web project's own terms: three open
  # issues, one carrying a two-comment thread that the import mirrors, which
  # is what the issue detail's Comments section is a picture of. The comment
  # counts are left out — the fake recomputes them from the comment rows.
  cat > "$SHOTS/gh-issues.json" <<'EOF'
[
  {"id": 3000142, "node_id": "I_fake142", "number": 142,
   "title": "Header flickers on first paint in Safari",
   "body": "On a cold load in Safari 18 the header renders once unstyled and again a frame later.\n\nSteps:\n\n1. Clear the cache.\n2. Open `/dashboard`.\n3. Watch the logo and the nav jump.",
   "state": "open", "state_reason": null, "closed_at": null,
   "created_at": "2026-09-28T09:12:00Z", "updated_at": "2026-09-30T16:40:00Z",
   "labels": [{"id": 11, "name": "bug"}, {"id": 12, "name": "area/header"}],
   "assignees": [], "user": {"login": "mira-k"}, "milestone": null,
   "url": "https://api.github.com/repos/acme/web/issues/142",
   "html_url": "https://github.com/acme/web/issues/142"},
  {"id": 3000138, "node_id": "I_fake138", "number": 138,
   "title": "Dark mode tokens for the settings page",
   "body": "The settings page still hard-codes its greys. Move it onto the design tokens so dark mode reaches it.",
   "state": "open", "state_reason": null, "closed_at": null,
   "created_at": "2026-09-22T14:05:00Z", "updated_at": "2026-09-22T14:05:00Z",
   "labels": [{"id": 13, "name": "enhancement"}, {"id": 14, "name": "design-system"}],
   "assignees": [], "user": {"login": "devon"}, "milestone": null,
   "url": "https://api.github.com/repos/acme/web/issues/138",
   "html_url": "https://github.com/acme/web/issues/138"},
  {"id": 3000131, "node_id": "I_fake131", "number": 131,
   "title": "Document the cache headers the CDN honours",
   "body": "",
   "state": "open", "state_reason": null, "closed_at": null,
   "created_at": "2026-09-15T08:30:00Z", "updated_at": "2026-09-15T08:30:00Z",
   "labels": [{"id": 15, "name": "docs"}],
   "assignees": [], "user": {"login": "mira-k"}, "milestone": null,
   "url": "https://api.github.com/repos/acme/web/issues/131",
   "html_url": "https://github.com/acme/web/issues/131"},
  {"id": 3100001, "node_id": "IC_fake3100001",
   "url": "https://api.github.com/repos/acme/web/issues/comments/3100001",
   "html_url": "https://github.com/acme/web/issues/142#issuecomment-3100001",
   "issue_url": "https://api.github.com/repos/acme/web/issues/142",
   "body": "Reproduced on 18.1. Chrome and Firefox are fine, so it looks like the font swap.",
   "user": {"login": "devon"},
   "created_at": "2026-09-29T10:02:00Z", "updated_at": "2026-09-29T10:02:00Z"},
  {"id": 3100002, "node_id": "IC_fake3100002",
   "url": "https://api.github.com/repos/acme/web/issues/comments/3100002",
   "html_url": "https://github.com/acme/web/issues/142#issuecomment-3100002",
   "issue_url": "https://api.github.com/repos/acme/web/issues/142",
   "body": "Agreed. Preloading the header font should be enough; the nav jump goes with it.",
   "user": {"login": "mira-k"},
   "created_at": "2026-09-30T16:40:00Z", "updated_at": "2026-09-30T16:40:00Z"}
]
EOF
  wrap "$FAKEGH" gh FAKEGH_SCENARIO=success FAKEGH_REPO=acme/web \
    FAKEGH_PR_BRANCH=feat/2-bump-the-design-tokens 'FAKEGH_PR_TITLE=Bump the design tokens' \
    "FAKEGH_ISSUES_FILE=$SHOTS/gh-issues.json"

  # The Jira half (task 142.20): cmd/fakejira's corpus for the mobile-app
  # project, bound to its MOB project at the end of the seed. What
  # tui-issue-jira is a picture of: MOB-7, a Bug with labels and a copied
  # two-comment thread, whose third comment is restricted to a role and so is
  # never imported (§5.6) — the shot shows the thread without it. A Story and
  # a Task beside it, so the list has one of each issue type; and MOB-4, open
  # here and closed in the fake after the import as Won't Do, because the
  # initial import asks only for issues not yet done — it is how the project
  # has an issue that stays open here with an upstream note (task 172).
  cat > "$SHOTS/jira-corpus.json" <<'EOF'
{
  "site": {
    "serverTitle": "Jira",
    "myself": {"accountId": "557058:docs-bot", "displayName": "Docs Bot", "emailAddress": "docs@example.invalid"}
  },
  "projects": [
    {
      "id": "10100", "key": "MOB", "name": "Mobile",
      "statuses": [
        {"id": "10100", "name": "To Do", "category": "new"},
        {"id": "10101", "name": "In Progress", "category": "indeterminate"},
        {"id": "10102", "name": "Done", "category": "done"}
      ],
      "transitions": [
        {"id": "11", "name": "Start progress", "from": ["10100"], "to": "10101"},
        {"id": "31", "name": "Done", "from": ["10100", "10101"], "to": "10102",
         "fields": [{"key": "resolution", "name": "Resolution", "required": true,
                     "allowedValues": [{"id": "10000", "name": "Done"}, {"id": "10001", "name": "Won't Do"}]}]},
        {"id": "41", "name": "Reopen", "from": ["10102"], "to": "10100"}
      ]
    }
  ],
  "issues": [
    {
      "id": "10204", "key": "MOB-4", "project": "MOB",
      "summary": "Port the settings screen to a web view", "issueType": "Story", "priority": "Low",
      "labels": ["settings"],
      "reporter": {"accountId": "557058:priya", "displayName": "Priya Nair"},
      "status": "10100",
      "created": "2026-09-02T09:00:00.000+0000", "updated": "2026-09-02T09:00:00.000+0000"
    },
    {
      "id": "10207", "key": "MOB-7", "project": "MOB",
      "summary": "Push notifications arrive twice after an app update", "issueType": "Bug", "priority": "High",
      "labels": ["push", "android"],
      "reporter": {"accountId": "557058:tomas", "displayName": "Tomas Berg"},
      "description": {"type": "doc", "version": 1, "content": [{"type": "paragraph", "content": [{"type": "text", "text": "After updating to 4.12 on Android, every push arrives twice until the app is reopened."}]}]},
      "descriptionHtml": "<p>After updating to 4.12 on Android, every push arrives twice until the app is reopened.</p>",
      "status": "10100",
      "created": "2026-09-24T08:15:00.000+0000", "updated": "2026-09-26T14:20:00.000+0000"
    },
    {
      "id": "10209", "key": "MOB-9", "project": "MOB",
      "summary": "Offline mode for the order history screen", "issueType": "Story", "priority": "Medium",
      "labels": ["offline"],
      "reporter": {"accountId": "557058:priya", "displayName": "Priya Nair"},
      "description": {"type": "doc", "version": 1, "content": [{"type": "paragraph", "content": [{"type": "text", "text": "Cache the last 50 orders so the screen opens without a connection."}]}]},
      "descriptionHtml": "<p>Cache the last 50 orders so the screen opens without a connection.</p>",
      "status": "10100",
      "created": "2026-09-18T10:00:00.000+0000", "updated": "2026-09-18T10:00:00.000+0000"
    },
    {
      "id": "10211", "key": "MOB-11", "project": "MOB",
      "summary": "Raise the minimum iOS version to 17", "issueType": "Task", "priority": "Medium",
      "labels": ["ios"],
      "reporter": {"accountId": "557058:tomas", "displayName": "Tomas Berg"},
      "status": "10101",
      "created": "2026-09-27T11:30:00.000+0000", "updated": "2026-09-28T09:00:00.000+0000"
    }
  ],
  "comments": [
    {
      "id": "20701", "issue": "10207",
      "author": {"accountId": "557058:priya", "displayName": "Priya Nair"},
      "body": {"type": "doc", "version": 1, "content": [{"type": "paragraph", "content": [{"type": "text", "text": "Reproduced on a Pixel 8. The old FCM token is still registered next to the new one."}]}]},
      "bodyHtml": "<p>Reproduced on a Pixel 8. The old FCM token is still registered next to the new one.</p>",
      "created": "2026-09-25T09:10:00.000+0000", "updated": "2026-09-25T09:10:00.000+0000"
    },
    {
      "id": "20702", "issue": "10207",
      "author": {"accountId": "557058:tomas", "displayName": "Tomas Berg"},
      "body": {"type": "doc", "version": 1, "content": [{"type": "paragraph", "content": [{"type": "text", "text": "Then unregistering the previous token on upgrade should fix it."}]}]},
      "bodyHtml": "<p>Then unregistering the previous token on upgrade should fix it.</p>",
      "created": "2026-09-26T14:20:00.000+0000", "updated": "2026-09-26T14:20:00.000+0000"
    },
    {
      "id": "20703", "issue": "10207",
      "author": {"accountId": "557058:priya", "displayName": "Priya Nair"},
      "body": {"type": "doc", "version": 1, "content": [{"type": "paragraph", "content": [{"type": "text", "text": "Support only: two enterprise customers have reported this."}]}]},
      "bodyHtml": "<p>Support only: two enterprise customers have reported this.</p>",
      "visibility": {"type": "role", "value": "Administrators"},
      "created": "2026-09-26T15:00:00.000+0000", "updated": "2026-09-26T15:00:00.000+0000"
    }
  ]
}
EOF

  say "config"
  write_config agent-chat

  say "workflows"
  cat > "$CONFIG_DIR/workflows/feature-pr.yaml" <<'EOF'
name: feature-pr
description: Implement a task on its own branch, verify it, gate it, and push.
defaults:
  agent: cursor
  max_retries: 2
  timeout: 4h
steps:
  - id: implement
    type: agent
    prompt: |
      Implement the following task in this repository.

      Title: {{.Task.Title}}
      Work on the current branch ({{.Task.BranchName}}).
    check: git status --porcelain
  - id: commit
    type: command
    run: |
      printf 'rate limiting\n' >> internal/limits.go
      printf 'cache warm-up\n' >> internal/cache.go
      printf '\n## Rate limits\n\nRequests are capped per token.\n' >> docs/runbook.md
      git add -A && git commit -q -m "{{.Task.Title}}"
  - id: review
    type: manual
    instructions: |
      Review the diff for task #{{.Task.ID}} on branch {{.Task.BranchName}}.
  - id: publish
    type: command
    run: git push -q -u origin {{.Task.BranchName}}
EOF

  cat > "$CONFIG_DIR/workflows/docs-refresh.yaml" <<'EOF'
name: docs-refresh
description: Regenerate the reference pages and commit the result.
defaults:
  agent: codex
  timeout: 4h
steps:
  - id: draft
    type: agent
    prompt: 'Refresh the documentation for: {{.Task.Title}}'
  - id: commit
    type: command
    run: 'git commit -q --allow-empty -m "docs {{.Task.Title}}"' 
EOF

  cat > "$CONFIG_DIR/workflows/feature-delivery.yaml" <<'EOF'
name: feature-delivery
description: Fan a feature out across the surfaces it touches, then merge.
defaults:
  agent: codex
  timeout: 4h
steps:
  - id: plan
    type: agent
    prompt: 'Plan the delivery of {{.Task.Title}}.'
  - id: delivery_lanes
    type: fan_out
    lanes:
      - id: api
        steps:
          - {id: api_impl, type: agent, prompt: build the api surface}
          - {id: api_test, type: command, run: 'go vet ./...'}
      - id: tui
        steps:
          - {id: tui_impl, type: agent, prompt: build the tui surface}
      - {id: docs, workflow: docs-refresh}
      - {id: package, workflow: release-train, if: '{{ .Fields.release }}'}
    merge:
      on_conflict: agent
      agent: {id: fixup, type: agent, prompt: resolve the merge conflict}
  - id: approve
    type: manual
    instructions: Approve publication of {{.Task.Title}}.
EOF

  cat > "$CONFIG_DIR/workflows/release-train.yaml" <<'EOF'
name: release-train
description: Tag, build and publish the release artifacts.
steps:
  - id: verify
    type: command
    run: git log -1 --oneline
  - id: sign_off
    type: manual
    instructions: Sign off on the release.
EOF

  cat > "$CONFIG_DIR/workflows/incident-response.yaml" <<'EOF'
name: incident-response
description: Triage an incident, mitigate, then write the postmortem.
defaults:
  agent: cursor
steps:
  - id: triage
    type: agent
    prompt: 'Triage: {{.Task.Title}}'
  - id: mitigate
    type: command
    run: git commit -q --allow-empty -m "mitigation applied"
EOF

  cat > "$CONFIG_DIR/workflows/security-audit.yaml" <<'EOF'
name: security-audit
description: Sweep the dependency tree and report what needs attention.
steps:
  - id: sweep
    type: command
    run: git log --oneline -5
EOF

  # Invalid on purpose: the Workflows registry has to be able to show what a
  # broken entry looks like, and it must not be a file any task depends on.
  cat > "$CONFIG_DIR/workflows/legacy-deploy.yaml" <<'EOF'
name: legacy-deploy
description: Kept for reference — no longer loads.
steps:
  - id: deploy
    type: not-a-step-type
    run: ./deploy.sh
EOF

  # The step behind the layout screenshot. Its output is a real `go test -v`
  # run in the task's worktree, on a loop, so the live tail in the picture is
  # a program's own output rather than a fixture's idea of one. The loop is
  # sized to outlast a full capture run, not to end: at 300 rounds it had
  # finished before the Output tape reached it, and the picture showed the
  # `report` step done under a caption about a live test run (review F1).
  # `running` below fails the tape rather than letting that happen again.
  cat > "$CONFIG_DIR/workflows/verify-build.yaml" <<'EOF'
name: verify-build
description: Keep building and testing the branch while it is worked on.
defaults:
  max_retries: 0
  timeout: 4h
steps:
  - id: soak
    type: command
    run: |
      i=0
      while [ $i -lt 3000 ]; do
        i=$((i + 1))
        go test -count=1 -v ./... 2>&1
        sleep 3
      done
  - id: report
    type: command
    run: git log -1 --oneline
EOF

  # Declared fields (tasks 022 and 058), for the New task shot of them: one of
  # every type, a pattern, a required enum with a default, and a `multiple`
  # one. No task is created from it — the form is the picture.
  cat > "$CONFIG_DIR/workflows/change-request.yaml" <<'EOF'
name: change-request
description: Apply a ticketed production change, canary first, and verify it.
fields:
  - name: ticket
    label: Ticket
    description: The change ticket, with its project prefix.
    type: string
    required: true
    pattern: '^CHG-[0-9]+$'
  - name: environment
    label: Environment
    description: Where the change lands first.
    type: enum
    required: true
    values: [dev, staging, prod]
    default: staging
  - name: regions
    label: Regions
    description: Every region the rollout reaches.
    type: enum
    multiple: true
    values: [us-east, us-west, eu-west, ap-south]
  - name: canary
    label: Canary percent
    type: integer
    default: 5
  - name: dry-run
    label: Dry run
    description: Plan the change without applying it.
    type: boolean
    default: true
defaults:
  agent: cursor
steps:
  - id: plan
    type: agent
    prompt: 'Plan {{ index .Task.Fields "ticket" }} for {{ index .Task.Fields "environment" }}: {{.Task.Title}}'
  - id: apply
    type: command
    run: 'git commit -q --allow-empty -m "{{ index .Task.Fields "ticket" }}: {{.Task.Title}}"'
EOF

  # A loop (§7.8, task 083), for the shot of its rollup and its iteration
  # tiers: once per service, and the fourth one fails. The task blocks inside
  # the loop rather than running in it, so it holds no slot and the picture
  # does not depend on when it is taken — three folded passes above the one
  # it stopped on, which is the pass a reader arrives to read.
  cat > "$CONFIG_DIR/workflows/service-migrations.yaml" <<'EOF'
name: service-migrations
description: Migrate each service's schema in turn, verifying each before the next.
defaults:
  agent: cursor
  max_retries: 0
steps:
  - id: preflight
    type: command
    run: git log -1 --oneline
  - id: services
    type: loop
    for_each: [auth, billing, search, ledger, gateway]
    steps:
      - id: migrate
        type: command
        run: |
          echo "{{ .Loop.Item }}: applying 0042_add_tenant_id.up.sql"
          {{ if eq .Loop.Item "ledger" }}echo "ledger: lock timeout after 30s on ledger.entries, held by a reporting job"
          exit 1{{ end }}
          echo "{{ .Loop.Item }}: migrated, 3 tables altered"
      - id: verify
        type: agent
        prompt: 'Check every read path of the {{ .Loop.Item }} service against the migrated schema.'
  - id: sign_off
    type: manual
    instructions: Sign off on the migrated services.
EOF

  # A multi-round fan_out (§7.6, task 084), for the shots of the lane tree,
  # the lane selector and the per-lane diff: two lanes, and a third that
  # `needs` both and so is spawned in a second round, cut from a branch that
  # already has the first two merged into it. It parks at a gate, which holds
  # no slot, so the parent sits in `awaiting_children` with one round merged
  # and one waiting on a human.
  cat > "$CONFIG_DIR/workflows/platform-upgrade.yaml" <<'EOF'
name: platform-upgrade
description: Upgrade the storage driver and its client side by side, then switch the handlers over.
defaults:
  agent: cursor
  max_retries: 0
steps:
  - id: plan
    type: command
    run: |
      printf '# v2 storage driver\n\n1. storage: open connections through the v2 driver\n2. client: adopt the v2 client\n3. handlers: switch over once both have merged\n' > docs/upgrade-plan.md
      git add -A && git commit -q -m "plan the v2 storage upgrade"
  - id: upgrade
    type: fan_out
    lanes:
      - id: storage
        steps:
          - {id: storage_impl, type: agent, prompt: 'Open connections through the v2 storage driver.'}
          - id: storage_commit
            type: command
            run: |
              printf '\n// OpenV2 opens a connection through the v2 driver.\nfunc OpenV2() error { return nil }\n' >> internal/cache.go
              git add -A && git commit -q -m "storage: open connections through the v2 driver"
      - id: client
        steps:
          - {id: client_impl, type: agent, prompt: 'Adopt the v2 storage client in the request path.'}
          - id: client_commit
            type: command
            run: |
              printf '\n// Client names the storage client the request path uses.\nfunc Client() string { return "v2" }\n' >> internal/server.go
              git add -A && git commit -q -m "client: adopt the v2 storage client"
      - id: handlers
        needs: [storage, client]
        steps:
          - {id: handlers_impl, type: agent, prompt: 'Switch the handlers over to the v2 driver and client.'}
          - id: handlers_commit
            type: command
            run: |
              printf '\n// LimitV2 is the limit, read through the v2 driver.\nfunc LimitV2() int { return Limit() }\n' >> internal/limits.go
              git add -A && git commit -q -m "handlers: switch to the v2 driver"
          - id: handlers_review
            type: manual
            instructions: Read the handler diff before the upgrade joins.
  - id: release
    type: manual
    instructions: Approve the v2 storage upgrade.
EOF

  say "repositories"
  local p
  for p in api web docs-portal platform-infra agent-adapters release-tooling security-labs mobile-app; do
    make_repo "$p"
  done

  # web is the one GitHub project: a github.com origin is the whole of what
  # makes a project one (§13.2), and it is what the Pull Request tab and the
  # open-a-pull-request popup need. Pushes are rewritten to the local bare
  # repository, so the workflow's publish step still lands somewhere real;
  # `git remote get-url` does not apply pushInsteadOf, so the daemon still
  # reads github.com. Nothing fetches: make_repo pushed main without an
  # upstream, so a task's base-branch fetch has nothing to ask for.
  git -C "$REPOS/web" remote set-url origin https://github.com/acme/web.git
  git -C "$REPOS/web" config "url.$REPOS/web.git.pushInsteadOf" https://github.com/acme/web.git

  # A project-scoped copy, so the registry can show real shadowing.
  mkdir -p "$REPOS/api/.vincent/workflows"
  cat > "$REPOS/api/.vincent/workflows/feature-delivery.yaml" <<'EOF'
name: feature-delivery
description: The api repo's own delivery workflow — shadows the global copy.
defaults:
  agent: codex
steps:
  - id: plan
    type: agent
    prompt: 'Plan the delivery of {{.Task.Title}}.'
  - id: ship
    type: command
    run: git commit -q --allow-empty -m "ship {{.Task.Title}}"
EOF
  git -C "$REPOS/api" add .vincent
  git -C "$REPOS/api" commit -qm "add the project-scoped workflow"

  # platform-infra's handoff workflow (task 137.14): `role: handoff`, so only
  # a handoff runs it, and project-scoped so no other project's Workflows
  # view or new-task form gains a row. The manual step is what keeps the
  # seeded handoff live — parked at a gate, which holds no slot — without
  # the `paused` a paused start would put on every marker it claims. The
  # `run:` bodies stay in the sh∩pwsh intersection the gates are held to.
  mkdir -p "$REPOS/platform-infra/.vincent/workflows"
  cat > "$REPOS/platform-infra/.vincent/workflows/handoff-train.yaml" <<'EOF'
name: handoff-train
description: Stack the handed-off changes, hold them for a review, then close the issues.
role: handoff
steps:
  - id: stack
    name: List the delivered commits
    type: command
    run: git log -1 --oneline
  - id: review
    name: Review the train
    type: manual
    instructions: Read the stacked changes before their issues close.
  - id: deliver
    name: Close the issues
    type: command
    run: vincent handoff deliver {{.Handoff.ID}} --all --close completed
EOF
  git -C "$REPOS/platform-infra" add .vincent
  git -C "$REPOS/platform-infra" commit -qm "add the handoff workflow"

  # Acknowledge the first-run full-auto notice up front. It is a real part of
  # the product (§16) but it owns the keyboard until it is dismissed, and the
  # first tape of a run would otherwise spend its keystrokes closing it and
  # photograph the board it never reached.
  printf '{\n  "full_auto_notice_ack": true\n}\n' > "$DATA_DIR/tui.json"

  say "fake jira"
  jira_up

  say "daemon"
  daemon_up

  say "projects"
  register() { # register NAME WORKFLOW CAP
    api POST /projects "{\"path\":\"$REPOS/$1\",\"name\":\"$1\",\"default_workflow\":\"$2\",\"max_parallel_tasks\":$3}" | jq -r .id
  }
  P_API="$(register api feature-pr 4)"
  P_WEB="$(register web feature-pr 3)"
  P_DOCS="$(register docs-portal docs-refresh 1)"
  P_INFRA="$(register platform-infra incident-response 2)"
  P_ADAPT="$(register agent-adapters feature-pr 2)"
  P_REL="$(register release-tooling release-train 2)"
  register security-labs security-audit 2 >/dev/null

  # Issues (task 130, issue #677): what the issue list and an issue's detail
  # are pictures of. Local issues on two projects with no GitHub origin, one
  # of each priority from urgent to none, and one closed as not planned so
  # the `done` lane has a row. Creating an issue starts no
  # task, so nothing here moves a task id or a board shot.
  say "issues"
  issue() { # issue PROJECT TITLE KIND PRIORITY LABELS_JSON [BODY]
    api POST /issues "$(jq -cn --argjson p "$1" --arg t "$2" --arg k "$3" \
      --argjson pr "$4" --argjson l "$5" --arg b "${6:-}" \
      '{project_id: $p, title: $t, kind: $k, priority: $pr, labels: $l, body: $b}')" | jq -r .id
  }
  issue "$P_API" '429 responses omit Retry-After on the websocket upgrade' bug 1 '["rate-limit"]' \
    'The upgrade path answers 429 with no `Retry-After`, so clients retry at once and stay limited.' >/dev/null
  issue "$P_API" 'Expose per-token usage in the admin API' feature 3 '["admin","api"]' \
    'Operators want to see how close a token is to its budget without reading the limiter logs.' >/dev/null
  local dropped
  dropped="$(issue "$P_API" 'Rate-limit by client IP as well as by token' feature 4 '["rate-limit"]')"
  api POST "/issues/$dropped/close" '{"reason":"not_planned"}' >/dev/null
  issue "$P_INFRA" 'eu-west replica lag alarm fires too late' bug 2 '["monitoring"]' \
    'The alarm waits for ten minutes of lag; a restore needs it at two.' >/dev/null
  issue "$P_INFRA" 'Write the runbook for a DNS rollback' chore 0 '["docs"]' >/dev/null

  # The imported half: the web project's corpus (see the gh wrapper above),
  # brought in by the reconciler's first tick and asked for again here so the
  # seed need not wait out a poll. The thread on #142 is mirrored by the same
  # pass, after the issues — so the wait is for its comments, not its row.
  api POST "/projects/$P_WEB/issues/sync" >/dev/null
  local imported="" comments=""
  for (( i = 0; i < 120; i++ )); do
    imported="$(api GET "/issues?project_id=$P_WEB&remote_number=142" | jq -r '.[0].id // empty')"
    if [[ -n "$imported" ]]; then
      comments="$(api GET "/issues/$imported/comments" | jq '[.comments[] | select(.remote)] | length')"
      [[ "$comments" == "2" ]] && break
    fi
    sleep 0.5
  done
  [[ "$comments" == "2" ]] || fail "acme/web#142 and its two comments were never imported (issue ${imported:-none}, ${comments:-0} comments)"
  I_FLICKER="$imported"

  # The issues board (task 134, issue #766) is photographed on
  # platform-infra, the one project whose seeded tasks already end in every
  # state a lane needs, so no task is added for it and no task id moves.
  # Three of these issues are linked to tasks created further down (the
  # blocked loop, the paused postmortem, the archived DNS rollback), which
  # fills `in progress` (with a `!`) and `hand-off`; the replica-lag issue
  # above and the runbook stay task-less, which is `open`; and the one
  # closed here is `done`. They are created after the import so the
  # imported issues keep the ids tui-issue and tui-task-issue show.
  I_TENANT="$(issue "$P_INFRA" 'Every service schema needs a tenant_id column' chore 2 '["migrations"]' \
    'Row-level isolation needs the column on every table before the policy can be switched on.')"
  I_POSTMORTEM="$(issue "$P_INFRA" 'Publish the eu-west replica outage postmortem' chore 3 '["incident"]')"
  I_DNS="$(issue "$P_INFRA" 'The eu-west DNS change broke the status page' bug 1 '["incident","dns"]' \
    'status.example.com resolves to the retired load balancer since the change.')"
  local paged
  paged="$(issue "$P_INFRA" 'Page the on-call when a replica restore stalls' feature 2 '["monitoring"]')"
  api POST "/issues/$paged/close" '{"reason":"completed"}' >/dev/null

  say "tasks"
  add() { # add PROJECT WORKFLOW TITLE [EXTRA_JSON]
    local extra="${4:-}"
    api POST /tasks "{\"project_id\":$1,\"workflow\":\"$2\",\"title\":$(jq -Rn --arg t "$3" '$t')${extra:+,$extra}}" | jq -r .id
  }

  # Fast lane first: these have to finish before the slow tasks take the
  # concurrency slots, otherwise they sit `queued` behind a 15-minute agent.
  T_GATE="$(add "$P_API" feature-pr 'add rate limiting to the public API')"
  wait_state "$T_GATE" awaiting_gate 120

  T_DONE="$(add "$P_WEB" feature-pr 'bump the design tokens')"
  wait_state "$T_DONE" awaiting_gate 120
  api POST "/tasks/$T_DONE/approve" >/dev/null
  wait_state "$T_DONE" done 120

  # Its pull request (issue #414): the gh wrapper named this task's branch as
  # #412's head, and the reconciler links it on its next tick, exactly as it
  # links one a human opened on GitHub.
  local branch linked=""
  branch="$(api GET "/tasks/$T_DONE" | jq -r .branch_name)"
  [[ "$branch" == "feat/2-bump-the-design-tokens" ]] \
    || fail "the design-tokens task's branch is $branch, not the head the gh wrapper names"
  for (( i = 0; i < 60; i++ )); do
    linked="$(api GET "/tasks/$T_DONE/github/pull" | jq -r .linked)"
    [[ "$linked" == "true" ]] && break
    sleep 0.5
  done
  [[ "$linked" == "true" ]] || fail "the reconciler never linked #412 to task $T_DONE"

  # Finished and pushed with no pull request: the task the open-a-pull-request
  # popup is photographed on, since that is exactly what `P` offers to fix.
  # The description is what the popup guesses the pull request's body from.
  T_NOPR="$(add "$P_WEB" feature-pr 'tighten the focus ring contrast' \
    '"description":"The focus ring fails WCAG AA against the dark header. Raise it to 3:1 and keep the 2px offset."')"
  wait_state "$T_NOPR" awaiting_gate 120
  api POST "/tasks/$T_NOPR/approve" >/dev/null
  wait_state "$T_NOPR" done 120

  # Chats (task 067, issue #413), seeded while claude still points at the
  # conversational CLI — the three swaps below are one-way.
  say "chats"
  # The optional fourth argument opens the chat *on an issue* (task 140):
  # `POST /v1/chats` takes `issue_id` and holds the issue's main worktree for
  # the chat's life. A chat on a task is a different endpoint — see
  # `linked_chat` below.
  newchat() { # newchat PROJECT AGENT TITLE [ISSUE_ID]
    local issue=""
    [[ -n "${4:-}" ]] && issue=",\"issue_id\":$4"
    api POST /chats "{\"project_id\":$1,\"agent\":\"$2\",\"title\":$(jq -Rn --arg t "$3" '$t')$issue}" | jq -r .id
  }
  chat_send() { # chat_send ID MESSAGE
    api POST "/chats/$1/send" "{\"message\":$(jq -Rn --arg m "$2" '$m')}" >/dev/null
  }

  # The conversation the workspace shots are of. Two finished turns, so a
  # prompt bubble sits *inside* the history rather than only at the top of it,
  # and the second answer differs from the first — which is the fake CLI
  # resuming its own session rather than starting over. Both answers are
  # markdown with a fenced block and links in them, because the copy picker
  # and the link picker (task 076) are pictures of what prose contains.
  C_RATE="$(newchat "$P_API" claude 'where is the rate limit applied?')"
  chat_send "$C_RATE" 'Where does the rate limiter actually cap traffic? Read internal/limits.go and internal/server.go before you answer.'
  wait_chat "$C_RATE" idle 120
  chat_send "$C_RATE" 'What should the 429 body say, and which header carries the wait?'
  wait_chat "$C_RATE" idle 120
  # A shell run after the second turn (task 170), so the workspace shots
  # have a shell card in the history beside the turns. Through the CLI, the
  # way a reader runs one, and a git command so its output is the seed
  # repository's own history rather than anything of the host's.
  "$VINCENT" chat shell "$C_RATE" 'git log --oneline -3' >/dev/null

  # A finished chat on another adapter and another project, the one
  # tui-chat-handoff's neighbours are not.
  C_WEB="$(newchat "$P_WEB" cursor 'why does the header flicker on first paint?')"
  chat_send "$C_WEB" 'The header flickers on first paint. Where is it rendered twice?'
  wait_chat "$C_WEB" idle 120

  # A `running` row: codex is the 15-minute wrapper, so this turn is still
  # going when the camera arrives, which is what the turning glyph in the
  # state cell and the counting last-activity cell are pictures of (task 089).
  # On api, beside C_RATE and C_ASK: the chats board shows one project, and
  # tui-chats is a picture of the three kinds of row together.
  C_INFRA="$(newchat "$P_API" codex 'walk me through the eu-west failover')"
  chat_send "$C_INFRA" 'Walk me through the eu-west failover, one step at a time.'
  wait_chat "$C_INFRA" running 120

  write_config agent-triage
  sleep 3 # the config watcher, then the adapter's binary-identity re-probe

  T_ASK="$(add "$P_INFRA" incident-response 'restore the eu-west read replica' '"agent":"claude"')"
  wait_state "$T_ASK" awaiting_input 120

  write_config agent-ask
  sleep 3

  # A chat waiting on a human: the row the chats board sorts to the top and
  # the only thing its header badge counts. On api, for the reason C_INFRA is.
  C_ASK="$(newchat "$P_API" claude 'should the adapter probe models on every start?')"
  chat_send "$C_ASK" 'Should the adapter probe its model catalog on every start, or cache it?'
  wait_chat "$C_ASK" awaiting_input 120

  # Archived chats (task 092, issue #415): two finished conversations, ended.
  # cursor rather than claude — claude now points at the wrapper that asks —
  # and after the chats above, so the live board's chat ids are unchanged.
  ended_chat() { # ended_chat PROJECT TITLE MESSAGE
    local id
    id="$(newchat "$1" cursor "$2")"
    chat_send "$id" "$3"
    wait_chat "$id" idle 120
    api POST "/chats/$id/archive" >/dev/null
  }
  ended_chat "$P_REL" 'how are the release notes assembled?' \
    'Where do the release notes come from, and who edits them before a tag?'
  ended_chat "$P_API" 'is the retry budget per step or per task?' \
    'Is max_retries spent per step, or across the whole task?'

  # Chats opened *on a task* (task 119, issue #580): what the task
  # workspace's Chats section lists and what the boards prefix with
  # `task #N · `. Three things about the placement are load-bearing:
  #
  #   - The task is $T_GATE, parked at `awaiting_gate` — one of the four
  #     stopped states `chat` is offered from — and the one the
  #     tui-task-details tape already photographs, so that shot reaches the
  #     new section without new navigation.
  #   - Both are *closed* after their turn. An open linked chat locks its
  #     task to `cancel` alone, which strips the action keys from the footer
  #     of tui-task-steps, tui-task-workflow and tui-task-step-details —
  #     three committed frames of this same task. Closed chats leave those
  #     true; the Chats section lists closed chats by design. The cost: the
  #     `chat #N holds this task` hint is never photographed. Closing is
  #     also terminal (§5.5), so these two rows land on the *archived* chats
  #     board, not the live one — tui-archived-chats is captured with them.
  #   - Last in this phase, for the reason the `ended_chat` pair gives:
  #     every chat id above stays what it is, so the chat shots do not move.
  #     cursor for the same reason too — it is the adapter the seed never
  #     swaps, and it is feature-pr's default.
  linked_chat() { # linked_chat TASK TITLE MESSAGE
    local id
    id="$(api POST "/tasks/$1/chat" \
      "{\"agent\":\"cursor\",\"title\":$(jq -Rn --arg t "$2" '$t')}" | jq -r .id)"
    chat_send "$id" "$3"
    wait_chat "$id" idle 120
    api POST "/chats/$id/close" >/dev/null
  }
  linked_chat "$T_GATE" 'does the limiter cover the websocket upgrade?' \
    'Does the new limiter cover the websocket upgrade path, or only plain HTTP?'
  linked_chat "$T_GATE" 'which header carries the retry hint?' \
    'Which response header carries the wait on a 429, and does this branch set it?'

  # Asking another agent (task 171, issue #1020), on web — whose chats board
  # no tape photographs, so its rows can grow — and last in this phase, so
  # every chat id above stays what it is. Both cut from before C_WEB's turn
  # 2, which it is given here: cut from before turn 1 there is no earlier
  # turn to summarize, and turn 0 — what tui-chat-fork is of — would be empty.
  #
  #   - A fork onto claude, never sent: it stays idle with its turn-0 seeded
  #     context pending, which tui-chat-fork is a picture of, beside the
  #     `forked from #N (cursor)` provenance. Its title is its own, so the
  #     tape's filter finds it and not the compare's sides.
  #   - A compare of cursor and codex on turn 2's own prompt: cursor is the
  #     fast wrapper and answers, codex the slow one and is still working
  #     when the camera arrives, so tui-chat-compare shows a finished answer
  #     beside a live one — and the two modes, cursor restricted and codex
  #     full-auto with its reason. It needs two free chat slots, which is
  #     why write_config sets max_parallel_chats above the default: C_INFRA
  #     and C_ASK already hold two.
  chat_send "$C_WEB" 'Would a CSS-only fix do, or does the double render have to go?'
  wait_chat "$C_WEB" idle 120
  api POST "/chats/$C_WEB/fork" \
    '{"turn":2,"agent":"claude","title":"header flicker, asked again on claude"}' >/dev/null
  api POST "/chats/$C_WEB/compare" '{"turn":2,"agents":["cursor","codex"]}' >/dev/null

  # The usage window, last of the claude work for the reason write_config
  # gives: the observation outlives the swap, so nothing that needs an answer
  # from claude may come after this. The task parks on the §11 hold task 003
  # gives it, and the observation task 026 records is what the board header
  # badge and the daemon view's quota line are pictures of. The CLI names a
  # 90-minute reset, so nothing re-admits this task during a capture run.
  write_config agent-walled
  sleep 3
  T_WALLED="$(add "$P_ADAPT" incident-response 'retune the planner prompts' '"agent":"claude"')"
  wait_hold "$T_WALLED" 120

  # Blocked: a command that fails with retries exhausted. It is its own
  # workflow so nothing the other shots need has to be sabotaged. It is also
  # the task the Steps & Attempts shot is of (issue #414), which is why it has
  # an agent step — a row with tokens and a cost — and why the failing step
  # prints before it exits and gets one retry: two failed attempts, each with
  # the tail of its output as its result summary.
  cat > "$CONFIG_DIR/workflows/publish-check.yaml" <<'EOF'
name: publish-check
description: Verify the published artifacts are reachable.
defaults:
  max_retries: 1
steps:
  - id: fetch
    type: command
    run: git log -1 --oneline
  - id: collect
    type: agent
    agent: cursor
    prompt: 'List the release artifacts for {{.Task.Title}} and the checksum each should carry.'
  - id: verify
    type: command
    run: |
      echo "vincent_darwin_arm64.tar.gz: OK"
      echo "vincent_linux_amd64.tar.gz: FAILED"
      echo "sha256sum: WARNING: 1 computed checksum did NOT match"
      exit 1
EOF
  sleep 2 # the registry watcher
  T_BLOCK="$(add "$P_REL" publish-check 'verify the signed checksums')"
  wait_state "$T_BLOCK" blocked 120

  # Everything from here to the slow lane was added for issue #415, and is
  # seeded here rather than at the end because it has to run: once the slow
  # lane below is admitted, every slot is taken for the rest of the run.

  # The loop: three passes that succeed and a fourth that blocks, so the
  # board's STEP column carries the rollup and the timeline the tiers.
  T_LOOP="$(add "$P_INFRA" service-migrations 'add tenant_id to every service schema' "\"issue_id\":$I_TENANT")"
  wait_state "$T_LOOP" blocked 120

  # The fan-out: round 0's two lanes run, finish and are merged, and the
  # merge spawns round 1's lane, which parks at its gate.
  T_FAN="$(add "$P_API" platform-upgrade 'move to the v2 storage driver')"
  local gated=""
  for (( i = 0; i < 240; i++ )); do
    gated="$(api GET "/tasks?parent_id=$T_FAN" | jq -r '[.[] | select(.state == "awaiting_gate")] | length')"
    [[ "$gated" == "1" ]] && break
    sleep 0.5
  done
  [[ "$gated" == "1" ]] || fail "task $T_FAN never spawned its second round to a gate: $(api GET "/tasks?parent_id=$T_FAN" | jq -c '[.[] | {id, state}]')"
  wait_state "$T_FAN" awaiting_children 60

  # Archived tasks (task 092): what the archived board lists — one that
  # finished on its own, one that went through its gate, and one cancelled
  # before it ever ran. All three on platform-infra, because the archived
  # board shows one project; feature-pr and docs-refresh are global, so infra
  # can run them.
  #
  # The first of them is also what tui-issue-work photographs (issue #934):
  # the issue detail's Work tab of "The eu-west DNS change broke the status
  # page", with its archived task and a chat in each ended state. Three
  # things about the placement are load-bearing:
  #
  #   - Both issue chats come *before* the task. A chat on an issue newer
  #     than its latest delivery puts the issue in `in_progress`, closed or
  #     not (issueLatestChatCond), and a live one makes it Active
  #     (issueLiveChatCond) — either would pull it out of the `hand-off`
  #     lane tui-issues photographs it in. Created first, the task's later
  #     delivery keeps the lane `hand_off`. So no live issue chat at all.
  #   - Each issue chat ends before the next starts: a chat on an issue
  #     holds the issue's main worktree, and the next one (or the task)
  #     would get a 409 `issue_worktree_occupied` while it does.
  #   - The chat on the task carries no `issue_id`, so it does not move the
  #     lane; it needs the task stopped and its worktree still there, so it
  #     comes after `done` and before the archive.
  #
  # cursor, and after every chat above, for the reasons `ended_chat` and
  # `linked_chat` give: claude must not be asked anything after
  # agent-walled, and no chat id a chat shot photographs moves.
  local archived c
  c="$(newchat "$P_INFRA" cursor 'which records did the DNS change touch?' "$I_DNS")"
  chat_send "$c" 'Which records did the eu-west DNS change touch, and which of them serve the status page?'
  wait_chat "$c" idle 120
  api POST "/chats/$c/archive" >/dev/null
  c="$(newchat "$P_INFRA" cursor 'is a rollback safe with the TTLs we set?' "$I_DNS")"
  chat_send "$c" 'Is rolling the DNS change back safe with the TTLs it set, or do we wait them out?'
  wait_chat "$c" idle 120
  api POST "/chats/$c/close" >/dev/null
  archived="$(add "$P_INFRA" incident-response 'roll back the eu-west DNS change' "\"issue_id\":$I_DNS")"
  wait_state "$archived" done 120
  linked_chat "$archived" 'did the rollback restore the status page?' \
    'Did the rollback restore the status page, and is anything still cached at the edge?'
  api POST "/tasks/$archived/archive" >/dev/null
  archived="$(add "$P_INFRA" feature-pr 'drop the codex 0.9 compatibility shim')"
  wait_state "$archived" awaiting_gate 120
  api POST "/tasks/$archived/approve" >/dev/null
  wait_state "$archived" done 120
  api POST "/tasks/$archived/archive" >/dev/null
  archived="$(add "$P_INFRA" docs-refresh 'retire the v1 API reference' '"paused":true')"
  wait_state "$archived" paused 30
  api POST "/tasks/$archived/cancel" >/dev/null
  wait_state "$archived" aborted 30
  api POST "/tasks/$archived/archive" >/dev/null

  # A task from the imported issue (task 130.13, issue #677), parked at its
  # gate: an unsettled task is what puts the `●` on the issue's row and
  # under its Tasks heading, and the task's own Issue section is what
  # tui-task-issue photographs. cursor, so no claude swap is involved, and a
  # gate holds no slot — but it has to be admitted to reach one, which is
  # why it is here, ahead of the slow lane that fills every slot for good.
  local from_issue
  from_issue="$(add "$P_WEB" feature-pr 'stop the header flicker on first paint' "\"issue_id\":$I_FLICKER")"
  wait_state "$from_issue" awaiting_gate 120

  # A handoff (task 137.14): what tui-issues' markers, tui-handoff-form,
  # tui-issue-handoff and tui-handoff-task are pictures of. Four more
  # platform-infra issues, each with a task that finishes on its own — an
  # implicit `change` delivery, ready under incident-response's default
  # `hand_off: auto` — so all four sit in `hand-off`. Three are claimed by
  # one handoff, started as a human with no grant; one of those is then
  # delivered (and closed), one parked `waiting`, and one left `claimed`.
  # The fourth stays `pending`, the card the form tape opens on. Here, with
  # the other tasks that must run, ahead of the slow lane that fills every
  # slot; after every issue above, so no issue id the other tapes show moves.
  local hand=() t n
  for n in \
    'Rotate the eu-west TLS certificates before they expire|rotate the eu-west TLS certificates' \
    'Alert when the backup bucket stops receiving writes|alert on a silent backup bucket' \
    'Raise the connection pool limit on the read replicas|raise the replica connection pool limit' \
    'Retire the legacy-metrics exporter|retire the legacy-metrics exporter'; do
    hand+=("$(issue "$P_INFRA" "${n%%|*}" chore 2 '["ops"]')")
    t="$(add "$P_INFRA" incident-response "${n#*|}" "\"issue_id\":${hand[${#hand[@]}-1]}")"
    wait_state "$t" done 120
  done
  local lane=""
  for (( i = 0; i < 60; i++ )); do
    lane="$(api GET "/issues?project_id=$P_INFRA" | jq -r --argjson ids "$(printf '%s\n' "${hand[@]}" | jq -sc .)" \
      '[.[] | select(.id as $i | $ids | index($i)) | .lane] | unique | join(",")')"
    [[ "$lane" == "hand_off" ]] && break
    sleep 0.5
  done
  [[ "$lane" == "hand_off" ]] || fail "the four handoff issues never all reached hand_off (lanes: ${lane:-none})"
  I_TRAIN_DONE="${hand[0]}" I_TRAIN_WAIT="${hand[1]}" I_TRAIN_CLAIM="${hand[2]}"
  local h
  h="$(api POST /handoffs "$(jq -cn --argjson p "$P_INFRA" --argjson a "$I_TRAIN_DONE" --argjson b "$I_TRAIN_WAIT" --argjson c "$I_TRAIN_CLAIM" \
    '{project_id: $p, workflow: "handoff-train", issue_ids: [$a, $b, $c], title: "ship the eu-west ops fixes"}')")"
  T_TRAIN="$(jq -r .task_id <<<"$h")"
  H_TRAIN="$(jq -r .id <<<"$h")"
  wait_state "$T_TRAIN" awaiting_gate 120
  api POST "/handoffs/$H_TRAIN/items/$I_TRAIN_DONE/deliver" '{"close":"completed"}' >/dev/null
  api POST "/handoffs/$H_TRAIN/items/$I_TRAIN_WAIT/wait" \
    '{"note":"waiting on the storage team to open the backup bucket alarm"}' >/dev/null
  local marks=""
  for (( i = 0; i < 60; i++ )); do
    marks="$(api GET "/handoffs/$H_TRAIN" | jq -r '[.items[] | .outcome] | join(",")')"
    [[ "$marks" == "delivered,waiting," ]] && break
    sleep 0.5
  done
  [[ "$marks" == "delivered,waiting," ]] || fail "handoff $H_TRAIN's items never read delivered, waiting, claimed (outcomes: ${marks:-none})"

  # A transcript long enough that the output pane has to truncate it. The cap
  # is 5000 records and only *live* chunks trip it (internal/tui/detail.go), so
  # this has to keep producing while the TUI watches rather than have produced:
  # 100 lines a second crosses the cap in under a minute and keeps going —
  # slow enough that paging back to the top outruns the arriving tail. It has
  # to outlive the whole capture too: tui-task-overview-running needs it still
  # running, and 600 batches (ten minutes) ran out before that tape was
  # reached. 3000 batches is the 300000 documents the lines count to.
  cat > "$CONFIG_DIR/workflows/corpus-index.yaml" <<'EOF'
name: corpus-index
description: Reindex every document in the corpus.
defaults:
  max_retries: 0
  timeout: 4h
steps:
  - id: reindex
    type: command
    run: |
      i=0
      b=0
      while [ $b -lt 3000 ]; do
        b=$((b + 1))
        j=0
        while [ $j -lt 100 ]; do
          i=$((i + 1))
          j=$((j + 1))
          echo "indexed document $i of 300000 - docs/corpus/page-$i.md"
        done
        sleep 1
      done
EOF
  sleep 2

  # The task the layout screenshot is taken of: a long build-and-test soak
  # whose output pane has something real moving through it.
  add "$P_API" verify-build 'harden the rate limiter' >/dev/null
  add "$P_DOCS" corpus-index 'reindex the documentation corpus' >/dev/null

  # Slow lane: these stay `running` for the camera (15-minute agent step).
  add "$P_API" feature-delivery 'ship the usage-limit banner' >/dev/null
  add "$P_ADAPT" feature-pr 'probe cursor models over the network' '"agent":"codex"' >/dev/null
  add "$P_WEB" docs-refresh 'document the new cache headers' >/dev/null
  add "$P_API" docs-refresh 'document the rate-limit headers' >/dev/null

  T_PAUSE="$(add "$P_INFRA" docs-refresh 'write the eu-west postmortem' "\"issue_id\":$I_POSTMORTEM")"
  sleep 3
  api POST "/tasks/$T_PAUSE/pause" >/dev/null || true

  add "$P_ADAPT" docs-refresh 'refresh the adapter capability table' >/dev/null
  add "$P_REL" docs-refresh 'refresh the release checklist' >/dev/null

  # Triggers (task 096): an armed command source whose first poll records the
  # two events it already shows as `seeded` ledger rows and fires nothing —
  # the events file is never appended to, so no task comes of it and the board
  # shots are unchanged — beside a disabled GitHub source, which never polls.
  # The interval is an hour because the first poll is the one that matters:
  # every later one records the same two events again as a `deduped` pair, and
  # at 30s a full capture run reached the triggers tape with a ledger of
  # nothing else.
  say "triggers"
  printf '%s\n' '{"id":"build-4211","branch":"feat/1-add-rate-limiting"}' \
    '{"id":"build-4212","branch":"feat/2-bump-the-design-tokens"}' > "$SHOTS/ci-events.ndjson"
  cat > "$CONFIG_DIR/triggers/ci-red.yaml" <<EOF
id: ci-red
enabled: true
source:
  type: command
  project: $P_API
  poll_interval: 1h
  command: ["$FAKEAGENT", "trigger-poll", "$SHOTS/ci-events.ndjson"]
action:
  type: create_task
  workflow: feature-pr
  title: 'fix the red build {{ .Event.id }}'
dedupe_key: 'ci:{{ .Event.id }}'
limits:
  max_per_hour: 5
EOF
  cat > "$CONFIG_DIR/triggers/label-to-task.yaml" <<EOF
id: label-to-task
enabled: false
source:
  type: github_issues
  project: $P_WEB
match:
  action: labeled
  labels: [agent-please]
action:
  type: create_task
  workflow: feature-pr
  title: '{{ .Event.Issue.Title }}'
  issue: '{{ .Event.IssueID }}'
dedupe_key: 'gh:issue:{{ .Event.Issue.Number }}:label:agent-please'
EOF
  chmod 600 "$CONFIG_DIR"/triggers/*.yaml
  # Not api(): the file reaches the registry on the watcher's next reload, so
  # a 404 before it does is expected rather than fatal.
  local seeded="" got=""
  for (( i = 0; i < 60; i++ )); do
    got="$(curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/triggers/ci-red" || true)"
    seeded="$(jq -r '.poll.seeded // false' <<<"$got" 2>/dev/null || true)"
    [[ "$seeded" == "true" ]] && break
    sleep 0.5
  done
  [[ "$seeded" == "true" ]] || fail "trigger ci-red never seeded: $got"

  # The Jira-bound project (task 142.20), registered last so every other
  # project, task and issue keeps the id the other shots show. Bound at
  # creation to the fake's MOB project; the sync is asked for rather than
  # waited out, and the wait is for MOB-7's two public comments, which the
  # same pass copies after the issues. Then MOB-4 is closed in the fake as
  # Won't Do, and the next poll notes it here, leaving it open (task 172).
  say "jira project"
  local p_mob
  p_mob="$(api POST /projects "$(jq -cn --arg p "$REPOS/mobile-app" --arg s "$JBASE" \
    '{path: $p, name: "mobile-app", default_workflow: "feature-pr", max_parallel_tasks: 2,
      issue_source: {provider: "jira", jira: {site: $s, projects: [{key: "MOB"}]}}}')" | jq -r .id)"
  api POST "/projects/$p_mob/issues/sync" >/dev/null
  local mob7="" mob_comments=""
  for (( i = 0; i < 120; i++ )); do
    mob7="$(api GET "/issues?project_id=$p_mob&source=jira" | jq -r '.[] | select(.source.key == "MOB-7") | .id')"
    if [[ -n "$mob7" ]]; then
      mob_comments="$(api GET "/issues/$mob7/comments" | jq '[.comments[] | select(.remote)] | length')"
      [[ "$mob_comments" == "2" ]] && break
    fi
    sleep 0.5
  done
  [[ "$mob_comments" == "2" ]] || fail "MOB-7 and its two public comments were never imported (issue ${mob7:-none}, ${mob_comments:-0} comments)"
  [[ "$(api GET "/issues?project_id=$p_mob&source=jira" | jq length)" == "4" ]] \
    || fail "the MOB import is not the four open issues: $(api GET "/issues?project_id=$p_mob&source=jira" | jq -c 'map(.source.key)')"
  local out
  out="$(curl -sS -X POST -u "$JIRA_SHOTS_USER:$JIRA_SHOTS_TOKEN" -H "Content-Type: application/json" \
    -d '{"transition":{"id":"31"},"fields":{"resolution":{"name":"Won'"'"'t Do"}}}' \
    -w $'\n%{http_code}' "$JBASE/rest/api/3/issue/MOB-4/transitions")" || fail "closing MOB-4 in the fake failed"
  [[ "${out##*$'\n'}" == 2* ]] || fail "closing MOB-4 in the fake -> ${out##*$'\n'}: ${out%$'\n'*}"
  local mob4=""
  for (( i = 0; i < 120; i++ )); do
    mob4="$(api GET "/issues?project_id=$p_mob&source=jira" | jq -r '.[] | select(.source.key == "MOB-4") | "\(.state)/\(.source.note.state // "")"')"
    [[ "$mob4" == "open/closed" ]] && break
    sleep 0.5
  done
  [[ "$mob4" == "open/closed" ]] || fail "MOB-4 never carried an upstream close note here (last: ${mob4:-none})"

  sleep 6
  say "seeded — $(api GET /tasks | jq 'length') tasks and $(api GET /chats | jq '.chats | length') chats across $(api GET /projects | jq 'length') projects"
}

# ---------------------------------------------------------------------------
# Capture
# ---------------------------------------------------------------------------

# tape NAME HEIGHT_PX PROJECT BODY — writes a tape with the shared frame
# settings and runs it. The TUI is started under the seeded $HOME, for the status-line row
# seed_home explains; VHS itself is not, because its headless browser lives
# under the real one. Only the launch is hidden — VHS writes no screenshot for a frame
# reached by keys pressed while hidden, so every tape shows its own driving —
# and every keystroke is followed by
# a sleep: VHS types faster than a human, and a key that lands before Bubble
# Tea has repainted goes to the previous layer (a Down meant for the form's
# rail ends up inside the textarea that still has the keyboard).
#
# The third VHS trap is the palette's ghost (#743). VHS photographs xterm.js's
# canvas text layer, and that renderer can leave a cell of the palette's left
# border painted after the palette closes, even though the terminal buffer
# (and every real terminal) holds a blank there: the TUI's output is correct.
# A screen reached through the palette whose rows under the box stay empty
# keeps the `│`/`└` in its picture. No mid-tape `Set` can force a repaint, so
# such a tape opens the help overlay, scrolls it so different text crosses
# those cells, and closes it before the Screenshot — the repaint that follows
# clears the ghost. Reopening the palette does not: its own close leaves it.
#
# The TUI lands on its first tab, the issues list with the seed's default
# `tui.tabs` (#789). A tape that photographs the task board, or drives it
# with a board key (`/`, `V`, `n`), therefore presses a visible `Tab` to
# reach Tasks first — outside the Hide block, for the trap above — and
# TestBoardTapesSwitchToTasksFirst holds every tape to it. Tapes that start
# with `:` or `@` reach their screen from anywhere, and the issue tapes
# start where they land.
#
# PROJECT is the project the TUI opens on, passed as `--project` (task 132).
# Every screen but the project picker and overview shows one project, and
# without the flag the startup choice falls to the last-used project — that
# is, to whatever the previous tape left selected — or to the first by name,
# because the tapes run from $SHOTS, which is inside no seeded repository.
# A name the daemon does not list fails here rather than in the picture,
# where the TUI would quietly fall back to another project.
tape() {
  local name="$1" height="$2" project="$3" body="$4"
  [[ -n "${VINCENT_SHOTS_ONLY:-}" && "${VINCENT_SHOTS_ONLY}" != "$name" ]] && return 0
  project_id "$project" >/dev/null
  local file="$TAPES/$name.tape"
  cat > "$file" <<EOF
Output "$GIFS/$name.gif"
Require vincent

Set Shell "bash"
Set FontSize $FONT_PX
Set Width ${TAPE_WIDTH:-$COLS_PX}
Set Height $height
Set Padding 24
Set Margin 36
Set MarginFill "#11141a"
Set BorderRadius 10
Set WindowBar Colorful
Set WindowBarSize 44
Set Theme "TokyoNight"
Set TypingSpeed 12ms

Hide
Type "clear && HOME=$HOME_DIR vincent --project $project" Enter
Sleep 5s
Show
$body
# VHS writes a Screenshot on the *next* frame it captures, so a tape that ends
# on one records nothing at all. This trailing sleep is what makes the file
# appear.
Sleep 2s
EOF
  say "capture $name"
  rm -f "$OUT/$name.png" # so a tape that records nothing fails loudly
  ( cd "$SHOTS" && PATH="$BIN:$PATH" vhs "$file" >/dev/null ) || fail "vhs failed on $name"
  [[ -f "$OUT/$name.png" ]] || fail "vhs produced no $OUT/$name.png"
}

# project_id NAME — the id of the seeded project called NAME, or a failure.
project_id() {
  local id
  id="$(api GET /projects | jq -r --arg n "$1" '.[] | select(.name == $n) | .id')"
  [[ "$id" =~ ^[0-9]+$ ]] || fail "no project called '$1' is registered"
  printf '%s' "$id"
}

# owns PROJECT KIND NEEDLE TAPE — fails unless exactly one task, chat or issue
# (KIND) of PROJECT matches NEEDLE the way that board's `/` filter does: a
# case-insensitive substring of the same fields — a task's id, title, state
# and state words (filterTasks, stateWords), a chat's title, agent and branch
# (filterChats), an issue's `#id`, title, kind and labels (issueMatches). A
# needle that matched a title only here would pass with the board showing
# several rows. Keep each haystack in step with its Go function. A tape that filters to its subject is a picture of
# that row only if the row is on the board the tape opens: a filter that
# matches nothing still renders, and the empty board it photographs is a
# PNG like any other, so the check is made here, before vhs runs. TAPE names
# the tape the check is for, so VINCENT_SHOTS_ONLY skips the others' checks.
owns() {
  local project="$1" kind="$2" needle="$3" pid rows n tok=0
  [[ -n "${VINCENT_SHOTS_ONLY:-}" && "${VINCENT_SHOTS_ONLY}" != "$4" ]] && return 0
  pid="$(project_id "$project")"
  case "$kind" in
    task)
      rows="$(api GET "/tasks?project_id=$pid")"
      hay='[(.id | tostring), .title, .state,
            ({awaiting_input: "awaiting input", awaiting_gate: "awaiting approval",
              awaiting_children: "waiting on lanes"}[.state] // .state),
            .workflow, .step_name, .branch_name]
           + (if .github_pull then ["#\(.github_pull.number)", "pr \(.github_pull.number)"] else [] end)'
      ;;
    chat)
      rows="$(api GET "/chats?project_id=$pid" | jq '.chats')"
      hay='[.title, .agent, .branch]'
      ;;
    issue)
      rows="$(api GET "/issues?project_id=$pid")"
      hay='["#\(.id)", (.id | tostring), .title, .kind, .author,
            ({"1": "urgent", "2": "high", "3": "medium", "4": "low"}[(.priority // 0) | tostring])]
           + (if .source then [.source.ref, .source.short_ref, .source.key] else [] end)
           + (.labels // [])'
      tok=1 # a `#N` needle is an id: a whole token, as the issues filter takes it
      ;;
    *) fail "owns: unknown kind $kind" ;;
  esac
  n="$(jq --arg n "$needle" --argjson tok "$tok" "[.[] | select(($hay | map(. // \"\") | join(\" \") | ascii_downcase) as \$h
    | (\$n | ascii_downcase) as \$q
    | if \$tok == 1 and (\$q | startswith(\"#\")) then (\" \" + \$h + \" \") | contains(\" \" + \$q + \" \")
      else \$h | contains(\$q) end)] | length" <<<"$rows")"
  [[ "$n" == "1" ]] || fail "$4 filters to '$needle', but $project has $n ${kind}s matching it, not 1"
}

# running PROJECT NEEDLE SHOT fails unless the one task NEEDLE filters to is
# still `running`: a tape whose caption describes a live run must not
# photograph a finished one (review F1). Like owns, it is a no-op for a shot
# VINCENT_SHOTS_ONLY leaves out.
running() {
  local project="$1" needle="$2" pid state
  [[ -n "${VINCENT_SHOTS_ONLY:-}" && "${VINCENT_SHOTS_ONLY}" != "$3" ]] && return 0
  pid="$(project_id "$project")"
  state="$(api GET "/tasks?project_id=$pid" | jq -r --arg n "$needle" \
    '[.[] | select(.title | ascii_downcase | contains($n | ascii_downcase))][0].state')"
  [[ "$state" == "running" ]] || fail "$3 needs the '$needle' task running, but it is $state"
}

do_capture() {
  command -v vhs >/dev/null 2>&1 || fail "vhs is not on PATH — brew install vhs"
  daemon_attach
  mkdir -p "$TAPES" "$GIFS" "$OUT"

  # The three Workflows tapes open the global fan-out workflow by its row on
  # api's Workflows view, which lists the global registry and api's own
  # entries grouped by scope, This project, Global and Built-in, each by name
  # (task 150.7). api shadows feature-delivery, and the global copy is the one
  # with the lanes. Every
  # workflow the seed or the built-ins add moves it, so the row is computed
  # the way the view sorts rather than counted by hand, which is how those
  # tapes once photographed docs-refresh instead.
  local wf_row p_api
  p_api="$(project_id api)"
  wf_row="$(jq -n --argjson g "$(api GET /workflows)" --argjson p "$(api GET "/workflows?project_id=$p_api")" '
    [($p.workflows[] | select(.scope == "project") | {name, rank: 0}),
     ($g.workflows[] | {name, rank: (if .scope == "global" then 1 else 2 end)})]
    | sort_by(.rank, .name) | map("\(.name)/\(.rank)") | index("feature-delivery/1")')"
  [[ "$wf_row" =~ ^[0-9]+$ ]] || fail "feature-delivery is not in api's Workflows view"

  # The task board: its columns, cards and preview (task 150.6), wide enough
  # for all of them.
  owns api task 'harden' tui-board
  running api 'harden' tui-board
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-board 1250 api '
Tab
Sleep 6s
Screenshot "'"$OUT"'/tui-board.png"
'

  # Bulk selection — `V` takes every row the filter is showing, and the
  # footer reports what the action keys would act on.
  tape tui-multi-select 1400 api '
Tab
Sleep 2s
Sleep 2s
Type "V"
Sleep 3s
Screenshot "'"$OUT"'/tui-multi-select.png"
'

  # The Diff tab: grouped by file, collapsed, with one file expanded.
  owns web task 'design tokens' tui-diff
  tape tui-diff 1250 web '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "design tokens"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Type "d"
Sleep 4s
Down 1
Sleep 500ms
Enter
Sleep 3s
Screenshot "'"$OUT"'/tui-diff.png"
'

  # New task, driven to its Execution stage with a real request in it and the
  # model override's list open. The form opens on the workflow row: the
  # project row above it is the selection, drawn and never focused (task
  # 132.13), so the project is the one the tape launches on.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-new-task 1250 api '
Tab
Sleep 2s
Type "n"
Sleep 3s
Tab
Sleep 500ms
Enter
Sleep 500ms
Type "cap the public API per token per minute"
Sleep 500ms
Enter
Sleep 500ms
Down 1
Sleep 500ms
Enter
Sleep 500ms
Type "Return 429 with a Retry-After header once a token is over budget."
Sleep 500ms
Escape
Sleep 1s
Down 4
Sleep 500ms
Enter
Sleep 500ms
Backspace 3
Type "80"
Sleep 500ms
Enter
Sleep 1s
Down 1
Sleep 500ms
Enter
Sleep 1s
Down 2
Sleep 500ms
Enter
Sleep 1s
Down 3
Sleep 1s
Sleep 1s
Screenshot "'"$OUT"'/tui-new-task.png"
'

  # Workflows, expanded into the control-flow graph of the fan-out workflow.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-workflow-graph 1400 api '
Type ":"
Sleep 1s
Type "workflows"
Sleep 1s
Enter
Sleep 3s
Down '"$wf_row"'
Sleep 1s
Type "g"
Sleep 4s
Screenshot "'"$OUT"'/tui-workflow-graph.png"
'

  # The same graph with the step-detail popup open on `plan`, the node the
  # graph opens on: the prompt in
  # full, and the values inherited from the file'"'"'s defaults block marked as
  # inherited. The graph beneath is the shot above and is unchanged, which is
  # why this is a second tape rather than a replacement.
  #
  # `enter` is pressed *outside* a Hide block and the tape does not end on the
  # Screenshot: keys inside Hide never reach a screenshot, and a Screenshot is
  # written on the next captured frame, so a tape ending on one records
  # nothing.
  # The structured editor (task 065), open on the same fan-out workflow: rows
  # rendered from the served §8.2 schema, with the row under the cursor
  # explaining itself. `i` is pressed outside a Hide block and the tape does
  # not end on the Screenshot, for the two VHS traps documented above.
  tape tui-workflow-editor 1400 api '
Type ":"
Sleep 1s
Type "workflows"
Sleep 1s
Enter
Sleep 3s
Down '"$wf_row"'
Sleep 1s
Type "i"
Sleep 4s
Down 4
Sleep 2s
Screenshot "'"$OUT"'/tui-workflow-editor.png"
Sleep 2s
'

  tape tui-workflow-step 1400 api '
Type ":"
Sleep 1s
Type "workflows"
Sleep 1s
Enter
Sleep 3s
Down '"$wf_row"'
Sleep 1s
Type "g"
Sleep 4s
Enter
Sleep 3s
Screenshot "'"$OUT"'/tui-workflow-step.png"
Sleep 2s
'

  # Triggers (task 096): the list with the armed command source selected and
  # its ledger of `seeded` deliveries beside it.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-triggers 1250 api '
Type ":"
Sleep 1s
Type "triggers"
Sleep 1s
Enter
Sleep 4s
Type "?"
Sleep 2s
# the palette ghost (#743), repainted away: see tape()
Down 6
Sleep 2s
Escape
Sleep 2s
Screenshot "'"$OUT"'/tui-triggers.png"
Sleep 2s
'

  # Chats (task 067): the second board, on api, with the chat waiting on a
  # human sorted to the top and counted in the header badge, a `running` row
  # below it, and a finished one. Wider than the other tapes, so the workspace
  # shows all three of its panes (task 150.5).
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-chats 1250 api '
Type ":"
Sleep 1s
Type "chats"
Sleep 1s
Enter
Sleep 4s
# the palette ghost (#743). The help repaint tape() describes does not
# work here: three chats leave the rows under them empty, and the help
# overlay leaves a corner of its own in them too when it closes. Opening the idle chat at
# the bottom — conversation and composer over every row, no popup box — and
# leaving it does; the cursor then goes back to the top row.
Down 2
Sleep 1s
Enter
Sleep 4s
Escape
Sleep 3s
Up 2
Sleep 2s
Screenshot "'"$OUT"'/tui-chats.png"
Sleep 2s
'

  # The chat workspace, at `quiet` — the reading level (task 071), which is
  # where the answer is prose and nothing else. ctrl+r cycles quiet → compact
  # → normal → verbose and starts at normal, so two presses reach it. The
  # board'"'"'s filter commits with enter rather than tab: this list types into
  # its filter field, and a tab would be typed into it.
  owns api chat 'rate limit' tui-chat
  tape tui-chat 1400 api '
Type ":"
Sleep 1s
Type "chats"
Sleep 1s
Enter
Sleep 4s
Type "?"
Sleep 2s
# the palette ghost (#743), repainted away: see tape()
Down 6
Sleep 2s
Escape
Sleep 2s
Type "/"
Sleep 500ms
Type "rate limit"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 5s
Ctrl+R
Sleep 1s
Ctrl+R
Sleep 3s
Screenshot "'"$OUT"'/tui-chat.png"
Sleep 2s
'

  # The handoff form (task 074): the new-task form opened on the chat. It
  # opens on the title row, three rows above the two that make it a handoff
  # rather than a new task — the base branch and the branch, marked
  # `(from the chat)` because they name a worktree that already exists — so
  # the tape walks down to them.
  # Wider than COLS_PX: at that width the Branch box cuts both rows' values,
  # and the `(from the chat)` marks the caption is about with them.
  owns api chat 'rate limit' tui-chat-handoff
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-chat-handoff 1050 api '
Type ":"
Sleep 1s
Type "chats"
Sleep 1s
Enter
Sleep 4s
Type "/"
Sleep 500ms
Type "rate limit"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 5s
Ctrl+T
Sleep 4s
Down 3
Sleep 2s
Screenshot "'"$OUT"'/tui-chat-handoff.png"
Sleep 2s
'

  # A fork onto another agent before its first turn (task 171): the
  # `forked from #N (cursor)` provenance and turn 0 — the seeded summary its
  # first turn will receive, editable until then — under the header that
  # carries the provenance too. On web, where the fork and the compare live.
  owns web chat 'asked again' tui-chat-fork
  tape tui-chat-fork 1250 web '
Type ":"
Sleep 1s
Type "chats"
Sleep 1s
Enter
Sleep 4s
Type "?"
Sleep 2s
# the palette ghost (#743), repainted away: see tape()
Down 6
Sleep 2s
Escape
Sleep 2s
Type "/"
Sleep 500ms
Type "asked again"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 5s
# The conversation opens at its live end; turn 0 starts above it, with
# the provenance and the heading, so page up to the start. Not alt+g: VHS
# delivers its Alt+g as a plain `g`, typed into the composer.
PageUp 4
Sleep 2s
Screenshot "'"$OUT"'/tui-chat-fork.png"
Sleep 2s
'

  # The compare screen (task 171): cursor and codex asked turn 2's prompt
  # again, side by side — cursor answered and runs restricted, codex is still
  # working and runs full-auto, with the reason pinned under it. Reached the
  # way a reader comes back to one: from a side's workspace, through the
  # palette's "compare side by side" (ctrl+p, since the composer has the
  # keyboard and `:` would be typed into it). Wider, so each side has room
  # for its prose.
  owns web chat 'codex' tui-chat-compare
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-chat-compare 1250 web '
Type ":"
Sleep 1s
Type "chats"
Sleep 1s
Enter
Sleep 4s
Type "/"
Sleep 500ms
Type "codex"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 5s
Ctrl+P
Sleep 1s
Type "compare side by side"
Sleep 1s
Enter
Sleep 5s
Screenshot "'"$OUT"'/tui-chat-compare.png"
Sleep 2s
'

  # The copy picker (task 076): one row per payload of each assistant message
  # — the markdown, the plain text, and every fenced block in it.
  owns api chat 'rate limit' tui-chat-copy
  tape tui-chat-copy 1400 api '
Type ":"
Sleep 1s
Type "chats"
Sleep 1s
Enter
Sleep 4s
Type "?"
Sleep 2s
# the palette ghost (#743), repainted away: see tape()
Down 6
Sleep 2s
Escape
Sleep 2s
Type "/"
Sleep 500ms
Type "rate limit"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 5s
Ctrl+Y
Sleep 3s
Screenshot "'"$OUT"'/tui-chat-copy.png"
Sleep 2s
'

  # Everything below was added for issue #414 and runs last on purpose. A
  # tape's picture depends on how long after the seed it is taken — the
  # triggers ledger grows a `deduped` pair on every poll and the board's
  # clocks keep counting — so new tapes go after the old ones rather than
  # beside the tab they are of, and the pictures above stay the ones they were.

  # The task workspace's other tabs (issue #414), each on the task whose
  # state is what the tab is for. The digits pick a tab.

  # Steps, on the blocked task: a command step and an agent step
  # that succeeded, then both failed attempts of the step it is blocked on,
  # each with vincent'"'"'s failure reason and the step'"'"'s result summary.
  # Narrowed below taskRailMinW, as tui-loop is, for the Steps tab: at
  # COLS_PX the workspace shows its rail and the Output tab instead.
  owns release-tooling task 'signed checksums' tui-task-steps
  TAPE_WIDTH=$((COLS_PX * 9 / 10)) tape tui-task-steps 1250 release-tooling '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "signed checksums"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
# the narrow workspace opens on Overview; Steps is the next tab
Tab
Sleep 2s
Screenshot "'"$OUT"'/tui-task-steps.png"
Sleep 2s
'

  # Task Details, on the task at its gate: the sectioned inspector, on the
  # Chats section the two linked chats seeded above put in the sidebar
  # (task 119). The pane renders one section at a time, so the count of
  # `Down` presses is the section index: description, overview, execution,
  # chats — and the Chats section exists only because this task has had a
  # chat, which is why the seed opens them on this task and no other.
  owns api task 'public API' tui-task-details
  tape tui-task-details 1400 api '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "public API"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Type ":"
Sleep 500ms
Type "section by section"
Sleep 1s
Enter
Sleep 2s
Down 3
Sleep 2s
Screenshot "'"$OUT"'/tui-task-details.png"
Sleep 2s
'

  # Output, on the soak: a real `go test -v` run arriving live.
  owns api task 'harden' tui-task-output
  running api 'harden' tui-task-output
  tape tui-task-output 1250 api '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "harden"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Sleep 5s
Screenshot "'"$OUT"'/tui-task-output.png"
Sleep 2s
'

  # Workflow, on the task at its gate: the graph with the run on it — two
  # steps done, the gate it is parked at, and the step it never reached.
  owns api task 'public API' tui-task-workflow
  tape tui-task-workflow 1400 api '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "public API"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Tab 3
Sleep 4s
Screenshot "'"$OUT"'/tui-task-workflow.png"
Sleep 2s
'

  # Step Details, on the same task'"'"'s agent step: the prompt it was
  # actually handed, and where each resolved value came from. The tab lands
  # on the gate'"'"'s attempt, the newest; the agent step is two above it.
  owns api task 'public API' tui-task-step-details
  tape tui-task-step-details 1400 api '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "public API"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Tab 2
Sleep 2s
Up 2
Sleep 3s
Screenshot "'"$OUT"'/tui-task-step-details.png"
Sleep 2s
'

  # Pull Request, on the finished task the reconciler linked to #412: its
  # facts, and one row per check on its head commit. The cursor is moved to
  # the failed Actions check, the one row `ctrl+r` is offered on.
  owns web task 'design tokens' tui-task-pull
  tape tui-task-pull 1250 web '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "design tokens"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Shift+Tab
Sleep 500ms
Shift+Tab
Sleep 4s
Down 1
Sleep 2s
Screenshot "'"$OUT"'/tui-task-pull.png"
Sleep 2s
'

  # The four popups (issue #414). None of them is ever submitted: the tape
  # ends with the popup open, and quitting the TUI discards the draft.

  # Repair (`R`), on the blocked task, with a prompt written and kept —
  # `esc` inside the field keeps the text and leaves it; `ctrl+s` would keep
  # it and start the repair (#1172), which would move every tape after this
  # one.
  owns release-tooling task 'signed checksums' tui-repair
  tape tui-repair 1250 release-tooling '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "signed checksums"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Type "R"
Sleep 2s
Enter
Sleep 1s
Type "The verify step exits 1. Find out why the checksum comparison fails and fix it."
Sleep 1s
Escape
Sleep 2s
Screenshot "'"$OUT"'/tui-repair.png"
Sleep 2s
'

  # Follow-up (`F`), on the finished task, with a prompt written and kept
  # by `esc`, for the reason the repair tape gives.
  owns web task 'design tokens' tui-follow-up
  tape tui-follow-up 1250 web '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "design tokens"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Type "F"
Sleep 2s
Down 1
Sleep 500ms
Enter
Sleep 1s
Type "Rebase the branch onto main and re-run the token snapshot tests."
Sleep 1s
Escape
Sleep 2s
Screenshot "'"$OUT"'/tui-follow-up.png"
Sleep 2s
'

  # The answer form, on the task whose claude step asked two questions (the
  # agent-triage wrapper): the single-choice one answered, and one box ticked
  # on the multi-select one below it — three rows down, past the free-text
  # row every question ends with. Nothing is submitted.
  owns platform-infra task 'read replica' tui-answer
  tape tui-answer 1250 platform-infra '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "read replica"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Enter
Sleep 2s
Space
Sleep 1s
Down 3
Sleep 1s
Space
Sleep 2s
Screenshot "'"$OUT"'/tui-answer.png"
Sleep 2s
'

  # Open a pull request (`P`, from Task Details), on the finished task that
  # has none: the title and body vincent guessed, and the draft toggle.
  owns web task 'focus ring' tui-create-pr
  tape tui-create-pr 1250 web '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "focus ring"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Sleep 2s
Shift+Tab
Sleep 1s
Type "P"
Sleep 3s
Screenshot "'"$OUT"'/tui-create-pr.png"
Sleep 2s
'

  # Everything below was added for issue #415, and follows the tapes of #414
  # for the reason given above them.

  # New task on the workflow that declares fields (tasks 022, 058). The
  # workflow picker narrows only behind `/` — a letter typed into it is a
  # key, and the `q` in "request" quits the TUI — so the tape filters, then
  # commits the filter and the choice with two enters. In Fields the ticket
  # gets a value, and the `multiple` enum is left open with two regions
  # ticked: the list is the only way to change one. The form opens on its
  # workflow list, where `/` starts the filter; the project is platform-infra,
  # the one the tape launches on.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-new-task-fields 1250 platform-infra '
Tab
Sleep 2s
Type "n"
Sleep 3s
Type "/"
Sleep 500ms
Type "change"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 1s
Tab
Sleep 500ms
Enter
Sleep 500ms
Type "rotate the eu-west database credentials"
Sleep 500ms
Enter
Sleep 500ms
Down 2
Sleep 500ms
Enter
Sleep 1s
Enter
Sleep 500ms
Type "CHG-2291"
Sleep 500ms
Enter
Sleep 1s
Down 2
Sleep 500ms
Enter
Sleep 1s
Space
Sleep 500ms
Down 2
Sleep 500ms
Space
Sleep 2s
Screenshot "'"$OUT"'/tui-new-task-fields.png"
Sleep 2s
'

  # The loop (task 083), on the task blocked in its fourth pass: the rollup
  # on the header line, and the passes folded shut with the one it stopped on
  # open. `up` stops on the folded pass above it and `right` opens that one
  # too, so the picture has a pass that succeeded beside the one that did not.
  # The folded timeline is the Steps tab, which only a terminal narrower than
  # taskRailMinW (130 columns) has — at COLS_PX the workspace draws its rail
  # of steps beside the tabs instead (task 150.6), and `up`/`right` there move
  # nothing the caption is about. Nine tenths of COLS_PX is about 124
  # columns. tui-task-steps-lanes is narrowed for the same reason.
  owns platform-infra task 'tenant_id' tui-loop
  TAPE_WIDTH=$((COLS_PX * 9 / 10)) tape tui-loop 1400 platform-infra '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "tenant_id"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
# the narrow workspace opens on Overview; Steps is the next tab
Tab
Sleep 2s
Up 1
Sleep 1s
Right
Sleep 2s
Screenshot "'"$OUT"'/tui-loop.png"
Sleep 2s
'

  # The fan-out (task 084), parked between its two rounds: the Overview lists
  # its three lanes.
  owns api task 'v2 storage' tui-lanes
  tape tui-lanes 1250 api '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "v2 storage"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
Sleep 3s
Shift+Tab
Sleep 2s
Screenshot "'"$OUT"'/tui-lanes.png"
Sleep 2s
'

  # The Output tab, with `>` moved off the task and onto its first lane.
  owns api task 'v2 storage' tui-lane-output
  tape tui-lane-output 1250 api '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "v2 storage"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Sleep 2s
Type ">"
Sleep 3s
Screenshot "'"$OUT"'/tui-lane-output.png"
Sleep 2s
'

  # The Diff tab, grouped by lane: `O` opens everything, and `enter` folds
  # the first lane again so the frame holds all three sections.
  owns api task 'v2 storage' tui-lane-diff
  tape tui-lane-diff 1250 api '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "v2 storage"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Type "d"
Sleep 4s
Type "O"
Sleep 2s
Enter
Sleep 2s
Screenshot "'"$OUT"'/tui-lane-diff.png"
Sleep 2s
'

  # The pull requests screen (task 052): the open listing of the one GitHub
  # project, with #412 claimed by the task the reconciler linked it to.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-pull-requests 1050 web '
Type ":"
Sleep 1s
Type "pull requests"
Sleep 1s
Enter
Sleep 5s
Screenshot "'"$OUT"'/tui-pull-requests.png"
Sleep 2s
'

  # The two archived boards (task 092), each opened from the palette.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-archived 1050 platform-infra '
Type ":"
Sleep 1s
Type "archived tasks"
Sleep 1s
Enter
Sleep 4s
Screenshot "'"$OUT"'/tui-archived.png"
Sleep 2s
'

  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-archived-chats 1050 api '
Type ":"
Sleep 1s
Type "archived chats"
Sleep 1s
Enter
Sleep 4s
Type "?"
Sleep 2s
# the palette ghost (#743), repainted away: see tape()
Down 6
Sleep 2s
Escape
Sleep 2s
Screenshot "'"$OUT"'/tui-archived-chats.png"
Sleep 2s
'

  # Settings (task 152), opened from the palette on its first category.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-settings 1250 api '
Type ":"
Sleep 1s
Type "settings"
Sleep 1s
Enter
Sleep 4s
Screenshot "'"$OUT"'/tui-settings.png"
Sleep 2s
'

  # The branch template's editor, with the daemon's preview of the name.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-settings-branch 1250 api '
Type ":"
Sleep 1s
Type "settings"
Sleep 1s
Enter
Sleep 4s
Tab 2
Sleep 1s
Enter
Sleep 2s
Screenshot "'"$OUT"'/tui-settings-branch.png"
Sleep 2s
'

  # The confirmation a key that decides what the daemon runs stops at.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-settings-confirm 1250 api '
Type ":"
Sleep 1s
Type "settings"
Sleep 1s
Enter
Sleep 4s
Tab 4
Sleep 1s
Enter
Sleep 1s
Ctrl+U
Sleep 500ms
Type "/opt/agents/claude-next"
Sleep 1s
Enter
Sleep 2s
Screenshot "'"$OUT"'/tui-settings-confirm.png"
Sleep 2s
'

  # The skills offer (`S`, task 095), over the seeded home: one skill a
  # version behind and linked into claude, one not installed.
  tape tui-skills 1400 api '
Type ":"
Sleep 1s
Type "daemon"
Sleep 1s
Enter
Sleep 4s
Type "S"
Sleep 2s
Screenshot "'"$OUT"'/tui-skills.png"
Sleep 2s
'

  # The chat skill list (task 124.19), on the same seeded conversation
  # tui-chat is of. One tape, two pictures, because the list has two ways in:
  # `tab` browses it, and typing the sigil the agent itself uses opens it
  # filtered. Browse goes first — it is what pays for the probe, so
  # the inline frame is not racing a spawn of the CLI. A `Down` precedes each
  # Screenshot: both openers start with nothing highlighted, so that `enter`
  # still sends the draft as typed, and the three reserved description lines
  # are blank until a row is picked.
  owns api chat 'rate limit' tui-chat-skills
  tape tui-chat-skills 1400 api '
Type ":"
Sleep 1s
Type "chats"
Sleep 1s
Enter
Sleep 4s
Type "?"
Sleep 2s
# the palette ghost (#743), repainted away: see tape()
Down 6
Sleep 2s
Escape
Sleep 2s
Type "/"
Sleep 500ms
Type "rate limit"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 5s
Tab
Sleep 4s
Down
Sleep 2s
Screenshot "'"$OUT"'/tui-chat-skills.png"
Sleep 2s
Escape
Sleep 1s
Type "/re"
Sleep 3s
Down
Sleep 2s
Screenshot "'"$OUT"'/tui-chat-skills-inline.png"
Sleep 2s
'

  # The chat composer's `@` file picker (task 126.11), on the same seeded
  # conversation, in a tape of its own because the picker and the skills list
  # are never drawn together — one TUI can only photograph one of them.
  # `@internal` is typed rather than a bare `@`: a bare sigil opens nothing,
  # and the query is what puts the ranking in the picture. It matches the four
  # files make_repo writes under `internal/` in every seeded repository, on
  # the whole-path tier — pick another query and check it against that
  # function first, since these repositories hold eight files and not this
  # one's. A `Down` precedes the Screenshot for the reason the two above it
  # do, and one more: the line reserved under the rows carries the highlighted
  # row's whole path and is blank until a row is picked.
  owns api chat 'rate limit' tui-chat-files
  tape tui-chat-files 1400 api '
Type ":"
Sleep 1s
Type "chats"
Sleep 1s
Enter
Sleep 4s
Type "?"
Sleep 2s
# the palette ghost (#743), repainted away: see tape()
Down 6
Sleep 2s
Escape
Sleep 2s
Type "/"
Sleep 500ms
Type "rate limit"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 5s
# The chat keeps its draft (task 164), and tui-chat-skills, which runs just
# before this tape, leaves `/re` in it: clear the line, or `@internal` lands
# after it and opens no picker.
Ctrl+U
Sleep 1s
Type "@internal"
Sleep 3s
Down
Sleep 2s
Screenshot "'"$OUT"'/tui-chat-files.png"
Sleep 2s
'

  # The three monitoring journeys (task 129.19), one Overview per question,
  # each on the task whose state the question is about: the corpus reindex
  # while it runs (what is happening now?), the checksum task blocked on its
  # failed step (where and why did it fail?) and the design-tokens task done
  # with its pull request linked (what did it deliver?). These tapes are wide
  # enough for the workspace's rail, where a fresh open lands on Output, so
  # `0` picks the Overview. Finished starts folded, so a finished task takes
  # one more `enter`: the first commits the filter, the second opens its group
  # and the third opens the task. The
  # running one is the reindex rather than the soak the Output tape uses, so
  # the two pictures show two different running tasks.
  owns docs-portal task 'reindex' tui-task-overview-running
  running docs-portal 'reindex' tui-task-overview-running
  tape tui-task-overview-running 1250 docs-portal '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "reindex"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 5s
Sleep 2s
Shift+Tab
Sleep 2s
Screenshot "'"$OUT"'/tui-task-overview-running.png"
Sleep 2s
'

  owns release-tooling task 'signed checksums' tui-task-overview-blocked
  tape tui-task-overview-blocked 1250 release-tooling '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "signed checksums"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
Sleep 2s
Shift+Tab
Sleep 2s
Screenshot "'"$OUT"'/tui-task-overview-blocked.png"
Sleep 2s
'

  owns web task 'design tokens' tui-task-overview-done
  tape tui-task-overview-done 1250 web '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "design tokens"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
Sleep 2s
Shift+Tab
Sleep 2s
Screenshot "'"$OUT"'/tui-task-overview-done.png"
Sleep 2s
'

  # The issue screens (task 130, issue #677), last for the reason the #415
  # block gives: a tape added above another re-times the shots after it.

  # The issues board on platform-infra, the project seeded with an issue in
  # every lane (issue #766): two task-less ones in `open`, the blocked loop's
  # and the paused postmortem's issues in `in progress` (the first with a
  # `!`), the archived DNS rollback's in `hand-off`, and one closed as
  # completed in `done`. The done column starts hidden (task 150 decision 10
  # as amended), so the tape presses `s` to show all four. The list is the
  # screen the TUI lands on (#789), so the tape opens no palette and has no
  # ghost to repaint.
  tape tui-issues 1250 platform-infra '
Sleep 3s
Type "s"
Sleep 8s
Screenshot "'"$OUT"'/tui-issues.png"
Sleep 2s
'

  # One imported issue: its labels, the mirrored GitHub thread, the task
  # started from it waiting at its gate, and the Source section last. The
  # filter commits on its own enter, so the second enter opens the row.
  owns web issue 'flickers' tui-issue
  tape tui-issue 1600 web '
Sleep 3s
Type "/"
Sleep 500ms
Type "flickers"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
Screenshot "'"$OUT"'/tui-issue.png"
Sleep 2s
'

  # The issue form, opened with `i` on a local issue and filled from it.
  # Nothing is typed into it and it is never saved.
  owns api issue 'per-token' tui-issue-form
  tape tui-issue-form 1250 api '
Sleep 3s
Type "/"
Sleep 500ms
Type "per-token"
Sleep 1s
Enter
Sleep 1s
Type "i"
Sleep 3s
Screenshot "'"$OUT"'/tui-issue-form.png"
Sleep 2s
'

  # Task Details on the task started from #142, on its Issue section. As in
  # tui-task-details the count of `Down` presses is the section index:
  # description, overview, execution, fields, lifecycle, issue.
  owns web task 'header flicker' tui-task-issue
  tape tui-task-issue 1250 web '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "header flicker"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 3s
Type ":"
Sleep 500ms
Type "section by section"
Sleep 1s
Enter
Sleep 2s
Down 5
Sleep 2s
Screenshot "'"$OUT"'/tui-task-issue.png"
Sleep 2s
'

  # The project picker (task 132.4), opened with `@` over the board: every
  # seeded project with its attention, running, active and open-issue figures.
  tape tui-project-picker 1250 api '
Sleep 2s
Type "@"
Sleep 3s
Screenshot "'"$OUT"'/tui-project-picker.png"
Sleep 2s
'

  # The project overview (task 132.15), reached from the palette: every seeded
  # project's figures and the totals row, and what needs you across all of
  # them. The highlighted project's detail pane needs a terminal of
  # overviewFullWidth()+overviewDetailWidth columns, wider than this tape, so
  # it is not in the shot. Appended last, after tui-projects was retired, for
  # the reason the swap order is one-way.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-project-overview 1250 api '
Type ":"
Sleep 1s
Type "project overview"
Sleep 1s
Enter
Sleep 3s
Sleep 2s
Type "?"
Sleep 2s
# the palette ghost (#743), repainted away: see tape()
Down 6
Sleep 2s
Escape
Sleep 2s
Screenshot "'"$OUT"'/tui-project-overview.png"
Sleep 2s
'

  # The handoff screens (task 137.14), appended last for the reason the
  # #415 block gives. The seed's handoff-train handoff claims three
  # platform-infra issues — one delivered and closed, one waiting, one
  # claimed — and leaves a fourth pending.

  # The handoff form, opened with `I` on the pending issue after `space`
  # selects it: the workflow (handoff-train, the one `role: handoff`
  # workflow platform-infra has), the seven grant capabilities all off, the
  # title and paused. It is never submitted.
  owns platform-infra issue 'legacy-metrics' tui-handoff-form
  tape tui-handoff-form 1250 platform-infra '
Sleep 3s
Type "/"
Sleep 500ms
Type "legacy-metrics"
Sleep 1s
Enter
Sleep 1s
Space
Sleep 1s
Type "I"
Sleep 3s
Screenshot "'"$OUT"'/tui-handoff-form.png"
Sleep 2s
'

  # The waiting issue's detail: the Work line counting its finished task, and
  # the Handoff section under it — the handoff, its task, the outcome and the
  # note.
  owns platform-infra issue 'backup bucket' tui-issue-handoff
  tape tui-issue-handoff 1250 platform-infra '
Sleep 3s
Type "/"
Sleep 500ms
Type "backup bucket"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
Screenshot "'"$OUT"'/tui-issue-handoff.png"
Sleep 2s
'

  # The handoff's task, parked at its manual review gate: the Overview's
  # Items block lists each claimed issue with its delivery and outcome.
  owns platform-infra task 'ops fixes' tui-handoff-task
  tape tui-handoff-task 1400 platform-infra '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "ops fixes"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
Sleep 2s
Shift+Tab
Sleep 2s
Screenshot "'"$OUT"'/tui-handoff-task.png"
Sleep 2s
'

  # The daemon view with the log holding the keys (task 138.17): the blocks
  # pane pins its end, so the adapters block — all four, copilot's quota
  # `unknown` by design (§9.9) — is on screen where the daemon dashboard,
  # whose config list takes the room, cuts it off.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-daemon-adapters 1400 api '
Type ":"
Sleep 1s
Type "daemon"
Sleep 1s
Enter
Sleep 4s
Screenshot "'"$OUT"'/tui-daemon-adapters.png"
Sleep 2s
'

  # The issue detail's Work tab (task 144, issue #934): "The eu-west DNS
  # change broke the status page", whose Tasks list holds its archived task
  # and whose Chats list holds a chat in each ended state — archived and
  # closed on the issue, closed on the task. The seed explains why none is
  # live. The issue sits in the hand-off lane, and the filter narrows the
  # list to it, so the second enter opens it; tab moves to the Work tab.
  owns platform-infra issue 'status page' tui-issue-work
  tape tui-issue-work 1250 platform-infra '
Sleep 3s
Type "/"
Sleep 500ms
Type "status page"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 2s
Tab
Sleep 3s
Screenshot "'"$OUT"'/tui-issue-work.png"
Sleep 2s
'

  # One Jira issue (task 142.20), appended last for the reason the #415
  # block gives: MOB-7 on the Jira-bound mobile-app project — its key-style
  # ref, its labels, the two public comments the import mirrored (the
  # restricted third is not there) and the Source section naming the site.
  # Driven the way tui-issue is: the filter commits on its own enter, and the
  # second opens the row.
  owns mobile-app issue 'twice' tui-issue-jira
  tape tui-issue-jira 1600 mobile-app '
Sleep 3s
Type "/"
Sleep 500ms
Type "twice"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
Screenshot "'"$OUT"'/tui-issue-jira.png"
Sleep 2s
'

  # The global pause (task 149), appended last because it changes what every
  # project is doing: the seed's running tasks park at their next step
  # boundary, which would move every tape after it. The header badge and
  # the status line under it are what the shot is for; the board under them
  # is api's. The pause is lifted again afterwards, so a seeded daemon left
  # up to iterate on tapes (`seed`) is not left paused.
  if [[ -z "${VINCENT_SHOTS_ONLY:-}" || "${VINCENT_SHOTS_ONLY}" == "tui-global-pause" ]]; then
    api POST /daemon/pause '{"reason":"upgrading vincent"}' >/dev/null
  fi
  tape tui-global-pause 1250 api '
Tab
Sleep 6s
Screenshot "'"$OUT"'/tui-global-pause.png"
Sleep 2s
'
  if [[ -z "${VINCENT_SHOTS_ONLY:-}" || "${VINCENT_SHOTS_ONLY}" == "tui-global-pause" ]]; then
    api POST /daemon/continue >/dev/null
  fi

  # The issue preview (task 150.3) needs a terminal wider than every other
  # tape's, so this one alone sets TAPE_WIDTH. The selection moves to the
  # blocked in-progress issue, and the sleep outlasts the description's read.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-issues-preview 1250 platform-infra '
Sleep 3s
Right
Sleep 500ms
Down
Sleep 3s
Screenshot "'"$OUT"'/tui-issues-preview.png"
Sleep 2s
'

  # The wide task workspace on the blocked task (task 150.6): the steps, the
  # output, the details, and the failure pinned under the tab.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-task-workspace 1250 release-tooling '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "signed checksums"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 5s
Screenshot "'"$OUT"'/tui-task-workspace.png"
Sleep 2s
'

  # The wide new-chat form (task 150.11), between the chat list and what the
  # chat would get. The title row has the keyboard when the form opens.
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-new-chat 1250 api '
Type ":"
Sleep 1s
Type "chats"
Sleep 1s
Enter
Sleep 3s
Type "n"
Sleep 3s
Type "why does the eu-west replica lag at midnight?"
Sleep 2s
Screenshot "'"$OUT"'/tui-new-chat.png"
Sleep 2s
'

  # Chat search (task 158): every chat, live and ended, searched from the
  # palette. "rollback" is in the prompt of the closed chat on the archived
  # DNS rollback task (linked_chat above), so the picture shows an ended
  # chat found by its words — what the board's own `/` cannot do.
  tape tui-chat-search 1250 platform-infra '
Type ":"
Sleep 1s
Type "search all chats"
Sleep 1s
Enter
Sleep 2s
Type "rollback"
Sleep 3s
Screenshot "'"$OUT"'/tui-chat-search.png"
Sleep 2s
'

  # The fan-out's lanes on the Steps tab: `O` opens both rounds, so each
  # round's lanes sit inside it — round 0's two merged, round 1's at its
  # gate — and `G` lands the cursor on the last stop, which is that gated
  # lane, since the parent is parked on the fan_out and has no later rows.
  owns api task 'v2 storage' tui-task-steps-lanes
  TAPE_WIDTH=$((COLS_PX * 9 / 10)) tape tui-task-steps-lanes 1250 api '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "v2 storage"
Sleep 1s
Enter
Sleep 1s
Enter
Sleep 4s
# the narrow workspace opens on Overview; Steps is the next tab
Tab
Sleep 2s
Type "O"
Sleep 1s
Type "G"
Sleep 2s
Screenshot "'"$OUT"'/tui-task-steps-lanes.png"
Sleep 2s
'

  # The same fan-out on the board: `L` hangs its lanes under the parent's
  # card as boxes, and ↓ selects the first of them.
  owns api task 'v2 storage' tui-board-lanes
  TAPE_WIDTH=$((COLS_PX * 3 / 2)) tape tui-board-lanes 1250 api '
Tab
Sleep 2s
Type "/"
Sleep 500ms
Type "v2 storage"
Sleep 1s
Enter
Sleep 1s
Type "L"
Sleep 3s
Down
Sleep 2s
Screenshot "'"$OUT"'/tui-board-lanes.png"
Sleep 2s
'
}

case "${1:-all}" in
  seed) do_seed ;;
  capture) do_capture ;;
  clean) do_clean ;;
  all) do_seed; do_capture; do_clean ;;
  *) fail "unknown argument: $1 (expected seed, capture, clean or all)" ;;
esac
