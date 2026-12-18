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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR test/e2e/g3/t01.sh OUT_DIR 3<LAB_LOCK
#
# T01, the trial of the G3 runner on the lab, with the chart that
# hack/lab/g3.sh installed: relay-1 is listed in voip-ns1 on worker-a,
# and the run waits up to 300 s for its Pod to be Ready. Then the lab's
# g0run places the oracle call of lab m01, with the lab lock its caller
# holds on fd 3. OUT_DIR gets what go run ./test/e2e/g3/cmd/judge T01
# OUT_DIR reads: the Relay, the Pod as last read and the call's run in
# call/.

set -o errexit -o nounset -o pipefail

out=$1
k() { kubectl --kubeconfig "${KUBECONFIG:?}" "$@"; }

jq -n '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: "relay-1", namespace: "voip-ns1"},
  spec: {nodeNames: ["worker-a"]}}' >"$out/relay-1.json"
k create -f "$out/relay-1.json"
end=$((SECONDS + 300))
until k get -n voip-ns1 pod relay-1 -o json >"$out/pod.json" 2>/dev/null &&
  jq -e 'any(.status.conditions[]?; .type == "Ready" and .status == "True")' "$out/pod.json" >/dev/null; do
  ((SECONDS < end)) || break
  sleep 2
done
"${LAB_STATE:?}/bin/current/g0run" lab m01 -state "$LAB_STATE" -out "$out/call" -lock-fd 3 >"$out/call.log" 2>&1 ||
  echo "g0run lab m01: exit $?" >>"$out/call.log"
