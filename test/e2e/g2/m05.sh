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

# Usage: GATEFAULT_VARIANT=planned|sigterm [GATEFAULT_ARM=0] test/e2e/g2/m05.sh OUT_DIR
#
# Case M05 of docs/cases/g2.md on the kind cluster of the path case, with
# gatefault.sh's R: relay-3 on the first worker, running the faults
# image, is the only candidate until relay-2 joins on the second worker.
# Each call is a pair of sipcase's scripted UAs, running the call's
# scripts in test/media/sipua/testdata. OUT_DIR/trigger.log gets the
# line "trigger N" when the driver saw the trigger of step N of the
# schedule and "action N" when it acted, each after the time in ns.

set -o errexit -o nounset -o pipefail

[[ ${GATEFAULT_VARIANT:-} == @(planned|sigterm) ]] || {
  echo "usage: GATEFAULT_VARIANT=planned|sigterm [GATEFAULT_ARM=0] m05.sh OUT_DIR" >&2
  exit 2
}
# shellcheck source=test/e2e/g2/gatefault.sh
source "$(dirname "${BASH_SOURCE[0]}")/gatefault.sh"
# Eight UAs: c3's are up beside those of c1, c2 and c5.
case_id=M05 judged=M05 g2_relays=1 drv_uas=8

# mark WHAT N writes the line "WHAT N" to OUT_DIR/trigger.log.
mark() { echo "$(date +%s%N) $1 $2" >>"$out/trigger.log"; }

# place CALL TRY CALLER CALLEE places try TRY of CALL from UA CALLER to
# UA CALLEE with sipcase in the background, in OUT_DIR/CALL-TRY, until the
# exit stops it. The invite step gets a Call-ID of its own that starts
# "m05CALL-", so that each try may land on another relay.
place() {
  local d=$out/$1-$2 side scripts=()
  mkdir -p "$d/scripts"
  for side in a b; do
    scripts+=("-$side" "")
    [[ -e $root/test/media/sipua/testdata/m05-$1-ua-$side.json ]] || continue
    jq --arg id "m05$1-$2-$(date +%s%N)" 'map(if .action == "invite" then .callid = $id else . end)' \
      "$root/test/media/sipua/testdata/m05-$1-ua-$side.json" >"$d/scripts/ua-$side.json"
    scripts[-1]=$d/scripts/ua-$side.json
  done
  bg "$out/bin/sipcase" kind -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -sipua "$out/bin/sipua" -out "$d" \
    "${scripts[@]}" -a-ua "$3" -b-ua "$4" -limit 10m >"$d.log" 2>&1
}

# A test that sources this file gets the functions and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

(cd "$root" && CGO_ENABLED=0 go build -trimpath -o "$out/bin/" ./test/e2e/g2/sipcase ./test/media/cmd/sipua)
drv_up
mkdir -p "$out/image"
kind_r
