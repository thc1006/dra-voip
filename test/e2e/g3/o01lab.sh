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

# Usage: O01_VARIANT=maintenance|reboot|retire|kamailio KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/o01lab.sh OUT_DIR 3<LAB_LOCK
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
# The variant kamailio, with Kamailio's Pod on worker-a, ends the relays of
# both workers, relay-1 after a call through it, and deletes that Pod before
# kubectl drain. Once Kamailio is open again it asks for relay-1b on worker-a,
# calls through it and then uncordons worker-b for relay-2b.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge O01 OUT_DIR reads;
# commands.jsonl there has each command, its times, status and output.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?} variant=${O01_VARIANT:?}
case $variant in
maintenance | reboot | retire | kamailio) ;;
*) echo "o01lab.sh: O01_VARIANT is $variant, not maintenance, reboot, retire or kamailio" >&2 && exit 2 ;;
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

# at_node NODE makes NODE the node under maintenance, on the VM vm.
at_node() {
  node=$1 vm=$a
  [[ $1 == worker-a ]] || vm=$b
  words[node]=$1
  words[record]=$(k get endpointownerships -o json |
    jq -er --arg n "$1" '.items[] | select(.spec.owners[-1].nodeName == $n) | .metadata.name')
}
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
if [[ $variant == kamailio ]]; then
  # shellcheck source=test/e2e/g3/callslib.sh
  . "$root/test/e2e/g3/callslib.sh"
  call_to=(-kamailio 10.77.0.11)
  hold_call() {
    sleep "${O01_HOLD:-30}"
    call_end
  }
  # The record's count of Kamailio's guard lines needs the old Pod's log.
  kamailio_leaves() {
    read -r old_uid old_restarts _ < <(kamailio_restarts) || fail "no Kamailio Pod before the delete"
    mkdir -p "$out/kamailio-pods"
    follow_kamailio "$old_uid" 3>&- & # without the lab lock
    follower=$!
    wait_for 30 '[[ -s $out/kamailio-pods/$old_uid.log ]]' || stop_follower
  }
  kamailio_left() {
    local next
    read -r next _ < <(kamailio_restarts) || fail "no Kamailio Pod after the delete"
    follow_end "$old_uid" "$old_restarts" "$next"
  }
  again() {
    local relay=relay-1b
    [[ $node == worker-a ]] || relay='relay-2b'
    g2_relay voip-ns1 "$relay" "$node" || { echo "$relay did not become a candidate" >>"$out/unmet.txt"; fail "no $relay"; }
    claim voip-ns1 "$relay" >"$out/claim-${relay#relay-}.json"
    [[ $node == worker-a ]] || return 0
    echo '[{"id": "call", "action": "invite"}, {"id": "end", "action": "bye", "delay": "20s"}]' >"$out/after-script.json"
    sipcase -a-ua ua-c -b-ua ua-d -a "$out/after-script.json" -out "$out/call-after" "${call_to[@]}" -limit 2m >"$out/call-after.log" 2>&1 || true
  }
fi
load_counters() { on "$vm" 'sudo nft -f -' <"$out/guide/counters.nft"; }
# shellcheck disable=SC2329 # guide calls it
on_node() { on "$vm" "set -e; $1"; }
load_access() { on "$vm" 'sudo nft -f -' <"$out/guide/access.nft"; }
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

relay_again() {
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
}

call='' watcher=''
# shellcheck disable=SC2329 # the trap calls it
finish() {
  unwatch
  [[ $variant != kamailio ]] || calls_stop
  stop_follower
  # g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
  [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true
}
trap finish EXIT

echo "$variant" >"$out/variant"
words=([source]=kamailio [address]=10.77.0.10) nodes=(worker-a)
[[ $variant != kamailio ]] || words[address]=10.77.0.11 nodes=(worker-b worker-a)
step "the access rules, before the first relay"
for n in "${nodes[@]}"; do
  at_node "$n"
  guide "$access_rules"
  load_access
done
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
  relay_again
elif [[ $variant == kamailio ]]; then
  step "the call through relay-1"
  call_start
  step "relay-2"
  g2_relay voip-ns1 relay-2 worker-b
  maintain_kamailio worker-a worker-b
  at_node worker-a
  for n in relayepochs controlterms blockquarantines; do k get "$n" -o json >"$out/$n.json"; done
else
  step "the call through relay-1"
  g2_call call 120s &
  call=$!
  call_media "$call" 'relay_media voip-ns1 relay-1'
  maintain
  relay_again
fi
unwatch
k get endpointownership "${words[record]}" -o json >"$out/record-after.json"
for n in "${nodes[@]}"; do node_log "$n" --all-containers >"$out/node-$n.log"; done
step "done"
