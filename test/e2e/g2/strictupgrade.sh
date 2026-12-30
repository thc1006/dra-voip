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

# Usage: UPGRADE_BASE=COMMIT test/e2e/g2/strictupgrade.sh OUT_DIR
#
# The upgrade with witness.source kamailio from a base whose relays refuse
# port-latching, and strict-source too if the base is older than that flag,
# in the steps docs/operations.md gives, on the cluster that
# hack/demo/demo.sh makes, with its CONTAINER_RUNTIME and DEMO_KEEP.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-strict by default.
# It installs the chart and images of the commit UPGRADE_BASE, built in its
# worktree _output/upgrade-base/COMMIT unless that records them, with
# Kamailio and relay-1 on the first worker. Then it upgrades to HEAD with
# kamailio.strictSource and kamailio.portLatching false, which starts
# Kamailio again, and a call through relay-1 must pass; with them true, while
# relay-1 still runs the base's relay, relay-1 must refuse the call's offer;
# once relay-2 has replaced relay-1, a call through relay-2 must pass with
# the flags.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-strict}
# shellcheck source=test/e2e/g2/lib.sh
source "$root/test/e2e/g2/lib.sh"
base=$(git -C "$root" rev-parse --verify "${UPGRADE_BASE:?the commit to install first}^{commit}")
tree=$root/_output/upgrade-base/$base

# current: the executor applied every set in Kamailio's present
# incarnation; acked alone also holds for the Pod before a restart.
current() {
  local inc
  inc=$("${kubectl[@]}" get controlterm kamailio-0 -o jsonpath='{.status.incarnation}')
  "${kubectl[@]}" get setauthorities -o json | jq -e --arg i "$inc" '$i != "" and (.items | length > 0 and
    all(.status.revision >= .spec.revision and .status.readBack == "Matched" and .status.incarnation == $i))'
}

# upgrade FLAGS upgrades to HEAD's chart and images with
# kamailio.strictSource and kamailio.portLatching FLAGS, then starts Kamailio
# again, which a new executor image or a flag's argument does by itself, and
# waits until it holds relay-1's set again.
upgrade() {
  make -C "$root" apply-crds KUBECTL="kubectl --kubeconfig $out/cluster/kubeconfig" || fail "make apply-crds failed"
  "$helm" upgrade dra-voip "$root/deployments/helm/dra-voip" --kubeconfig "$out/cluster/kubeconfig" \
    --namespace dra-voip-system --reset-then-reuse-values --wait --timeout 5m \
    --set "images.node=${head_digests[0]}" --set "images.controller=${head_digests[1]}" \
    --set "relay.image=${head_digests[2]}" --set "relay.rtpengineImage=${head_digests[3]}" \
    --set "images.executor=$head_executor" --set "kamailio.strictSource=$1" --set "kamailio.portLatching=$1" >"$out/helm-flags-$1.log" 2>&1 ||
    fail "helm upgrade with the flags $1 failed; see $out/helm-flags-$1.log"
  "${kubectl[@]}" rollout restart -n kamailio deployment/kamailio
  "${kubectl[@]}" rollout status -n kamailio deployment/kamailio --timeout=300s || fail "Kamailio did not start again"
  wait_for 240 "ControlTerm that the executor fenced to and opened" fenced
  wait_for 300 "every set applied in Kamailio's new incarnation" current
}

# place NAME places a call through Kamailio into OUT_DIR/call-NAME and
# prints its exit status.
place() {
  local rc=0
  path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -out "$out/call-$1" -duration 10s \
    >"$out/call-$1.log" 2>&1 || rc=$?
  echo "$rc"
}

tagged=() relays=() placing=() pinned=()
for img in kamailio postgres; do
  ref=$(git -C "$root" show "$base:deployments/helm/dra-voip/values.yaml" | sed -n "s/^  $img: //p")
  "$runtime" image inspect "$ref" >/dev/null 2>&1 || fail "image $ref is missing; run $runtime pull $ref"
  pinned+=("$ref")
