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
# Checks hack/run-tests.sh: tests run at once, each in its own TMPDIR, all
# are run and printed, and a failed one is named and fails the run.

# The scripts are expanded by the sh that runs them.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}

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
a_tmp=$(cat "$tmp/a.tmp") b_tmp=$(cat "$tmp/b.tmp")
if [[ $a_tmp == "${TMPDIR:-}" || $b_tmp == "${TMPDIR:-}" || $a_tmp == "$b_tmp" ]]; then
  fail "TMPDIR of a $a_tmp, of b $b_tmp, want one of their own each"
fi

script bad 'echo "bad output"; exit 3'
script int 'kill -INT $$; sleep 1; echo "INT ignored"'
rc=0
out=$("$hack/run-tests.sh" "$tmp/p1" "$tmp/bad" "$tmp/int" "$tmp/p2" 2>&1) || rc=$?
((rc == 1)) || fail "a failed test: exit $rc, want 1"
grep -qx "FAIL: $tmp/bad (exit 3)" <<<"$out" || fail "the failed test is not named: $out"
grep -qx "FAIL: $tmp/int (exit 130)" <<<"$out" || fail "a test's INT is ignored: $out"
grep -qx "bad output" <<<"$out" || fail "no output of the failed test: $out"
grep -qx "p2 done" <<<"$out" || fail "a failed test stops the others: $out"

if ((fails)); then
  exit 1
fi
echo "run-tests_test: all checks passed"
