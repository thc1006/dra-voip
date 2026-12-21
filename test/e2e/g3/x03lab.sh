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

# Usage: X03_VARIANT=sigterm|sigkill KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/x03lab.sh OUT_DIR 3<LAB_LOCK
#
# X03 on the lab, as test/e2e/g3/x03.sh runs it on kind, on the G2 path
# that hack/lab/g3.sh installed with one block on each worker. Kamailio
# sends a call to any candidate, so relay-1 on worker-a is the only one
# when its call of 60 s starts. Once both sides' media reach relay-1,
# relay-2 is listed on worker-b and relay-3, of any node, waits Pending.
# Then sigterm deletes voip-controller's Pod and sigkill kills its
# process on the VM of its node, and the run waits for voip-controller to
# be Ready again. After the call the run waits X03_SETTLE seconds, 20 by
# default, as x03.sh does. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge X03 OUT_DIR reads.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"
variant=${X03_VARIANT:-} settle=${X03_SETTLE:-20}
case $variant in
sigterm | sigkill) ;;
*) echo "x03lab.sh: X03_VARIANT is $variant, not sigterm or sigkill" >&2 && exit 2 ;;
esac

controller() { k get pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller -o json; }
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
# media: RTPengine in relay-1 has confirmed both sides' RTP and RTCP.
media() { (($(k logs -n voip-ns1 relay-1 -c relay | grep -c 'Confirmed peer address') >= 4)); }
unschedulable() {
  k get -n voip-ns1 pod relay-3 -o json | jq -e '.spec.nodeName == null and any(.status.conditions[]?;
    .type == "PodScheduled" and .reason == "Unschedulable" and (.message | contains("cannot allocate all claims")))'
}

# cluster_state WHEN writes what the X03 judge compares, as demo.sh does
# on kind, and what the lab adds: the ControlTerms and SetAuthorities, the
# executor's log, and Kamailio's sets and candidates as it lists them.
cluster_state() {
  local r
  controller >"$out/controller-$1.json"
  k get controlterms -o json >"$out/controlterms-$1.json"
  k get setauthorities -o json >"$out/setauthorities-$1.json"
  k logs -n kamailio deploy/kamailio -c executor >"$out/executor-$1.log"
  for r in "rtpengine.show all" "htable.dump cand"; do
    # shellcheck disable=SC2086 # the RPC and its argument
    k exec -n kamailio deploy/kamailio -c kamailio -- kamcmd $r
  done >"$out/kamailio-$1.txt"
  k get leases -n dra-voip-system -o json >"$out/leases-$1.json"
  k get pods -A -o json >"$out/relays-$1.json"
  k get configmaps -A --field-selector metadata.name=voip-relays-ledger -o json >"$out/ledgers-$1.json"
  for r in relayepochs resourceslices blockquarantines; do k get "$r" -o json >"$out/$r-$1.json"; done
  k get resourceclaims -A -o json >"$out/resourceclaims-$1.json"
}

# restarted OLD: one voip-controller Pod is Ready, and it is not OLD, the
# Pod's UID and restarts before.
restarted() {
  controller | jq -e --arg old "$1" '.items | length == 1 and (.[0] |
    "\(.metadata.uid) \([.status.containerStatuses[].restartCount] | add)" != $old and
    any(.status.conditions[]; .type == "Ready" and .status == "True"))'
}

call=
# g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
# shellcheck disable=SC2329 # the trap calls it
finish() { [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true; }
trap finish EXIT

echo "$variant" >"$out/variant"
: >"$out/marks.tsv"
g2_relay voip-ns1 relay-1 worker-a
g2_call call 60s &
call=$!
wait_for 120 media
g2_relay voip-ns2 relay-2 worker-b
g2_relay voip-ns1 relay-3 "" nowait
wait_for 60 unschedulable

log "the restart of voip-controller, $variant"
cluster_state before
# shellcheck disable=SC2034 # wait_for reads it
old=$(jq -r '.items[0] | "\(.metadata.uid) \([.status.containerStatuses[].restartCount] | add)"' "$out/controller-before.json")
mark restart
case $variant in
sigterm) k delete pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller --wait=false ;;
sigkill)
  node=$(jq -r '.items[0].spec.nodeName' "$out/controller-before.json")
  on "$(k get node "$node" -o 'jsonpath={.status.addresses[?(@.type=="InternalIP")].address}')" 'sudo pkill -KILL -x voip-controller'
  ;;
esac
# shellcheck disable=SC2016 # wait_for evaluates it
wait_for 120 'restarted "$old"'
mark controller-ready

wait "$call"
call=
# A restarted voip-controller that forgot a relay would make its Pod on
# its first sync; the judge reads the cluster after that window.
sleep "$settle"
cluster_state after
# The new process's log; a Pod that never started has none.
k logs -n dra-voip-system -l app.kubernetes.io/name=voip-controller --tail=-1 >"$out/controller-after.log" || true
log "done"
