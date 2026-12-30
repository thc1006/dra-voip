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

# Usage: hack/demo/handover_test.sh
#
# Checks, in a shell that sources hack/demo/handover.sh, which run.json
# heard takes for a call without loss, and which logs of dra-voip-node
# two_processes takes for two processes of one boot. Set VERBOSE=1 to
# print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/../lib/selftest.sh"
detail() { echo "exit $rc, want $want" && cat "$tmp/err"; }

# judge NAME WANT FUNCTION FILE...: FUNCTION of handover.sh returns WANT.
judge() {
  rc=0 want=$2
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER -u D08_VARIANT bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    "${@:3}"' judge "$hack/handover.sh" "$tmp/out" "${@:3}" 2>"$tmp/err" || rc=$?
  check "$1" test "$rc" -eq "$want"
}

# loss LOST/SENT... writes a run.json with a direction for each argument.
loss() {
  printf '%s\n' "$@" | jq -nR '{directions: [inputs | split("/") | map(tonumber) |
    {loss: {endToEnd: {lost: .[0], denominator: .[1]}}}]}' >"$tmp/run.json"
}

loss 0/3000 0/2999
judge "heard takes a call without loss" 0 heard "$tmp/run.json"
loss 0/3000 1/2999
judge "heard refuses one lost packet in one direction" 1 heard "$tmp/run.json"
loss 0/3000 0/0
judge "heard refuses a direction without packets" 1 heard "$tmp/run.json"
loss 0/3000
judge "heard refuses a call with one direction" 1 heard "$tmp/run.json"

# events PROCESS BOOT_ID... prints a log line, then an event for each pair.
events() {
  echo "a log line"
  printf 'dravoip-event {"process": "%s", "bootID": %s}\n' "$@"
}

old=$tmp/old.log new=$tmp/new.log
events P1 '"b1"' P1 '"b1"' >"$old"
events P2 '"b1"' >"$new"
judge "two_processes takes two processes of one boot" 0 two_processes "$old" "$new"
events P2 '"b2"' >"$new"
judge "two_processes refuses a second boot" 1 two_processes "$old" "$new"
events P1 '"b1"' >"$new"
judge "two_processes refuses one process" 1 two_processes "$old" "$new"
events P2 '"b1"' P3 '"b1"' >"$new"
judge "two_processes refuses a third process" 1 two_processes "$old" "$new"
events P1 null >"$old"
events P2 null >"$new"
judge "two_processes refuses events without a boot ID" 1 two_processes "$old" "$new"

if ((fails)); then
  echo "handover_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "handover_test: $passes checks passed"
