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

# Usage: hack/lib/selftest_test.sh
#
# Runs each case in a new bash, with errexit, nounset and pipefail as the
# tests set them, that sources selftest.sh, and compares its output.

# The cases are expanded in that bash.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

# The cases set VERBOSE themselves.
unset VERBOSE
lib=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/selftest.sh
fails=0 passes=0

# want NAME OUTPUT COMMANDS: COMMANDS print OUTPUT.
want() {
  local got
  got=$(bash -c 'set -o errexit -o nounset -o pipefail; source "$1"; eval "$2"' _ "$lib" "$3" 2>&1) || got+=" (exit $?)"
  if [[ $got == "$2" ]]; then
    passes=$((passes + 1))
  else
    fails=$((fails + 1))
    echo "FAIL $1"
    printf 'got:\n%s\nwant:\n%s\n' "$got" "$2" | sed 's/^/    /'
  fi
}

want "check counts a pass and a fail" $'FAIL f\n1 1' 'check p true; check f false; echo "$passes $fails"'
want "check keeps the words of its command" 1 'check p test "a b" = "a b"; echo "$passes"'
want "a fail does not stop the test" $'FAIL f\nnext' 'check f false; echo next'
want "VERBOSE=1 prints a pass" "PASS p" 'VERBOSE=1 check p true'
want "a fail prints the detail indented" $'FAIL f\n    a\n    b' 'detail() { printf "a\nb\n"; }; check f false'
want "a detail that fails does not stop the test" $'FAIL f\n    a\nnext' 'detail() { echo a; false; }; check f false; echo next'
want "a pass prints no detail" "" 'detail() { echo d; }; check p true'
want "fail counts a fail" "1 0" 'fail x 2>/dev/null; echo "$fails $passes"'
want "fail prints its message to stderr" "FAIL: a b" 'fail a b 2>&1 >/dev/null'
want "not_alive passes only for a process that ended" ok 'true & wait $!; not_alive $! && ! not_alive $$ && ! not_alive "" && echo ok'
# Once the parent is a sleep, nothing collects its child.
want "not_alive passes for a zombie" ok 'exec 3< <(sleep 30 & echo $!; exec sleep 30); read -r pid <&3
  for _ in {1..100}; do [[ $(ps -o comm= -p $!) != sleep ]] || break; sleep 0.1; done
  kill "$pid"
  for _ in {1..100}; do s=$(ps -o stat= -p "$pid" || true); [[ $s != Z* ]] || break; sleep 0.1; done
  if [[ $s == Z* ]] && not_alive "$pid"; then echo ok; fi; kill $!'

# Each fake case starts with an empty $FAKE_LOG.
logs='export FAKE_LOG=$(mktemp -d); trap "rm -rf $FAKE_LOG" EXIT; d=$FAKE_LOG; mkdir "$d/bin"; '
want "fake logs and runs its body" $'body a\na b\nx a b' "$logs"'fake "$d/bin" x "echo body \$1"; "$d/bin/x" a b; cat "$d/x" "$d/all"'
want "fake logs under the base name" "q" "$logs"'mkdir "$d/bin/sub"; fake "$d/bin" sub/y ""; "$d/bin/sub/y" q; cat "$d/y"'
want "logged finds the text in a fake's calls" ok "$logs"'fake "$d/bin" x ""; "$d/bin/x" a b; logged x "a b" && ! logged x c && ! logged y a && echo ok'
want "before compares the first calls" ok "$logs"'fake "$d/bin" x ""; "$d/bin/x" 1; "$d/bin/x" 2; "$d/bin/x" 1; before 1 2 && ! before 2 1 && ! before 1 1 && ! before 1 3 && ! before 3 1 && echo ok'

want "needs goes on when its command succeeds" next 'needs x true; echo next'
want "needs ends the test" "_: no a b, nothing is checked" 'RUNNER_ENVIRONMENT=self-hosted needs "a b" false; echo next'
want "needs fails the test on GitHub's runners" "_: no a b, nothing is checked (exit 1)" 'RUNNER_ENVIRONMENT=github-hosted needs "a b" false; echo next'

if ((fails)); then
  echo "selftest_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "selftest_test: $passes checks passed"
