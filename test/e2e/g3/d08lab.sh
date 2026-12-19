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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/d08lab.sh OUT_DIR 3<LAB_LOCK
#
# D08's node-pod-deleted on the lab, as hack/demo/handover.sh runs it on
# kind, on the G2 path that hack/lab/g3.sh installed with one block on
# each worker. relay-a on worker-a is the only candidate, and relay-b,
# which only worker-a may run, waits Pending for its block. During
# relay-a's call of 60 s, once both sides' media reach it,
# dra-voip-node's Pod on worker-a is replaced, its new Pod is Ready, and
# relay-a's identity is read before and after. Then relay-a's Pod is
# deleted, relay-b gets its block on worker-a, and a call of 20 s goes
# through relay-b; voip-controller must not make relay-a again for
# D08_SETTLE seconds, 30 by default, as on kind. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge D08 OUT_DIR reads; steps.txt has demo.sh's step
# lines, and on a failure the reason and the step it stopped at, as
# handover.sh leaves them. handover.sh's other summary snapshots, its
# checks of the node's log and its timeline, which the judge does not
# read, are left out.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?} settle=${D08_SETTLE:-30}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"

current=start
step() {
  current=$1
  echo "demo: $1" >>"$out/steps.txt"
}
fail() {
  echo "demo: $*" >>"$out/steps.txt"
  exit 1
}
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
media() { (($(k logs -n voip-ns1 relay-a -c relay | grep -c 'Confirmed peer address') >= 4)); }
unschedulable() {
  k get -n voip-ns2 pod relay-b -o json | jq -e '.spec.nodeName == null and any(.status.conditions[]?;
    .type == "PodScheduled" and .reason == "Unschedulable" and (.message | contains("cannot allocate all claims")))'
}
# heard FILE: in run.json FILE, every RTP packet each side sent reached
# the other side through the relay.
heard() { jq -e '[.directions[].loss.endToEnd | .denominator > 0 and .lost == 0] | length == 2 and all' "$1" >/dev/null; }

