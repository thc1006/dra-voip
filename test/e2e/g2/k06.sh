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
# is still denied. The binding is put back on every way out, and the
# copy of relay-2 is denied again. OUT_DIR gets what K06 in test/e2e/g2
# reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
ctl=system:serviceaccount:dra-voip-system:voip-controller
binding='relay-pods.dra.voip'
values=/spec/matchResources/namespaceSelector/matchExpressions/0/values
always='(.spec.containers[] | select(.name == "relay")).restartPolicy = "Always"'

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

drv_up
step "relay-2 and the binding"
kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1.json"
kc get -n voip-ns2 pod relay-2 -o json >"$out/relay-2-before.json"
kc get validatingadmissionpolicybinding "$binding" -o json >"$out/binding-before.json"
namespaces=$(jq -c ".spec.matchResources.namespaceSelector.matchExpressions[0].values" "$out/binding-before.json")
at_exit restore
swap "$namespaces" '["voip-ns1"]' >"$out/binding-narrowed.json"
await 60 "admission of the marker in voip-ns2 only" narrowed

step "the binding put back"
restore
await 60 "denial of the marker in voip-ns2" restored
step "done"
