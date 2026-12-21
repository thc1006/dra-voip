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

# Usage: D14_VARIANT=disk KUBECONFIG=FILE LAB_STATE=DIR test/e2e/g3/d14lab.sh OUT_DIR 3<LAB_LOCK
#
# D14 on the lab, as test/e2e/g3/d14.sh runs it on kind, on the chart that
# hack/lab/g3.sh installed: while no block of worker-a is granted, labctl
# takes snapshot d14 of worker-a's disk. relay-1 then gets a block of
# worker-a and is Ready, and worker-a is reverted to d14, so that
# dra-voip-node boots on a state from before the grant. The run then waits
# D14_SETTLE seconds, 20 by default, for the slices, and deletes the
# snapshot. OUT_DIR gets what go run ./test/e2e/g3/cmd/judge D14 OUT_DIR
# reads.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1")
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
variant=${D14_VARIANT:-} settle=${D14_SETTLE:-20}
case $variant in
disk) ;;
*) echo "d14lab.sh: D14_VARIANT is $variant, not disk" >&2 && exit 2 ;;
esac
ns=voip-ns1

# worker STEP runs labctl's STEP on snapshot d14 of worker-a under the lab lock.
worker() { "$state/bin/current/labctl" "$1" -state "$state" -vm worker-a -name d14 -lock-fd 3 "${@:2}"; }
eo() { k get endpointownerships -o json | jq -e 'first(.items[] | select(.spec.owners[-1].nodeName == "worker-a"))'; }
boot() { k get node worker-a -o 'jsonpath={.status.nodeInfo.bootID}'; }
# back BOOT: worker-a booted again, and dra-voip-node registered on the new boot.
back() {
  local b
  b=$(boot)
  [[ -n $b && $b != "$1" ]] && registered worker-a "$b" ""
}
tainted() {
  k get resourceslices -o json | jq -e --arg d "$1" 'any(.items[] | select(.spec.nodeName == "worker-a") | .spec.devices[]?;
    .name == $d and (.taints // []) != [])'
}
watcher=() snapshot=
# shellcheck disable=SC2329 # the trap calls it
finish() {
  if ((${#watcher[@]})); then kill "${watcher[@]}" 2>/dev/null || true; fi
  if [[ -n $snapshot ]]; then worker worker-snapshot-delete >"$out/snapshot-delete.json" || true; fi
}
trap finish EXIT

echo "$variant" >"$out/variant"
log "the snapshot"
eo >"$out/eo-copy.json"
k get relayepochs -o json >"$out/relayepochs-copy.json"
b=$(boot)
snapshot=1
worker worker-snapshot >"$out/snapshot.json"
wait_for 300 'back "$b"'

log "relay-1"
jq -n --arg ns "$ns" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: "relay-1", namespace: $ns},
  spec: {nodeNames: ["worker-a"]}}' >"$out/relay-1.json"
k create -f "$out/relay-1.json"
wait_for 60 'k get -n "$ns" pod relay-1'
k wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s
wait_for 60 'k get relayepochs -o json | jq -e ".items | length > 0"'
# A new taint takes up to 10 s to reach the slice; the watch is to start after it.
wait_for 30 'tainted "$(claim "$ns" relay-1 | jq -er ".status.allocation.devices.results[0].device")"'
eo >"$out/eo-granted.json"

log "the revert"
# Not k: $! must be kubectl's own PID.
kubectl --kubeconfig "$kc" get resourceslices --field-selector spec.nodeName=worker-a --watch --output-watch-events -o json \
  >"$out/slices-watch.json" &
watcher=("$!")
wait_for 30 '[[ -s $out/slices-watch.json ]]'
k get blockquarantines -o json >"$out/blockquarantines-before.json"
b=$(boot)
worker worker-revert >"$out/revert.json"
wait_for 300 'back "$b"'
touch "$out/node-back"

# What follows is judged, so a wait that ends without it does not stop the run.
want=$(($(jq '.spec.blocks | length' "$out/eo-granted.json") + $(jq '.items | length' "$out/blockquarantines-before.json")))
for _ in {1..60}; do
  k get blockquarantines -o json >"$out/blockquarantines-after.json"
  (($(jq '.items | length' "$out/blockquarantines-after.json") >= want)) && break
  sleep 2
done
on "$a" "sudo crictl ps -q --label io.kubernetes.pod.namespace=$ns --label io.kubernetes.pod.name=relay-1" >"$out/relay-1-crictl.txt"
# Two more slice updates of 10 s each may follow the quarantine.
sleep "$settle"
if kill -0 "${watcher[0]}" 2>/dev/null; then touch "$out/watch-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
k get -n "$ns" pod relay-1 -o json >"$out/relay-1-after.json"
k get blockquarantines -o json >"$out/blockquarantines-after.json"
eo >"$out/eo-after.json"
node_log worker-a --all-containers >"$out/node-after.log"
log "done"
