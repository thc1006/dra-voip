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

# Usage: hack/demo/handover.sh OUT_DIR
#
# A block handed from relay-a in voip-ns1 to relay-b in voip-ns2, on the
# cluster that hack/demo/demo.sh makes, with its records, its
# CONTAINER_RUNTIME and DEMO_KEEP. DRAVOIP_DEMO_CLUSTER names the cluster,
# dravoip-g1-handover by default. relay-a holds the first worker's block;
# relay-b, which only that worker may run, waits Pending for it while the
# second worker's block is free. A call goes through relay-a with g0run,
# and each side must hear the other with no packet lost. Then relay-a is
# deleted; relay-b gets the block once dra-voip-node has moved it from
# Cooling to Available, and a second call goes through relay-b.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-handover}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"

# heard FILE: in run.json FILE, every RTP packet each side sent reached
# the other side through the relay.
heard() {
  jq -e '[.directions[].loss.endToEnd | .denominator > 0 and .lost == 0] | length == 2 and all' "$1" >/dev/null
}

up

step "the blocks"
blocks

step "relay-a"
add_relay "$ns" relay-a "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-a --timeout=300s || fail "relay-a is not Ready"
wait_for 60 RelayEpoch epoch
device=$(claim "$ns" relay-a | jq -er '.status.allocation.devices.results[0].device')
snapshot 2-relay-a "relay-a Ready with a RelayEpoch"

step "relay-b waits"
add_relay "$ns2" relay-b "$worker"
wait_for 60 "PodScheduled condition of relay-b that no node can allocate its claim" unschedulable "$ns2" relay-b
claim "$ns2" relay-b | jq -e '.status.allocation == null' >/dev/null || fail "relay-b's claim is allocated"
# relay-b waits for relay-a's block alone: the second worker's is free.
slice "$worker2" | jq -s -e 'all(.[].spec.devices[]; (.taints // []) == [])' >/dev/null || fail "the block of $worker2 is not free"
snapshot 3-pending "relay-a Ready, relay-b Pending"

step "the call through relay-a"
call "$ns" relay-a "$out/call-a"
heard "$out/call-a/run.json" || fail "packets of the call through relay-a were lost; see $out/call-a/run.json"

step "relay-a's end"
"${kubectl[@]}" logs -n "$ns" relay-a -c relay >"$out/relay-a.log"
"${kubectl[@]}" delete -n "$ns" pod/relay-a --wait=false
"${kubectl[@]}" wait -n "$ns" --for=delete pod/relay-a --timeout=60s
not_recreated "$ns" relay-a

step "relay-b takes the block"
"${kubectl[@]}" wait -n "$ns2" --for=condition=Ready pod/relay-b --timeout=120s || fail "relay-b is not Ready"
node=$("${kubectl[@]}" get -n "$ns2" pod relay-b -o jsonpath='{.spec.nodeName}')
claimb=$(claim "$ns2" relay-b)
got=$(jq -r '.status.allocation.devices.results[0].device' <<<"$claimb")
[[ $node == "$worker" && $got == "$device" ]] || fail "relay-b runs on $node with $got, not on $worker with $device"
snapshot 4-relay-b "relay-a gone, relay-b Ready on its block"

step "the call through relay-b"
call "$ns2" relay-b "$out/call-b"
heard "$out/call-b/run.json" || fail "packets of the call through relay-b were lost; see $out/call-b/run.json"
"${kubectl[@]}" logs -n "$ns2" relay-b -c relay >"$out/relay-b.log"

step "the summary"
node_logs
freed_first "$device" relay-b "$(jq -r .metadata.uid <<<"$claimb")"
step "done"