done
cluster_up 2
head_digests=("${digests[@]}")
built voip-kamailio-executor
head_executor=$(jq -r .image "$root/_output/images/voip-kamailio-executor.json")

step "the base's images"
[[ -d $tree ]] || git -C "$root" worktree add --detach "$tree" "$base"
echo "$base" >"$out/base"
images=()
root=$tree head=$base built dra-voip-node voip-controller voip-relay voip-kamailio-executor
for img in dra-voip-node voip-controller voip-relay voip-kamailio-executor; do
  images+=("$(jq -r .image "$tree/_output/images/$img.json")")
done
for ref in "${pinned[@]}"; do
  # cluster.sh loads only localhost/REPO:TAG.
  short=${ref%@*}
  "$runtime" tag "$ref" "localhost/dra-voip/${short##*/}"
  tagged+=("localhost/dra-voip/${short##*/}")
  images+=("localhost/dra-voip/${short##*/}")
done
images+=("$head_executor")
"$root/hack/kind/cluster.sh" load "$name" "${images[@]}" >"$out/digests-base.txt"
mapfile -t based <"$out/digests-base.txt"
head_executor=${based[6]}
# The base runs HEAD's RTPengine image, which is pinned.
digests=("${based[0]}" "${based[1]}" "${based[2]}" "${head_digests[3]}")

step "the base's chart with Kamailio"
cp_ip=$("$runtime" inspect --format "{{(index .NetworkSettings.Networks \"$name\").IPAddress}}" "$name-control-plane")
path ualist -subnet "$subnet" -kamailio "$cp_ip" -uas 2 >"$out/ua.list"
manifests 2 -sets >"$out/sets.yaml"
"${kubectl[@]}" create namespace kamailio
chart=$tree/deployments/helm/dra-voip install_chart --set witness.source=kamailio --set relay.protocol=2 \
  --set "images.executor=${based[3]}" --set "images.kamailio=${based[4]}" --set "images.postgres=${based[5]}" \
  --set "kamailio.listen=$cp_ip:5060" --set-file "kamailio.uaList=$out/ua.list"
"${kubectl[@]}" wait -n kamailio --for=condition=Ready pod -l app.kubernetes.io/name=kamailio --timeout=300s ||
  fail "the Kamailio Pod is not Ready"
wait_for 240 "ControlTerm that the executor fenced to and opened" fenced
"${kubectl[@]}" apply -f "$out/sets.yaml"
wait_for 120 "read-back of every set from Kamailio" acked
blocks
add_relay "$ns" relay-1 "$worker"
relays=("$ns relay-1")
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s || fail "relay-1 is not Ready"
wait_for 120 "candidate set of relay-1 in Kamailio" candidate "$(claim "$ns" relay-1 | jq -r .metadata.uid)"

step "the upgrade without the flags, and a call through relay-1"
upgrade false
[[ $(place off) == 0 ]] || fail "the call through relay-1 failed after the upgrade without the flags; see $out/call-off.log"
carried "$ns" relay-1 || fail "relay-1 did not carry the call after the upgrade without the flags"

step "the flags on while relay-1 runs the base's relay"
upgrade true
[[ $(place early) != 0 ]] || fail "a call passed through relay-1 of the base with the flags on"
relay_log "$ns" relay-1
grep -q 'flags \[strict-source port-latching\] not allowed' "$out/summary/relay-relay-1.log" ||
  fail "relay-1 did not refuse the flags; see $out/summary/relay-relay-1.log"

step "relay-2 in place of relay-1, and a call with the flags"
"${kubectl[@]}" delete pod -n "$ns" relay-1 --wait=true
add_relay "$ns" relay-2 "$worker"
relays+=("$ns relay-2")
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-2 --timeout=300s || fail "relay-2 is not Ready"
wait_for 120 "candidate set of relay-2 in Kamailio" candidate "$(claim "$ns" relay-2 | jq -r .metadata.uid)"
[[ $(place on) == 0 ]] || fail "the call through relay-2 with the flags failed; see $out/call-on.log"
carried "$ns" relay-2 || fail "relay-2 did not carry the call with the flags"
step "done"
