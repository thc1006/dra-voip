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

# Usage: test/e2e/g3/x03handover.sh OUT_DIR
#
# X03's handover between two voip-controllers that run side by side, on the
# kind cluster of the G2 path case with one block on each worker.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g3-x03handover by default.
# relay-1 and relay-2 run, and relay-3 waits Pending. During a call of 120 s
# through Kamailio the Deployment gets a second replica, which waits for
# the Lease. Then the leader's process is stopped with SIGSTOP until the
# executor has fenced to the second one's term, and goes on with SIGCONT
# while the second one leads. From the stop on, a wait that fails does not
# end the run: the judge needs the state after. OUT_DIR gets what
# go run ./test/e2e/g3/cmd/judge X03-HANDOVER OUT_DIR reads.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-x03handover}
# The fixed inventory: a run.json of g2_up is not one that the judge reads.
DEMO_SEED=0
# shellcheck source=test/e2e/g2/control.sh
source "$root/test/e2e/g2/control.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
source "$root/test/e2e/g3/watchlib.sh"

# kamailio_list RPC ends Kamailio's answer with a line that shows it is whole.
kamailio_list() { "${kubectl[@]}" exec -n kamailio deploy/kamailio -c kamailio -- sh -c "kamcmd $1 && echo listed"; }

# state WHEN writes what the judge compares at WHEN.
state() {
  cluster_state "$1"
  keep "$out/controlterms-$1.json" "${kubectl[@]}" get controlterms -o json
  keep "$out/setauthorities-$1.json" "${kubectl[@]}" get setauthorities -o json
  keep "$out/kamailio-sets-$1.txt" kamailio_list "rtpengine.show all"
  keep "$out/kamailio-candidates-$1.txt" kamailio_list "htable.dump cand"
}

# standby: a second voip-controller waits for the Lease; second is its Pod.
standby() {
  second=$(controller | jq -er --arg old "$leader" '.items[].metadata.name | select(. != $old)') &&
    "${kubectl[@]}" logs -n dra-voip-system "$second" | grep -qi 'attempting to acquire leader lease'
}

# signal SIGNAL sends the first leader's process SIGNAL.
signal() {
  # A container that ended has PID 0, which kill takes for its own group.
  # shellcheck disable=SC2016 # the node's shell expands it
  "$runtime" exec "$node" sh -c 'pid=$(crictl inspect -o go-template --template "{{.info.pid}}" "$2") &&
    [ "$pid" -gt 1 ] && kill -s "$1" "$pid"' _ "$1" "$container"
}

# ended: the first leader's container ended after SIGCONT.
ended() {
  controller | jq -e --arg p "$leader" --arg c "$container" 'any(.items[]; .metadata.name == $p and
    .status.containerStatuses[0].lastState.terminated.containerID == "containerd://" + $c)'
}

g2_blocks=1 g2_up 2
(cd "$root" && CGO_ENABLED=0 go build -o "$bin/g2-path" ./test/e2e/g2/cmd/path)
add_relay "$ns" relay-3 ""
wait_for 60 "PodScheduled condition of relay-3 that no node can allocate its claim" unschedulable "$ns" relay-3
# shellcheck disable=SC2034 # control.sh reads it
live=("${relays[@]}") watcher=()
: >"$out/marks.tsv"
nodes_watch "$(controller | jq -r '.items[0].spec.containers[0].image')"

step "the call and a second voip-controller"
call_up handover 120
state before
read -r leader node container < <(jq -r '.items[0] |
  "\(.metadata.name) \(.spec.nodeName) \(.status.containerStatuses[0].containerID | ltrimstr("containerd://"))"' "$out/controller-before.json")
raised=$(jq '.items[0].spec.term' "$out/controlterms-before.json")
"${kubectl[@]}" scale deploy -n dra-voip-system voip-controller --replicas=2
wait_for 120 "second voip-controller that waits for the Lease" standby
mark side-by-side
keep "$out/controller-both.json" controller
# Both run their loop for the relay Pods meanwhile.
sleep 10

step "the handover to the second voip-controller"
signal STOP
mark stop
if (wait_for 60 "fence to the second voip-controller's term" term_above "$raised"); then mark fenced; fi
if signal CONT; then mark resume; fi
if (wait_for 60 "end of the first leader" ended); then mark old-ended; fi

rc=0
wait "${placing[0]}" || rc=$?
placing=()
echo "$rc" >"$out/call-rc.txt"
# A voip-controller that forgot a relay would make its Pod on a sync; the
# judge reads the cluster after that window.
sleep 20
state after
nodes_unwatch
"${kubectl[@]}" logs -n dra-voip-system "$second" --tail=-1 >"$out/controller-after.log" || true
"${kubectl[@]}" logs -n dra-voip-system "$leader" --previous --tail=-1 >"$out/controller-old.log" || true

kill "${watcher[@]}" 2>/dev/null || true
watcher=()
step "the evidence"
evidence
((rc == 0)) || fail "the call failed; see $out/summary/handover-call.log"
step "done"
