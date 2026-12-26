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

# Usage: D14_VARIANT=disk|memory-after-witness|memory-after-base-read|memory-after-cas KUBECONFIG=FILE LAB_STATE=DIR test/e2e/g3/d14lab.sh OUT_DIR 3<LAB_LOCK
#
# D14 on the lab, as test/e2e/g3/d14.sh runs it on kind, on the chart that
# hack/lab/g3.sh installed: while no block of worker-a is granted, labctl
# takes snapshot d14 of worker-a's disk. relay-1 then gets a block of
# worker-a and is Ready, and worker-a is reverted to d14, so that
# dra-voip-node boots on a state from before the grant. In the memory
# variants, with dra-voip-node's fault build and two blocks a worker,
# relay-1's Prepare pauses at the variant's point (prepare/after-witness,
# after-base-read or after-cas), the snapshot keeps worker-a's memory,
# and relay-2 is Ready on worker-a too before the revert; the paused
# Prepare goes on after the snapshot and again after the revert. Before
# the second time, worker-a's TCP connections to port 443, which came back
# with its memory, are closed, so that dra-voip-node opens a new one.
# controller-node.txt lists the nodes of voip-controller's Pods just
# before the snapshot. The run then waits D14_SETTLE seconds, 20 by
# default, for the slices, and deletes the snapshot. OUT_DIR gets what go
# run ./test/e2e/g3/cmd/judge D14 OUT_DIR reads.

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
memory-after-witness | memory-after-base-read | memory-after-cas) point=prepare/${variant#memory-} ;;
*) echo "d14lab.sh: D14_VARIANT is $variant, not disk, memory-after-witness, memory-after-base-read or memory-after-cas" >&2 && exit 2 ;;
esac
ns=voip-ns1 release=/var/lib/dra-voip/d14-release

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
# g3.sh's table inet dravoip, whose counters Prepare reads, is gone after a boot.
nft_table() { on "$a" 'sudo nft -f -' <"$out/nft-worker-a.batch"; }
# relay NAME lists relay NAME on worker-a and waits for its Pod.
relay() {
  local r=$1
  jq -n --arg ns "$ns" --arg r "$r" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: $r, namespace: $ns},
    spec: {nodeNames: ["worker-a"]}}' >"$out/$r.json"
  k create -f "$out/$r.json"
  wait_for 60 'k get -n "$ns" pod "$r"'
}
hits() { on "$a" 'sudo cat /var/lib/dra-voip/fault-hits.log 2>/dev/null || true'; }
tainted() {
  k get resourceslices -o json | jq -e --arg d "$1" 'any(.items[] | select(.spec.nodeName == "worker-a") | .spec.devices[]?;
    .name == $d and (.taints // []) != [])'
}
watcher=() snapshot=
armed=
# shellcheck disable=SC2329 # the trap calls it
finish() {
  if ((${#watcher[@]})); then kill "${watcher[@]}" 2>/dev/null || true; fi
  # Without the release file a paused Prepare never goes on.
  if [[ -n $armed ]]; then on "$a" "sudo touch $release; sudo rm -f /var/lib/dra-voip/faults.json /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/fault-hits.log" || true; fi
  if [[ -n $snapshot ]]; then worker worker-snapshot-delete >"$out/snapshot-delete.json" || true; fi
}
trap finish EXIT

echo "$variant" >"$out/variant"
log "the snapshot"
if [[ $variant != disk ]]; then
  # Files left from before could log a hit, or end the pause and its wait.
  on "$a" "sudo rm -f /var/lib/dra-voip/faults.json /var/lib/dra-voip/faults.json.tmp $release /var/lib/dra-voip/fault-hits.log"
  jq -n --arg p "$point" --arg f "$release" '[{point: $p, action: "pause", count: 1, file: $f}]' >"$out/faults.json"
  armed=1
  # dra-voip-node may read it at any time.
  on "$a" 'sudo tee /var/lib/dra-voip/faults.json.tmp >/dev/null && sudo mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json' <"$out/faults.json"
  relay relay-1
  wait_for 120 'hits | grep -qx "$point pause"'
  claim "$ns" relay-1 >"$out/relay-1-claim.json"
  node_log worker-a --all-containers >"$out/node-before-snapshot.log"
fi
eo >"$out/eo-copy.json"
k get relayepochs -o json >"$out/relayepochs-copy.json"
# The judge voids a run whose voip-controller ran on worker-a.
k get pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller \
  -o 'jsonpath={range .items[*]}{.spec.nodeName}{"\n"}{end}' >"$out/controller-node.txt"
# A memory revert takes the guest clock back to the snapshot.
b=$(boot) since=$(date +%s)
snapshot=1
if [[ $variant == disk ]]; then
  worker worker-snapshot >"$out/snapshot.json"
  wait_for 300 'back "$b"'
  nft_table
  relay relay-1
else
  worker worker-snapshot -memory >"$out/snapshot.json"
  on "$a" "sudo touch $release"
fi

log "relay-1"
k wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s
wait_for 60 'k get relayepochs -o json | jq -e ".items | length > 0"'
# A new taint takes up to 10 s to reach the slice; the watch is to start after it.
wait_for 30 'tainted "$(claim "$ns" relay-1 | jq -er ".status.allocation.devices.results[0].device")"'
if [[ $variant != disk ]]; then
  relay relay-2
  k wait -n "$ns" --for=condition=Ready pod/relay-2 --timeout=300s
  k get -n "$ns" pod relay-2 -o json >"$out/relay-2.json"
fi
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
if [[ $variant == disk ]]; then
  wait_for 300 'back "$b"'
  nft_table
  touch "$out/node-back"
else
  # The reverted disk has no release file.
  on "$a" "sudo ss -HKtnp dport = :443 && sudo touch $release" >"$out/connections-closed.txt"
  hits >"$out/fault-hits.log"
  on "$a" 'chronyc tracking' >"$out/chrony-after-revert.txt" || true
fi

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
if [[ $variant != disk ]]; then
  on "$a" "sudo journalctl -u kubelet --no-pager --since @$since" >"$out/kubelet-worker-a.log" || true
  # A later run's Prepare is to pause again, and its wait to see its own hit.
  on "$a" "sudo rm -f /var/lib/dra-voip/faults.json /var/lib/dra-voip/faults.json.tmp $release /var/lib/dra-voip/fault-hits.log"
  armed=
fi
log "done"
