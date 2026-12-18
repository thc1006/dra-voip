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

# The functions that the drivers of the G2 worker cases share, by the
# same names on kind and on the lab. A driver sources this file with
# OUT_DIR as its argument. With STAGE set, as the G3 runner sets it on
# the lab, the driver runs on the lab's cluster through hack/lab/lib.sh;
# otherwise on the kind cluster of the path case, which drv_up makes.

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
if [[ -n ${STAGE:-} ]]; then
  out=$1
  # The lab helpers k, on, log and wait_for.
  # shellcheck source=/dev/null
  source "$here/../../../hack/lab/lib.sh"
  kc() { k "$@"; }
  step() { log "$@"; }
  fail() {
    log "$@"
    exit 1
  }
  # The lab's wait_for evaluates a command line.
  await() { wait_for "$1" "$(printf '%q ' "${@:3}")" || fail "no $2 within $1 s"; }
  # The runner installed the chart and the relays before the driver.
  drv_up() { :; }
else
  DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-$(basename "$0" .sh)}
  # shellcheck source=test/e2e/g2/lib.sh
  source "$here/lib.sh"
  kc() { "${kubectl[@]}" "$@"; }
  await() { wait_for "$@"; }
  drv_up() { g2_up 2; }
fi

# reply NAME COMMAND... runs COMMAND and keeps in replies/NAME.txt what
# it printed: the object admitted, or the error.
reply() {
  mkdir -p "$out/replies"
  if ! "${@:2}" >"$out/replies/$1.txt" 2>"$out/replies/$1.err"; then
    mv "$out/replies/$1.err" "$out/replies/$1.txt"
  fi
}

# dry NAME AS sends the object on stdin as a server dry run of a create,
# as user AS unless it is empty, and keeps it in requests/NAME.json.
dry() {
  local as=()
  [[ -z $2 ]] || as=(--as "$2")
  mkdir -p "$out/requests"
  cat >"$out/requests/$1.json"
  reply "$1" kc create --dry-run=server -o json -f "$out/requests/$1.json" "${as[@]}"
}

# dry_patch NAME AS NS POD PATCH sends the JSON patch PATCH of Pod POD in
# NS as a server dry run, as dry does.
dry_patch() {
  local as=()
  [[ -z $2 ]] || as=(--as "$2")
  mkdir -p "$out/requests"
  echo "$5" >"$out/requests/$1.json"
  reply "$1" kc patch --dry-run=server -o json -n "$3" pod "$4" --type=json -p "$5" "${as[@]}"
}
