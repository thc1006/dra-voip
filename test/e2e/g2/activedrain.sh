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

# Usage: test/e2e/g2/activedrain.sh OUT_DIR
#
# The kind job's active-drain case of docs/cases/g2.md, on the cluster of
# the path case, with ua-c and ua-d on Kamailio's address list too.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-drain by default,
# and DEMO_SEED is the seed of the inventory, the current time by default.
# ua-a calls ua-b for 120 s. While that call A runs, a RelayDrain drains
# the relay that carries it, ua-c calls ua-d for 10 s, relay-3 takes the
# other block of the drained relay's worker and relay-4 waits for a block
# there. After call A, relay-4 gets A's block. OUT_DIR gets what
# go run ./test/e2e/g2/cmd/path judge -drain OUT_DIR reads, and in summary
# the logs of the cluster's parts, also when the run stops early.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-drain}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

# carrying: one relay's RTPengine confirmed a side of call A; relay is it.
carrying() {
  local r n p
  relay=
  for r in "${relays[@]}"; do
    read -r n p <<<"$r"
    if carried "$n" "$p"; then
      [[ -z $relay ]] || fail "both relays carried media of call A"
      relay=$r
    fi
  done
  [[ -n $relay ]]
}

# counted N: the counts of call A's block have N lines.
counted() {
  (($(wc -l <"$out/counts.txt") >= $1))
}

draining() {
  relay_epoch "$1" | jq -e '.status.node.phase == "Draining"'
}

# running: call A has not ended.
running() {
  kill -0 "${placing[0]}" 2>/dev/null
}

# allocated NS POD: the claim of POD has a device.
allocated() {
  claim "$1" "$2" | jq -e '.status.allocation.devices.results | length == 1'
}

# fresh_neighbors CALL: every node forgets the addresses of ua-c and ua-d
# before CALL, so that none sends to the MAC of the UAs of the call before;
# what each node had goes to OUT_DIR/summary.
fresh_neighbors() {
  local c
  for c in "$name-control-plane" "$worker" "$worker2"; do
    "$runtime" exec "$c" ip neigh show >"$out/summary/neigh-$c-$1.txt"
    "$runtime" exec "$c" ip neigh flush to "${subnet%.*}.223"
    "$runtime" exec "$c" ip neigh flush to "${subnet%.*}.224"
  done
}

# reused BLOCK UID: a RelayEpoch of BLOCK has a Claim UID other than UID.
reused() {
  "${kubectl[@]}" get relayepochs -o json |
    jq -e --arg b "$1" --arg c "$2" 'any(.items[]; .spec.block == $b and .spec.claimUID != $c)'
}

g2_up 4
g2path=$root/_output/bin/g2-path
(cd "$root" && go build -o "$g2path" ./test/e2e/g2/cmd/path)

step "call A"
"${kubectl[@]}" get relayepochs --watch --output-watch-events -o json >"$out/relayepochs-watch.json" &
watcher=("$!")
"$g2path" call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -uas 4 -call active -out "$out/call-a" \
  >"$out/summary/call-a.log" 2>&1 &
placing=("$!")
wait_for 60 "relay that carries call A" carrying
read -r n p <<<"$relay"
for r in "${relays[@]}"; do
  [[ $r == "$relay" ]] || read -r n2 p2 <<<"$r"
done
"${kubectl[@]}" logs -f -n "$n" "$p" -c relay >"$out/summary/relay-drained.log" 2>&1 &
watcher+=("$!")
uid=$(claim "$n" "$p" | jq -r .metadata.uid)
relay_epoch "$uid" >"$out/relayepoch-before.json"
node=$(jq -r .spec.node "$out/relayepoch-before.json")
block=$(jq -r .spec.block "$out/relayepoch-before.json")
# Each line: the time in ns, "packets" and the packets to the block's media ports.
# shellcheck disable=SC2016 # the node's shell expands them
"$runtime" exec "$node" sh -c 'for _ in $(seq "$2"); do
  echo "$(date +%s%N) $(nft list counter inet dravoip "media-$1" | grep -o "packets [0-9]*")"; sleep 1; done' \
  counts "$block" 400 >"$out/counts.txt" &
watcher+=("$!")
wait_for 30 "five counts of block $block" counted 5

step "the drain of $p while call A runs"
drain "$n" "$p"
wait_for 60 "Draining RelayEpoch of $p" draining "$uid"
running || fail "call A ended before $p was Draining"

step "calls B during the drain"
for i in 1 2 3; do
  fresh_neighbors "call-b$i"
  path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -uas 4 -call new -out "$out/call-b$i"
done
running || fail "call A ended before the calls B did"

step "a relay that waits for call A's block"
add_relay "$n" relay-3 "$node"
wait_for 60 "allocation of relay-3's claim" allocated "$n" relay-3
add_relay "$n" relay-4 "$node"
wait_for 60 "relay-4 that no block is allocated to" unschedulable "$n" relay-4
date +%s%N >"$out/during-time.txt"
"${kubectl[@]}" get relayepochs -o json >"$out/relayepochs-during.json"
"${kubectl[@]}" get -n "$n" pods -o json >"$out/during.json"
running || fail "call A ended before relay-4 waited for a block"
relays+=("$n relay-3" "$n relay-4")

step "the end of call A"
wait "${placing[0]}" || fail "call A failed; see $out/summary/call-a.log"
placing=()
wait_for 180 "Ended RelayEpoch of $p" relay_ended "$uid"
relay_epoch "$uid" >"$out/relayepoch.json"
# The block is cleaned and cooled for 30 s first.
wait_for 120 "Available block $block again" freed "$node" "$block"
wait_for 180 "RelayEpoch of block $block under a new claim" reused "$block" "$uid"
# Counts after Available show no packet came later.
wait_for 30 "three more counts of block $block" counted $(($(wc -l <"$out/counts.txt") + 3))
kill "${watcher[@]}" 2>/dev/null || true
watcher=()

step "the verdict"
for c in "$name-control-plane" "$worker" "$worker2"; do
  "$runtime" exec "$c" cat /proc/sys/kernel/random/boot_id
done >"$out/boot-ids.txt"
uid2=$(claim "$n2" "$p2" | jq -r .metadata.uid)
relay_epoch "$uid2" >"$out/relayepoch-other.json"
"$runtime" exec "$node" cat "/var/lib/dra-voip/journal/$uid/ng.journal" >"$out/ng.journal"
"$runtime" exec "$(jq -r .spec.node "$out/relayepoch-other.json")" cat "/var/lib/dra-voip/journal/$uid2/ng.journal" >"$out/ng-other.journal"
evidence
path judge -drain "$out" | tee "$out/verdict.txt"
step "done"