# identity NS POD prints what relay POD on worker-a keeps while it runs,
# as handover.sh reads it on kind: its RelayEpoch, the taints its block
# is published with, the PID and start time of voip-relay and of its
# child RTPengine, and the inode of voip-relay's one UDP socket, the gate.
identity() {
  local c id
  c=$(claim "$1" "$2")
  k get relayepochs -o json | jq -r --arg c "$(jq -r .metadata.uid <<<"$c")" \
    '.items[] | select(.spec.claimUID == $c) | "epoch \(.metadata.name) \(.spec.epoch)"'
  k get resourceslices -o json | jq -r --arg d "$(jq -r '.status.allocation.devices.results[0].device' <<<"$c")" \
    '.items[] | select(.spec.nodeName == "worker-a") | .spec.devices[] | select(.name == $d) |
      "taints \([.taints[]? | "\(.key)=\(.value)"] | join(","))"'
  id=$(k get -n "$1" pod "$2" -o jsonpath='{.status.containerStatuses[?(@.name=="relay")].containerID}')
  on "$a" "sudo sh -s ${id#containerd://}" <<'EOF'
start() { sed "s/.*) //" "/proc/$1/stat" | cut -d" " -f20; }
pid=$(crictl inspect -o go-template --template "{{.info.pid}}" "$1")
echo "relay $pid $(start "$pid")"
for c in $(cat /proc/"$pid"/task/*/children); do
  if [ "$(cat "/proc/$c/comm")" = rtpengine ]; then echo "rtpengine $c $(start "$c")"; fi
done
socks=" $(for f in /proc/"$pid"/fd/*; do readlink "$f"; done | sed -n "s/^socket:\[\([0-9]*\)\]$/\1/p" | tr "\n" " ")"
while read -r _ _ _ _ _ _ _ _ _ inode _; do
  case $socks in *" $inode "*) echo "gate $inode" ;; esac
done <"/proc/$pid/net/udp"
EOF
}

call=
# g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
# placed: relay-b's claim has a device and its Pod a node.
placed() {
  claim voip-ns2 relay-b | jq -e '.status.allocation.devices.results[0].device != null' &&
    [[ -n $(k get -n voip-ns2 pod relay-b -o jsonpath='{.spec.nodeName}') ]]
}

# shellcheck disable=SC2329 # the trap calls it
finish() {
  local rc=$?
  if ((rc != 0)); then echo "demo: stopped at: $current" >>"$out/steps.txt"; fi
  [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true
}
trap finish EXIT
: >"$out/marks.tsv"

step "relay-a"
g2_relay voip-ns1 relay-a worker-a
device=$(claim voip-ns1 relay-a | jq -er '.status.allocation.devices.results[0].device')

step "relay-b waits"
g2_relay voip-ns2 relay-b worker-a nowait
wait_for 60 unschedulable || fail "relay-b is not Pending for want of a block"
claim voip-ns2 relay-b | jq -e '.status.allocation == null' >/dev/null || fail "relay-b's claim is allocated"
mark relay-b-pending
# relay-b waits for relay-a's block alone: worker-b's is free.
k get resourceslices -o json | jq -e 'all(.items[] | select(.spec.nodeName == "worker-b") | .spec.devices[]; (.taints // []) == [])' >/dev/null ||
  fail "the block of worker-b is not free"

step "the call through relay-a and the restart of dra-voip-node"
g2_call call-a 60s &
call=$!
wait_for 120 media || fail "the media of both sides did not reach relay-a"
identity voip-ns1 relay-a >"$out/identity-before.txt"
mark identity-before
mark node-delete
node_restart worker-a 300 || fail "dra-voip-node on worker-a did not register again in the same boot"
# Registered is not Ready: the new Pod is Ready once it has published its slices.
k wait -n dra-voip-system --for=condition=Ready "$(node_pod worker-a)" --timeout=120s || fail "dra-voip-node's new Pod on worker-a is not Ready"
mark node-ready
identity voip-ns1 relay-a >"$out/identity-after.txt"
mark identity-after
wait "$call"
call=
heard "$out/call-a/run.json" || fail "packets of the call through relay-a were lost; see $out/call-a/run.json"
for f in epoch taints relay rtpengine gate; do
  (($(grep -c "^$f " "$out/identity-before.txt") == 1)) || fail "relay-a has not one $f; see $out/identity-before.txt"
done
diff "$out/identity-before.txt" "$out/identity-after.txt" >&2 || fail "relay-a changed in the restart of dra-voip-node"

step "relay-a's end"
k logs -n voip-ns1 relay-a -c relay >"$out/relay-a.log"
mark relay-a-delete
k delete -n voip-ns1 pod/relay-a --wait=false
wait_for 180 placed || fail "relay-b has no device and node within 180 s"
k wait -n voip-ns1 --for=delete pod/relay-a --timeout=60s
for _ in $(seq $((settle / 2))); do
  [[ -z $(k get -n voip-ns1 pod relay-a --ignore-not-found -o name) ]] || fail "voip-controller created relay-a again"
  sleep 2
done

step "relay-b takes the block"
k wait -n voip-ns2 --for=condition=Ready pod/relay-b --timeout=120s || fail "relay-b is not Ready"
node=$(k get -n voip-ns2 pod relay-b -o jsonpath='{.spec.nodeName}')
claimb=$(claim voip-ns2 relay-b)
got=$(jq -r '.status.allocation.devices.results[0].device' <<<"$claimb")
[[ $node == worker-a && $got == "$device" ]] || fail "relay-b runs on $node with $got, not on worker-a with $device"
mkdir -p "$out/summary"
k get endpointownerships,relayepochs,resourceslices -o json >"$out/summary/4-relay-b.json"

step "the call through relay-b"
# shellcheck disable=SC2034 # wait_for reads it
uid=$(jq -r .metadata.uid <<<"$claimb")
# shellcheck disable=SC2016 # wait_for evaluates it
wait_for 120 'candidate "$uid"' || fail "relay-b's set is not a candidate"
g2_call call-b 20s
heard "$out/call-b/run.json" || fail "packets of the call through relay-b were lost; see $out/call-b/run.json"
k logs -n voip-ns2 relay-b -c relay >"$out/relay-b.log"
step "done"
