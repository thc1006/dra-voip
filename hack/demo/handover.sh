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
# second worker's block is free. A call of 60 s goes through relay-a with
# g0run. Once both sides' media reach relay-a, dra-voip-node's Pod on the
# worker is deleted, and the DaemonSet's next Pod is Ready on the same boot
# before the call ends. Each side must hear the other with no packet lost,
# and relay-a must keep its RelayEpoch, the processes of voip-relay and
# RTPengine, its gate socket and the state its block is published with.
# Then relay-a is deleted; relay-b gets the block once dra-voip-node has
# moved it from Cooling to Available, and a second call goes through
# relay-b. OUT_DIR/timeline.tsv, from hack/demo/timeline.sh, has the
# time of each step and the clock it was read from.
#
# D08_VARIANT, node-pod-deleted by default, is what happens to dra-voip-node
# instead of its Pod's deletion: node-sigkill kills its process,
# node-upgraded upgrades the chart to the same build in another image during
# a call of 180 s, node-rolled-back upgrades it so, rolls it back and
# upgrades it again during one of 300 s, and kubelet-restarted and containerd-restarted restart
# that service of the worker, which leaves dra-voip-node's process alone, so
# they write no timeline.tsv; nor does node-sigkill, as a killed process logs
# no stop.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-handover}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
source "$root/test/e2e/g3/watchlib.sh"
# shellcheck source=hack/lab/relayident.sh
source "$root/hack/lab/relayident.sh"

variant=${D08_VARIANT:-node-pod-deleted} length=60s
case $variant in
  node-pod-deleted | node-sigkill | kubelet-restarted | containerd-restarted) ;;
  node-upgraded) length=180s ;;
  node-rolled-back) length=300s ;;
  *)
    echo "$0: D08_VARIANT=$variant is no variant of D08" >&2
    exit 2
    ;;
esac

# node_pod prints the dra-voip-node Pods of the first worker.
node_pod() {
  "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    --field-selector "spec.nodeName=$worker" -o jsonpath='{.items[*].metadata.name}'
}

# identity NS POD prints what relay POD on the first worker keeps while it
# runs: its RelayEpoch, the state its block is published with, and what
# relay_ident prints of it.
identity() {
  local c id
  c=$(claim "$1" "$2")
  "${kubectl[@]}" get relayepochs -o json | jq -r --arg c "$(jq -r .metadata.uid <<<"$c")" \
    '.items[] | select(.spec.claimUID == $c) | "epoch \(.metadata.name) \(.spec.epoch)"'
  slice "$worker" | jq -r --arg d "$(jq -r '.status.allocation.devices.results[0].device' <<<"$c")" \
    '.spec.devices[] | select(.name == $d) | "taints \([.taints[]? | "\(.key)=\(.value)"] | join(","))"'
  id=$("${kubectl[@]}" get -n "$1" pod "$2" -o jsonpath='{.status.containerStatuses[?(@.name=="relay")].containerID}')
  # shellcheck disable=SC2016 # expanded in the worker
  "$runtime" exec "$worker" bash -c "$(declare -f relay_ident)"$'\n''relay_ident "$1"' _ "${id#containerd://}"
}

# confirmed: RTPengine in relay-a has confirmed the media addresses of
# both sides, RTP and RTCP.
confirmed() {
  (($("${kubectl[@]}" logs -n "$ns" relay-a -c relay | grep -c 'Confirmed peer address') >= 4))
}

# upgrades: helm changes dra-voip-node's image in the variant.
upgrades() { [[ $variant == node-upgraded || $variant == node-rolled-back ]]; }

# helm_node ARG... runs helm ARG... on the release and adds its exit code
# to helm-rc.txt, which the judge reads.
helm_node() {
  local rc=0
  "$helm" "$@" --kubeconfig "$out/cluster/kubeconfig" --namespace dra-voip-system --wait --timeout 150s >>"$out/helm.log" 2>&1 || rc=$?
  echo "$rc" >>"$out/helm-rc.txt"
}

# upgrade_node upgrades the chart to the image of node-image.
upgrade_node() {
  helm_node upgrade dra-voip "$root/deployments/helm/dra-voip" --reuse-values --set "images.node=$(<"$out/node-image")"
}

# replaces: the variant ends dra-voip-node's process.
replaces() { [[ $variant != *-restarted ]]; }

# nodes_of WHEN writes dra-voip-node's Pods on the first worker.
nodes_of() {
  keep "$out/node-$1.json" "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    --field-selector "spec.nodeName=$worker" -o json
}

# unit WHEN writes the InvocationID of the variant's service, which a
# restart changes.
unit() {
  keep "$out/unit-$1.txt" "$runtime" exec "$worker" systemctl show -P InvocationID "${variant%-restarted}"
}

