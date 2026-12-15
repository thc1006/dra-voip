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

# Usage: test/e2e/g3/f04.sh OUT_DIR
#
# F04's cooling check on kind, on the cluster that hack/demo/demo.sh makes,
# with its CONTAINER_RUNTIME and DEMO_KEEP. DRAVOIP_DEMO_CLUSTER names the
# cluster, dravoip-g1-g3-f04 by default. A call goes through relay-1 on the
# first worker, and relay-1 is then deleted. Once the slice shows its block
# Cooling, the injector, in a container on the kind network, sends RTP for
# 2 s to the port of relay-1 that the caller's media went to. OUT_DIR gets
# what go run ./test/e2e/g3/cmd/judge F04 OUT_DIR reads: relay-1's claim,
# the block's media counter before and after the injection, the
# injector's output, the BlockQuarantines and the nodes' logs.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-f04}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"

# packets DEVICE prints the count of DEVICE's media counter on the first
# worker.
packets() {
  "$runtime" exec "$worker" nft list counter inet dravoip "media-$1" | sed -n 's/^[[:space:]]*packets \([0-9]*\) bytes.*/\1/p'
}

# state DEVICE prints the state that the first worker's slice gives
# DEVICE in its taint, or nothing for Available.
state() {
  slice "$worker" | jq -rs --arg d "$1" '.[].spec.devices[] | select(.name == $d) |
    (.taints // [])[] | select(.key == "dra.voip/state") | .value'
}

cooling() {
  [[ $(state "$1") == Cooling ]]
}

up 1
(cd "$root" && CGO_ENABLED=0 go build -o "$out/bin/injector" ./test/media/cmd/injector)
step "the blocks"
blocks

step "relay-1 and its call"
add_relay "$ns" relay-1 "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s || fail "relay-1 is not Ready"
wait_for 60 RelayEpoch epoch
claim "$ns" relay-1 >"$out/claim-1.json"
device=$(jq -er '.status.allocation.devices.results[0].device' "$out/claim-1.json")
call "$ns" relay-1 "$out/call"
port=$(jq -er 'first(.resolved.relayPorts[] | select(.ua == "ua-a" and .component == "rtp") | .port)' "$out/call/run.json")

step "relay-1's end"
"${kubectl[@]}" delete -n "$ns" pod/relay-1 --wait=false
wait_for 120 "$device Cooling in the slice" cooling "$device"

step "the injection"
packets "$device" >"$out/counter-before.txt"
"$runtime" run --rm --network "$name" -v "$out/bin/injector:/injector:ro" --entrypoint /injector "$pjsua" \
  foreign -to "$ip:$port" -duration 2s -unconnected >"$out/injector.txt"
packets "$device" >"$out/counter-after.txt"

step "the end of Cooling"
# What follows is judged, so a block that stays Cooling does not stop the run.
for _ in {1..45}; do
  cooling "$device" || break
  sleep 2
done
"${kubectl[@]}" get blockquarantines -o json >"$out/blockquarantines.json"
snapshot 2-after "relay-1 gone, the injection made"
node_logs
step "done"
