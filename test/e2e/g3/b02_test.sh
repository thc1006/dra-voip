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

# Usage: test/e2e/g3/b02_test.sh
#
# Checks the end of test/e2e/g3/b02.sh and b02kubevoip.sh: expansion
# and last_look.
# Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp" # not the repository, which the drivers must enter
fails=0 passes=0

check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name"
    sed 's/^/  /' "$tmp/log"
  fi
}

# b02 DRIVER SCRIPT runs SCRIPT after sourcing DRIVER, in a new OUT_DIR,
# sets rc to its exit status, and keeps its output for check.
b02() {
  rm -rf "$tmp/out" && mkdir "$tmp/out"
  rc=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '. "$1" "$2" || exit; '"$2" b02 "$here/$1" "$tmp/out" \
    >"$tmp/log" 2>&1 || rc=$?
}

# driver DRIVER ALL SOME ARG... checks expansion and last_look of DRIVER,
# with a go that logs where it ran and its arguments, which must be
# ARG..., and prints ALL, every step, or SOME, which lacks one.
driver() {
  local d=$1 all=$2 some=$3 whole="sleep 30 & watchers=(\$!)"
  shift 3
  b02 "$d" "$whole; go() { printf '%s\n' \"\$PWD\" \"\$@\" >\$out/go-args; echo '$all'; }; expansion"
  check "$d: expansion passes a whole watch and every step" test "$rc" -eq 0
  check "$d: expansion writes expansion.json" test "$(cat "$tmp/out/expansion.json")" == "$all"
  check "$d: expansion reads the run's watches" test "$(cat "$tmp/out/go-args")" == "$(printf '%s\n' "$root" run ./test/e2e/g3/cmd/expansion "$@")"
  b02 "$d" "true & watchers=(\$!); wait; go() { echo '$all'; }; expansion"
  check "$d: expansion fails when a watch stopped" test "$rc" -eq 1
  b02 "$d" "$whole; go() { echo '$some'; }; expansion"
  check "$d: expansion fails when a step is missing" test "$rc" -eq 1
  b02 "$d" "$whole; last_look; wait \$! || echo \$? >\$out/watch-rc"
  check "$d: last_look stops the watches" test "$(cat "$tmp/out/watch-rc" 2>/dev/null)" == 143
}

driver b02.sh '{"accepted": "a", "allocated": "b", "ready": "c"}' '{"accepted": "a", "allocated": "b"}' "$tmp/out" relay-3
driver b02kubevoip.sh '{"accepted": "a", "allocated": "b", "serving": "c", "ready": "d"}' \
  '{"accepted": "a", "allocated": "b", "ready": "d"}' -kubevoip 2 "$tmp/out" relay

if ((fails)); then
  echo "b02_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "b02_test: $passes checks passed"