# restarted OLD: dra-voip-node's container in Pod OLD has restarted.
restarted() {
  "${kubectl[@]}" get -n dra-voip-system pod "$1" -o json | jq -e '.status.containerStatuses[0].restartCount > 0'
}

# act OLD does what the variant does to dra-voip-node, whose Pod is OLD,
# and waits up to 120 s until it shows.
act() {
  case $variant in
    node-pod-deleted)
      "${kubectl[@]}" delete -n dra-voip-system pod "$1" --wait=false
      wait_for 120 "a dra-voip-node Pod on $worker after $1" new_node_pod "$1"
      ;;
    node-sigkill)
      "$runtime" exec "$worker" pkill -KILL -x dra-voip-node
      wait_for 120 "restart of dra-voip-node in $1" restarted "$1"
      ;;
    node-upgraded) upgrade_node ;;
    node-rolled-back)
      upgrade_node
      nodes_of step-1
      helm_node rollback dra-voip
      nodes_of step-2
      upgrade_node
      ;;
    *)
      unit before
      "$runtime" exec "$worker" systemctl restart "${variant%-restarted}"
      unit after
      # The Pods' status is from before the restart until kubelet writes it again.
      sleep 15
      ;;
  esac
}

# restart OLD runs during the call through relay-a: once both sides'
# media reach it, it does the variant's act on dra-voip-node, whose Pod on
# the first worker is OLD, waits up to 120 s for its Pod there to be Ready,
# and reads relay-a's identity and the cluster before and after. The Pod's
# status after the wait goes to node-pod-after.json: the wait also fails
# when it cannot be made.
restart() {
  local next
  wait_for 120 "media of both sides at relay-a" confirmed
  identity "$ns" relay-a >"$out/identity-before.txt"
  mark identity-before
  nodes_of before
  cluster_state before
  if replaces; then wait_for 10 "log of $1" test -s "$out/summary/node-$worker-old.log"; fi
  mark node-delete
  act "$1"
  next=$(node_pod)
  mark node-wait
  if "${kubectl[@]}" wait -n dra-voip-system --for=condition=Ready "pod/$next" --timeout=120s; then mark node-ready; else mark node-not-ready; fi
  "${kubectl[@]}" get -n dra-voip-system pod "$next" -o json >"$out/node-pod-after.json" || true
  nodes_of after
  identity "$ns" relay-a >"$out/identity-after.txt"
  mark identity-after
  cluster_state after
  keep "$out/node-after.log" "${kubectl[@]}" logs -n dra-voip-system "$next"
}

# new_node_pod OLD: the first worker's only dra-voip-node Pod is not OLD.
new_node_pod() {
  local p
  p=$(node_pod)
  [[ -n $p && $p != "$1" && $p != *" "* ]]
}

# heard FILE: in run.json FILE, every RTP packet each side sent reached
# the other side through the relay.
heard() {
  jq -e '[.directions[].loss.endToEnd | .denominator > 0 and .lost == 0] | length == 2 and all' "$1" >/dev/null
}

# placed NS POD reads POD's claim and node until both are set, for at
# most 180 s, and writes each read to OUT_DIR/POD-reads.tsv: what was
# read, when the request was sent and when the reply came, by the host's
# CLOCK_REALTIME, and the device or node it gave.
placed() {
  local end=$((SECONDS + 180)) name t dev node
  name=$("${kubectl[@]}" get -n "$1" pod "$2" -o jsonpath='{.status.resourceClaimStatuses[0].resourceClaimName}')
  while ((SECONDS < end)); do
    t=$(date +%s.%N)
    dev=$("${kubectl[@]}" get -n "$1" resourceclaim "$name" -o jsonpath='{.status.allocation.devices.results[0].device}')
    printf 'claim\t%s\t%s\t%s\n' "$t" "$(date +%s.%N)" "${dev:--}" >>"$out/$2-reads.tsv"
    t=$(date +%s.%N)
    node=$("${kubectl[@]}" get -n "$1" pod "$2" -o jsonpath='{.spec.nodeName}')
    printf 'pod\t%s\t%s\t%s\n' "$t" "$(date +%s.%N)" "${node:--}" >>"$out/$2-reads.tsv"
    if [[ -n $dev && -n $node ]]; then return 0; fi
  done
  fail "$2 has no device and node within 180 s"
}

# two_processes LOG...: the events in LOGs are from two processes of
# dra-voip-node in one boot.
two_processes() {
  cat "$@" | sed -n 's/^dravoip-event //p' |
    jq -s -e 'all(.[]; .bootID != null) and ([.[].bootID] | unique | length) == 1 and ([.[].process] | unique | length) == 2' >/dev/null
}

