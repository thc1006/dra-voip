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

# Usage: test/baselines/kubevoip.sh OUT_DIR
#
# The KubeVoIP baseline on kind (test/baselines/README.md): KubeVoIP 0.6.8
# from its chart and its relay of deployments/baselines/kubevoip with two
# replicas behind LoadBalancer Services, MetalLB giving those Services
# addresses of the kind network. The chart and the MetalLB manifest must
# match their sha256, and every image is pinned by digest. The cluster,
# its steps, DEMO_KEEP and CONTAINER_RUNTIME are those of
# hack/demo/demo.sh; DRAVOIP_DEMO_CLUSTER names the cluster,
# dravoip-g1-kubevoip by default.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-kubevoip}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"

deploy=$root/deployments/baselines
kv_ns=kubevoip
# KubeVoIP's release v0.6.8 is commit 6fc8ec239ed9b7b62e91687c699baf2ece430c61;
# the sha256 is that of the chart's layer on ghcr.io.
kv_chart=oci://ghcr.io/kubevoip/charts/kubevoip
kv_version=0.6.8
kv_sha256=615652b9f97e5f65db354c911de9881f44e9e69147778116fea8c4c1bab741e1
metallb_url=https://raw.githubusercontent.com/metallb/metallb/v0.16.2/config/manifests/metallb-native.yaml
metallb_sha256=e5f7c268f114c446dc60aaad71b7cabf861f637743e033e354d7d48592807c6d
metallb_images=(
  quay.io/metallb/controller:v0.16.2@sha256:34a6f107f29c4fc6e9d084a7f3bdb781aae7b5ee2b534195a2775ab68c09c503
  quay.io/metallb/speaker:v0.16.2@sha256:01666518b091a6651d68891c802db84b2219495d7e0e41c2e61c46f9976be231
)

# checked FILE SHA256 fails unless FILE has that sha256.
checked() {
  local got
  got=$(sha256sum "$1")
  [[ ${got%% *} == "$2" ]] || fail "$1 has sha256 ${got%% *}, not $2"
}

# pool prints the addresses MetalLB gives: .240 to .247 of the cluster's
# network, as g0run names its hosts by the last byte (.205, .221 to .224).
pool() {
  local base=${subnet%/*}
  echo "${base%.*}.240-${base%.*}.247"
}

# metallb installs MetalLB with its images pinned and its pool.
metallb() {
  local f=$out/upstream/metallb-native.yaml img
  local pin=()
  mkdir -p "$out/upstream"
  curl -fsSL --proto '=https' --retry 3 -o "$f" "$metallb_url"
  checked "$f" "$metallb_sha256"
  for img in "${metallb_images[@]}"; do
    pin+=(-e "s|image: ${img%@*}\$|image: $img|")
  done
  sed "${pin[@]}" "$f" >"$out/upstream/metallb-pinned.yaml"
  "${kubectl[@]}" apply -f "$out/upstream/metallb-pinned.yaml"
  "${kubectl[@]}" -n metallb-system rollout status deployment/controller --timeout=300s
  "${kubectl[@]}" -n metallb-system rollout status daemonset/speaker --timeout=300s
  sed "s|POOL|$(pool)|" "$deploy/metallb/l2.yaml" >"$out/upstream/l2.yaml"
  # The pool goes through MetalLB's webhook, which may not serve yet.
  wait_for 120 "MetalLB's pool" "${kubectl[@]}" apply -f "$out/upstream/l2.yaml"
}

# kubevoip installs KubeVoIP's chart in its namespace and its relay.
kubevoip() {
  "$helm" pull "$kv_chart" --version "$kv_version" --destination "$out/upstream"
  checked "$out/upstream/kubevoip-$kv_version.tgz" "$kv_sha256"
  "$helm" install kubevoip "$out/upstream/kubevoip-$kv_version.tgz" --kubeconfig "$out/cluster/kubeconfig" \
    --namespace "$kv_ns" --create-namespace --wait --timeout 5m -f "$deploy/kubevoip/values.yaml"
  "${kubectl[@]}" apply -n "$kv_ns" -f "$deploy/kubevoip/relay.yaml"
  "${kubectl[@]}" wait -n "$kv_ns" --for=condition=Ready mediarelay/relay --timeout=300s
}

# A script that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

start_cluster
subnet=$(kind_subnet)
helm=$("$root/hack/fetch-helm.sh")/v4.3.3/helm

step "MetalLB"
metallb
step "KubeVoIP"
kubevoip
step "done"
