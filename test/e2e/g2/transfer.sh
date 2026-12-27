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

# Usage: test/e2e/g2/transfer.sh OUT_DIR
#
# The kind job's transfer case of docs/cases/g2.md, on the cluster of the
# path case, where only the first worker has a record. relay-1 there
# becomes a candidate. The first worker stops, the second takes its
# address and, by docs/operations.md, its record: the old blocks are
# retired and one is added. relay-2 takes that one, and ua-a calls ua-b
# through it. OUT_DIR gets what path.sh leaves, of relay-2, and what
# judge -transfer reads besides: relay-1's RelayEpoch and the record, each
# before the stop and after the call, the time of the transfer, the Events,
# and the SetAuthorities' watch (sets-watch.jsonl). DRAVOIP_DEMO_CLUSTER names the cluster,
# dravoip-g1-g2-transfer by default, and DEMO_SEED is the inventory's
# seed, the current time by default. With TRANSFER_ROLLBACK=IMAGE,
# a dra-voip-node of an older commit that hack/build-images.sh built, no
# relay runs on the second worker: the first one comes back and adds its
# conflict to the record, and IMAGE then runs on the second one, which
# judge -transfer checks instead.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-transfer}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
g2_relays=1
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
# A run before in OUT_DIR may have left it.
rm -f "$out/rollback.txt"

record() { "${kubectl[@]}" get endpointownership "demo.$ip" -o json; }

# blocks applies the first worker's record alone: the second has to own
# none to take it.
blocks() {
  "${kubectl[@]}" create --dry-run=client -o json -f "$out/manifests.yaml" |
    jq -e --arg n "$worker" '(.items // [.])[] | select(.kind == "EndpointOwnership" and .spec.owners[-1].nodeName == $n)' |
    "${kubectl[@]}" apply -f -
  wait_for 120 "ResourceSlice of $worker" slice "$worker"
}

plan() { "$bin/dra-voip-plan" "$@" -kubeconfig "$out/cluster/kubeconfig" | tee -a "$out/plan.txt"; }

not_ready() {
  "${kubectl[@]}" get node "$worker" -o json | jq -e 'any(.status.conditions[]; .type == "Ready" and .status != "True")'
}

pod_gone() { [[ -z $("${kubectl[@]}" get pod -n "$ns" relay-1 --ignore-not-found -o name) ]]; }

# taken: the second worker quarantined each old block and wrote the record.
taken() {
  record | jq -e '.status.writerIncarnation == .spec.owners[-1].incarnation' &&
    "${kubectl[@]}" get blockquarantines -o json |
    jq -e --argjson n "${#old[@]}" '[.items[] | select(.spec.reason == "TransferInit")] | length >= $n'
}

retired() { record | jq -e --arg b "$1" 'any(.status.retiredBlocks[]?; .name == $b)'; }

# conflicted: the first worker added its conflict to the record.
conflicted() {
  record | jq -e --arg u "${uuids[0]}" 'any(.status.conflicts[]?; .machineUUID == $u and .reason == "ForeignMachine")'
}

# rolled_log saves the log of the Pod of the old build.
rolled_log() {
  "${kubectl[@]}" logs -n dra-voip-system "$(jq -r .metadata.name "$out/rolled-pod.json")" -c node >"$out/rolled.log" 2>&1
}

rolled() {
  "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$worker2" -o json |
    jq -e --arg i "$old_image" '.items[0] | select(.spec.containers[0].image == $i and .status.containerStatuses[0].state.running != null)' \
      >"$out/rolled-pod.json"
}

# voip-controller runs on the control plane node, so that it outlives the
# first worker.
cp="node-role.kubernetes.io/control-plane"
g2_up 2 --set-string "controller.nodeSelector.${cp//./\\.}=" \
  --set "controller.tolerations[0].key=$cp" --set 'controller.tolerations[0].operator=Exists'
bin=$root/_output/bin
(cd "$root" && go build -o "$bin/m04" ./test/e2e/g2/m04/cmd/m04 && go build -o "$bin/dra-voip-plan" ./cmd/dra-voip-plan)
uid1=$(claim "$ns" relay-1 | jq -r .metadata.uid)
relay_epoch "$uid1" >"$out/relayepoch-old.json"
record >"$out/record-before.json"
mapfile -t old < <(jq -r '.spec.blocks[].name' "$out/record-before.json")
"${kubectl[@]}" get setauthorities --watch --output-watch-events -o json |
  jq -c --unbuffered '{at: now, event: .}' >"$out/sets-watch.jsonl" &
watcher=("$!")
wait_for 30 "watch of the SetAuthorities" test -s "$out/sets-watch.jsonl"
relay_log "$ns" relay-1
node_logs
mv "$out/summary/node-$worker.log" "$out/summary/node-old.log"

