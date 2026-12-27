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

# Usage: test/e2e/g3/d03_test.sh
#
# Checks, with a fake runtime and no cluster, that test/e2e/g3/d03.sh
# removes its fault build when the run ends and renames faults.json into
# place on the worker, and which objects watch_current wants.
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

# d03 SCRIPT runs SCRIPT after sourcing d03.sh in a new OUT_DIR, with a
# runtime that writes its calls to OUT_DIR/calls and prints the ID id-1
# for a build. It sets rc to the run's exit status.
d03() {
  rm -rf "$tmp/out" && mkdir "$tmp/out"
  : >"$tmp/out/calls"
  rc=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    runtime=fake_runtime
    fake_runtime() { echo "$*" >>"$out/calls"; [[ $1 != build ]] || echo id-1; }
    go() { :; }
    jq() { echo base; }
    '"$1" d03 "$here/d03.sh" "$tmp/out" >/dev/null 2>&1 || rc=$?
}

d03 'fault_image; last_look'
check "a build and last_look pass" test "$rc" -eq 0
check "last_look removes the fault build by its ID" grep -qx 'rmi id-1' "$tmp/out/calls"
d03 'last_look'
check "last_look without a build passes" test "$rc" -eq 0
check "last_look before the build removes nothing" test ! -s "$tmp/out/calls"
d03 'worker=w; put_faults'
want="cp $tmp/out/faults.json w:/var/lib/dra-voip/faults.json.tmp
exec w mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json"
check "put_faults renames faults.json into place" test "$(cat "$tmp/out/calls")" == "$want"

# current ITEMS: a watch that saw u1 at version 2, and u2 come and go, ends with ITEMS.
current() {
  # shellcheck disable=SC2016 # expanded by the inner shell
  bash -c 'set -o errexit -o nounset -o pipefail; sleep() { :; }; . "$1"; watch_current "$2" echo "$3"' _ "$here/watchlib.sh" "$tmp/events" "{\"items\": [$1]}"
}
stale() { ! current "$1"; }
object() { echo "{\"metadata\": {\"uid\": \"$1\", \"resourceVersion\": \"$2\"}}"; }
for e in "ADDED u1 1" "MODIFIED u1 2" "ADDED u2 3" "DELETED u2 4"; do
  read -r type uid rv <<<"$e"
  echo "{\"type\": \"$type\", \"object\": $(object "$uid" "$rv")}"
done >"$tmp/events"
check "a watch with the last version is current" current "$(object u1 2)"
check "a watch without the last version is not current" stale "$(object u1 5)"
check "a watch without a new object is not current" stale "$(object u1 2), $(object u3 5)"
check "a watch without a deletion is not current" stale ""
truncate -s -5 "$tmp/events"
check "a watch whose last event is cut is not current" stale "$(object u1 2)"

if ((fails)); then
  echo "d03_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "d03_test: $passes checks passed"
