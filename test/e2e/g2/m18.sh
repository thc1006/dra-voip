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

# Usage: [M18_PART=worker|ng02|ng03|keys|bridge] test/e2e/g2/m18.sh OUT_DIR
#
# M18's worker variant of docs/cases/g2.md, on kind or on the lab as
# workerdrv.sh picks. The worker access rules of nftrules -access go
# into table inet dravoip on relay-1's and relay-2's nodes for the run,
# and come out again on every way out. Each worker's table is listed
# before, once installed, after the tests and once removed. With
# M18_PART=ng03, NG03's run: no pings and no listener, but an offer and
# its delete through relay-1's gate, sent with L4's ngsend from Kamailio's
# node, and the gate's journal after them. With M18_PART=keys, M18's keys
# variant: no pings, connections or listener, but offers with wrong dra-*
# keys to relay-1's gate, one with those of relay-s, a relay drained
# before. With M18_PART=ng02, on the lab only, whose captures have the
# gate's requests to RTPengine, NG02's run: with relay-s drained as in
# keys, an offer, the offers of ngsend's ng02 template, the first offer's
# request ID again with another SDP, and the call's delete, in this order
# through relay-1's gate. With M18_PART=bridge, on the lab only, M18's
# bridge variant: RTP from ua-1 to relay-1's gate, forged with Kamailio's
# source and then from ua-1's own address, read at the lab host's bridge
# table and on worker-a's tap. OUT_DIR gets what M18, NG02 or NG03 in
# test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
part=${M18_PART:-worker}
[[ $part != bridge || -n ${STAGE:-} ]] || fail "M18's bridge variant needs the lab's bridge"
[[ $part != ng02 || -n ${STAGE:-} ]] || fail "NG02 needs the lab's captures"
[[ $part != bridge ]] || command -v tcpdump >/dev/null || fail "M18's bridge variant needs tcpdump on the lab host"

# nftrules runs the stage's build on the lab, the source on kind.
nftrules() {
  if [[ -n ${STAGE:-} ]]; then
    "$STAGE/bin/nftrules" "$@"
  else
    (cd "$here/../../.." && go run ./hack/kind/nftrules "$@")
  fi
}

# list NODE WHEN keeps NODE's table in nft-NODE-WHEN.json.
list() { node_sh "$1" "nft -j list table inet dravoip" >"$out/nft-$1-$2.json"; }

# load NODE FILE [ARG...] gives nft on NODE the batch FILE with ARGs.
load() {
  node_sh "$1" "nft ${*:3} -f - <<'BATCH'
$(cat "$out/$2")
BATCH"
}

unload() { load "$1" "remove-$1.batch" && list "$1" removed; }

# epoch_of UID prints the epoch of the RelayEpoch of claim UID.
epoch_of() { kc get relayepochs -o json | jq -r --arg c "$1" 'first(.items[] | select(.spec.claimUID == $c)) | .spec.epoch'; }

ended() { kc get relayepochs -o json | jq -e --arg c "$1" 'any(.items[]; .spec.claimUID == $c and .status.node.phase == "Ended")' >/dev/null; }

ready() { kc get -n voip-ns1 pod "$1" -o json | jq -e 'any(.status.conditions[]?; .type == "Ready" and .status == "True")' >/dev/null; }

# attr DEVICE NAME prints attribute NAME of DEVICE in slices.json.
attr() { jq -r --arg d "$1" --arg a "$2" '[.items[].spec.devices[] | select(.name == $d)][0].attributes[$a] | .int // .string' "$out/slices.json"; }

# The jq function sdp(PORT) is an offer's SDP.
# shellcheck disable=SC2016 # jq's own
sdp='def sdp($port): "v=0\r\no=- 1 1 IN IP4 192.0.2.1\r\ns=-\r\nc=IN IP4 192.0.2.1\r\nt=0 0\r\nm=audio \($port) RTP/AVP 0\r\n";'

drv_up
step "Kamailio and the workers"
kc get deployment -n kamailio kamailio -o json >"$out/kamailio.json"
listen=$(jq -r '.spec.template.spec.containers[] | select(.name == "kamailio") | .args[] | select(startswith("udp:")) | ltrimstr("udp:")' \
  "$out/kamailio.json")