step "the first worker stops"
"$runtime" stop -t 0 "$worker"
stopped=$(date -u +%FT%TZ)
wait_for 180 "$worker that is not Ready" not_ready
"${kubectl[@]}" delete pod -n "$ns" relay-1 --force --grace-period=0
wait_for 60 "end of relay-1's Pod" pod_gone

step "the second worker takes the address and the record"
"$runtime" exec "$worker2" ip addr add "$ip/${subnet#*/}" dev eth0
for n in "$name-control-plane" "$worker2"; do "$runtime" exec "$n" ip neigh flush to "$ip"; done
date +%s.%N >"$out/transfer-time.txt"
plan transfer -realm demo -ip "$ip" -node "$worker2" -machine-uuid "${uuids[1]}" \
  -fencing-ref "stop of container $worker at $stopped" -statement "the container has no copy"
wait_for 60 "takeover of the record by $worker2" taken

step "the old blocks go and one comes"
for b in "${old[@]}"; do plan retire -record "demo.$ip" -block "$b" -witness-source kamailio; done
for b in "${old[@]}"; do
  wait_for 60 "Retired block $b" retired "$b"
  plan retire -record "demo.$ip" -block "$b" -witness-source kamailio
done
"${kubectl[@]}" get endpointownerships -o json >"$out/records.json"
"$bin/m04" plan "$out/records.json" "demo.$ip" | jq '.records[0].blocks[-1].retired = false' >"$out/plan-add.json"
plan add-block -plan "$out/plan-add.json" -record "demo.$ip" -witness-source kamailio
record >"$out/record-added.json"
"$root/hack/kind/nft.sh" "$worker2" "$out/record-added.json"
wait_for 120 "ResourceSlice of $worker2" slice "$worker2"

if [[ -n ${TRANSFER_ROLLBACK:-} ]]; then
  step "the first worker comes back"
  # It makes judge -transfer judge the rollback.
  echo "$TRANSFER_ROLLBACK" >"$out/rollback.txt"
  # Its address is its own again.
  "$runtime" exec "$worker2" ip addr del "$ip/${subnet#*/}" dev eth0
  for n in "$name-control-plane" "$worker2"; do "$runtime" exec "$n" ip neigh flush to "$ip"; done
  "$runtime" start "$worker"
  wait_for 180 "conflict of $worker in the record" conflicted
  record >"$out/record-conflict.json"

  step "$TRANSFER_ROLLBACK on the second worker"
  old_image=$("$root/hack/kind/cluster.sh" load "$name" "$TRANSFER_ROLLBACK")
  "${kubectl[@]}" set image -n dra-voip-system daemonset/dra-voip-node "node=$old_image"
  # The rollout waits for the first worker's Pod, which stops by itself.
  "${kubectl[@]}" delete pod -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$worker2"
  wait_for 120 "dra-voip-node of the old build on $worker2" rolled
  sleep 30
  # Also of a Pod that did not run on.
  "${kubectl[@]}" get pod -n dra-voip-system "$(jq -r .metadata.name "$out/rolled-pod.json")" -o json >"$out/rolled-pod-end.json"
  mv "$out/rolled-pod-end.json" "$out/rolled-pod.json"
  rolled_log
  record >"$out/record-rolled.json"

  step "the verdict"
  kill "${watcher[@]}" 2>/dev/null || true
  watcher=()
  evidence
  path judge -transfer "$out" | tee "$out/verdict.txt"
  step "done"
  exit
fi

step "relay-2 and the call"
add_relay "$ns" relay-2 "$worker2"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-2 --timeout=300s || fail "relay-2 is not Ready"
uid2=$(claim "$ns" relay-2 | jq -r .metadata.uid)
wait_for 120 "candidate set of relay-2 in Kamailio" candidate "$uid2"
relays=("$ns relay-2")
path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -out "$out/call"
carried "$ns" relay-2 || fail "relay-2 did not carry the call's media"
relay_epoch "$uid1" >"$out/relayepoch-old-after.json"
"${kubectl[@]}" get events -A -o json >"$out/events.json"
"${kubectl[@]}" get endpointownerships -o json >"$out/endpointownerships.json"

step "the drain of relay-2"
drain "$ns" relay-2
wait_for 180 "Ended RelayEpoch of relay-2" relay_ended "$uid2"
relay_epoch "$uid2" >"$out/relayepoch.json"
wait_for 120 "Available block of relay-2 again" freed "$worker2" "$(jq -r .spec.block "$out/relayepoch.json")"
kill "${watcher[@]}" 2>/dev/null || true
watcher=()

step "the verdict"
journal "$worker2" "$uid2" ng.journal
# kubectl reads no log from the stopped worker.
"${kubectl[@]}" delete node "$worker" --wait=false
"${kubectl[@]}" delete pods -n dra-voip-system --field-selector "spec.nodeName=$worker" --force --grace-period=0
evidence
path judge -transfer "$out" | tee "$out/verdict.txt"
step "done"
