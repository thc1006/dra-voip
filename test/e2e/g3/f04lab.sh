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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/f04lab.sh OUT_DIR 3<LAB_LOCK
#
# F04's cooling variant on the lab, as test/e2e/g3/f04.sh runs it on kind,
# on the G2 path that hack/lab/g3.sh installed with one block on each
# worker. relay-1 on worker-a carries the oracle call of lab m01, with
# the lab lock its caller holds on fd 3, and is then deleted. Once the
# slice shows its block Cooling, the stage's injector sends RTP for 2 s
# from the injection point to the port of relay-1 that ua-a's media went
# to. OUT_DIR gets what go run ./test/e2e/g3/cmd/judge F04 OUT_DIR reads.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=test/e2e/g3/f04lib.sh
. "$root/test/e2e/g3/f04lib.sh"
kubectl=(k) worker=worker-a

fail() {
  log "$*"
  exit 1
}
# packets DEVICE prints the count of DEVICE's media counter on worker-a.
packets() {
  on "$a" "sudo nft list counter inet dravoip media-$1" | sed -n 's/^[[:space:]]*packets \([0-9]*\) bytes.*/\1/p'
}

[[ -x $stage/bin/injector ]] || fail "no injector in the stage"
log "relay-1 and its call"
g2_relay voip-ns1 relay-1 worker-a || fail "relay-1 is not a Ready candidate"
claim voip-ns1 relay-1 >"$out/claim-1.json"
device=$(jq -er '.status.allocation.devices.results[0].device' "$out/claim-1.json")
g2_call call 20s
(($(<"$out/call.exit") == 0)) || fail "the call through relay-1 ended with status $(<"$out/call.exit")"
port=$(jq -er 'first(.resolved.relayPorts[] | select(.ua == "ua-a" and .component == "rtp") | .port)' "$out/call/run.json")

log "relay-1's end"
k delete -n voip-ns1 pod/relay-1 --wait=false
wait_for 120 'cooling "$device"' || fail "$device is not Cooling in the slice"

log "the injection"
packets "$device" >"$out/counter-before.txt"
# shellcheck disable=SC2024 # the output is the run's, only the namespace needs root
sudo -n ip netns exec dravoip-lab-injector "$stage/bin/injector" foreign -to "$media_a:$port" -duration 2s -unconnected >"$out/injector.txt"
packets "$device" >"$out/counter-after.txt"

log "the end of Cooling"
# What follows is judged, so a block that stays Cooling does not stop the run.
wait_for 90 'left_cooling "$device"' || true
k get blockquarantines -o json >"$out/blockquarantines.json"
mkdir -p "$out/summary"
read_record node_log worker-a --all-containers >"$out/summary/node-worker-a.log"
log "done"