# A test that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

: >"$out/marks.tsv"
up 1
echo "$variant" >"$out/variant"
echo 1 >"$out/relay-protocol" # install_chart sets it
if upgrades; then
  step "the image to upgrade to"
  next=localhost/dra-voip-node:$name-next
  "$runtime" build -t "$next" --label dra.voip/d08=next - <<<"FROM $(jq -r .image "$root/_output/images/dra-voip-node.json")"
  keep "$out/node-image" "$root/hack/kind/cluster.sh" load "$name" "$next"
  [[ $(<"$out/node-image") != "${digests[0]}" ]] || fail "the image to upgrade to is the installed one"
fi

step "the blocks"
blocks

step "relay-a"
add_relay "$ns" relay-a "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-a --timeout=300s || fail "relay-a is not Ready"
wait_for 60 RelayEpoch epoch
claima=$(claim "$ns" relay-a)
device=$(jq -er '.status.allocation.devices.results[0].device' <<<"$claima")
snapshot 2-relay-a "relay-a Ready with a RelayEpoch"

step "relay-b waits"
add_relay "$ns2" relay-b "$worker"
wait_for 60 "PodScheduled condition of relay-b that no node can allocate its claim" unschedulable "$ns2" relay-b
claim "$ns2" relay-b | jq -e '.status.allocation == null' >/dev/null || fail "relay-b's claim is allocated"
mark relay-b-pending
# relay-b waits for relay-a's block alone: the second worker's is free.
slice "$worker2" | jq -s -e 'all(.[].spec.devices[]; (.taints // []) == [])' >/dev/null || fail "the block of $worker2 is not free"
"${kubectl[@]}" get -n "$ns2" pod relay-b -o json >"$out/relay-b-pending.json"
"${kubectl[@]}" get -n "$ns2" events --field-selector involvedObject.name=relay-b -o json >"$out/relay-b-events.json"
snapshot 3-pending "relay-a Ready, relay-b Pending"

step "the call through relay-a and the restart of dra-voip-node"
# The old Pod's log, followed until its container exits; finish stops
# both background jobs if the run fails.
old=$(node_pod)
nodes_watch "$("${kubectl[@]}" get -n dra-voip-system pod "$old" -o jsonpath='{.spec.containers[0].image}')" "$worker"
watcher=()
if replaces; then
  timeout 400 "${kubectl[@]}" logs -n dra-voip-system -f "$old" >"$out/summary/node-$worker-old.log" &
  watcher+=("$!")
fi
restart "$old" &
watcher+=("$!")
call "$ns" relay-a "$out/call-a" -duration "$length"
rc=0
wait "${watcher[-1]}" || rc=$?
nodes_unwatch # also when the restart failed after the wait for the new Pod
((rc == 0)) || fail "the restart of dra-voip-node during the call failed"
grep -q ^node-ready "$out/marks.tsv" || fail "dra-voip-node's Pod on $worker is not Ready"
if upgrades && grep -qvx 0 "$out/helm-rc.txt"; then fail "helm failed; see $out/helm.log"; fi
if replaces; then wait "${watcher[0]}" || fail "the log of $old did not end with its container"; fi
watcher=()
heard "$out/call-a/run.json" || fail "packets of the call through relay-a were lost; see $out/call-a/run.json"
for f in epoch taints relay rtpengine gate; do
  (($(grep -c "^$f " "$out/identity-before.txt") == 1)) || fail "relay-a has not one $f; see $out/identity-before.txt"
done
diff "$out/identity-before.txt" "$out/identity-after.txt" || fail "relay-a changed in the restart of dra-voip-node"

step "relay-a's end"
"${kubectl[@]}" logs -n "$ns" relay-a -c relay >"$out/relay-a.log"
mark relay-a-delete
"${kubectl[@]}" delete -n "$ns" pod/relay-a --wait=false
placed "$ns2" relay-b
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
if replaces; then
  two_processes "$out/summary/node-$worker-old.log" "$out/summary/node-$worker.log" ||
    fail "dra-voip-node on $worker did not run as two processes of one boot"
fi
freed_first "$device" relay-b "$(jq -r .metadata.uid <<<"$claimb")"

if replaces && [[ $variant != node-sigkill ]]; then
  step "the timeline"
  "$root/hack/demo/timeline.sh" "$out" "$worker" "$device" "$(jq -r .metadata.uid <<<"$claima")" "$(jq -r .metadata.uid <<<"$claimb")" ||
    fail "the timeline lacks a step or the restart of dra-voip-node fell outside the call through relay-a; see $out/timeline.tsv"
fi
step "done"
