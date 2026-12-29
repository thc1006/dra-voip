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

# Usage: test/e2e/g3/d14.sh OUT_DIR
#
# D14's before-grant check on kind, on the cluster that hack/demo/demo.sh
# makes, with its CONTAINER_RUNTIME and DEMO_KEEP. DRAVOIP_DEMO_CLUSTER
# names the cluster, dravoip-g1-g3-d14 by default. While dra-voip-node is
# off the first worker and no block is granted, its state.db is copied.
# relay-1 then gets the worker's block and is Ready. dra-voip-node leaves
# again, the copy replaces state.db, and it comes back. OUT_DIR gets what
# go run ./test/e2e/g3/cmd/judge D14 OUT_DIR reads: the variant, the worker's
# EndpointOwnership at the copy, after the grant and at the end, the
# RelayEpochs at the copy, the BlockQuarantines before the return and at
# the end, a watch of the worker's slices from before the return, relay-1
# and the log of the node's new dra-voip-node. What nodes_watch records of
# the worker, and dra-voip-node's Pods there once the wait for the return
# ends, show whether the worker could have kept it from coming back.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-d14}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
source "$root/test/e2e/g3/watchlib.sh"

# eo prints the EndpointOwnership of the first worker.
eo() {
  "${kubectl[@]}" get endpointownerships -o json |
    jq -e --arg n "$worker" 'first(.items[] | select(.spec.owners[-1].nodeName == $n))'
}

node_pods() {
  "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    --field-selector "spec.nodeName=$worker" -o json
}

# away moves dra-voip-node off the first worker and waits for its Pod to go.
away() {
  "${kubectl[@]}" patch -n dra-voip-system daemonset dra-voip-node --type merge -p "$(jq -cn --arg n "$worker" '{spec: {template:
    {spec: {affinity: {nodeAffinity: {requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions:
    [{key: "kubernetes.io/hostname", operator: "NotIn", values: [$n]}]}]}}}}}}}')"
  wait_for 120 "dra-voip-node off $worker" gone
}

gone() {
  node_pods | jq -e '.items == []' >/dev/null
}

back() {
  "${kubectl[@]}" patch -n dra-voip-system daemonset dra-voip-node --type merge -p '{"spec":{"template":{"spec":{"affinity":null}}}}'
}

# tainted DEVICE: the first worker's slice publishes DEVICE with a taint.
tainted() {
  slice "$worker" | jq -s -e --arg d "$1" 'any(.[].spec.devices[]?; .name == $d and (.taints // []) != [])' >/dev/null
}

# started: a container of dra-voip-node on the first worker has run.
started() {
  node_pods | jq -e 'any(.items[].status.containerStatuses[]?; .state.running or .state.terminated or .restartCount > 0)' >/dev/null
}

up 1
echo before-grant >"$out/variant"
step "the blocks"
blocks

step "the copy of state.db"
away
eo >"$out/eo-copy.json"
"${kubectl[@]}" get relayepochs -o json >"$out/relayepochs-copy.json"
"$runtime" exec "$worker" cp -p /var/lib/dra-voip/state.db /root/state.db.d14
back
wait_for 180 "dra-voip-node back on $worker" started
wait_for 120 "ResourceSlice of $worker" slice "$worker"

step "relay-1"
add_relay "$ns" relay-1 "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s || fail "relay-1 is not Ready"
wait_for 60 RelayEpoch epoch
device=$(claim "$ns" relay-1 | jq -er '.status.allocation.devices.results[0].device')
# A new taint takes up to 10 s to reach the slice; the watch is to start
# after it.
wait_for 30 "the taint of $device" tainted "$device"
eo >"$out/eo-granted.json"
snapshot 2-relay "relay-1 Ready with a RelayEpoch"

step "the old state.db"
"${kubectl[@]}" get resourceslices --field-selector "spec.nodeName=$worker" --watch --output-watch-events -o json \
  >"$out/slices-watch.json" &
watcher=("$!")
wait_for 30 "watch of the slices" test -s "$out/slices-watch.json"
nodes_watch "$(node_pods | jq -r '.items[0].spec.containers[0].image')" "$worker"
away
"${kubectl[@]}" get blockquarantines -o json >"$out/blockquarantines-before.json"
"$runtime" exec "$worker" cp -p /root/state.db.d14 /var/lib/dra-voip/state.db
back
# A run whose dra-voip-node did not come back goes on, for the judge.
if (wait_for 180 "dra-voip-node back on $worker" started); then touch "$out/node-back"; fi
node_pods >"$out/node-pods.json"
nodes_unwatch

# What follows is judged, so a wait that ends without it does not stop the run.
blocks=$(jq '.spec.blocks | length' "$out/eo-granted.json")
for _ in {1..60}; do
  "${kubectl[@]}" get blockquarantines -o json >"$out/blockquarantines-after.json"
  (($(jq '.items | length' "$out/blockquarantines-after.json") >= blocks)) && break
  sleep 2
done
for _ in {1..10}; do
  "${kubectl[@]}" get -n "$ns" pod relay-1 -o json >"$out/relay-1-after.json"
  jq -e '.status.phase == "Failed"' "$out/relay-1-after.json" >/dev/null && break
  sleep 2
done
# Two more slice updates of 10 s each may follow the quarantine.
sleep 20
if kill -0 "${watcher[0]}" 2>/dev/null &&
  watch_current "$out/slices-watch.json" "${kubectl[@]}" get resourceslices --field-selector "spec.nodeName=$worker" -o json --request-timeout=10s; then touch "$out/watch-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
"${kubectl[@]}" get blockquarantines -o json >"$out/blockquarantines-after.json"
eo >"$out/eo-after.json"
# A container that was never made has no log. The judge takes the part as a
# log that was not read to its end.
part=$out/node-after.log.part
if "${kubectl[@]}" logs -n dra-voip-system "$(node_pods | jq -r '.items[0].metadata.name')" --all-containers >"$part" ||
  [[ ! -e $out/node-back && ! -s $part ]]; then
  mv "$part" "$out/node-after.log"
else
  [[ ! -e $out/node-back ]]
  step "node-after.log.part is not the whole log of dra-voip-node"
fi
snapshot 3-back "the old state.db back"
# dra-voip-node that did not come back may have no log.
if [[ -e $out/node-back ]]; then node_logs; else node_logs || true; fi
step "done"
