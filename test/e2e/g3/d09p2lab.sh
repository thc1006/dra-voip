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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/d09p2lab.sh OUT_DIR 3<LAB_LOCK
#
# D09-P2's rollout on the lab, on the G2 path that hack/lab/g3.sh
# installed with handover. relay-a on worker-a is the only candidate.
# During its call of 240 s, once both sides' media reach it, the
# DaemonSet dra-voip-node is restarted, and the run waits for each worker
# to have one Pod of the new revision, Ready, for D09P2_WAIT seconds, 602
# by default: the judge asks for 600, and SECONDS counts whole ones.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge D09-P2 OUT_DIR reads,
# also when that wait ends without it.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"
# shellcheck source=hack/keep.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/keep.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
. "$(dirname "${BASH_SOURCE[0]}")/watchlib.sh"

mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
node_pods() { k get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node -o json; }
# identity WHEN: identity-WHEN is marked only when all of it was read.
identity() {
  if relay_identity voip-ns1 relay-a >"$out/identity-$1.txt"; then mark "identity-$1"; fi
}
# rolled_out: the DaemonSet's Pods are all new and Ready, and no other is left.
rolled_out() {
  k get daemonset -n dra-voip-system dra-voip-node -o json | jq -e '.metadata.generation == .status.observedGeneration and
    .status.updatedNumberScheduled == .status.desiredNumberScheduled and .status.numberReady == .status.desiredNumberScheduled' &&
    node_pods | jq -e '.items | length == 2 and all(any(.status.conditions[]?; .type == "Ready" and .status == "True"))'
}

start=$(date +%s)
call=
# g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
# shellcheck disable=SC2329 # the trap calls it
finish() {
  [[ -z ${nodes_pid:-} ]] || kill "$nodes_pid" 2>/dev/null || true
  [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true
}
trap finish EXIT
: >"$out/marks.tsv"

g2_relay voip-ns1 relay-a worker-a
keep "$out/node-pods-before.json" node_pods
nodes_watch "$(jq -r '.items[0].spec.containers[0].image' "$out/node-pods-before.json")"
# kubelet removes the logs of a Pod that is gone, so each worker copies
# them from now on.
for ip in "$a" "$b"; do
  put "$ip" "$(dirname "${BASH_SOURCE[0]}")/nodelog.pl" /tmp/g3-nodelog.pl
  on "$ip" 'sudo systemd-run --unit=g3-nodelog perl /tmp/g3-nodelog.pl /var/log/pods /var/tmp/g3-nodelog.txt'
done
g2_call call-a 240s &
call=$!
call_media "$call" 'relay_media voip-ns1 relay-a'
identity before

log "the rollout"
mark rollout
k rollout restart -n dra-voip-system daemonset/dra-voip-node
if wait_for "${D09P2_WAIT:-602}" rolled_out; then mark rollout-done; else mark rollout-not-done; fi
nodes_unwatch
keep "$out/node-pods-after.json" node_pods || true
identity after
wait "$call"
call=
# The copies must go on past the marks above, whose clock is this host's.
sleep 3
keep "$out/kubelet-worker-a.log" on "$a" "sudo journalctl -u kubelet --no-pager -o short-iso-precise --since @$start" || true
keep "$out/kubelet-worker-b.log" on "$b" "sudo journalctl -u kubelet --no-pager -o short-iso-precise --since @$start" || true
keep "$out/node-log-worker-a.txt" on "$a" 'sudo cat /var/tmp/g3-nodelog.txt'
keep "$out/node-log-worker-b.txt" on "$b" 'sudo cat /var/tmp/g3-nodelog.txt'
log "done"
