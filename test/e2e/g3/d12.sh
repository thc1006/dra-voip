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

# Usage: test/e2e/g3/d12.sh OUT_DIR
#
# D12's revoked check on kind, on the cluster that hack/demo/demo.sh
# makes, with its CONTAINER_RUNTIME and DEMO_KEEP. DRAVOIP_DEMO_CLUSTER
# names the cluster, dravoip-g1-g3-d12 by default. With the second worker
# cordoned and kubelet on the first frozen, relay-x is listed with no
# affinity, is bound to the first worker with its claim allocated, and
# its claim's UID is unprepared through dra-voip-node's plugin socket.
# Then kubelet is thawed and the second worker uncordoned, and the run
# watches relay-x's namespace for D12_WINDOW seconds, 240 by default,
# which OUT_DIR/window records. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge D12 OUT_DIR reads: relay-x and its claim once
# bound, the watch of the namespace's Pods and the log of dra-voip-node
# on the first worker, and for the record its Events, claims and
# RelayEpochs at the end.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-d12}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"
window=${D12_WINDOW:-240}

# bound: relay-x is on a node and its claim is allocated.
bound() {
  "${kubectl[@]}" get -n "$ns" pod relay-x -o json | jq -e '.spec.nodeName != null' &&
    claim "$ns" relay-x | jq -e '.status.allocation != null'
}

kubelet_signal() {
  "$runtime" exec "$worker" systemctl kill --signal "$1" kubelet
}

# freeze cordons the second worker and stops kubelet on the first; thaw
# undoes both.
freeze() {
  frozen=1
  "${kubectl[@]}" cordon "$worker2"
  kubelet_signal STOP
}

thaw() {
  kubelet_signal CONT
  "${kubectl[@]}" uncordon "$worker2"
  frozen=
}

# last_look thaws a run stopped while frozen, for a cluster DEMO_KEEP keeps.
# shellcheck disable=SC2329 # demo.sh's exit trap calls it
last_look() {
  if [[ -n ${frozen:-} ]]; then thaw; fi
}

# A script that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

up 1
step "the blocks"
blocks
bin=$out/bin
(cd "$root" && CGO_ENABLED=0 go build -o "$bin/prepare" ./hack/demo/prepare)
"$runtime" cp "$bin/prepare" "$worker:/usr/local/bin/dravoip-prepare"

step "relay-x bound, its claim revoked"
freeze
add_relay "$ns" relay-x ""
wait_for 30 "relay-x bound with its claim allocated" bound
"${kubectl[@]}" get -n "$ns" pod relay-x -o json >"$out/pod-before.json"
claim "$ns" relay-x >"$out/claim-before.json"
"$runtime" exec "$worker" timeout 60 dravoip-prepare -unprepare -namespace "$ns" \
  -name "$(jq -r .metadata.name "$out/claim-before.json")" -uid "$(jq -r .metadata.uid "$out/claim-before.json")" >"$out/unprepare.json"
"${kubectl[@]}" get pods -n "$ns" --watch --output-watch-events -o json >"$out/pods-watch.json" &
watcher=("$!")
wait_for 30 "watch of the Pods" test -s "$out/pods-watch.json"
thaw

step "the window"
echo "$window" >"$out/window"
sleep "$window"
if kill -0 "${watcher[0]}" 2>/dev/null; then touch "$out/watch-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
"${kubectl[@]}" get -n "$ns" events -o json >"$out/events-after.json"
"${kubectl[@]}" get -n "$ns" resourceclaims -o json >"$out/claims-after.json"
"${kubectl[@]}" get relayepochs -o json >"$out/relayepochs-after.json"
"${kubectl[@]}" logs -n dra-voip-system --all-containers "$("${kubectl[@]}" get pods -n dra-voip-system \
  -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$worker" -o name)" >"$out/node-after.log"
snapshot 2-window "the window after relay-x's refusal"
node_logs
step "done"
