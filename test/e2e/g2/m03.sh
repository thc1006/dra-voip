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

# Usage: test/e2e/g2/m03.sh OUT_DIR
#
# M03 of docs/cases/g2.md, on kind or on the lab as workerdrv.sh picks.
# relay-1 and relay-2 start on one worker: on the lab on worker-a, where
# the install must put both blocks, on kind on the first worker. The
# worker's sockets are listed while both relays are idle and while an
# offer sent through each relay's gate is open, between two listings of
# each relay's processes. Then the offers are deleted. OUT_DIR gets what
# M03 in test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# On kind only relay-1 starts with the cluster.
# shellcheck disable=SC2034 # g2_up reads it
g2_relays=1
# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
declare -A sandbox unsent_of

# listing P WHEN keeps in procs-P-WHEN.txt the processes of relay P's
# container, as one pass of samples.
# shellcheck disable=SC2016 # the node's shell expands it
listing() {
  node_sh "$node" "$procs"'
set -o pipefail
now=$(date +%s%N)
procs '"${sandbox[$1]}"' | sed "s/^/$now /"
rc=$?
echo "# at $now rc $rc"' >"$out/procs-$1-$2.txt"
}

# started P NS: relay P's container runs its rtpengine, as procs-P-before.txt lists.
started() {
  sandbox[$1]=$(node_sh "$node" "crictl pods --name $1 --namespace $2 --state ready -q") && [[ -n ${sandbox[$1]} ]] &&
    listing "$1" before && grep -q ' rtpengine$' "$out/procs-$1-before.txt"
}

# scan WHEN keeps the node's sockets and the status of ss in sockets-WHEN.txt.
# PROC_ROOT keeps ss off sock_diag, which would load kernel modules.
# shellcheck disable=SC2016 # the node's shell expands it
scan() {
  node_sh "$node" 'PROC_ROOT=/proc ss -H -a -n -p -O -A inet,unix; rc=$?; echo "# rc $rc"' >"$out/sockets-$1.txt"
}

# keys P sets gate, gport, uid and epoch, which send reads, to relay P's.
keys() {
  uid=$(jq -r .metadata.uid "$out/claim-$1.json")
  read -r gate gport epoch <<<"$(jq -r --arg c "$uid" --slurpfile eo "$out/endpointownerships.json" '
    first(.items[] | select(.spec.claimUID == $c)) as $re | first($eo[0].items[].spec.blocks[] | select(.name == $re.spec.block)) |
    "\(.gateIngress.bindIP) \(.gateIngress.port) \($re.spec.epoch)"' "$out/relayepochs.json")"
  [[ -n $epoch ]] || fail "no block of $1 in the RelayEpochs"
}

# request P COMMAND writes COMMAND-P.json, relay P's request COMMAND for
# call m03-P, with its keys.
request() {
  jq -nc --arg p "$1" --arg c "$2" --arg u "$uid" --arg e "$epoch" '{name: $c, entries: ([["command", $c], ["call-id", "m03-\($p)"], ["from-tag", "m03"]] +
    if $c == "offer" then [["sdp", "v=0\r\no=- 1 1 IN IP4 192.0.2.1\r\ns=-\r\nc=IN IP4 192.0.2.1\r\nt=0 0\r\nm=audio 30000 RTP/AVP 0\r\n"]] else [] end +
    [["dra-proto", "2"], ["dra-claim-uid", $u], ["dra-relay-epoch", $e], ["dra-request-id", "m03-\($p)-\($c)"]])}' >"$out/$2-$1.json"
}

# objects keeps the Pods and claims of both relays and the blocks they have.
objects() {
  local r p
  for r in voip-ns1/relay-1 voip-ns2/relay-2; do
    p=${r#*/}
    kc get -n "${r%/*}" pod "$p" -o json >"$out/$p.json"
    kc get -n "${r%/*}" resourceclaim "$(jq -r '.status.resourceClaimStatuses[0].resourceClaimName' "$out/$p.json")" -o json >"$out/claim-$p.json"
  done
  kc get relayepochs -o json >"$out/relayepochs.json"
  kc get endpointownerships -o json >"$out/endpointownerships.json"
}

# unready WHY ends the run with the objects, which may show why.
unready() {
  objects || true
  fail "$1"
}

drv_up
step "relay-1 and relay-2 on one worker"
if [[ -n ${STAGE:-} ]]; then
  g2_relay voip-ns1 relay-1 worker-a || fail "relay-1 is not Ready with a candidate set"
  g2_relay voip-ns2 relay-2 worker-a || unready "relay-2 is not Ready with a candidate set"
else
  add_relay voip-ns2 relay-2 "$worker"
  relays+=("voip-ns2 relay-2")
  kc wait -n voip-ns2 --for=condition=Ready pod/relay-2 --timeout=300s || unready "relay-2 is not Ready"
  try_await 120 candidate "$(claim voip-ns2 relay-2 | jq -r .metadata.uid)" || unready "no candidate set of relay-2 in Kamailio within 120 s"
fi
node=$(kc get -n voip-ns1 pod relay-1 -o json | jq -r .spec.nodeName)
objects
knode=$(kc get pod -n kamailio -l app.kubernetes.io/name=kamailio -o json | jq -r '.items[0].spec.nodeName')

step "the processes of both relays and RTPengine's argv"
for r in voip-ns1/relay-1 voip-ns2/relay-2; do
  p=${r#*/}
  await 60 "$p's rtpengine" started "$p" "${r%/*}"
  read -r pid ticks <<<"$(awk '$4 == "rtpengine" {print $2, $3; exit}' "$out/procs-$p-before.txt")"
  # Only while the PID is still the rtpengine listed; the end shows that the argv is whole.
  node_sh "$node" "read -r st </proc/$pid/stat && f=(\${st##*) }) && [[ \${f[19]} == $ticks ]] && cat /proc/$pid/cmdline && echo end" >"$out/cmdline-$p" || true
done

step "the sockets of $node, idle"
scan idle

step "an offer through each relay's gate"
for p in relay-1 relay-2; do
  keys "$p"
  request "$p" offer
  send "offer-$p.json" "" "ngsend-offer-$p"
  unsent_of[$p]=$unsent
done
for p in relay-1 relay-2; do
  jq -n --arg p "$p" --arg u "${unsent_of[$p]}" '{($p): {offerID: "m03-\($p)-offer", unsent: $u}}'
done | jq -s add >"$out/offers.json"

step "the sockets of $node with the offers open"
scan offers
for p in relay-1 relay-2; do listing "$p" after; done

step "the deletes and the journals"
for p in relay-1 relay-2; do
  keys "$p"
  request "$p" delete
  send "delete-$p.json" "m03-$p" "ngsend-delete-$p"
  [[ -z $unsent ]] || step "$p's delete was not sent: $unsent"
  journal "$node" "$uid" "ng-$p.journal" || step "$p's journal was not read"
done
node_log "$node" >"$out/node-end.log"
step "done"
