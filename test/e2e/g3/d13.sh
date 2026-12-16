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

# Usage: test/e2e/g3/d13.sh OUT_DIR
#
# D13's new-machine check on kind, on the cluster that hack/demo/demo.sh
# makes, with its CONTAINER_RUNTIME and DEMO_KEEP. DRAVOIP_DEMO_CLUSTER
# names the cluster, dravoip-g1-g3-d13 by default. The first worker's
# record names another machine, so that its dra-voip-node is a new
# machine under the node name of an old one. The run waits until
# dra-voip-node has stopped twice more after the record. OUT_DIR gets
# what go run ./test/e2e/g3/cmd/judge D13 OUT_DIR reads: the worker's
# Node, its record as the manifest has it and at the end, its
# dra-voip-node Pod before the record and at the end with the log of its
# last run, and a watch of its slices from before the record.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-d13}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"

eo() {
  "${kubectl[@]}" get endpointownerships -o json |
    jq -e --arg n "$worker" 'first(.items[] | select(.spec.owners[-1].nodeName == $n))'
}

node_pod() {
  "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    --field-selector "spec.nodeName=$worker" -o json | jq -e '.items[0]'
}

# stopped N: the containers of dra-voip-node on the first worker have
# restarted N times.
stopped() {
  node_pod | jq -e --argjson n "$1" '[.status.containerStatuses[]?.restartCount] | add >= $n' >/dev/null
}

up 1
step "the record of another machine"
"${kubectl[@]}" get node "$worker" -o json >"$out/node.json"
old=$(cat /proc/sys/kernel/random/uuid)
sed -i "s/${uuids[0]}/$old/" "$out/manifests.yaml"
grep -q "$old" "$out/manifests.yaml" || fail "the first worker's machine UUID is not in the manifests"
wait_for 120 "ResourceSlice of $worker" slice "$worker"
"${kubectl[@]}" get resourceslices --field-selector "spec.nodeName=$worker" --watch --output-watch-events -o json \
  >"$out/slices-watch.json" &
watcher=("$!")
wait_for 30 "watch of the slices" test -s "$out/slices-watch.json"
"${kubectl[@]}" create --dry-run=client -o json -f "$out/manifests.yaml" |
  jq -e --arg n "$worker" 'first((.items // [.])[] | select(.kind == "EndpointOwnership" and .spec.owners[-1].nodeName == $n))' \
    >"$out/eo-applied.json"
node_pod >"$out/node-pod-before.json"
before=$(jq '[.status.containerStatuses[]?.restartCount] | add // 0' "$out/node-pod-before.json")
"${kubectl[@]}" apply -f "$out/manifests.yaml"
wait_for 120 "ResourceSlice of $worker2" slice "$worker2"

# What follows is judged, so a wait that ends without it does not stop the run.
for _ in {1..90}; do
  stopped $((before + 2)) && break
  sleep 2
done
if kill -0 "${watcher[0]}" 2>/dev/null; then touch "$out/watch-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
eo >"$out/eo-after.json"
node_pod >"$out/node-pod.json"
"${kubectl[@]}" logs -n dra-voip-system "$(jq -r .metadata.name "$out/node-pod.json")" --all-containers --previous \
  >"$out/node-previous.log" || true
snapshot 2-refused "the record of another machine refused"
node_logs
step "done"
