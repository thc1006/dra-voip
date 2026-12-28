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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/d13call.sh OUT_DIR 3<LAB_LOCK
#
# D13-CALL on the lab, on the G2 path that hack/lab/g3.sh installed with
# one block, on worker-a. relay-1 there becomes a candidate. g0run fences
# worker-a, worker-c joins as Node worker-a and takes worker-a's lab-media
# address, and the record moves to it by "Transferring an address to a new
# machine" of docs/operations.md: transfer, retire of the old block,
# add-block, relay-2. Then g0run places M01's call, a check by the
# approved oracle, with worker-c in worker-a's place. OUT_DIR gets what
# go run ./test/e2e/g3/cmd/judge D13-CALL OUT_DIR reads. A step of the
# transfer that does not succeed ends the run with its name in stopped-at,
# for the judge to fail.

# wait_for evaluates its commands, and lib.sh sets a, b, cp and kc.
# shellcheck disable=SC2016,SC2154
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
c=10.78.0.13 ns=voip-ns1
oracle=$root/test/media/oracle/approved/d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae.json
rtpengine=localhost/dra-voip/rtpengine:mr26.0.1.33

lab() { "$state/bin/current/labctl" "$@" -state "$state" -lock-fd 3; }
plan() { "$stage/bin/dra-voip-plan" "$@" -kubeconfig "$kc" 2>&1 | tee -a "$out/plan.txt"; }
record() { k get endpointownership "$name" -o json; }
not_ready() { k get node worker-a -o json | jq -e 'any(.status.conditions[]; .type == "Ready" and .status != "True")'; }
# joined: Node worker-a is Ready on the machine $uuid.
joined() {
  k get node worker-a -o json | jq -e --arg u "$uuid" '(.status.nodeInfo.systemUUID | ascii_downcase) == ($u | ascii_downcase) and
    any(.status.conditions[]; .type == "Ready" and .status == "True")'
}
# conflicted: worker-c, not the record's owner yet, added its conflict.
conflicted() { record | jq -e --arg u "$uuid" 'any(.status.conflicts[]?; (.machineUUID | ascii_downcase) == ($u | ascii_downcase))'; }
# taken: worker-c quarantined each old block and wrote the record.
taken() {
  record | jq -e '.status.writerIncarnation == .spec.owners[-1].incarnation' &&
    k get blockquarantines -o json | jq -e --argjson n "${#old[@]}" '[.items[] | select(.spec.reason == "TransferInit")] | length >= $n'
}
retired() { record | jq -e --arg b "$1" 'any(.status.retiredBlocks[]?; .name == $b)'; }
stop_at() {
  log "the transfer stopped at: $1"
  echo "$1" >"$out/stopped-at"
  k get blockquarantines -o json >"$out/blockquarantines.json"
  record >"$out/record-end.json"
  exit 0
}

g2_relay "$ns" relay-1 worker-a
k get endpointownerships -o json | jq -e '.items[0]' >"$out/record-before.json"
name=$(jq -r .metadata.name "$out/record-before.json")
mapfile -t old < <(jq -r '.spec.blocks[].name' "$out/record-before.json")

log "worker-c"
lab create-worker-c -evidence "$out/evidence"
cp "$out"/evidence/lab-build/*/worker-c.json "$out/worker-c.json"
uuid=$(jq -er '.[0].uuid' "$out/worker-c.json")
# labctl up loads RTPengine on the two workers only.
on "$b" "sudo ctr -n k8s.io images export - $rtpengine" </dev/null | on "$c" 'sudo ctr -n k8s.io images import - >/dev/null'
images "$c" >"$out/images-worker-c.txt"
# The chart names RTPengine by worker-a's digest, so relay-2 needs it too.
want=$(digest "$rtpengine" "$out/images-worker-a.txt") got=$(digest "$rtpengine" "$out/images-worker-c.txt")
if [[ -z $want || $got != "$want" ]]; then
  log "worker-c has RTPengine as ${got:-none}, worker-a as ${want:-none}"
  exit 1
fi
on "$c" 'sudo install -d -o root -g root -m 0700 /var/lib/dra-voip'

log "the fence"
"$stage/bin/g0run" fence -vm worker-a -witness cp -after 15s -for 60s -out "$out" -state "$state" -lock-fd 3 >"$out/fence.txt" 2>&1
wait_for 180 not_ready
k delete -n "$ns" pod relay-1 --grace-period=0 --force
wait_for 60 'p=$(k get -n "$ns" pod relay-1 -o name --ignore-not-found) && [[ -z $p ]]'

log "worker-c joins as Node worker-a"
lab join-worker-c -node worker-a
wait_for 180 joined
on "$c" "sudo ip addr add $media_a/24 dev media0"
# Each peer may still have worker-a's MAC for the address.
for ip in "$cp" "$b" 10.78.0.21 10.78.0.22; do on "$ip" "sudo ip neigh flush to $media_a"; done

log "the transfer"
# The transfer acknowledges the conflict of worker-c's dra-voip-node, but
# refuses one that comes while it writes. D13 judges whether it comes.
wait_for 120 conflicted || true
plan transfer -realm "$(jq -r .spec.realm "$out/record-before.json")" -ip "$(jq -r .spec.localIP "$out/record-before.json")" \
  -node worker-a -machine-uuid "$uuid" -fencing-ref "$(sha256sum <"$out/fence.json" | cut -d' ' -f1)" \
  -statement "worker-a was destroyed by the lab's fence" >"$out/transfer.txt" || stop_at transfer
wait_for 120 taken || stop_at takeover
k get blockquarantines -o json >"$out/blockquarantines.json"
for b0 in "${old[@]}"; do plan retire -record "$name" -block "$b0" -witness-source kamailio || stop_at retire; done
for b0 in "${old[@]}"; do
  wait_for 120 'retired "$b0"' || stop_at retire
  plan retire -record "$name" -block "$b0" -witness-source kamailio || stop_at retire
done
k get endpointownerships -o json >"$out/records.json"
"$stage/bin/m04" plan "$out/records.json" "$name" | jq '.records[0].blocks[-1].retired = false' >"$out/plan-add.json"
plan add-block -plan "$out/plan-add.json" -record "$name" -witness-source kamailio || stop_at add-block
record | "$stage/bin/nftrules" -node worker-a >"$out/nft-worker-c.batch"
on "$c" 'sudo nft -c -f -' <"$out/nft-worker-c.batch"
on "$c" 'sudo nft -f -' <"$out/nft-worker-c.batch"
new=$(jq -er '.records[0].blocks[-1].name' "$out/plan-add.json")
wait_for 180 'k get resourceslices -o json | jq -e --arg b "$new" "any(.items[].spec.devices[]?; .name == \$b)"' || stop_at slice
g2_relay "$ns" relay-2 worker-a || stop_at relay
record >"$out/record-end.json"
k get -n "$ns" pod relay-2 -o json >"$out/pod.json"

log "the call"
g2_call call 20s -case M01 -purpose check -oracle "$oracle" -worker-c "$out/worker-c.json"
log "done"
