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

# Usage: LAB_STATE=DIR STAGE=DIR test/e2e/g3/n02repair.sh OUT_DIR 3<LAB_LOCK
#
# N02 after a repair, on the lab's G2 path that hack/lab/g3.sh installed
# with one block of 4 media ports on each worker. cp is the ingress: it has
# 10.77.0.9 and forwards UDP to a port range of it to a worker. worker-a's
# record gets a block with that address and range, and ua-a calls ua-b
# through relay-1 on it. The range then moves to worker-b's record: the
# block is retired clean, release-range, the ingress drops the range and
# forgets its flows, add-block names that as the revocation, and the ingress
# forwards the range to worker-b. ua-c calls ua-d through relay-2 there.
# Once worker-a's block is retired, and until worker-b has had the range for
# 3 s or more, the injection point sends what ua-a sent in the first call
# again and again, from its address to the same port. For 3 s before the
# revocation only the ingress's rule is worker-b's. OUT_DIR gets the UAs'
# files of the calls in first and new, the captures of labcap, what the
# ingress did, the plans, the records and the times in marks.tsv, on the
# clock of the captures.
# Once relay-1 is deleted, a step of the product that does not succeed ends
# the run with its name in stopped-at.

set -o errexit -o nounset -o pipefail

[[ -n ${STAGE:-} ]] || {
  echo "usage: LAB_STATE=DIR STAGE=DIR n02repair.sh OUT_DIR" >&2
  exit 2
}
# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/../g2/workerdrv.sh"
public=10.77.0.9 cp_media=10.77.0.10

mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
stop_at() {
  step "the repair stopped at: $1"
  echo "$1" >"$out/stopped-at"
  k get endpointownerships -o json >"$out/records-end.json"
  exit 0
}
plan() { "$STAGE/bin/dra-voip-plan" "$@" -kubeconfig "$kc" 2>&1 | tee -a "$out/plan.txt"; }
record_of() { k get endpointownerships -o json | jq -er --arg n "$1" '.items[] | select(.spec.owners[-1].nodeName == $n) | .metadata.name'; }
clean() { k get endpointownership "$1" -o json | jq -e --arg b "$2" 'any(.status.retiredBlocks[]?; .name == $b and .clean)'; }
published() { k get resourceslices -o json | jq -e --arg b "$1" 'any(.items[].spec.devices[]?; .name == $b and ((.taints // []) | length) == 0)'; }

# retire RECORD BLOCK retires BLOCK clean and disables its set.
retire() {
  plan retire -record "$1" -block "$2" -witness-source kamailio && try_await 120 clean "$1" "$2" &&
    plan retire -record "$1" -block "$2" -witness-source kamailio
}

# give NODE RECORD [REF] adds a block with the public range to RECORD, and
# succeeds once NODE publishes it; block has its name. A step that is not
# the product's ends the run.
give() {
  k get endpointownerships -o json >"$out/records-$1.json" || fail "the records were not read"
  "$STAGE/bin/m04" plan "$out/records-$1.json" "$2" "$public:$first" | jq '.records[0].blocks[-1].retired = false' >"$out/plan-$1.json" ||
    fail "no plan of a block for $1"
  block=$(jq -er '.records[0].blocks[-1].name' "$out/plan-$1.json") || fail "the plan for $1 names no block"
  plan add-block -plan "$out/plan-$1.json" -record "$2" -witness-source kamailio -address-partitions ${3:+-revocation-ref "$3"} || return
  k get endpointownership "$2" -o json | "$STAGE/bin/nftrules" -node "$1" >"$out/nft-$1.batch" || fail "no nft rules for $1"
  on "$(node_ip "$1")" 'sudo nft -f -' <"$out/nft-$1.batch" || fail "$1 does not take its nft rules"
  try_await 180 published "$block"
}

# ingress NAME [IP] keeps in NAME.json what cp's ingress did to forward the
# range to IP, or to revoke it.
ingress() { node_sh cp "/tmp/ingress -public $public -first $first -last $((first + 3)) ${2:+-to $2}" >"$out/$1.json"; }

