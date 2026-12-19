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

# Usage: test/e2e/g2/k06.sh OUT_DIR
#
# K06's second-start variant of docs/cases/g2.md, on kind or on the lab
# as workerdrv.sh picks. The binding of relay-pods is narrowed to
# voip-ns1, so a relay Pod in voip-ns2 may restart its container, until
# a copy of relay-2 that does so is admitted there while one of relay-1
# is still denied. voip-controller's identity then creates scratch-1,
# relay-2's spec on relay-2's node with that restart, and once it is
# Ready the driver kills its RTPengine. It waits for the container's
# restart and the first AlreadyAuthorized of the claim, and watches 70 s
# more: CoolingTime, a periodic round and a margin. The binding is put
# back on every way out, and the copy of relay-2 is denied again.
# OUT_DIR gets what K06 in test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
ctl=system:serviceaccount:dra-voip-system:voip-controller
binding='relay-pods.dra.voip'
values=/spec/matchResources/namespaceSelector/matchExpressions/0/values
always='(.spec.containers[] | select(.name == "relay")).restartPolicy = "Always"'
# shellcheck disable=SC2016 # jq's $node
on_node='.spec.affinity = {nodeAffinity: {requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [
  {matchFields: [{key: "metadata.name", operator: "In", values: [$node]}]}]}}}'

# swap FROM TO patches the binding's namespaces from the JSON list FROM
# to TO, and fails if they are not FROM.
swap() {
  kc patch validatingadmissionpolicybinding "$binding" --type=json -o json -p "$(jq -nc --argjson from "$1" --argjson to "$2" \
    --arg path "$values" '[{op: "test", path: $path, value: $from}, {op: "replace", path: $path, value: $to}]')"
}

restore() {
  swap '["voip-ns1"]' "$namespaces" >/dev/null || true
  kc get validatingadmissionpolicybinding "$binding" -o json >"$out/binding-restored.json"
}

# narrowed: a copy of relay-2 that restarts its container is admitted in
# voip-ns2, its reply the Pod, and one of relay-1 is denied in voip-ns1.
narrowed() {
  copy relay-2-before k06-marker-ns2 "$always" | dry marker-ns2 "$ctl"
  copy relay-1 k06-marker-ns1 "$always" | dry marker-ns1 "$ctl"
  jq -e '.kind == "Pod"' "$out/replies/marker-ns2.txt" >/dev/null &&
    grep -q "ValidatingAdmissionPolicy '$binding'" "$out/replies/marker-ns1.txt"
}

restored() {
  copy relay-2-before k06-marker-ns2 "$always" | dry marker-ns2-restored "$ctl"
  grep -q "ValidatingAdmissionPolicy '$binding'" "$out/replies/marker-ns2-restored.txt"
}

# started: scratch-1 is Ready, and its relay container runs an rtpengine;
# sandbox is its pod sandbox.
started() {
  kc get -n voip-ns2 pod scratch-1 -o json >"$out/scratch-1-before.json" &&
    jq -e 'any(.status.conditions[]?; .type == "Ready" and .status == "True")' "$out/scratch-1-before.json" >/dev/null &&
    sandbox=$(node_sh "$node" "crictl pods --name scratch-1 --namespace voip-ns2 --state ready -q") && [[ -n $sandbox ]] &&
    node_sh "$node" "$procs; procs $sandbox" >"$out/procs-before.txt" && grep -q ' rtpengine$' "$out/procs-before.txt"
}

restarted() {
  kc get -n voip-ns2 pod scratch-1 -o json | jq -e 'any(.status.containerStatuses[]?; .name == "relay" and .restartCount >= 1)' >/dev/null
}

# refused: after the mark, AuthorizeStart of the claim answered
# AlreadyAuthorized.
refused() {
  node_log "$node" | sed -n 's/^dravoip-event //p' | jq -se --argjson seq "$(jq .seq "$out/mark.json")" --arg c "$uid" \
    'any(.[]; .seq > $seq and .kind == "authorize-result" and .data.claim == $c and .data.result == "AlreadyAuthorized")' >/dev/null
}

drv_up
step "relay-2 and the binding"
kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1.json"
kc get -n voip-ns2 pod relay-2 -o json >"$out/relay-2-before.json"
kc get validatingadmissionpolicybinding "$binding" -o json >"$out/binding-before.json"
namespaces=$(jq -c ".spec.matchResources.namespaceSelector.matchExpressions[0].values" "$out/binding-before.json")
at_exit restore
swap "$namespaces" '["voip-ns1"]' >"$out/binding-narrowed.json"
await 60 "admission of the marker in voip-ns2 only" narrowed

step "scratch-1"
node=$(jq -r .spec.nodeName "$out/relay-2-before.json")
watch_to watch-slices.json resourceslices
copy relay-2-before scratch-1 "$always | $on_node" --arg node "$node" | kc create --as "$ctl" -f - >/dev/null
await 300 "Ready scratch-1 with an rtpengine" started
echo "$sandbox" >"$out/sandbox-before.txt"
claim=$(jq -r '.status.resourceClaimStatuses[0].resourceClaimName' "$out/scratch-1-before.json")
uid=$(kc get -n voip-ns2 resourceclaim "$claim" -o jsonpath='{.metadata.uid}')
node_mark "$node" mark.json
# Longer than the waits below; the exit ends it.
samples "$node" "$sandbox" 1200 samples-scratch-1.tsv
# The samples must hold the rtpengine before it is killed.
await 60 "a sample of scratch-1's rtpengine" grep -q ' rtpengine$' "$out/samples-scratch-1.tsv"

step "the kill of scratch-1's rtpengine"
read -r pid ticks <<<"$(awk '$3 == "rtpengine" {print $1, $2; exit}' "$out/procs-before.txt")"
# The node kills the PID only while it is the process that started at ticks.
alive=$(node_sh "$node" "read -r st </proc/$pid/stat && f=(\${st##*) }) && [[ \${f[19]} == $ticks ]] && kill -9 $pid && echo true || echo false")
jq -n --argjson pid "$pid" --argjson ticks "$ticks" --argjson alive "$alive" \
  '{pid: $pid, startTicks: $ticks, comm: "rtpengine", alive: $alive}' >"$out/kill.json"
await 300 "restart of scratch-1's relay container" restarted
await 300 "AlreadyAuthorized for claim $uid" refused
start=$SECONDS
sleep 70
# The samples' times come from the node's clock, and so does the end.
jq -n --argjson s $((SECONDS - start)) --argjson end "$(node_sh "$node" 'date +%s%N')" '{seconds: $s, end: $end}' >"$out/window.json"

step "what the run left"
node_sh "$node" "crictl pods --name scratch-1 --namespace voip-ns2 -q" | head -n 1 >"$out/sandbox-after.txt"
kc get -n voip-ns2 pod scratch-1 -o json >"$out/scratch-1.json"
kc get -n voip-ns2 pod relay-2 -o json >"$out/relay-2-after.json"
kc get -n voip-ns2 resourceclaim "$claim" -o json >"$out/claim-scratch-1.json"
node_log "$node" >"$out/node-end.log"
mkdir -p "$out/objects"
kc get relayepochs -o json >"$out/objects/relayepochs.json"
kc get blockquarantines -o json >"$out/objects/blockquarantines.json"
end_watches

step "the binding put back"
restore
await 60 "denial of the marker in voip-ns2" restored
step "done"
