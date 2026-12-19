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

# workerdrv_test.sh runs workerdrv.sh on kind and on the lab against
# fakes of the libraries it sources, and checks the commands each
# function gives kubectl and the files dry and dry_patch keep. Then it
# runs the drivers that source it on the lab's fakes.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}

mkdir -p "$T/root/test/e2e/g2" "$T/root/hack/lab" "$T/bin"
cp "$here/workerdrv.sh" "$here/k05.sh" "$T/root/test/e2e/g2/"
# The fake kubectl logs its argument count and arguments. It prints
# relay-1, admits the dry runs named good or controller-copy, and the
# first marker as a policy just installed would, and denies the others.
cat >"$T/bin/kubectl" <<'SH'
#!/bin/bash
echo "kubectl $#: $*" >>"$T/calls"
case $* in
*"get -n voip-ns1 pod relay-1 -o json"*) cat "$T/relay-1.json" ;;
*"get -n voip-ns2 pod relay-2 -o json"*) sed 's/relay-1/relay-2/; s/voip-ns1/voip-ns2/' "$T/relay-1.json" ;;
*"apply -o json -f -"*) cat >"$T/namespace.json"; echo '{"kind": "Namespace"}' ;;
# ng08-free is left from an earlier run.
*"create -o json -f -"*) cat >/dev/null; echo 'Error from server (AlreadyExists): namespaces "ng08-free" already exists' >&2; exit 1 ;;
*--dry-run=server*good* | *--dry-run=server*controller-copy*) echo '{"kind": "Pod"}' ;;
*--dry-run=server*requests/marker.json*)
  echo >>"$T/markers"
  (($(wc -l <"$T/markers") > 1)) || { echo '{"kind": "Pod"}'; exit 0; }
  echo "Error from server (Forbidden): ValidatingAdmissionPolicy 'relay-pods.dra.voip' with binding 'relay-pods.dra.voip' denied request: x" >&2
  exit 1 ;;
*--dry-run=server*)
  echo "Error from server (Forbidden): ValidatingAdmissionPolicy 'relay-pods.dra.voip' with binding 'relay-pods.dra.voip' denied request: x" >&2
  exit 1 ;;
*) echo '{"kind": "Pod"}' ;;
esac
SH
cat >"$T/relay-1.json" <<'JSON'
{"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "relay-1", "namespace": "voip-ns1", "uid": "u1"},
  "spec": {"nodeName": "worker-a", "priority": 0,
    "initContainers": [{"name": "install", "image": "relay@sha256:1", "command": ["voip-relay", "install", "/opt/voip-relay/voip-relay"]}],
    "containers": [{"name": "relay", "image": "rtpengine@sha256:2", "resources": {"claims": [{"name": "endpoint"}]}}],
    "resourceClaims": [{"name": "endpoint", "resourceClaimTemplateName": "relay-endpoint"}]},
  "status": {"resourceClaimStatuses": [{"name": "endpoint", "resourceClaimName": "claim-1"}]}}
JSON
sed -i "2a T=$T" "$T/bin/kubectl"
chmod +x "$T/bin/kubectl"
cat >"$T/root/test/e2e/g2/lib.sh" <<'SH'
out=$1
kubectl=(kubectl --kubeconfig "$out/cluster/kubeconfig")
g2_up() { echo "g2_up $*" >>"$T/calls"; }
wait_for() { echo "wait_for $*" >>"$T/calls"; }
SH
cat >"$T/root/hack/lab/lib.sh" <<'SH'
k() { kubectl --kubeconfig lab "$@"; }
log() { echo "log $*" >>"$T/calls"; }
wait_for() { eval "$2" >/dev/null || eval "$2" >/dev/null; }
SH
cat >"$T/driver.sh" <<'SH'
#!/bin/bash
set -o errexit -o nounset -o pipefail
source "$T/root/test/e2e/g2/workerdrv.sh"
drv_up
kc get pods >/dev/null
echo '{"kind": "Pod"}' | dry good system:serviceaccount:x:y
echo '{}' | dry bad ""
dry_patch image "" voip-ns1 relay-1 '[{"op": "test"}]'
await 10 "a pod" kc get pod "relay 1"
SH