[[ $listen == *:* ]] || fail "no udp listen address in Kamailio's arguments"
kc get endpointownerships -o json >"$out/endpointownerships.json"
# nftrules reads the objects, not a list of them.
jq -c '.items[]' "$out/endpointownerships.json" >"$out/nftrules-in.jsonl"
workers=()
for r in voip-ns1/relay-1 voip-ns2/relay-2; do
  workers+=("$(kc get -n "${r%/*}" pod "${r#*/}" -o json | jq -r .spec.nodeName)")
done

step "the access rules on ${workers[*]}"
for w in "${workers[@]}"; do
  list "$w" before
  nftrules -node "$w" -access "${listen%:*}" <"$out/nftrules-in.jsonl" >"$out/access-$w.batch"
  nftrules -node "$w" -remove <"$out/nftrules-in.jsonl" >"$out/remove-$w.batch"
  at_exit "unload $w"
  load "$w" "access-$w.batch" -c
  load "$w" "access-$w.batch"
  list "$w" installed
done

step "relay-1's gate and backend"
claim=$(kc get -n voip-ns1 pod relay-1 -o json | jq -r '.status.resourceClaimStatuses[0].resourceClaimName')
device=$(kc get -n voip-ns1 resourceclaim "$claim" -o json | jq -r '.status.allocation.devices.results[0].device')
kc get resourceslices -o json >"$out/slices.json"
gate=$(attr "$device" localIP) gport=$(attr "$device" gateIngressPort) bport=$(attr "$device" relayBackendPort)
jq -n --arg d "$device" --arg w "${workers[0]}" --arg ip "$gate" --argjson g "$gport" --argjson b "$bport" \
  '{device: $d, worker: $w, gateIP: $ip, gatePort: $g, backendPort: $b}' >"$out/relay-1-block.json"

step "Kamailio's sockets and routes, and the pings to relay-1's gate"
knode=$(kc get pod -n kamailio -l app.kubernetes.io/name=kamailio -o json | jq -r '.items[0].spec.nodeName')
# PROC_ROOT keeps ss off sock_diag, which would load kernel modules.
node_sh "$knode" "PROC_ROOT=/proc ss -Huanp | grep kamailio" >"$out/kamailio-sockets.txt"
for w in "${workers[@]}"; do
  ip=$(jq -r --arg w "$w" '[.items[] | select(.spec.nodeName == $w) | .spec.devices[0].attributes.localIP.string][0]' "$out/slices.json")
  node_sh "$knode" "ip -o route get $ip" >>"$out/routes-kamailio.txt"
done
if [[ $part == worker ]]; then
  ng_ping "$knode" "${listen%:*}" "$gate" "$gport" ping-control.txt
  # A UA's host on the lab; relay-2's node, from any address, on kind.
  foreign=(ua-1 10.77.0.21)
  [[ -n ${STAGE:-} ]] || foreign=("${workers[1]}" 0.0.0.0)
  ng_ping "${foreign[@]}" "$gate" "$gport" ping-foreign.txt
fi

uid=$(kc get -n voip-ns1 resourceclaim "$claim" -o json | jq -r .metadata.uid)
epoch=$(epoch_of "$uid")

if [[ $part == @(worker|ng03) ]]; then
  step "connections to relay-1's backend"
  node_sh "${workers[0]}" "$connect; connect $bport" >"$out/connect-root.txt"
  node_sh "${workers[0]}" "$connect; connect $bport 65534" >"$out/connect-nobody.txt"
  # port-forward dials from the runtime, as root.
  local_port=$((20000 + RANDOM % 10000))
  bg kc port-forward -n voip-ns1 pod/relay-1 "$local_port:$bport" >"$out/portforward.log" 2>&1
  # kubectl also forwards from [::1] alone, when another program has the
  # port on 127.0.0.1, where connect goes.
  if try_await 30 grep -q "^Forwarding from 127\.0\.0\.1:" "$out/portforward.log"; then
    eval "$connect"
    connect "$local_port" >"$out/connect-port-forward.txt"
  else
    # The judge voids an error.
    step "no port-forward on $local_port within 30 s"
    echo "error no port-forward" >"$out/connect-port-forward.txt"
  fi
