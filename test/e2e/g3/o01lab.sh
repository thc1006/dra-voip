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

# Usage: O01_VARIANT=maintenance|reboot|retire KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/o01lab.sh OUT_DIR 3<LAB_LOCK
#
# O01 on the lab: "Maintenance of a node with relays" of docs/operations.md
# for worker-a, by the guide's own commands, on the G2 path that
# hack/lab/g3.sh installed with two blocks on each worker. relay-1 on
# worker-a carries a call of 120 s while worker-a is cordoned and its relays
# are asked to drain, and relay-w, which only worker-a may run, is asked for
# after the cordon.
# The variant reboot also reboots worker-a after kubectl drain and loads its
# counters and access rules again. After the uncordon a call of 20 s goes
# through relay-w.
# The variant retire, with one block on each worker, follows "Retiring a
# block" for relay-1's block, which a forced stop quarantined, and calls
# through relay-w on the block added in its place.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge O01 OUT_DIR reads;
# commands.jsonl there has each command, its times, status and output.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?} variant=${O01_VARIANT:?} node=worker-a
case $variant in
maintenance | reboot | retire) ;;
*) echo "o01lab.sh: O01_VARIANT is $variant, not maintenance, reboot or retire" >&2 && exit 2 ;;
esac
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
export PATH=$stage/bin:$PATH KUBECONFIG=$kc
step() { log "$*"; }
fail() {
  log "$*"
  exit 1
}
# shellcheck source=test/e2e/g3/o01lib.sh
. "$root/test/e2e/g3/o01lib.sh"

ask_waiting() { g2_relay voip-ns2 relay-w "$node" nowait; }
call_end() {
  wait "$call" || true
  call=
}
rebooted() {
  k get node "$node" -o json | jq -e --arg b "$1" '.status.nodeInfo.bootID != $b and
    any(.status.conditions[]; .type == "Ready" and .status == "True")'
}
if [[ $variant == reboot ]]; then
  maintenance() {
    local boot
    boot=$(k get node "$node" -o 'jsonpath={.status.nodeInfo.bootID}')
    # The connection ends with the reboot.
    on "$a" 'sudo systemctl reboot' || true
    # Not expect: a VM that does not come back says nothing of the guide.
    wait_for "${O01_SETUP:-300}" 'rebooted "$boot"'
    guide 'kubectl get endpointownership <record> -o json | nftrules -node <node> >counters.nft'
    load_counters
    guide "$access_rules"
    load_access
  }
fi
load_counters() { on "$a" 'sudo nft -f -' <"$out/guide/counters.nft"; }
# shellcheck disable=SC2329 # guide calls it
on_node() { on "$a" "set -e; $1"; }
load_access() { on "$a" 'sudo nft -f -' <"$out/guide/access.nft"; }
new_plan() {
  # errexit is off inside $( ).
  k get endpointownerships -o json >"$out/records.json" || return
  guide "$host_values" on_node | inventory_node >"$out/inventory-node.json" || return
  # The inventory has the record's blocks and one more, with m04's numbers.
  m04 plan "$out/records.json" "${words[record]}" |
    jq --slurpfile base "$root/internal/plan/testdata/base-lab.json" --slurpfile records "$out/records.json" \
      --slurpfile host "$out/inventory-node.json" '
      .records[0].blocks[-1].retired = false | .records[0] as $r | $base[0] | .nodes = {($r.nodeName): $host[0]} | .blocks = [$r.blocks[] |
        {nodeName: $r.nodeName, schemaVersion: "dra-voip-block-v2", realm: $r.realm, localIP: $r.localIP,
          ipFamily: $r.ipFamily, retired: false} + del(.name)] | .retiredStatus = ([$records[0].items[] |
        select(.metadata.name == $r.name) | .status.retiredBlocks[]? | {(.name): .clean}] | add // {})
      ' >"${words[inventory]}" || return
  guide 'dra-voip-plan plan -inventory <inventory> -o <plan>' >&2 || return
  jq -r '.records[0].blocks[-1].name' "${words[plan]}"
}
quarantined() {
  k get blockquarantines -o json | jq -e --arg b "${words[block]}" 'any(.items[]; .spec.block == $b and .spec.reason == "ForcedStop")'
}

call='' watcher=''
# shellcheck disable=SC2329 # the trap calls it
finish() {
  unwatch
  # g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
  [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true
}
trap finish EXIT

echo "$variant" >"$out/variant"
words=([node]=$node [source]=kamailio [address]=10.77.0.10 [record]=$(k get endpointownerships -o json |
  jq -er --arg n "$node" '.items[] | select(.spec.owners[-1].nodeName == $n) | .metadata.name'))
step "the access rules, before the first relay"
guide "$access_rules"
load_access
step "relay-1"
g2_relay voip-ns1 relay-1 "$node"
claim voip-ns1 relay-1 >"$out/claim-1.json"
if [[ $variant == retire ]]; then
  words+=([block]=$(claim voip-ns1 relay-1 | jq -er '.status.allocation.devices.results[0].device')
    [inventory]=$out/inventory.json [plan]=$out/plan.json [namespace]=voip-ns1 [pod]=relay-1)
  echo "${words[block]}" >"$out/block"
  watch resourceslices --field-selector "spec.nodeName=$node"
  step "the forced stop of relay-1"
  dra-voip-plan drain -relay voip-ns1/relay-1
  dra-voip-plan force-stop -relay voip-ns1/relay-1
  # A set-up of the test, not a state that the guide waits for.
  wait_for "${O01_SETUP:-120}" quarantined
  k get blockquarantines -o json >"$out/blockquarantines.json"
  guide 'kubectl delete pod -n <namespace> <pod>'
  retire
  ask_waiting
else
  step "the call through relay-1"
  g2_call call 120s &
  call=$!
  call_media "$call" 'relay_media voip-ns1 relay-1'
  maintain
fi

step "a relay on the node again"
if wait_for 180 'k get -n voip-ns2 pod relay-w -o json | jq -e ".spec.nodeName != null"' &&
  k wait -n voip-ns2 --for=condition=Ready pod/relay-w --timeout=120s &&
  uid=$(claim voip-ns2 relay-w | jq -r .metadata.uid) && wait_for 120 'candidate "$uid"'; then
  [[ $variant == retire ]] || wait_for 30 watched || true
  claim voip-ns2 relay-w >"$out/claim-w.json"
  g2_call call-after 20s
else
  echo "relay-w did not become a candidate" >>"$out/unmet.txt"
fi
unwatch
k get endpointownership "${words[record]}" -o json >"$out/record-after.json"
node_log "$node" --all-containers >"$out/node-$node.log"
step "done"
