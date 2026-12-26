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
# voip-ns1, so a relay Pod in voip-ns2 may restart its container. Copies
# that do so are sent for up to 60 s, until relay-2's is admitted there
# while relay-1's is still denied. voip-controller's identity then
# creates scratch-1, relay-2's spec on relay-2's node with that restart,
# and once it is Ready the driver kills its RTPengine. It waits for the
# container's restart and AuthorizeStart's first answer to it, and
# watches 70 s more: CoolingTime, a periodic round and a margin. For NG06
# it then creates scratch-2, relay-2's spec on relay-1's node, whose new
# Claim must get an epoch of its own. The binding is put back on every
# way out, and the copy of relay-2 is sent again until it is denied. A
# copy that is never denied is left for the judges. OUT_DIR gets what K06
# and NG06 in test/e2e/g2 read.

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

# restore keeps the binding as marker-ns2-restored was sent under it: the
# exit puts it back again, but does not write over the file.
restore() {
  swap '["voip-ns1"]' "$namespaces" >/dev/null || true
  [[ -s $out/binding-restored.json ]] || kc get validatingadmissionpolicybinding "$binding" -o json >"$out/binding-restored.json"
}

# narrowed: a copy of relay-2 that restarts its container is admitted in
# voip-ns2, its reply the Pod, and one of relay-1 is denied in voip-ns1.
narrowed() {
  copy relay-2-before k06-marker-ns2 "$always" | dry marker-ns2 "$ctl"
  copy relay-1 k06-marker-ns1 "$always" | dry marker-ns1 "$ctl"
  ns2_admitted && grep -q "ValidatingAdmissionPolicy '$binding'" "$out/replies/marker-ns1.txt"
}

ns2_admitted() { jq -e '.kind == "Pod"' "$out/replies/marker-ns2.txt" >/dev/null; }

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

ready2() {
  kc get -n voip-ns2 pod scratch-2 -o json >"$out/scratch-2.json" &&
    jq -e 'any(.status.conditions[]?; .type == "Ready" and .status == "True")' "$out/scratch-2.json" >/dev/null
}

# answered: after the mark, AuthorizeStart of the claim gave a result,
# which SecondStartAs judges.
answered() {
  node_log "$node" | sed -n 's/^dravoip-event //p' | jq -se --argjson seq "$(jq .seq "$out/mark.json")" --arg c "$uid" \
    'any(.[]; .seq > $seq and .kind == "authorize-result" and .data.claim == $c)' >/dev/null
}

drv_up
step "relay-2 and the binding"
kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1.json"
kc get -n voip-ns2 pod relay-2 -o json >"$out/relay-2-before.json"
kc get validatingadmissionpolicybinding "$binding" -o json >"$out/binding-before.json"
namespaces=$(jq -c ".spec.matchResources.namespaceSelector.matchExpressions[0].values" "$out/binding-before.json")
at_exit restore
swap "$namespaces" '["voip-ns1"]' >"$out/binding-narrowed.json"
# scratch-1 needs marker-ns2 admitted; marker-ns1 admitted is for the judge.
if ! try_await 60 narrowed; then
  ns2_admitted || fail "marker-ns2 not admitted within 60 s"
  step "marker-ns1 not denied by relay-pods within 60 s"
fi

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
kill_listed "$node" procs-before.txt rtpengine kill.json
# A run without one of these goes on, for the judge.
try_await 300 restarted || step "scratch-1's relay container did not start again within 300 s"
try_await 300 answered || step "no answer to AuthorizeStart of claim $uid within 300 s"
start=$SECONDS
sleep 70
# The samples' times come from the node's clock, and so does the end.
jq -n --argjson s $((SECONDS - start)) --argjson end "$(node_sh "$node" 'date +%s%N')" '{seconds: $s, end: $end}' >"$out/window.json"

step "scratch-2, a new Claim on relay-1's node"
node2=$(jq -r .spec.nodeName "$out/relay-1.json")
node_mark "$node2" mark-scratch-2.json
copy relay-2-before scratch-2 "$on_node" --arg node "$node2" | kc create --as "$ctl" -f - >/dev/null
# K06's evidence comes first: a scratch-2 that is not Ready voids only NG06.
try_await 300 ready2 || step "scratch-2 not Ready within 300 s"

step "what the run left"
node_sh "$node" "crictl pods --name scratch-1 --namespace voip-ns2 -q" | head -n 1 >"$out/sandbox-after.txt"
kc get -n voip-ns2 pod scratch-1 -o json >"$out/scratch-1.json"
kc get -n voip-ns2 pod relay-2 -o json >"$out/relay-2-after.json"
kc get -n voip-ns2 resourceclaim "$claim" -o json >"$out/claim-scratch-1.json"
claim2=$(jq -r '.status.resourceClaimStatuses[0].resourceClaimName // empty' "$out/scratch-2.json")
[[ -z $claim2 ]] || kc get -n voip-ns2 resourceclaim "$claim2" -o json >"$out/claim-scratch-2.json"
node_log "$node" >"$out/node-end.log"
node_log "$node2" >"$out/node-scratch-2-end.log"
mkdir -p "$out/objects"
kc get relayepochs -o json >"$out/objects/relayepochs.json"
kc get blockquarantines -o json >"$out/objects/blockquarantines.json"
end_watches

step "the binding put back"
restore
try_await 60 restored || step "marker-ns2-restored not denied by relay-pods within 60 s"
step "done"
