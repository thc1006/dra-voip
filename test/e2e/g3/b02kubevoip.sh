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

# Usage: [B02_VARIANT=V] test/e2e/g3/b02kubevoip.sh OUT_DIR
#
# The KubeVoIP arm of B02 (#2952) on kind, without calls: KubeVoIP's
# MediaRelay of test/baselines/kubevoip.sh goes from two replicas to
# three. In variant widen (the default) its range grows by one replica's
# ports, so the old replicas keep theirs; in variant replicas only the
# count changes and KubeVoIP splits the same range again. The watches of
# the namespace's MediaRelays, Deployments, Services, EndpointSlices and
# Pods go to OUT_DIR as F02's do, with every object before and after the
# change, and OUT_DIR/expansion.json gets when they saw each step of
# adding replica 2.
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-b02kv}
# shellcheck source=test/baselines/kubevoip.sh
source "$root/test/baselines/kubevoip.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
source "$root/test/e2e/g3/f02lib.sh"
variant=${B02_VARIANT:-widen}
case $variant in
  widen) change='{"spec": {"replicas": 3, "media": {"end": 22023}}}' ;;
  replicas) change='{"spec": {"replicas": 3}}' ;;
  *) fail "unknown B02_VARIANT $variant" ;;
esac
kinds=(mediarelays deployments services endpointslices pods)
all=$(IFS=,; echo "${kinds[*]}")

# ready_endpoint SERVICE succeeds once an EndpointSlice of SERVICE has a
# ready endpoint; an unset ready is ready, as the API says.
ready_endpoint() {
  "${kubectl[@]}" get -n "$kv_ns" endpointslices -l "kubernetes.io/service-name=$1" -o json |
    jq -e '[.items[].endpoints[]? | select(.conditions.ready != false)] | length > 0'
}

# last_look stops the watches when the run fails.
# shellcheck disable=SC2329 # demo.sh's exit trap calls it
last_look() { f02_unwatch; }

# expansion stops the watches, writes OUT_DIR/expansion.json, and fails
# unless the watches ran until then and it has every step of replica 2.
expansion() {
  f02_unwatch
  (cd "$root" && go run ./test/e2e/g3/cmd/expansion -kubevoip 2 "$out" relay) >"$out/expansion.json"
  f02_expanded accepted allocated serving ready
}

# A script that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

start_cluster "$rtpengine" "$pjsua"
subnet=$(kind_subnet)
helm=$("$root/hack/fetch-helm.sh")/v4.3.3/helm
step "MetalLB"
metallb
step "KubeVoIP"
kubevoip
"${kubectl[@]}" get -n "$kv_ns" "$all" -o json >"$out/before.json"
for k in "${kinds[@]}"; do
  f02_timed "$out/$k-watch.json" "$k" -n "$kv_ns"
done
# Each kind has objects already, so a watch has started once its file has a line.
for k in "${kinds[@]}"; do
  wait_for 30 "watch of the $k" test -s "$out/$k-watch.json"
done

step "replica 2 ($variant)"
"${kubectl[@]}" patch -n "$kv_ns" mediarelay relay --type merge -p "$change"
wait_for 120 "Deployment relay-rtpengine-2" "${kubectl[@]}" get -n "$kv_ns" deployment relay-rtpengine-2
for i in 0 1 2; do
  "${kubectl[@]}" rollout status -n "$kv_ns" "deployment/relay-rtpengine-$i" --timeout=300s
done
wait_for 60 "ready endpoint of relay-rtpengine-2" ready_endpoint relay-rtpengine-2
"${kubectl[@]}" get -n "$kv_ns" "$all" -o json >"$out/after.json"
expansion
step "done"