fi

if [[ $part == worker ]]; then
  step "a listener of another user on the free block's backend"
  free=$(jq -r --arg n "${workers[0]}" --arg d "$device" '[.items[] | select(.spec.nodeName == $n) | .spec.devices[] | select(.name != $d)][0].attributes.relayBackendPort.int' \
    "$out/slices.json")
  # Kernel 6.12 drops the listener's own SYN-ACK too, so the connect itself times out.
  hold "${workers[0]}" echo "$free" listener.log 65534
  await 30 "the listener" grep -qx "echo [0-9]*" "$out/listener.log"
  node_sh "${workers[0]}" "$connect; connect $free 10001" >"$out/echo.txt"
fi

if [[ $part == ng03 ]]; then
  step "an offer and its delete through relay-1's gate"
  call=ng03-$RANDOM$RANDOM
  jq -nc --arg c "$call" --arg u "$uid" --arg e "$epoch" "$sdp"'[["dra-proto", "2"], ["dra-claim-uid", $u], ["dra-relay-epoch", $e]] as $dra |
    {name: "offer", entries: ([["command", "offer"], ["call-id", $c], ["from-tag", "ng03"],
      ["sdp", sdp(30000)]] + $dra + [["dra-request-id", "ng03-offer"]])},
    {name: "delete", at: "500ms", entries: ([["command", "delete"], ["call-id", $c], ["from-tag", "ng03"]] + $dra + [["dra-request-id", "ng03-delete"]])}' \
    >"$out/ng03-requests.json"
  jq -n --arg c "$call" '{callID: $c, offerID: "ng03-offer", deleteID: "ng03-delete"}' >"$out/ng03.json"
  send ng03-requests.json "$call"
  echo "$unsent" >"$out/ng03-unsent.txt"
  journal "${workers[0]}" "$uid" ng.journal || step "relay-1's journal was not read"
fi

if [[ $part == @(keys|ng02) ]]; then
  step "relay-s on the free block of relay-1's node, drained"
  jq -n --arg n "${workers[0]}" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: "relay-s", namespace: "voip-ns1"},
    spec: {nodeNames: [$n]}}' | kc create -f - >/dev/null
  await 300 "Ready relay-s" ready relay-s
  kc get -n voip-ns1 pod relay-s -o json >"$out/relay-s.json"
  uid_s=$(kc get -n voip-ns1 resourceclaim "$(jq -r '.status.resourceClaimStatuses[0].resourceClaimName' "$out/relay-s.json")" -o json | jq -r .metadata.uid)
  epoch_s=$(epoch_of "$uid_s")
  jq -n --arg uid "$(jq -r .metadata.uid "$out/relay-s.json")" --arg user "$(kc auth whoami -o jsonpath='{.status.userInfo.username}')" \
    '{apiVersion: "dra.voip/v1alpha1", kind: "RelayDrain", metadata: {name: "m18-keys"},
      spec: {target: {relay: {namespace: "voip-ns1", name: "relay-s", uid: $uid}}, requester: $user}}' | kc create -f - >/dev/null
  await 300 "relay-s's epoch Ended" ended "$uid_s"
fi

