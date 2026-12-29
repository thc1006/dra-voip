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

# Usage: test/e2e/g2/forcestop.sh OUT_DIR
#
# The kind case force-stop-no-executor of docs/cases/g2.md, on a cluster of
# its own: control.sh's cases take every block of theirs again, and the
# block that this one quarantines would fail the case that drained it
# before. DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-forcestop
# by default. go run ./test/e2e/g2/cmd/path judge -forced OUT_DIR reads
# OUT_DIR, which is laid out as control.sh's.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-forcestop}
# shellcheck source=test/e2e/g2/control.sh
source "$(dirname "${BASH_SOURCE[0]}")/control.sh"

# executor SIGNAL sends the executor's process SIGNAL.
executor() {
  # shellcheck disable=SC2016 # the node's shell expands it
  "$runtime" exec "$name-control-plane" sh -c \
    'kill -s "$1" "$(crictl inspect -o go-template --template "{{.info.pid}}" "$(crictl ps -q --name "^executor$")")"' _ "$1"
}

g2_up 4
(cd "$root" && CGO_ENABLED=0 go build -o "$bin/g2-path" ./test/e2e/g2/cmd/path && go build -o "$bin/dra-voip-plan" ./cmd/dra-voip-plan)
# shellcheck disable=SC2034 # control.sh reads it
live=("${relays[@]}")
"${kubectl[@]}" get relayepochs --watch --output-watch-events -o json >"$out/relayepochs-watch.json" &
watcher=("$!")

step "force-stop-no-executor"
d=$out/force-stop-no-executor
call_up force-stop-no-executor 60
executor STOP
date +%s%N >"$d/executor-stopped.txt"
plan drain -relay "$n/$p"
# Without force the drain waits for the executor.
sleep 10
relay_epoch "$uid" >"$d/relayepoch-waiting.json"
plan force-stop -relay "$n/$p"
wait_for 60 "end of $p's relay container" stopped force-stop-no-executor
"${kubectl[@]}" get setauthorities -o json >"$d/sets-stopped.json"
executor CONT
end_of force-stop-no-executor
call_end force-stop-no-executor
wait_for 60 "read-back of every set from Kamailio" acked

kill "${watcher[@]}" 2>/dev/null || true
watcher=()

step "the verdict"
evidence
"$bin/g2-path" judge -forced "$out" | tee "$out/verdict.txt"
step "done"
