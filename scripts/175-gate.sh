#!/usr/bin/env bash
# Task 175 gate (spec §5.5, §9.2, §13.2): what a chat's live turn is running,
# driven over the wire against the committed fakeagent, so CI never calls a
# real agent CLI. The fake's `background` scenario starts two background
# commands, answers, and leaves the turn waiting on them; they outlast every
# assertion here, so nothing races the clock.
#
#   1. the list: GET /v1/chats/{id}/work names both commands as background and
#      stoppable and says the turn is waiting, and the chat's own body and the
#      chat list carry waiting_on 2
#   2. the details of a running command: its state and what it has printed so
#      far, which the daemon reads from the agent CLI as it is asked
#   3. refusals: a stop without a call id is 422, one for a call that is not
#      running is 409 invalid_state, and the details of an unknown call 404
#   4. stopping one leaves the other and the turn running; stopping the last
#      lets the turn end `done` by itself, and a finished command's details
#      read `stopped` with its output kept
#
# The scenarios share one turn, in order, so there is no single-scenario mode.
#
# This gate's bash obeys the standing rules: `| tr -d '\r'` on any multi-line
# capture, and never `| grep -q`.
#
# Requirements: bash, go, git, curl, jq.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/lib/gate.sh
source "$ROOT/scripts/lib/gate.sh"
TMP="$(mktemp -d)"
BIN="$TMP/bin"

VINCENT="$BIN/vincent$(gate_exe)"
FAKEAGENT="$BIN/fakeagent$(gate_exe)"

fail() { echo "GATE FAIL: $*" >&2; exit 1; }

cleanup() {
  "$VINCENT" daemon stop --force >/dev/null 2>&1 || true
  rm -rf "$TMP"
}
trap cleanup EXIT

hostpath() {
  if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else printf '%s\n' "$1"; fi
}

echo "== build vincent + fakeagent"
gate_build "$BIN" vincent fakeagent

CONFIG_DIR="$TMP/config"
DATA_DIR="$TMP/data"
mkdir -p "$CONFIG_DIR" "$DATA_DIR"
export VINCENT_CONFIG_DIR
VINCENT_CONFIG_DIR="$(hostpath "$CONFIG_DIR")"
export VINCENT_DATA_DIR
VINCENT_DATA_DIR="$(hostpath "$DATA_DIR")"

# Both commands run until they are stopped: the first for ten minutes, the
# second for ever.
export FAKEAGENT_SCENARIO=background
export FAKEAGENT_BACKGROUND_MS=600000
export FAKEAGENT_BACKGROUND_LINGER=1
SUITE="toolu_bfake0001"
SERVER="toolu_bfake0002"

REPO="$TMP/repo"
mkdir -p "$REPO"
git -C "$REPO" init -q -b main
git -C "$REPO" config user.email gate@example.com
git -C "$REPO" config user.name "175 Gate"
git -C "$REPO" commit -q --allow-empty -m "175 gate root"

cat > "$CONFIG_DIR/config.yaml" <<YAML
agents:
  claude:
    path: "$(hostpath "$FAKEAGENT")"
YAML

echo "== start the daemon"
"$VINCENT" daemon start
PORT="$(jq -r .port "$DATA_DIR/daemon.json")"
TOKEN="$(cat "$DATA_DIR/token")"
BASE="http://127.0.0.1:$PORT/v1"

api() {
  local method="$1" path="$2"
  shift 2
  curl -sS -X "$method" -H "Authorization: Bearer $TOKEN" \
    -H "Content-Type: application/json" "$@" "$BASE$path"
}

# api_status METHOD PATH [curl args...] -> the status code, the body left in
# $TMP/body.json.
api_status() {
  local method="$1" path="$2"
  shift 2
  curl -sS -o "$TMP/body.json" -w '%{http_code}' -X "$method" \
    -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
    "$@" "$BASE$path"
}

# expect_refusal CODE WANT_STATUS WANT_ERROR WHAT
expect_refusal() {
  local code="$1" want_status="$2" want_error="$3" what="$4" got
  [[ "$code" == "$want_status" ]] \
    || fail "$what answered $code, want $want_status: $(cat "$TMP/body.json")"
  got="$(jq -r .error.code < "$TMP/body.json" | tr -d '\r')"
  [[ "$got" == "$want_error" ]] || fail "$what was refused as $got, want $want_error"
}

# wait_work FILTER WHAT — poll the work list until the jq filter is true.
wait_work() {
  local filter="$1" what="$2" i=0 ticks
  ticks="$(gate_ticks 60)"
  while (( i < ticks )); do
    api GET "/chats/$CHAT_ID/work" > "$TMP/work.json"
    if [[ "$(jq -r "$filter" < "$TMP/work.json" | tr -d '\r')" == "true" ]]; then return 0; fi
    i=$(( i + 1 ))
    sleep "$GATE_POLL"
  done
  fail "$what: the work list is $(cat "$TMP/work.json")"
}

