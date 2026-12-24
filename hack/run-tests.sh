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

# Usage: hack/run-tests.sh TEST...
#
# Runs the TEST scripts, eight at a time, each with its output in a file
# and a TMPDIR of its own. Prints "=== start TEST" as each one starts and
# its output when it ends, then names the tests that failed, and fails if
# any did. On TERM, HUP or INT it stops the running tests first.

set -o errexit -o nounset -o pipefail

tmp=$(mktemp -d)
trap 'chmod -R u+rwx "$tmp"; rm -rf "$tmp"' EXIT
declare -A name log start
failed=() running=0

# stop ends the running tests and waits for them without a limit, so the
# EXIT trap does not remove their files.
stop() {
  local pids
  pids=$(jobs -rp)
  # shellcheck disable=SC2086 # one word per pid
  if [[ -n $pids ]]; then kill $pids 2>/dev/null || true; wait; fi
  exit "$1"
}
trap 'stop 143' TERM HUP
trap 'stop 130' INT

# reap waits for a test to end and prints its output. It polls: some bash
# 5.2 releases leave the variable of wait -n -p unset.
reap() {
  local pid rc ended=
  until [[ $ended ]]; do
    for pid in "${!name[@]}"; do
      if kill -0 "$pid" 2>/dev/null; then continue; fi
      ended=1
      rc=0
      wait "$pid" || rc=$?
      running=$((running - 1))
      echo "--- ${name[$pid]}: exit $rc after $((SECONDS - start[$pid])) s"
      cat "${log[$pid]}"
      if ((rc)); then failed+=("${name[$pid]} (exit $rc)"); fi
      unset "name[$pid]"
    done
    [[ $ended ]] || sleep 0.1
  done
}

i=0
for t in "$@"; do
  if ((running == 8)); then reap; fi
  i=$((i + 1))
  echo "=== start $t"
  mkdir "$tmp/$i"
  # bash 5.3 passes the background subshell's ignored INT on to the test; reset it.
  (trap - INT && TMPDIR=$tmp/$i exec "$t") >"$tmp/$i.log" 2>&1 </dev/null &
  name[$!]=$t log[$!]=$tmp/$i.log start[$!]=$SECONDS
  running=$((running + 1))
done
while ((running)); do reap; done
if ((${#failed[@]})); then
  printf 'FAIL: %s\n' "${failed[@]}" >&2
  exit 1
fi
