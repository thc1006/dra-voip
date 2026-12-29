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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/proxylab.sh OUT_DIR 3<LAB_LOCK
#
# PROXY, two calls whose caller is behind a SIP proxy, on the G2 path that
# hack/lab/g3.sh installed. ua-a runs behind a NAT on ua-1, and beside the
# NAT there runs proxy.cfg in the Kamailio image of cp, which ua-a sends
# its SIP through; its RTP goes through the NAT. Both calls go through
# relay-1 on worker-a: ua-a ends the first and ua-b the second. Then the
# driver deletes relay-1's Pod and waits up to 300 s for its block to be
# Available or Quarantined. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge PROXY OUT_DIR reads.

# Commands for the VMs and for wait_for expand there, not here.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=hack/lab/lib.sh
. "$here/../../../hack/lab/lib.sh"

# ended: worker-a's dra-voip-node logged that $block, once Cleaning, was
# Available or Quarantined.
ended() {
  node_log worker-a | sed -n 's/^dravoip-event //p' | jq -s -e --arg b "$block" '
    map(select(.kind == "block-state" and .data.block == $b) | .data) | (map(.to) | index("Cleaning")) as $c |
    $c != null and any(.[$c:][]; .to == "Available" or .to == "Quarantined")'
}

# start_proxy runs proxy.cfg on ua-1 from the image of the Kamailio on cp.
# The chart names it NAME:TAG@DIGEST, and containerd has it as NAME@DIGEST.
start_proxy() {
  local ref img=localhost/dra-voip/sip-proxy:lab
  ref=$(k get -n kamailio pod -l app.kubernetes.io/name=kamailio -o json |
    jq -er '.items[0].spec.containers[] | select(.name == "kamailio").image | sub(":[^:/@]+@"; "@")')
  on "$cp" "sudo ctr -n k8s.io images tag --force $ref $img >/dev/null && sudo ctr -n k8s.io images export --platform linux/amd64 - $img" </dev/null |
    on "$ua1" 'sudo podman load -q >/dev/null'
  put "$ua1" "$here/proxy.cfg" /tmp/proxy.cfg
  on "$ua1" "sudo podman run -d --name dravoip-proxy --network host -v /tmp/proxy.cfg:/proxy.cfg:ro $img -f /proxy.cfg -M 16 >/dev/null" </dev/null
}

# ua VM CALL UA SCRIPT PREFIX ARG... runs the scripted UA of CALL on VM,
# with SCRIPT unless it is empty, behind the command PREFIX, and keeps what
# it writes in OUT/CALL/UA. After 120 s it ends a UA whose call never came.
ua() {
  local d=/tmp/$2-$3
  on "$1" "mkdir $d && cat >$d.json" <<<"$4"
  on "$1" "sudo $5 timeout 120 /tmp/sipua -ua $3 -out $d ${4:+-script $d.json} ${*:6}" </dev/null || log "$3 of $2 failed"
  mkdir -p "$out/$2/$3"
  on "$1" "sudo tar -C $d -c ." </dev/null | tar -C "$out/$2/$3" -x
}

# call NAME CALLER_SCRIPT CALLEE_SCRIPT has ua-a call ua-b.
call() {
  log "the call $1"
  ua "$ua2" "$1" ua-b "$3" "" -addr 10.77.0.22:5060 -proxy 10.77.0.10:5060 -tone 1 &
  wait_for 30 "on $ua2 'test -e /tmp/$1-ua-b/sip.log' </dev/null"
  ua "$ua1" "$1" ua-a "$2" "ip netns exec dravoip-lab-uanat" -addr 10.77.1.21:5060 -proxy 10.77.1.2:5060 -tone 0
  wait
}

g2_relay voip-ns1 relay-1 worker-a
block=$(claim voip-ns1 relay-1 | jq -r '.status.allocation.devices.results[0].device')
echo "$block" >"$out/block"
log "the NAT and the proxy"
"$state/bin/current/labctl" ua-nat-up -state "$state" -lock-fd 3
start_proxy
for vm in "$ua1" "$ua2"; do put "$vm" "$stage/bin/sipua" /tmp/sipua; done
invite='{"id": "call", "action": "invite", "to": "sip:ua-b@10.77.0.22"}' answer='{"id": "answer", "action": "answer"}' bye='{"id": "end", "action": "bye", "delay": "5s"}'
call caller-bye "[$invite, $bye]" ""
call callee-bye "[$invite]" "[$answer, $bye]"
on "$ua1" 'sudo podman logs dravoip-proxy 2>&1' </dev/null >"$out/proxy.log"
k logs -n kamailio deploy/kamailio -c kamailio >"$out/kamailio.log"
log "relay-1's end"
k delete -n voip-ns1 pod/relay-1 --wait=false
wait_for 300 ended || true
node_log worker-a >"$out/node-worker-a.log"
k get blockquarantines -o json >"$out/blockquarantines.json"
log "done"
