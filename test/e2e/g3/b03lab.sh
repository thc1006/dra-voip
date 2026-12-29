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

# Usage: B03_MODE=MODE KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/b03lab.sh OUT_DIR 3<LAB_LOCK
#
# B03 on the lab: KubeVoIP's relays on the workers of ours, on an install
# of hack/lab/g3.sh with its options relays and kubevoip for the MODE
# service, or kubevoip=hostnetwork for hostnetwork. relay-1 is deleted, so
# a call through our Kamailio is on relay-2, on worker-b. While it runs, a
# relay of KubeVoIP is added on worker-b and removed; in hostnetwork
# KubeVoIP is also asked for one more, which no worker has a free port
# for, and OUT_DIR/scheduling.json gets its FailedScheduling events. Then
# a call runs through KubeVoIP while relay-3 on worker-a and relay-4 on
# worker-b are added and removed, as either worker may carry it. Each
# change comes B03_BEFORE seconds, 30 by default, after its call began,
# and the call goes on for B03_AFTER seconds, 30 by default, after it.
#
# OUT_DIR/ours and OUT_DIR/kubevoip have the calls, with the time of each
# step of the change in changes.tsv, the longest gaps from its first step
# on in gaps.json, and in sockets the UDP sockets on each worker and in the
# KubeVoIP relays there, before the call and with the relay added.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=hack/lab/kubevoip.sh
. "$root/hack/lab/kubevoip.sh"
# shellcheck source=test/e2e/g3/callslib.sh
. "$root/test/e2e/g3/callslib.sh"
before=${B03_BEFORE:-30} after=${B03_AFTER:-30} mode=${B03_MODE:-} ns=voip-ns1
case $mode in
service) had=2 ;;
hostnetwork) had=1 ;;
*) echo "b03lab.sh: B03_MODE is service or hostnetwork, not $mode" >&2; exit 2 ;;
esac
trap calls_stop EXIT

# mark notes the time of a step of the change beside its call.
mark() { printf '%s\t%s\n' "$(date -u +%FT%T.%NZ)" "$1" >>"$out/changes.tsv"; }

# sockets WHEN writes sockets/WORKER-WHEN.txt beside the call for each worker: its
# UDP sockets, then those in the network namespace of each KubeVoIP relay.
sockets() {
  local w ip pod
  mkdir -p "$out/sockets"
  for w in worker-a worker-b; do
    ip=$a
    [[ $w == worker-a ]] || ip=$b
    {
      echo "# node $w"
      on "$ip" 'sudo ss -uanpH' </dev/null
      for pod in $(k get -n "$kv_ns" pods -l app.kubernetes.io/name=rtpengine --field-selector "spec.nodeName=$w,status.phase=Running" -o jsonpath='{.items[*].metadata.name}'); do
        echo "# pod $pod"
        on "$ip" "p=\$(sudo crictl pods --name '^$pod\$' --state ready -q) && c=\$(sudo crictl ps --pod \"\$p\" -q) &&
          sudo nsenter -t \"\$(sudo crictl inspect -o go-template --template '{{.info.pid}}' \"\$c\")\" -n ss -uanpH" </dev/null
      done
    } >"$out/sockets/$w-$1.txt"
  done
}

# resize N gives KubeVoIP N relays of 256 media ports each. In hostnetwork
# each advertises its node's address on lab-mgmt, which RTPengine binds to.
resize() {
  local network=''
  if [[ $mode == hostnetwork ]]; then
    network=$(jq -nc --argjson n "$1" --arg a "$a" --arg b "$b" \
      '{replicaOverrides: ([$a, $b, $a][:$n] | to_entries | map({replica: .key, externalAddress: .value}))}')
  fi
  k patch -n "$kv_ns" mediarelay relay --type merge \
    -p "{\"spec\": {\"replicas\": $1, \"media\": {\"end\": $((21999 + 256 * $1))}${network:+, \"network\": $network}}}"
}

# scheduling writes the FailedScheduling events of KubeVoIP's third relay
# and fails while there are none.
# shellcheck disable=SC2329 # wait_for calls it
scheduling() {
  k get -n "$kv_ns" events --field-selector reason=FailedScheduling -o json |
    jq '.items |= map(select(.involvedObject.name | startswith("relay-rtpengine-2-")))' >"$top/scheduling.json"
  jq -e '.items | length > 0' "$top/scheduling.json"
}