chmod +x "$T/driver.sh"

# drive DRIVER ENV... runs DRIVER with ENV in a new OUT_DIR, $T/out, as
# the G3 runner does: by its path.
drive() {
  rm -rf "$T/out" "$T/calls" "$T/markers"
  mkdir "$T/out"
  env T="$T" PATH="$T/bin:$PATH" "${@:2}" "$1" "$T/out" || fail "$*: exit $?"
}

drive "$T/driver.sh" STAGE=
grep -qx 'g2_up 2' "$T/calls" || fail "kind: no g2_up 2: $(cat "$T/calls")"
grep -qx "kubectl 4: --kubeconfig $T/out/cluster/kubeconfig get pods" "$T/calls" || fail "kind: kc: $(cat "$T/calls")"
grep -qx 'wait_for 10 a pod kc get pod relay 1' "$T/calls" || fail "kind: await: $(cat "$T/calls")"

drive "$T/driver.sh" STAGE=stage
if grep -q g2_up "$T/calls"; then fail "lab: drv_up made a cluster"; fi
grep -qx 'kubectl 4: --kubeconfig lab get pods' "$T/calls" || fail "lab: kc: $(cat "$T/calls")"
# The pod name keeps its space through the lab's eval.
grep -qx 'kubectl 5: --kubeconfig lab get pod relay 1' "$T/calls" || fail "lab: await: $(cat "$T/calls")"
grep -qx "kubectl 10: --kubeconfig lab create --dry-run=server -o json -f $T/out/requests/good.json --as system:serviceaccount:x:y" "$T/calls" ||
  fail "dry: $(cat "$T/calls")"
grep -qx "kubectl 8: --kubeconfig lab create --dry-run=server -o json -f $T/out/requests/bad.json" "$T/calls" ||
  fail "dry without a user: $(cat "$T/calls")"
grep -qx 'kubectl 13: --kubeconfig lab patch --dry-run=server -o json -n voip-ns1 pod relay-1 --type=json -p \[{"op": "test"}\]' "$T/calls" ||
  fail "dry_patch: $(cat "$T/calls")"
[[ $(cat "$T/out/requests/good.json") == '{"kind": "Pod"}' && $(cat "$T/out/replies/good.txt") == '{"kind": "Pod"}' ]] ||
  fail "dry admitted: $(cat "$T/out/requests/good.json" "$T/out/replies/good.txt")"
grep -q '^Error from server (Forbidden): ' "$T/out/replies/bad.txt" || fail "dry denied: $(cat "$T/out/replies/bad.txt")"
[[ $(cat "$T/out/requests/image.json") == '[{"op": "test"}]' ]] || fail "dry_patch request: $(cat "$T/out/requests/image.json")"

# K05: the marker first, then each request as voip-controller but the
# patch, each changed only as its rule needs, in the files K05 reads.
drive "$T/root/test/e2e/g2/k05.sh" STAGE=stage
creates=$(grep -n -e '--dry-run=server' "$T/calls" | cut -d: -f1)
[[ $(grep -e '--dry-run=server' "$T/calls" | head -n 1) == *requests/marker.json* ]] || fail "k05: the marker is not first: $(cat "$T/calls")"
grep -q "denied request" "$T/out/marker.txt" || fail "k05: marker.txt is not the denial: $(cat "$T/out/marker.txt")"
(($(wc -l <<<"$creates") == 8)) || fail "k05: $(wc -l <<<"$creates") dry runs, want 8"
(($(grep -e 'create --dry-run=server' "$T/calls" | grep -c -e '--as system:serviceaccount:dra-voip-system:voip-controller$') == 7)) ||
  fail "k05: not every create as voip-controller: $(cat "$T/calls")"
grep -q -e 'patch --dry-run=server -o json -n voip-ns1 pod relay-1 --type=json -p .*rtpengine@sha256:2"}]$' "$T/calls" ||
  fail "k05: patch: $(cat "$T/calls")"
