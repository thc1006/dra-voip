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

# Usage: test/e2e/g2/m04/m04.sh OUT_DIR
#
# The kind job's M04 of docs/cases/g2.md, main variant, on the cluster of
# the path case with one block a worker and relay-1 alone, on the first.
# ua-a calls ua-b for 150 s through relay-1; 20 s after relay-1 carries
# it, dra-voip-plan add-block adds a block to relay-1's record. Once the
# block is Available, relay-3 takes it and ua-c calls ua-d for 15 s, at
# most four times, until relay-3 carries a call. From call A's start to
# its end, OUT_DIR gets the record's watch (eo-watch.jsonl), call A's items
# a second (samples.jsonl) and block 1's counter (counts.txt). The verdict
# of go run ./test/e2e/g2/m04/cmd/m04 judge OUT_DIR goes to verdict.txt.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-m04 by default, and
# DEMO_SEED is the seed of the inventory, the current time by default.
# With M04_LOAD=1 it runs the load variant: block 1 has 3072 media ports,
# and from the first records to 5 s after the new block is Available,
# SIPp at .225 and .226 places 30 calls a second through Kamailio, which
# judge -load judges. With M04_WORKERB=1 it runs the worker-b variant:
# once relay-1 carries call A, relay-2 takes worker-b's block, and the
# new block goes into worker-b's record, where relay-3 takes it; call A
# lasts 200 s and the new calls get eight tries. M04_A_SECONDS sets call
# A's length.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-m04}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
load=${M04_LOAD:-}
workerb=${M04_WORKERB:-}
[[ -z $load || -z $workerb ]] || { echo "m04.sh: M04_LOAD and M04_WORKERB exclude each other" >&2; exit 2; }
a_seconds=${M04_A_SECONDS:-$([[ -n $workerb ]] && echo 200 || echo 150)}
tries=$([[ -n $workerb ]] && echo 8 || echo 4)
g2_blocks=1 g2_relays=1
if [[ -n $load ]]; then g2_media_ports=3072 g2_extra_uas="225:5060 226:5060"; fi
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/../lib.sh"
# shellcheck source=test/e2e/g2/load/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/../load/lib.sh"

# sample prints call A's items now as a line of samples.jsonl. A failed
# read, an unreadable endpoint.json too, prints none; an item that is gone,
# as a RelayEpoch, a device or an endpoint.json can be, is written as
# absent or null, so that Kept fails on it.
sample() {
  local eps re sa claims dev sha
  eps=$("${kubectl[@]}" get relayepochs -o json) || return 1
  re=$(jq -c --arg c "$uid" 'first(.items[] | select(.spec.claimUID == $c)) // null' <<<"$eps")
  sa=$("${kubectl[@]}" get setauthority "set-$set1" -o json --ignore-not-found) || return 1
  claims=$("${kubectl[@]}" get -n "$n" resourceclaims -o json) || return 1
  dev=$(jq -r --arg c "$uid" 'first(.items[] | select(.metadata.uid == $c)) | .status.allocation.devices.results[0].device // "absent"' <<<"$claims")
  # shellcheck disable=SC2016 # the node's shell expands it
  sha=$("$runtime" exec "$node" sh -c '[ -e "$1" ] || { echo absent; exit 0; }; sha256sum "$1"' sha "/var/lib/dra-voip/claims/$uid/endpoint.json") || return 1
  jq -cn --argjson re "$re" --argjson sa "${sa:-null}" --arg dev "${dev:-absent}" --arg sha "${sha%% *}" '{at: now, device: $dev, endpointSHA: $sha,
    claimUID: $re.spec.claimUID, epoch: $re.spec.epoch, phase: $re.status.node.phase,
    setClaimUID: $sa.spec.claimUID, setEpoch: $sa.spec.epoch, setMember: $sa.spec.member}'
}

