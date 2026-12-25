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

# Usage: [M17_HOLD=listen|bound] test/e2e/g2/m17.sh OUT_DIR
#
# M17's first variant of docs/cases/g2.md, on kind or on the lab as
# workerdrv.sh picks. A holder takes the backend port of the one free block
# of relay-1's node, listening or only bound as M17_HOLD says (listen if
# unset), before Relay relay-m17 asks for a relay on that node. The
# driver waits for two FailedPrepareDynamicResources events of its Pod or
# 240 s, deletes the Pod, and only then stops the holder. Relays must not
# be started again on a deadline: on kind the chart gets
# relay.startDeadlineSeconds=0, on the lab the runner's row does. OUT_DIR
# gets what M17 in test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
mode=${M17_HOLD:-listen}

refused() {
  kc get events -n voip-ns1 --field-selector involvedObject.name=relay-m17 -o json >"$out/events-relay-m17.json" &&
    jq -e '[.items[] | select(.reason == "FailedPrepareDynamicResources") | .count // 1] | add >= 2' "$out/events-relay-m17.json" >/dev/null
}

gone() { ! kc get -n voip-ns1 pod relay-m17 -o name >/dev/null 2>&1; }

# No PROC_ROOT: /proc/net/tcp lacks a TCP socket that is only bound, as in mode bound.
port_free() { node_sh "$node" "ss -Htan state all 'sport = :$port'" >"$out/port-free.txt" && [[ ! -s $out/port-free.txt ]]; }

drv_chart=(--set relay.startDeadlineSeconds=0)
drv_up
step "the free block of relay-1's node"
node=$(kc get -n voip-ns1 pod relay-1 -o json | jq -r .spec.nodeName)
kc get resourceslices -o json >"$out/slices-before.json"
kc get resourceclaims -A -o json >"$out/claims-before.json"
read -r block port < <(jq -r --arg n "$node" --slurpfile c "$out/claims-before.json" '
  [$c[0].items[].status.allocation.devices.results[]?.device] as $used |
  [.items[] | select(.spec.nodeName == $n) | .spec.devices[] | select(.name | IN($used[]) | not)] |
  if length == 1 then "\(.[0].name) \(.[0].attributes.relayBackendPort.int)" else "- -" end' "$out/slices-before.json")
[[ $port =~ ^[0-9]+$ ]] || fail "not one free block on $node"

step "the holder of port $port"
hold "$node" "$mode" "$port" holder.log
await 60 "the holder on port $port" grep -qx "$mode [0-9]*" "$out/holder.log"
read -r pid ticks < <(sed -n '1s/^# pid //p' "$out/holder.log")
jq -n --argjson pid "$pid" --argjson ticks "$ticks" --arg mode "$mode" --argjson port "$port" --arg block "$block" \
  --argjson at "$(node_sh "$node" 'date +%s%N')" \
  '{pid: $pid, startTicks: $ticks, comm: "perl", mode: $mode, port: $port, block: $block, at: $at}' >"$out/holder.json"
node_sh "$node" "ss -Htanp state all 'sport = :$port'" >"$out/ss-before.txt"

step "relay-m17"
node_mark "$node" mark.json
watch_to watch-pods-voip-ns1.json pods -n voip-ns1
jq -n --arg n "$node" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: "relay-m17", namespace: "voip-ns1"},
  spec: {nodeNames: [$n]}}' | kc create -f - >/dev/null
# One refusal may be all within the window; M17 judges what there is.
try_await 240 refused || step "fewer than two refused Prepares within 240 s"

step "what the run left"
kc get -n voip-ns1 pod relay-m17 -o json >"$out/relay-m17.json"
claim=$(jq -r '.status.resourceClaimStatuses[0].resourceClaimName // empty' "$out/relay-m17.json")
[[ -z $claim ]] || kc get -n voip-ns1 resourceclaim "$claim" -o json >"$out/claim-relay-m17.json"
node_sh "$node" "read -r st </proc/$pid/stat && f=(\${st##*) }) && [[ \${f[19]} == $ticks ]] && echo true || echo false" >"$out/holder-alive.txt"
node_log "$node" >"$out/node-end.log"
mkdir -p "$out/objects"
kc get blockquarantines -o json >"$out/objects/blockquarantines.json"

step "relay-m17 deleted before the holder stops"
kc delete -n voip-ns1 pod relay-m17 --wait=false >/dev/null
await 120 "relay-m17's Pod gone" gone
end_watches
samples_stop "$node" holder.log
await 30 "port $port free" port_free
step "done"
