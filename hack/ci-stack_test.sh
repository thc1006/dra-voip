#!/usr/bin/env bash

# Copyright The DRA VoIP Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Usage: hack/ci-stack_test.sh
#
# Runs hack/ci-stack.sh against a fake gh and sleep on PATH. The fake gh
# records its arguments, waits GH_SLEEP seconds if set, and answers its Nth
# call with the pull request in fixture N, or the last one; the real gh is
# never called. A TERM ends the wait, and the fake notes in GH_STOPPED how
# many 0.1 s steps it had waited. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

# Functions in the caller's environment would shadow the fakes.
unset -f gh sleep

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/ci-stack.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'FAKE'
#!/usr/bin/env bash
{ printf '[%s]' "$@"; echo; } >>"$GH_ARGV"
if [[ -n ${GH_SLEEP:-} ]]; then
  trap 'echo "$i" >>"$GH_STOPPED"; exit 0' TERM
  for ((i = 0; i < GH_SLEEP * 10; i++)); do command -p sleep 0.1; done
fi
n=$(wc -l <"$GH_ARGV")
f=$GH_FIXTURES/$n.json
[[ -e $f ]] || f=$GH_FIXTURES/$(<"$GH_FIXTURES/last").json
if [[ $(cat "$f") == fail ]]; then
  echo "fake gh: failed" >&2
  exit 1
fi
jq -r "$4" "$f"
FAKE
cat >"$tmp/bin/sleep" <<'FAKE'
#!/usr/bin/env bash
FAKE
chmod +x "$tmp/bin/gh" "$tmp/bin/sleep"
export PATH="$tmp/bin:$PATH" GH_ARGV=$tmp/argv GH_FIXTURES=$tmp/fixtures GH_STOPPED=$tmp/stopped
export GH_TOKEN=token DEFAULT_BRANCH=main GITHUB_EVENT_NAME=pull_request GITHUB_EVENT_PATH=$tmp/event.json \
  GITHUB_REPOSITORY=o/r GITHUB_BASE_REF=layer-1 CI_STACK_TRIES=3

# event STACK [ACTION]: writes pull request 7's event, with STACK as its
# stack.
event() {
  jq -n --argjson stack "$1" --arg action "${2:-synchronize}" \
    '{action: $action, pull_request: {number: 7, stack: $stack}}' >"$GITHUB_EVENT_PATH"
}

# answers STACK...: the fake gh's Nth call gets pull request 7 with the Nth
# STACK, or fails for "fail".
answers() {
  local i=0 s
  rm -rf "$GH_FIXTURES"
  mkdir "$GH_FIXTURES"
  for s; do
    i=$((i + 1))
    if [[ $s == fail ]]; then
      echo fail >"$GH_FIXTURES/$i.json"
    else
      jq -n --argjson stack "$s" '{number: 7, stack: $stack}' >"$GH_FIXTURES/$i.json"
    fi
  done
  echo "$i" >"$GH_FIXTURES/last"
}

# check NAME WANT CALLS: runs the script, compares its output with WANT and
# the number of gh calls with CALLS.
check() {
  local got calls
  : >"$GH_ARGV"
  got=$("$script" 2>"$tmp/err") || got="exit $?"
  calls=$(wc -l <"$GH_ARGV")
  if [[ $got == "$2" && $calls == "$3" ]]; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $1"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $1: got \"$got\" after $calls gh calls, want \"$2\" after $3"
    sed 's/^/    /' "$tmp/err"
  fi
}

top='{"position": 3, "size": 3, "base": {"ref": "main", "sha": "abc"}}'
lower='{"position": 1, "size": 3, "base": {"ref": "main", "sha": null}}'

event "$top"
answers null
check "the stack in the event" "3 3 abc" 0
event "$lower"
answers '{"position": 1, "size": 1, "base": {"ref": "main", "sha": "abc"}}'
check "a rerun after the layers above were closed" "1 1 abc" 1
answers null
check "a rerun after the stack was undone" "" 1
answers "$lower"
check "a layer below the top" "1 3 " 1
answers fail "$top"
check "a layer below the top, gh fails" "1 3 " 1
GH_TOKEN='' check "a layer below the top, no token" "1 3 " 0
event null
answers "$lower"
check "the stack from the pull request" "1 3 " 1
[[ $(cat "$GH_ARGV") == "[api][repos/o/r/pulls/7][--jq]"* ]] || {
  fails=$((fails + 1))
  echo "FAIL the stack from the pull request: gh got $(cat "$GH_ARGV")"
}
answers null null "$top"
check "a stack linked after two tries" "3 3 abc" 3
answers null
check "a layer whose stack is never linked" "" 3
answers fail "$top"
check "gh fails once" "3 3 abc" 2
answers fail
check "gh fails every time" "" 3
if grep -q 'in no stack' "$tmp/err"; then
  fails=$((fails + 1))
  echo "FAIL gh fails every time: the script says the pull request is in no stack: $(cat "$tmp/err")"
fi
# slow NAME GH_SLEEP CALLS: when each call takes GH_SLEEP seconds, the
# script stops at its 5 s deadline after one to CALLS calls, and stops each
# call of over 10 s within 11 s of the fake's steps. A host that stops the
# test stops the steps too, and the clock is not read.
slow() {
  local calls stopped late
  : >"$GH_ARGV"
  : >"$GH_STOPPED"
  GH_SLEEP=$2 CI_STACK_TRIES=12 CI_STACK_INTERVAL=0 CI_STACK_WAIT=5 "$script" >/dev/null 2>"$tmp/err" || true
  calls=$(wc -l <"$GH_ARGV")
  stopped=$(wc -l <"$GH_STOPPED")
  late=$(awk '$1 > 110' "$GH_STOPPED" | wc -l)
  if ((calls >= 1 && calls <= $3 && late == 0 && (stopped == calls || $2 <= 10))); then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $1"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $1: $calls gh calls, $stopped stopped by timeout, $late of them late; want 1 to $3, each call over 10 s stopped within 11 s"
  fi
}
answers null
slow "a slow API stops at the deadline" 2 3
slow "a hung call is stopped" 60 1
GITHUB_BASE_REF=main check "a push to a pull request on main is asked once" "" 1
event null opened
CI_STACK_TRIES='' GITHUB_BASE_REF=main check "a pull request opened on main, never linked" "" 7
answers null null "$lower"
GITHUB_BASE_REF=main check "a first layer linked after two tries" "1 3 " 3
GH_TOKEN='' check "no token" "" 0
GITHUB_EVENT_NAME=push check "a push" "" 0

echo "${0##*/}: $passes passed, $fails failed"
((fails == 0))