# call DIR CALLER CALLEE places a call of 15 s and keeps its files in DIR.
call() {
  echo '[{"id": "call", "action": "invite"}, {"id": "bye", "action": "bye", "delay": "15s"}]' >"$out/$1-$2.json"
  echo '[{"id": "answer", "action": "answer"}]' >"$out/$1-$3.json"
  "$STAGE/bin/sipcase" lab -ssh "$build/ssh" -sipua "$STAGE/bin/sipua" -out "$out/$1" -a-ua "$2" -b-ua "$3" \
    -a "$out/$1-$2.json" -b "$out/$1-$3.json" -limit 5m >"$out/$1.log" 2>&1 3<&-
}

# late sends the first 500 RTP packets of ua-a's first call, 20 ms apart,
# over and over until the file late-stop is there or the driver is gone.
late() {
  local from to
  read -r from to < <(cut -f 2,3 "$out/first/ua-a/out/rtp-out.tsv" | sed -n '1p')
  until [[ -e $out/late-stop || ! -e /proc/$$ ]]; do
    # shellcheck disable=SC2024 # OUT_DIR is the user's
    sudo -n ip netns exec dravoip-lab-injector "$STAGE/bin/injector" replay -pcap "$out/first.pcap" \
      -from "$from" -to "$to" -first 0 -count 500 >>"$out/late.txt" 2>>"$out/late.stderr" || return
  done
}

for t in injector ingress; do [[ -x $STAGE/bin/$t ]] || fail "no $t in the stage"; done
drv_up
step "the ingress on cp"
node_put cp "$STAGE/bin/ingress" /tmp/ingress
node_sh cp "set -e
chmod 755 /tmp/ingress
ip addr add $public/24 dev media0
sysctl -w net.ipv4.ip_forward=1 net.ipv4.conf.all.send_redirects=0 net.ipv4.conf.media0.send_redirects=0"
# What a relay sends a UA has to pass the ingress, which knows its flow.
for n in worker-a worker-b; do
  node_sh "$n" "for u in 21 22 23 24; do ip route replace 10.77.0.\$u via $cp_media dev media0 || exit; done"
done
rec_a=$(record_of worker-a) rec_b=$(record_of worker-b)
# Past every port that the records have, and those that m04 plan adds.
first=$(jq '[.items[].spec.blocks[] | .mediaLast, .gateIngress.port, .relayBackend.port] | (max / 4 | floor + 2) * 4' "$out/endpointownerships.json")

step "the range at worker-a, and a call through relay-1"
for r in "$rec_a" "$rec_b"; do
  old=$(jq -er --arg r "$r" '.items[] | select(.metadata.name == $r) | .spec.blocks[0].name' "$out/endpointownerships.json")
  retire "$r" "$old" || fail "$old is not retired clean"
done
give worker-a "$rec_a" || fail "worker-a does not publish the block"
ingress to-worker-a "$media_a"
g2_relay voip-ns1 relay-1 worker-a || fail "relay-1 is not a Ready candidate"
rc=0
call first ua-a ua-b || rc=$?
echo "$rc" >"$out/first.exit"
cp "$out/capture/bridge.pcap" "$out/first.pcap"

step "worker-a gives up the range"
k delete -n voip-ns1 pod/relay-1 --wait=false
# The slice has a taint on the block from relay-1's start until it cooled.
try_await 300 published "$block" || stop_at cooling
retire "$rec_a" "$block" || stop_at retire
plan release-range -record "$rec_a" -advertised-ip "$public" -first "$first" || stop_at release-range

step "the revocation at the ingress, under ua-a's old flow"
bg late
late=$!
try_await 30 test -s "$out/late.txt" || fail "the old flow was not sent; see $out/late.stderr"
sleep 3
ingress rule-only "$media_b"
mark rule-only
sleep 3
mark revoke
ingress revoked
mark revoked
sleep 3

step "the range at worker-b"
give worker-b "$rec_b" "$(sha256sum <"$out/revoked.json" | cut -d' ' -f1)" || stop_at add-block
ingress to-worker-b "$media_b"
mark forwarded
sleep 3
mark late-end
touch "$out/late-stop"
wait "$late" || fail "the old flow was not sent to the end; see $out/late.stderr"
g2_relay voip-ns2 relay-2 worker-b || stop_at relay

step "a call through relay-2"
rc=0
call new ua-c ua-d || rc=$?
echo "$rc" >"$out/new.exit"
k get endpointownerships -o json >"$out/records-end.json"
k get addresspartitions -o json >"$out/partitions.json"
labcap_stop
step "done"