# no_pods N holds when KubeVoIP's relay N has no Pod left.
# shellcheck disable=SC2329 # wait_for calls it
no_pods() { k get -n "$kv_ns" pods -l "app.kubernetes.io/instance=relay-$1" -o json | jq -e '.items == []'; }

# shrink gives KubeVoIP as many relays as before. KubeVoIP keeps the
# Deployment and the Service of a relay that its MediaRelay no longer has,
# so shrink deletes them once the gateway has let go of that relay. The
# gateway starts again then. In hostnetwork it gets no reply from a relay on
# its own worker, so a taint keeps it off worker-a, where relay 0 runs.
shrink() {
  local i
  [[ $mode != hostnetwork ]] || k taint node worker-a "$kv_taint"
  resize "$had"
  wait_for 300 "kv_gateway $had"
  for ((i = had; i < 3; i++)); do
    k delete -n "$kv_ns" "deployment/relay-rtpengine-$i" "service/relay-rtpengine-$i"
    wait_for 180 "no_pods $i"
  done
  wait_for 300 "kv_replicas $had"
  [[ $mode != hostnetwork ]] || k taint node worker-a "$kv_taint-"
}

# answered holds when each relay of KubeVoIP has replied to its gateway.
# shellcheck disable=SC2329 # wait_for calls it
answered() {
  local pod
  pod=$(k get -n "$kv_ns" pods -l app.kubernetes.io/name=kamailio -o json | jq -r '.items[] | select(.metadata.deletionTimestamp == null).metadata.name')
  (($(k logs -n "$kv_ns" "$pod" | grep -c 'relay-rtpengine-.* found, support for it enabled') == had))
}

# kubevoip_changes has KubeVoIP add a relay on worker-b, and removes it.
kubevoip_changes() {
  k taint node worker-a "$kv_taint"
  mark "KubeVoIP is asked for a relay"
  resize "$((had + 1))"
  wait_for 300 "kv_replicas $((had + 1))"
  k taint node worker-a "$kv_taint-"
  k get -n "$kv_ns" pods -o json >"$out/pods-added.json"
  jq -e --arg p "relay-$had" 'any(.items[]; .metadata.labels["app.kubernetes.io/instance"] == $p and .spec.nodeName == "worker-b")' "$out/pods-added.json" >/dev/null
  mark "KubeVoIP added it"
  sockets added
  if [[ $mode == hostnetwork ]]; then
    mark "KubeVoIP is asked for a third relay"
    resize 3
    wait_for 120 scheduling
  fi
  mark "KubeVoIP is asked to remove it"
  shrink
  mark removed
}

# our_changes adds relay-3 on worker-a and relay-4 on worker-b and removes
# both.
our_changes() {
  local p
  mark "relay-3 and relay-4 are asked for"
  g2_relay "$ns" relay-3 worker-a
  g2_relay "$ns" relay-4 worker-b
  mark "relay-3 and relay-4 are added"
  sockets added
  mark "relay-3 and relay-4 are deleted"
  k delete -n "$ns" pod relay-3 relay-4 --wait=false
  for p in relay-3 relay-4; do wait_for 180 "relay_ended ${uids[$p]}"; done
  mark removed
}

# beside NAME CHANGES places a call into OUT_DIR/NAME and runs CHANGES
# while it goes on. The install has made OUT_DIR/kubevoip for its own files.
beside() {
  local out=$top/$1
  mkdir -p "$out"
  log "a call through $1"
  sockets before
  call_start
  sleep "$before"
  "$2"
  sleep "$after"
  call_end
}

top=$out
jq -n --arg mode "$mode" --argjson before "$before" --argjson after "$after" '{mode: $mode, before: $before, after: $after}' >"$out/plan.json"
uid=$(claim_uid "$ns" relay-1)
# A deleted Relay leaves its Pod, and a deleted Pod is not created again.
k delete -n "$ns" pod relay-1 --wait=false
wait_for 180 "relay_ended $uid"
beside ours kubevoip_changes
wait_for 60 answered
kv_login
# shellcheck disable=SC2034 # callslib.sh reads it
call_to=("${login[@]}" -number 102)
beside kubevoip our_changes
for d in ours kubevoip; do
  (cd "$root" && go run ./test/e2e/g3/cmd/expansion -since "$(head -1 "$out/$d/changes.tsv" | cut -f1)" -call call "$out/$d") >"$out/$d/gaps.json" ||
    log "$d/gaps.json lacks what could not be read"
done
log "done"
