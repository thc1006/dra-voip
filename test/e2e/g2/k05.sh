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

# Usage: test/e2e/g2/k05.sh OUT_DIR
#
# K05 of docs/cases/g2.md, on kind or on the lab as workerdrv.sh picks.
# Server dry runs of copies of relay-1's Pod, each changed to break one
# rule of the relay Pod policies, go as voip-controller, and a patch of
# relay-1's init image as the administrator. A copy that names relay-1's
# claim is sent first until relay-pods denies it, and an unchanged copy
# is the control. OUT_DIR gets what K05 in test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
ctl=system:serviceaccount:dra-voip-system:voip-controller

# copy NAME EDIT [JQ_ARG...] prints relay-1 as a client sends it, named
# NAME and changed by the jq filter EDIT.
copy() {
  jq "${@:3}" --arg name "$1" '{apiVersion, kind, metadata: {name: $name, namespace: .metadata.namespace},
    spec: (.spec | del(.nodeName, .priority, .preemptionPolicy))} | '"$2" "$out/relay-1.json"
}

# shellcheck disable=SC2016 # jq's $claim
by_name='.spec.resourceClaims = [{name: "endpoint", resourceClaimName: $claim}]'

# marker_denied: relay-pods denies a copy that names relay-1's claim.
marker_denied() {
  copy k05-marker "$by_name" --arg claim "$claim" | dry marker "$ctl"
  grep -q "ValidatingAdmissionPolicy 'relay-pods.dra.voip'" "$out/replies/marker.txt"
}

drv_up
step "the policies and relay-1"
mkdir -p "$out/objects"
kc get validatingadmissionpolicies -o json >"$out/policies.json"
kc get validatingadmissionpolicybindings -o json >"$out/bindings.json"
kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1.json"
kc get -n voip-ns1 pods -o json >"$out/objects/pods-voip-ns1-before.json"
claim=$(jq -er '.status.resourceClaimStatuses[0].resourceClaimName' "$out/relay-1.json")
await 60 "denial of the marker by relay-pods" marker_denied
cp "$out/replies/marker.txt" "$out/marker.txt"

step "the requests"
copy k05-twice '.spec.containers += [.spec.containers[] | select(.name == "relay") | .name = "again"]' |
  dry claim-twice-containers "$ctl"
copy k05-by-name "$by_name" --arg claim "$claim" | dry claim-by-name "$ctl"
copy k05-restart '(.spec.initContainers[] | select(.name == "install")).restartPolicy = "Always"' |
  dry sidecar-restart "$ctl"
copy k05-command '(.spec.initContainers[] | select(.name == "install")).command = ["voip-relay", "install", "/tmp/x"]' |
  dry sidecar-command "$ctl"
image=$(jq -er '.spec.containers[] | select(.name == "relay") | .image' "$out/relay-1.json")
dry_patch image-update "" voip-ns1 relay-1 "$(jq -nc --arg image "$image" '[
  {op: "test", path: "/spec/initContainers/0/name", value: "install"},
  {op: "replace", path: "/spec/initContainers/0/image", value: $image}]')"
copy k05-control . | dry controller-copy "$ctl"
kc get -n voip-ns1 pods -o json >"$out/objects/pods-voip-ns1-after.json"
step "done"
