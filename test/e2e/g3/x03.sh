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

# Usage: X03_VARIANT=sigterm|sigkill test/e2e/g3/x03.sh OUT_DIR
#
# X03's check of a single voip-controller's restart on kind, on the cluster
# that hack/demo/demo.sh makes, with its CONTAINER_RUNTIME and DEMO_KEEP.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g3-x03 by default.
# relay-1 runs on the first worker, relay-2 on the second, and relay-3
# waits Pending. A call of 60 s goes through relay-1; once both sides'
# media reach it, sigterm deletes voip-controller's Pod and sigkill kills
# its process, and the run waits for voip-controller to be Ready again.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge X03 OUT_DIR reads: the
# variant, the call, marks.tsv, and before and after the restart
# voip-controller's Pods, the Pods and relay ledgers of the managed
# namespaces, the RelayEpochs, the slices and the BlockQuarantines.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-x03}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"
variant=${X03_VARIANT:?sigterm or sigkill}

# mark NAME records in OUT_DIR/marks.tsv when NAME happened.
mark() {
  printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"
}

controller() {
  "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller -o json
}

# state WHEN writes what the judge compares before and after the restart.
state() {
  controller >"$out/controller-$1.json"
  "${kubectl[@]}" get leases -n dra-voip-system -o json >"$out/leases-$1.json"
  "${kubectl[@]}" get pods -A -o json >"$out/relays-$1.json"
  "${kubectl[@]}" get configmaps -A --field-selector metadata.name=voip-relays-ledger -o json >"$out/ledgers-$1.json"
  for k in relayepochs resourceslices blockquarantines; do
    "${kubectl[@]}" get "$k" -o json >"$out/$k-$1.json"
  done
}

# media: RTPengine in relay-1 has confirmed both sides' RTP and RTCP.
media() {
  (($("${kubectl[@]}" logs -n "$ns" relay-1 -c relay | grep -c 'Confirmed peer address') >= 4))
}

# restarted OLD: one voip-controller Pod is Ready, and it is not OLD, the
# Pod's UID and restarts before.
restarted() {
  controller | jq -e --arg old "$1" '.items | length == 1 and (.[0] |
    "\(.metadata.uid) \([.status.containerStatuses[].restartCount] | add)" != $old and
    any(.status.conditions[]; .type == "Ready" and .status == "True"))' >/dev/null
}

restart() {
  wait_for 120 "media of both sides at relay-1" media
  state before
  local old
  old=$(controller | jq -r '.items[0] | "\(.metadata.uid) \([.status.containerStatuses[].restartCount] | add)"')
  mark restart
  case $variant in
    sigterm) "${kubectl[@]}" delete pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller --wait=false ;;
    sigkill)
      node=$(controller | jq -r '.items[0].spec.nodeName')
      "$runtime" exec "$node" pkill -KILL -x voip-controller
      ;;
    *) fail "X03_VARIANT $variant is not sigterm or sigkill" ;;
  esac
  wait_for 120 "voip-controller Ready again" restarted "$old"
  mark controller-ready
}

echo "$variant" >"$out/variant"
: >"$out/marks.tsv"
up
step "the blocks"
blocks
step "the relays"
add_relay "$ns" relay-1 "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s || fail "relay-1 is not Ready"
add_relay "$ns2" relay-2 "$worker2"
"${kubectl[@]}" wait -n "$ns2" --for=condition=Ready pod/relay-2 --timeout=300s || fail "relay-2 is not Ready"
add_relay "$ns" relay-3 ""
wait_for 60 "PodScheduled condition of relay-3 that no node can allocate its claim" unschedulable "$ns" relay-3

step "the call through relay-1 and the restart of voip-controller"
restart &
watcher=("$!")
# A call that fails its checks is judged, so the after state is written.
rc=0
call "$ns" relay-1 "$out/call" -duration 60s || rc=$?
echo "$rc" >"$out/call-rc.txt"
wait "${watcher[0]}" || fail "the restart of voip-controller during the call failed"
watcher=()
# A restarted voip-controller that forgot a relay would make its Pod on
# its first sync; the judge reads the cluster after that window.
sleep 20
state after
# The new process's log; a Pod that never started has none.
"${kubectl[@]}" logs -n dra-voip-system -l app.kubernetes.io/name=voip-controller --tail=-1 >"$out/controller-after.log" || true
node_logs
((rc == 0)) || fail "the call through relay-1 failed its checks; see $out/call/run.json"
step "done"