# The patch tests the init container's name before it replaces the image.
jq -e '.[0] == {op: "test", path: "/spec/initContainers/0/name", value: "install"} and .[1].op == "replace"' \
  "$T/out/requests/image-update.json" >/dev/null || fail "k05: patch request: $(cat "$T/out/requests/image-update.json")"
r=$T/out/requests
for check in "claim-twice-containers [.spec.containers[] | .name, .resources.claims[0].name] == [\"relay\", \"endpoint\", \"again\", \"endpoint\"]" \
  "claim-by-name .spec.resourceClaims == [{name: \"endpoint\", resourceClaimName: \"claim-1\"}]" \
  "sidecar-restart .spec.initContainers[0].restartPolicy == \"Always\"" \
  "sidecar-command .spec.initContainers[0].command[2] == \"/tmp/x\"" \
  "controller-copy .metadata == {name: \"k05-control\", namespace: \"voip-ns1\"} and .spec.nodeName == null and .spec.priority == null"; do
  jq -e "${check#* }" "$r/${check%% *}.json" >/dev/null || fail "k05: ${check%% *}: $(cat "$r/${check%% *}.json")"
done
for f in policies.json bindings.json relay-1.json marker.txt replies/{claim-twice-containers,claim-by-name,sidecar-restart,sidecar-command,image-update,controller-copy}.txt; do
  [[ -s $T/out/$f ]] || fail "k05: no $f"
done

# NG08: each restart request in voip-ns1 as voip-controller, then its
# control in ng08-free as the administrator, and both replays.
drive "$T/root/test/e2e/g2/k05.sh" STAGE=stage K05_SET=ng08
jq -e '.kind == "Namespace"' "$T/out/namespace-ng08-free.json" >/dev/null || fail "ng08: no namespace: $(cat "$T/calls")"
jq -e '.metadata.labels["pod-security.kubernetes.io/enforce"] == "privileged"' "$T/namespace.json" >/dev/null ||
  fail "ng08: namespace sent: $(cat "$T/namespace.json")"
for check in "restart-rules .spec.containers[0] | .restartPolicy == \"Never\" and .restartPolicyRules[0].action == \"Restart\"" \
  "restart-all .spec.containers[0].restartPolicyRules[0].action == \"RestartAllContainers\"" \
  "pod-on-failure .spec.restartPolicy == \"OnFailure\" and .metadata.namespace == \"voip-ns1\"" \
  "control-restart-all .spec.containers[0].restartPolicyRules[0].action == \"RestartAllContainers\" and .metadata.namespace == \"ng08-free\"" \
  "control-pod-on-failure .spec.restartPolicy == \"OnFailure\" and .metadata.namespace == \"ng08-free\"" \
  "replay-relay-2 .metadata == {name: \"k05-replay-2\", namespace: \"voip-ns2\"}"; do
  jq -e "${check#* }" "$r/${check%% *}.json" >/dev/null || fail "ng08: ${check%% *}: $(cat "$r/${check%% *}.json")"
done
for n in control-restart-rules control-restart-all control-pod-on-failure; do
  grep -q -e "-f $r/$n.json$" "$T/calls" || fail "ng08: $n not as the administrator: $(cat "$T/calls")"
  jq -e '.metadata.namespace == "ng08-free"' "$r/$n.json" >/dev/null || fail "ng08: $n not in ng08-free: $(cat "$r/$n.json")"
done
for n in restart-rules restart-all pod-on-failure replay-relay-1 replay-relay-2; do
  grep -q -e "-f $r/$n.json --as system:serviceaccount:dra-voip-system:voip-controller$" "$T/calls" ||
    fail "ng08: $n not as voip-controller: $(cat "$T/calls")"
done
(($(grep -c -e '--dry-run=server' "$T/calls") == 10)) || fail "ng08: $(grep -c -e '--dry-run=server' "$T/calls") dry runs, want 10"

if ((fails)); then exit 1; fi
echo "workerdrv_test.sh: ok"