# available NODE BLOCK: dra-voip-node on NODE added BLOCK as Available.
available() {
  local pod
  pod=$("${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    --field-selector "spec.nodeName=$1" -o name)
  "${kubectl[@]}" logs -n dra-voip-system "$pod" --all-containers | sed -n 's/^dravoip-event //p' |
    jq -e -s --arg b "$2" 'any(.[]; .kind == "block-state" and .data.block == $b and .data.from == "" and .data.to == "Available")'
}

# records DIR writes the records and slices to OUT_DIR/DIR.
records() {
  mkdir -p "$out/$1"
  "${kubectl[@]}" get endpointownerships -o json >"$out/$1/endpointownerships.json"
  "${kubectl[@]}" get resourceslices -o json >"$out/$1/resourceslices.json"
}

g2_up 4
bin=$root/_output/bin
(cd "$root" && go build -o "$bin/g2-path" ./test/e2e/g2/cmd/path && go build -o "$bin/m04" ./test/e2e/g2/m04/cmd/m04 &&
  go build -o "$bin/dra-voip-plan" ./cmd/dra-voip-plan)
read -r n p <<<"${relays[0]}"
uid=$(claim "$n" "$p" | jq -r .metadata.uid)
node=$(relay_epoch "$uid" | jq -r .spec.node)
block1=$(relay_epoch "$uid" | jq -r .spec.block)
record=$("${kubectl[@]}" get endpointownerships -o json | jq -r --arg b "$block1" '.items[] | select(any(.spec.blocks[]; .name == $b)) | .metadata.name')
set1=$("${kubectl[@]}" get endpointownership "$record" -o json | jq -r --arg b "$block1" '.spec.blocks[] | select(.name == $b) | .kamailioSetID')

step "the samplers and call A"
"${kubectl[@]}" get endpointownerships --watch --output-watch-events -o json |
  jq -c --unbuffered '{at: now, event: .}' >"$out/eo-watch.jsonl" &
watcher=("$!")
# A failed read leaves a gap, which Kept judges.
(while :; do sample >>"$out/samples.jsonl" || true; sleep 0.5; done) &
watcher+=("$!")
# shellcheck disable=SC2016 # the node's shell expands them
"$runtime" exec "$node" sh -c 'for _ in $(seq "$2"); do
  echo "$(date +%s%N) $(nft list counter inet dravoip "media-$1" | grep -o "packets [0-9]*")"; sleep 1; done' \
  counts "$block1" 400 >"$out/counts.txt" &
watcher+=("$!")
"$bin/g2-path" call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -uas 4 -call active -duration "${a_seconds}s" \
  -out "$out/call-a" >"$out/summary/call-a.log" 2>&1 &
placing=("$!")
wait_for 60 "relay-1's media of call A" carried "$n" "$p"
# The target is the relay whose record gets the block: relay-1, or in the
# worker-b variant relay-2, which holds worker-b's block.
tn=$n tp=$p tuid=$uid tnode=$node tblock=$block1 trecord=$record
if [[ -n $workerb ]]; then
  add_relay "$ns2" relay-2 "$worker2"
  "${kubectl[@]}" wait -n "$ns2" --for=condition=Ready pod/relay-2 --timeout=300s || fail "relay-2 is not Ready"
  tn=$ns2 tp=relay-2 tuid=$(claim "$ns2" relay-2 | jq -r .metadata.uid)
  wait_for 120 "candidate set of relay-2 in Kamailio" candidate "$tuid"
  relays+=("$ns2 relay-2")
  tnode=$(relay_epoch "$tuid" | jq -r .spec.node)
  tblock=$(relay_epoch "$tuid" | jq -r .spec.block)
  trecord=$("${kubectl[@]}" get endpointownerships -o json | jq -r --arg b "$tblock" '.items[] | select(any(.spec.blocks[]; .name == $b)) | .metadata.name')
fi
echo "${workerb:+worker-b}${load:+load}" | sed 's/^$/main/' >"$out/variant.txt"
sleep 10
records before
if [[ -n $load ]]; then load_start "${subnet%.*}.225" "${subnet%.*}.226" "$DEMO_SEED-m04load-" 30; fi
relay_epoch "$uid" >"$out/before/relayepoch-1.json"
claim "$n" "$p" >"$out/before/claim-1.json"
if [[ -n $workerb ]]; then
  relay_epoch "$tuid" >"$out/before/relayepoch-2.json"
  claim "$tn" "$tp" >"$out/before/claim-2.json"
fi
sleep 10

step "the added block"
"$bin/m04" plan "$out/before/endpointownerships.json" "$trecord" >"$out/plan-add.json"
block2=$(jq -r '.records[0].blocks[-1].name' "$out/plan-add.json")
date +%s%N >"$out/add-time.txt"
"$bin/dra-voip-plan" add-block -plan "$out/plan-add.json" -record "$trecord" -witness-source kamailio \
  -kubeconfig "$out/cluster/kubeconfig" >"$out/add-block.txt" 2>&1 || fail "add-block failed; see $out/add-block.txt"
wait_for 60 "Available block $block2" available "$tnode" "$block2"
"${kubectl[@]}" get endpointownership "$trecord" -o json >"$out/record-added.json"
"$root/hack/kind/nft.sh" "$tnode" "$out/record-added.json" >/dev/null
sleep 5
if [[ -n $load ]]; then load_stop; fi
records after

step "relay-3 and the new calls"
add_relay "$tn" relay-3 "$tnode"
"${kubectl[@]}" wait -n "$tn" --for=condition=Ready pod/relay-3 --timeout=300s || fail "relay-3 is not Ready"
uid3=$(claim "$tn" relay-3 | jq -r .metadata.uid)
wait_for 120 "candidate set of relay-3 in Kamailio" candidate "$uid3"
relays+=("$tn relay-3")
# A failed call stays in its directory for the judge.
for k in $(seq "$tries"); do
  fresh_neighbors "call-n$k" 223 224
  "$bin/g2-path" call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -uas 4 -call new -duration 15s \
    -out "$out/call-n$k" || echo "call-n$k: g2-path exited $?" >>"$out/summary/calls-n.txt"
  if carried "$tn" relay-3; then break; fi
done

step "the end of call A"
wait "${placing[0]}" || fail "call A failed; see $out/summary/call-a.log"
placing=()
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
relay_epoch "$uid3" >"$out/relayepoch-3.json"
"$runtime" exec "$node" cat "/var/lib/dra-voip/journal/$uid/ng.journal" >"$out/ng-relay-1.journal"
"$runtime" exec "$tnode" cat "/var/lib/dra-voip/journal/$uid3/ng.journal" >"$out/ng-relay-3.journal"
if [[ -n $workerb ]]; then "$runtime" exec "$tnode" cat "/var/lib/dra-voip/journal/$tuid/ng.journal" >"$out/ng-relay-2.journal"; fi
# carried saved the relays' logs earlier; evidence keeps a log it has.
relay_log "$n" "$p"
relay_log "$tn" relay-3
if [[ -n $workerb ]]; then relay_log "$tn" "$tp"; fi
evidence

step "the verdict"
"$bin/m04" judge ${load:+-load} "$out" | tee "$out/verdict.txt"
step "done"
