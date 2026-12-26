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

# Usage: hack/run-tests_test.sh
#
# Checks hack/run-tests.sh: tests run at once, at most eight, each in its own
# TMPDIR, a free slot starts the next test, all are run and printed, a failed
# one is named and fails the run, a hanging one is named, and a signal stops
# the running tests.

# The scripts are expanded by the sh that runs them.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/lib/selftest.sh"

# script NAME BODY writes the test script NAME.
script() {
  printf '#!/bin/sh\n%s\n' "$2" >"$tmp/$1"
  chmod +x "$tmp/$1"
}

# Each of a and b ends only after the other has started.
script a 'echo "$TMPDIR" >"$0.tmp"; touch "$0.on"; i=0
until [ -e "${0%/*}/b.on" ] || [ $i = 100 ]; do sleep 0.1; i=$((i + 1)); done
[ -e "${0%/*}/b.on" ] && echo "a done"'
script b 'echo "$TMPDIR" >"$0.tmp"; touch "$0.on"; i=0
until [ -e "${0%/*}/a.on" ] || [ $i = 100 ]; do sleep 0.1; i=$((i + 1)); done
[ -e "${0%/*}/a.on" ] && echo "b done"'
names=()
for i in {1..10}; do
  script "p$i" "echo p$i done"
  names+=("$tmp/p$i")
done
rc=0
out=$("$hack/run-tests.sh" "$tmp/a" "$tmp/b" "${names[@]}" 2>&1) || rc=$?
((rc == 0)) || fail "passing tests: exit $rc: $out"
for n in a b p{1..10}; do
  grep -qx "$n done" <<<"$out" || fail "no output of $n: $out"
  grep -q "^--- $tmp/$n: exit 0 after " <<<"$out" || fail "no end line of $n: $out"
done
a_tmp=$(cat "$tmp/a.tmp") b_tmp=$(cat "$tmp/b.tmp") || true
if [[ -z $a_tmp || -z $b_tmp || $a_tmp == "${TMPDIR:-}" || $b_tmp == "${TMPDIR:-}" || $a_tmp == "$b_tmp" ]]; then
  fail "TMPDIR of a $a_tmp, of b $b_tmp, want one of their own each"
fi

script bad 'echo "bad output"; exit 3'
script int 'kill -INT $$; sleep 1; echo "INT ignored"'
rc=0
# A signal the caller ignores, such as HUP under nohup or INT in a background
# job, cannot be trapped by the shells below it, so env resets them.
out=$(env --default-signal=INT "$hack/run-tests.sh" "$tmp/p1" "$tmp/bad" "$tmp/int" "$tmp/p2" 2>&1) || rc=$?
((rc == 1)) || fail "a failed test: exit $rc, want 1"
grep -qx "FAIL: $tmp/bad (exit 3)" <<<"$out" || fail "the failed test is not named: $out"
grep -qx "FAIL: $tmp/int (exit 130)" <<<"$out" || fail "a test's INT is ignored: $out"
grep -qx "bad output" <<<"$out" || fail "no output of the failed test: $out"
grep -qx "p2 done" <<<"$out" || fail "a failed test stops the others: $out"

# The tests share a directory and count each other's markers, so the most
# that ever ran at once is the largest count. The first to see eight markers
# lets the later ones skip the wait.
mkdir "$tmp/cap"
body='d=${0%/*}/cap; touch "$d/run.$$"; i=0
until [ -e "$d/full" ] || [ $i = 50 ]; do
  [ "$(printf "%s\n" "$d"/run.* | wc -l)" -ge 8 ] && touch "$d/full"
  sleep 0.1; i=$((i + 1))
done
sleep 0.3; printf "%s\n" "$d"/run.* | wc -l >>"$d/counts"; rm "$d/run.$$"'
names=()
for i in {1..12}; do
  script "c$i" "$body"
  names+=("$tmp/c$i")
done
"$hack/run-tests.sh" "${names[@]}" >/dev/null 2>&1 || fail "the cap tests failed"
most=$(sort -n "$tmp/cap/counts" | tail -n 1)
((most == 8)) || fail "most tests at once: $most, want 8"

# The ninth test takes the first free slot while the first test still runs.
script long 'i=0; until [ -e "${0%/*}/ninth.on" ] || [ $i = 100 ]; do sleep 0.1; i=$((i + 1)); done
[ -e "${0%/*}/ninth.on" ]'
script ninth 'touch "$0.on"'
"$hack/run-tests.sh" "$tmp/long" "$tmp"/p{1..7} "$tmp/ninth" >/dev/null 2>&1 ||
  fail "the ninth test waits for the first to end"

# A test that hangs, and on TERM notes whether its TMPDIR is still there.
script hang 'on_term() { sleep 0.5; [ -d "$TMPDIR" ] && touch "$0.kept"; exit 0; }
trap on_term TERM; echo $$ >"$0.pid"; while :; do sleep 0.1; done'

# A signal to run-tests.sh alone stops the running test before its files go,
# and the test is named though it never ends.
for sig in TERM HUP INT; do
  rm -f "$tmp"/hang.{pid,kept}
  env --default-signal=TERM,HUP,INT "$hack/run-tests.sh" "$tmp/hang" >"$tmp/$sig.out" 2>&1 &
  pid=$!
  for _ in {1..50}; do
    [[ -s $tmp/hang.pid ]] && break
    sleep 0.1
  done
  if [[ ! -s $tmp/hang.pid ]]; then
    fail "the hanging test did not start within 5 s, before $sig: $(<"$tmp/$sig.out")"
    kill "$pid" 2>/dev/null || true
    wait "$pid" || true
    continue
  fi
  kill -s "$sig" "$pid"
  for _ in {1..50}; do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.1
  done
  rc=0
  if kill -0 "$pid" 2>/dev/null; then
    fail "run-tests.sh still runs 5 s after $sig"
    kill "$pid" "$(cat "$tmp/hang.pid")" || true
  fi
  wait "$pid" || rc=$?
  want=143
  [[ $sig == INT ]] && want=130
  ((rc == want)) || fail "run-tests.sh after $sig: exit $rc, want $want"
  [[ -e $tmp/hang.kept ]] || fail "the test lost its TMPDIR before it ended, after $sig"
  grep -qx "=== start $tmp/hang" "$tmp/$sig.out" || fail "the hanging test is not named: $(<"$tmp/$sig.out")"
  if grep -q "^--- $tmp/hang:" "$tmp/$sig.out"; then fail "the hanging test has an end line after $sig"; fi
  if ! not_alive "$(cat "$tmp/hang.pid")"; then
    fail "the test still runs, or its pid is missing, after $sig"
    kill "$(cat "$tmp/hang.pid")" || true
  fi
done

if ((fails)); then
  exit 1
fi
echo "run-tests_test: all checks passed"
