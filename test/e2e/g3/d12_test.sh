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

# Usage: test/e2e/g3/d12_test.sh
#
# Checks, with a fake runtime and kubectl and no cluster, that a run of
# test/e2e/g3/d12.sh that stops between its freeze and thaw leaves the
# first worker's kubelet running and the second worker uncordoned.
# Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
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
  fi
}

# d12 SCRIPT runs SCRIPT after sourcing d12.sh in a new OUT_DIR, with a
# runtime and kubectl that write their calls to OUT_DIR/calls. It sets rc
# to the run's exit status.
d12() {
  rm -rf "$tmp/out" && mkdir "$tmp/out"
  : >"$tmp/out/calls"
  rc=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    runtime=fake kubectl=(fake)
    fake() { echo "$*" >>"$out/calls"; }
    '"$1" d12 "$here/d12.sh" "$tmp/out" >/dev/null 2>&1 || rc=$?
}

thawed='exec dravoip-g1-g3-d12-worker systemctl kill --signal CONT kubelet
uncordon dravoip-g1-g3-d12-worker2'

d12 'freeze; last_look'
check "last_look after freeze passes" test "$rc" -eq 0
check "last_look after freeze thaws kubelet and uncordons" test "$(tail -n 2 "$tmp/out/calls")" == "$thawed"
d12 'freeze; thaw; last_look'
check "last_look after thaw passes" test "$rc" -eq 0
check "last_look after thaw does nothing" test "$(grep -c CONT "$tmp/out/calls")" -eq 1
d12 'last_look'
check "last_look before freeze does nothing" test ! -s "$tmp/out/calls"

if ((fails)); then
  echo "d12_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "d12_test: $passes checks passed"