if [[ $part == keys ]]; then
  step "offers with wrong keys to relay-1's gate"
  # Each breaks one rule of the gate's key check, or is a drained relay's.
  jq -nc --arg u "$uid" --arg e "$epoch" --arg us "$uid_s" --arg es "$epoch_s" --arg r "$RANDOM$RANDOM" "$sdp"'
    def offer($name; $dra): {name: $name, entries: ([["command", "offer"], ["call-id", "keys-\($name)-\($r)"], ["from-tag", "keys"],
      ["sdp", sdp(30000)]] + $dra)};
    offer("missing"; [["dra-proto", "2"], ["dra-claim-uid", $u], ["dra-relay-epoch", $e]]),
    offer("repeated"; [["dra-proto", "2"], ["dra-claim-uid", $u], ["dra-relay-epoch", $e], ["dra-request-id", "k1"], ["dra-request-id", "k2"]]),
    offer("proto"; [["dra-proto", "3"], ["dra-claim-uid", $u], ["dra-relay-epoch", $e], ["dra-request-id", "k3"]]),
    offer("forged"; [["dra-proto", "2"], ["dra-claim-uid", "00000000-0000-4000-8000-000000000000"], ["dra-relay-epoch", $e], ["dra-request-id", "k4"]]),
    offer("stale"; [["dra-proto", "2"], ["dra-claim-uid", $us], ["dra-relay-epoch", $es], ["dra-request-id", "k5"]])' >"$out/keys-requests.json"
  send keys-requests.json
  echo "$unsent" >"$out/keys-unsent.txt"
  journal "${workers[0]}" "$uid" ng.journal || step "relay-1's journal was not read"
fi

if [[ $part == ng02 ]]; then
  step "an offer, NG02's bad offers and the delete through relay-1's gate"
  "$STAGE/bin/ngsend" -template ng02 -claim "$uid" -epoch "$epoch" -other-claim "$uid_s" -other-epoch "$epoch_s" >"$out/ng02-template.json"
  call=ng02-$RANDOM$RANDOM
  jq -nc --arg c "$call" --arg u "$uid" --arg e "$epoch" --slurpfile bad "$out/ng02-template.json" "$sdp"'
    [["dra-proto", "2"], ["dra-claim-uid", $u], ["dra-relay-epoch", $e]] as $dra |
    def offer($name; $port): {name: $name, entries: ([["command", "offer"], ["call-id", $c], ["from-tag", "ng02"], ["sdp", sdp($port)]] +
      $dra + [["dra-request-id", "\($c)-offer"]])};
    offer("offer"; 30000), ($bad[] | del(.at)), offer("reused"; 30002),
    {name: "delete", entries: ([["command", "delete"], ["call-id", $c], ["from-tag", "ng02"]] + $dra + [["dra-request-id", "\($c)-delete"]])}' \
    >"$out/ng02-requests.json"
  send ng02-requests.json "$call"
  echo "$unsent" >"$out/ng02-unsent.txt"
  journal "${workers[0]}" "$uid" ng.journal || step "relay-1's journal was not read"
fi

# shellcheck disable=SC2024 # the listings and the capture are the runner's files
if [[ $part == bridge ]]; then
  step "forged and foreign RTP from ua-1 to relay-1's gate"
  [[ -x $STAGE/bin/injector ]] || fail "no injector in the stage"
  sudo -n nft -j list table bridge dravoip_lab >"$out/bridge-before.json"
  bg sudo -n tcpdump -i lm-worker-a --immediate-mode -B 16384 -s 0 -U -w - >"$out/lm-worker-a.pcap" 2>"$out/tcpdump.err"
  tap=${drv_pids[-1]}
  await 10 "tcpdump on lm-worker-a" grep -q "listening on" "$out/tcpdump.err"
  node_put ua-1 "$STAGE/bin/injector" /tmp/injector
  node_sh ua-1 "/tmp/injector forge -from $listen -to $gate:$gport -ssrc 24301 -seq 0 -ts 0 -duration 200ms" >"$out/injector-forge.txt"
  node_sh ua-1 "/tmp/injector foreign -from 10.77.0.21 -to $gate:$gport -duration 200ms" >"$out/injector-foreign.txt"
  sudo -n nft -j list table bridge dravoip_lab >"$out/bridge-after.json"
  stop "$tap"
  await 10 "the counts of the capture on lm-worker-a" grep -q "dropped by kernel" "$out/tcpdump.err"
fi

step "what the rules left"
# A worker without the table fails the listing, which M18 judges.
for w in "${workers[@]}"; do list "$w" tested || step "no table of $w listed after the tests"; done
mkdir -p "$out/objects"
kc get blockquarantines -o json >"$out/objects/blockquarantines.json"
step "done"
