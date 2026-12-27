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

# Usage: [K05_SET=k05|ng08|k06] test/e2e/g2/k05.sh OUT_DIR
#
# K05 of docs/cases/g2.md, on kind or on the lab as workerdrv.sh picks.
# Server dry runs of copies of relay-1's Pod, each changed to break one
# rule of the relay Pod policies, go as voip-controller, and a patch of
# relay-1's init image as the administrator. A copy that names relay-1's
# claim, the marker, is sent first until relay-pods denies it or for 60
# s, and an unchanged copy is the control. With K05_SET=ng08, NG08's
# restart requests go instead, each also to ng08-free, a namespace with
# no relay policy, and copies of relay-1 and relay-2 are sent again.
# With K05_SET=k06, K06's override variant sends relay-2 with its relay
# container's restartPolicy Always and with the Pod's restartPolicy
# OnFailure. ng08-free is applied, so a run on a cluster that kept it
# from an earlier run goes on. OUT_DIR gets what K05 or NG08 in
# test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
ctl=system:serviceaccount:dra-voip-system:voip-controller

# shellcheck disable=SC2016 # jq's $claim
by_name='.spec.resourceClaims = [{name: "endpoint", resourceClaimName: $claim}]'

# marker_denied: relay-pods denies a copy that names relay-1's claim.
marker_denied() {
  copy relay-1 k05-marker "$by_name" --arg claim "$claim" | dry marker "$ctl"
  grep -q "ValidatingAdmissionPolicy 'relay-pods.dra.voip'" "$out/replies/marker.txt"
}

drv_up
step "the policies and the relays"
mkdir -p "$out/objects"
kc get validatingadmissionpolicies -o json >"$out/policies.json"
kc get validatingadmissionpolicybindings -o json >"$out/bindings.json"
kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1.json"
kc get -n voip-ns2 pod relay-2 -o json >"$out/relay-2.json"
kc get -n voip-ns1 pods -o json >"$out/objects/pods-voip-ns1-before.json"
claim=$(jq -er '.status.resourceClaimStatuses[0].resourceClaimName' "$out/relay-1.json")
try_await 60 marker_denied || step "the marker not denied by relay-pods within 60 s"
cp "$out/replies/marker.txt" "$out/marker.txt"

k05() {
  copy relay-1 k05-twice '.spec.containers += [.spec.containers[] | select(.name == "relay") | .name = "again"]' |
    dry claim-twice-containers "$ctl"
  copy relay-1 k05-by-name "$by_name" --arg claim "$claim" | dry claim-by-name "$ctl"
  copy relay-1 k05-restart '(.spec.initContainers[] | select(.name == "install")).restartPolicy = "Always"' |
    dry sidecar-restart "$ctl"
  copy relay-1 k05-command '(.spec.initContainers[] | select(.name == "install")).command = ["voip-relay", "install", "/tmp/x"]' |
    dry sidecar-command "$ctl"
  local image
  image=$(jq -er '.spec.containers[] | select(.name == "relay") | .image' "$out/relay-1.json")
  dry_patch image-update "" voip-ns1 relay-1 "$(jq -nc --arg image "$image" '[
    {op: "test", path: "/spec/initContainers/0/name", value: "install"},
    {op: "replace", path: "/spec/initContainers/0/image", value: $image}]')"
  copy relay-1 k05-control . | dry controller-copy "$ctl"
}

# A container takes restartPolicyRules only with its own restartPolicy.
# shellcheck disable=SC2016 # jq's $action
rules='(.spec.containers[] | select(.name == "relay")) |= . + {restartPolicy: "Never",
  restartPolicyRules: [{action: $action, exitCodes: {operator: "In", values: [1]}}]}'

ng08() {
  # Outside the relay namespaces the relays' user may not be on the host network.
  local name edit action free='.metadata.namespace = "ng08-free" | del(.spec.hostNetwork)'
  jq -n '{apiVersion: "v1", kind: "Namespace", metadata: {name: "ng08-free",
    labels: {"pod-security.kubernetes.io/enforce": "privileged"}}}' | kc apply -o json -f - >"$out/namespace-ng08-free.json"
  kc get --raw /metrics | grep -E '^kubernetes_feature_enabled\{name="(ContainerRestartRules|RestartAllContainersOnContainerExits)"' \
    >"$out/features.txt" || true
  for name in restart-rules restart-all pod-on-failure; do
    edit=$rules action=Restart
    case $name in
    restart-all) action=RestartAllContainers ;;
    pod-on-failure) edit='.spec.restartPolicy = "OnFailure"' ;;
    esac
    copy relay-1 "ng08-$name" "$edit" --arg action "$action" | dry "$name" "$ctl"
    copy relay-1 "ng08-$name" "$edit | $free" --arg action "$action" | dry "control-$name" ""
  done
  copy relay-1 k05-replay-1 . | dry replay-relay-1 "$ctl"
  copy relay-2 k05-replay-2 . | dry replay-relay-2 "$ctl"
}

k06() {
  copy relay-2 k06-always '(.spec.containers[] | select(.name == "relay")).restartPolicy = "Always"' |
    dry override-container-always "$ctl"
  copy relay-2 k06-on-failure '.spec.restartPolicy = "OnFailure"' | dry override-pod-on-failure "$ctl"
}

step "the requests of ${K05_SET:=k05}"
case $K05_SET in
k05 | ng08 | k06) "$K05_SET" ;;
*) fail "K05_SET is $K05_SET, not k05, ng08 or k06" ;;
esac
kc get -n voip-ns1 pods -o json >"$out/objects/pods-voip-ns1-after.json"
step "done"
