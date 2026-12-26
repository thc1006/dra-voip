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

# Usage: test/e2e/g2/ng07.sh OUT_DIR
#
# NG07 of docs/cases/g2.md, on kind or on the lab as workerdrv.sh picks.
# relay-1's first process, voip-relay, is killed, and relay-1 fails. Then
# kubelet restarts and crictl is asked to start the exited container;
# 60 s later voip-controller's Pod is deleted, and once a new one raised
# the ControlTerm's term, or after 300 s, relay-1 too, watched for 120 s.
# OUT_DIR gets what NG07 in test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
ctl=(-n dra-voip-system -l app.kubernetes.io/name=voip-controller)

started() {
  sandbox=$(node_sh "$node" "crictl pods --name relay-1 --namespace voip-ns1 --state ready -q") && [[ -n $sandbox ]] &&
    node_sh "$node" "$procs; procs $sandbox" >"$out/procs-before.txt" && grep -q ' rtpengine$' "$out/procs-before.txt"
}

failed() {
  kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1-failed.json" && jq -e '.status.phase == "Failed"' "$out/relay-1-failed.json" >/dev/null
}

# replaced: a voip-controller Pod other than the one before is Ready and
# the ControlTerm's term is higher.
replaced() {
  kc get pod "${ctl[@]}" -o json | jq -e --slurpfile old "$out/controller-before.json" \
    'any(.items[]; .metadata.uid != $old[0].items[0].metadata.uid and any(.status.conditions[]?; .type == "Ready" and .status == "True"))' >/dev/null &&
    kc get controlterm kamailio-0 -o json | jq -e --slurpfile old "$out/controlterm-before.json" '.spec.term > $old[0].spec.term' >/dev/null
}

# invocation keeps kubelet's systemd invocation ID on the node.
invocation() { node_sh "$node" "systemctl show kubelet -p InvocationID --value" >>"$out/kubelet-invocation.txt"; }

drv_up
step "relay-1"
kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1-before.json"
node=$(jq -r .spec.nodeName "$out/relay-1-before.json")
claim=$(jq -r '.status.resourceClaimStatuses[0].resourceClaimName' "$out/relay-1-before.json")
kc get -n voip-ns1 resourceclaim "$claim" -o json >"$out/claim-relay-1.json"
kc get pod "${ctl[@]}" -o json >"$out/controller-before.json"
kc get controlterm kamailio-0 -o json >"$out/controlterm-before.json"
await 60 "relay-1's rtpengine" started
watch_to watch-slices.json resourceslices
watch_to watch-pods-voip-ns1.json pods -n voip-ns1 --watch-only
# The Pods the watch may change but did not add.
kc get pods -n voip-ns1 -o json >"$out/pods-voip-ns1-before.json"
node_mark "$node" mark.json
# Longer than the waits below; the exit ends it.
samples "$node" "$sandbox" 1200 samples-relay-1.tsv
await 60 "a sample of relay-1's rtpengine" grep -q ' rtpengine$' "$out/samples-relay-1.tsv"

step "the crash of relay-1's voip-relay"
kill_listed "$node" procs-before.txt voip-relay crash.json
try_await 300 failed || step "relay-1 was not Failed within 300 s"

step "kubelet restarted and the container started again"
invocation
node_sh "$node" "systemctl restart kubelet"
invocation
id=$(jq -r '.status.containerStatuses[]? | select(.name == "relay") | .containerID // "" | sub("^.*://"; "")' "$out/relay-1-failed.json")
node_sh "$node" "crictl start $id 2>&1; echo rc \$?" >"$out/crictl-start.txt"
sleep 60

step "voip-controller replaced and relay-1 deleted"
kc delete pod "${ctl[@]}" --wait=false >/dev/null
try_await 300 replaced || step "no new voip-controller with a higher term within 300 s"
kc get pod "${ctl[@]}" -o json >"$out/controller-after.json"
kc get controlterm kamailio-0 -o json >"$out/controlterm-after.json"
# relay-1 as it was last; only the Pod of the crash is deleted, by its UID.
kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1-last.json"
jq -n --arg uid "$(jq -r .metadata.uid "$out/relay-1-before.json")" '{kind: "DeleteOptions", apiVersion: "v1", preconditions: {uid: $uid}}' \
  >"$out/delete-relay-1.json"
if ! kc delete --raw /api/v1/namespaces/voip-ns1/pods/relay-1 -f "$out/delete-relay-1.json" >/dev/null; then
  step "relay-1 is not the Pod of the crash: not deleted"
fi
sleep 120
jq -n --argjson end "$(node_sh "$node" 'date +%s%N')" '{end: $end}' >"$out/window.json"

step "what the run left"
kc get -n voip-ns1 configmap voip-relays-ledger -o json >"$out/ledger-voip-ns1.json"
node_log "$node" >"$out/node-end.log"
node_sh "$node" "journalctl -u kubelet --no-pager -o short-iso --since -30min" >"$out/kubelet.log" || true
mkdir -p "$out/objects"
kc get blockquarantines -o json >"$out/objects/blockquarantines.json"
end_watches
step "done"
