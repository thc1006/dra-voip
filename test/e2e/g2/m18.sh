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

# Usage: test/e2e/g2/m18.sh OUT_DIR
#
# M18's worker variant of docs/cases/g2.md, on kind or on the lab as
# workerdrv.sh picks. The worker access rules of nftrules -access go
# into table inet dravoip on relay-1's and relay-2's nodes for the run,
# and come out again on every way out. Each worker's table is listed
# before, once installed, after the tests and once removed. OUT_DIR gets
# what M18 in test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"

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

# The node's shell function connect PORT [USER] connects as USER, or as
# root, to 127.0.0.1:PORT, sends an NG ping and prints what came back:
# "timeout" when the connection or the reply took over 3 s.
# shellcheck disable=SC2016 # the node's shell expands it
connect='connect() {
  local as=() rc=0
  [[ -z ${2:-} ]] || as=(setpriv --reuid "$2" --regid "$2" --clear-groups)
  "${as[@]}" timeout 3 bash -c "exec 3<>/dev/tcp/127.0.0.1/$1 && echo c1 d7:command4:pinge >&3 && read -r -t 2 l <&3; echo \${l:-timeout}" || rc=$?
  ((rc == 0)) || { ((rc == 124)) && echo timeout || echo "error $rc"; }
}'

# attr DEVICE NAME prints attribute NAME of DEVICE in slices.json.
attr() { jq -r --arg d "$1" --arg a "$2" '[.items[].spec.devices[] | select(.name == $d)][0].attributes[$a] | .int // .string' "$out/slices.json"; }

drv_up
step "Kamailio and the workers"
kc get deployment -n kamailio kamailio -o json >"$out/kamailio.json"
listen=$(jq -r '.spec.template.spec.containers[] | select(.name == "kamailio") | .args[] | select(startswith("udp:")) | ltrimstr("udp:")' \
  "$out/kamailio.json")
[[ $listen == *:* ]] || fail "no udp listen address in Kamailio's arguments"
kc get endpointownerships -o json | jq -c '.items[]' >"$out/endpointownerships.json"
workers=()
for r in voip-ns1/relay-1 voip-ns2/relay-2; do
  workers+=("$(kc get -n "${r%/*}" pod "${r#*/}" -o json | jq -r .spec.nodeName)")
done

step "the access rules on ${workers[*]}"
for w in "${workers[@]}"; do
  list "$w" before
  nftrules -node "$w" -access "${listen%:*}" <"$out/endpointownerships.json" >"$out/access-$w.batch"
  nftrules -node "$w" -remove <"$out/endpointownerships.json" >"$out/remove-$w.batch"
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
node_sh "$knode" "ss -Huanp | grep kamailio" >"$out/kamailio-sockets.txt"
for w in "${workers[@]}"; do
  ip=$(jq -r --arg w "$w" '[.items[] | select(.spec.nodeName == $w) | .spec.devices[0].attributes.localIP.string][0]' "$out/slices.json")
  node_sh "$knode" "ip -o route get $ip" >>"$out/routes-kamailio.txt"
done
ng_ping "$knode" "${listen%:*}" "$gate" "$gport" ping-control.txt
# A UA's host on the lab; relay-2's node, from any address, on kind.
foreign=(ua-1 10.77.0.21)
[[ -n ${STAGE:-} ]] || foreign=("${workers[1]}" 0.0.0.0)
ng_ping "${foreign[@]}" "$gate" "$gport" ping-foreign.txt

step "connections to relay-1's backend"
node_sh "${workers[0]}" "$connect; connect $bport" >"$out/connect-root.txt"
node_sh "${workers[0]}" "$connect; connect $bport 65534" >"$out/connect-nobody.txt"
# port-forward dials from the runtime, as root.
local_port=$((20000 + RANDOM % 10000))
bg kc port-forward -n voip-ns1 pod/relay-1 "$local_port:$bport" >"$out/portforward.log" 2>&1
await 30 "port-forward on $local_port" grep -q "^Forwarding from" "$out/portforward.log"
eval "$connect"
connect "$local_port" >"$out/connect-port-forward.txt"

step "a listener of another user on the free block's backend"
free=$(jq -r --arg n "${workers[0]}" --arg d "$device" '[.items[] | select(.spec.nodeName == $n) | .spec.devices[] | select(.name != $d)][0].attributes.relayBackendPort.int' \
  "$out/slices.json")
# Kernel 6.12 drops the listener's own SYN-ACK too, so the connect itself times out.
hold "${workers[0]}" echo "$free" listener.log 65534
await 30 "the listener" grep -qx "echo [0-9]*" "$out/listener.log"
node_sh "${workers[0]}" "$connect; connect $free 10001" >"$out/echo.txt"

step "what the rules left"
for w in "${workers[@]}"; do list "$w" tested; done
mkdir -p "$out/objects"
kc get blockquarantines -o json >"$out/objects/blockquarantines.json"
step "done"