# call_details CALL_ID — the first turn's details of one call, in
# $TMP/call.json.
call_details() { api GET "/chats/$CHAT_ID/turns/1/call?call_id=$1" > "$TMP/call.json"; }

call_field() { jq -r ".$1" < "$TMP/call.json" | tr -d '\r'; }

stop_work() {
  local code
  code="$(api_status POST "/chats/$CHAT_ID/work/stop" -d "$(jq -cn --arg c "$1" '{call_id: $c}')")"
  [[ "$code" == "204" ]] || fail "stopping $1 answered $code: $(cat "$TMP/body.json")"
}

PROJECT="$(api POST /projects -d "$(jq -cn --arg p "$(hostpath "$REPO")" '{path: $p}')")" \
  || fail "registering the project failed"
PROJECT_ID="$(printf '%s' "$PROJECT" | jq -r .id)"
[[ "$PROJECT_ID" != "null" && -n "$PROJECT_ID" ]] || fail "registering the project failed: $PROJECT"
CHAT="$(api POST /chats \
  -d "$(jq -cn --argjson p "$PROJECT_ID" '{project_id: $p, title: "running work", agent: "claude"}')")" \
  || fail "POST /v1/chats failed"
CHAT_ID="$(printf '%s' "$CHAT" | jq -r .id)"
[[ "$CHAT_ID" != "null" && -n "$CHAT_ID" ]] || fail "creating the chat failed: $CHAT"

echo "== 1. the list names what the turn is waiting on"
[[ "$(api GET "/chats/$CHAT_ID/work" | jq -r '.items | length')" == "0" ]] \
  || fail "a chat with no turn lists running work"
api POST "/chats/$CHAT_ID/send" -d '{"message": "run the suite"}' >/dev/null || fail "the send failed"
wait_work '.waiting and (.items | length) == 2' "the turn never waited on two commands"
[[ "$(jq -r 'all(.items[]; .kind == "command" and .background and .can_stop)' < "$TMP/work.json")" == "true" ]] \
  || fail "the items read $(cat "$TMP/work.json")"
[[ "$(jq -r '[.items[].call_id] | join(" ")' < "$TMP/work.json")" == "$SUITE $SERVER" ]] \
  || fail "the items are $(cat "$TMP/work.json")"
[[ "$(api GET "/chats/$CHAT_ID" | jq -r .chat.waiting_on)" == "2" ]] \
  || fail "the chat's body does not carry waiting_on 2"
[[ "$(api GET "/chats" | jq -r --argjson c "$CHAT_ID" '.. | objects | select(.id? == $c and has("waiting_on")) | .waiting_on' | tr -d '\r')" == "2" ]] \
  || fail "the chat list does not carry waiting_on 2"

echo "== 2. a running command's details"
call_details "$SUITE"
[[ "$(call_field kind)" == "command" && "$(call_field state)" == "running" ]] \
  || fail "the running command reads $(cat "$TMP/call.json")"
grep -q "fake/pkg" <<<"$(call_field output)" \
  || fail "the running command's output is missing: $(cat "$TMP/call.json")"

echo "== 3. what is refused"
code="$(api_status POST "/chats/$CHAT_ID/work/stop" -d '{}')"
expect_refusal "$code" 422 validation_failed "a stop without a call id"
code="$(api_status POST "/chats/$CHAT_ID/work/stop" -d '{"call_id": "toolu_nothing"}')"
expect_refusal "$code" 409 invalid_state "stopping a call that is not running"
code="$(api_status GET "/chats/$CHAT_ID/turns/1/call?call_id=toolu_nothing")"
expect_refusal "$code" 404 not_found "the details of an unknown call"

echo "== 4. stopping one task, then the last"
stop_work "$SUITE"
wait_work '(.items | length) == 1 and .waiting' "stopping one command"
[[ "$(jq -r '.items[0].call_id' < "$TMP/work.json" | tr -d '\r')" == "$SERVER" ]] \
  || fail "the wrong command was stopped: $(cat "$TMP/work.json")"
[[ "$(api GET "/chats/$CHAT_ID" | jq -r .chat.state)" == "running" ]] \
  || fail "stopping one command ended the turn"
stop_work "$SERVER"
wait_work '(.items | length) == 0' "stopping the last command"
i=0
ticks="$(gate_ticks 60)"
state=""
while (( i < ticks )); do
  state="$(api GET "/chats/$CHAT_ID" | jq -r '.turns[0].state' | tr -d '\r')"
  if [[ "$state" != "running" ]]; then break; fi
  i=$(( i + 1 ))
  sleep "$GATE_POLL"
done
[[ "$state" == "done" ]] || fail "the turn is $state after its last command was stopped, want done"
call_details "$SUITE"
[[ "$(call_field state)" == "stopped" ]] || fail "the stopped command reads $(cat "$TMP/call.json")"
grep -q "fake/pkg" <<<"$(call_field output)" \
  || fail "the stopped command's output was not kept: $(cat "$TMP/call.json")"

echo "GATE PASS: 175 (what a chat is running)"
