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

# Usage: test/baselines/samehost.sh OUT_DIR
#
# The same-host baseline on kind (test/baselines/README.md, B03): the
# demo's cluster with relay-1 on the first worker's block, and KubeVoIP's
# relay of test/baselines/kubevoip.sh in its Service mode on the same
# workers. The demo's call runs through relay-1, then through KubeVoIP's
# replica 0. OUT_DIR/sockets has, for each worker, the UDP sockets that ss
# shows in the node's network namespace and in that of each KubeVoIP Pod
# on it, before and after the calls. DRAVOIP_DEMO_CLUSTER names the
# cluster, dravoip-g1-samehost by default.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-samehost}
# shellcheck source=test/baselines/kubevoip.sh
source "$root/test/baselines/kubevoip.sh"

# sockets WHEN writes OUT_DIR/sockets/NODE-WHEN.txt for each worker: the
# node's UDP sockets, then those of each KubeVoIP Pod on the node.
sockets() {
  local n pods pod id
  mkdir -p "$out/sockets"
  for n in "$worker" "$worker2"; do
    pods=$("${kubectl[@]}" get -n "$kv_ns" pods -l app.kubernetes.io/name=rtpengine --field-selector "spec.nodeName=$n" \
      -o jsonpath='{range .items[*]}{.metadata.name} {.status.containerStatuses[0].containerID}{"\n"}{end}')
    {
      echo "# node $n"
      "$runtime" exec "$n" ss -uanpH
      while read -r pod id; do
        [[ -n $pod ]] || continue
        echo "# pod $pod"
        # shellcheck disable=SC2016 # expanded in the node
        "$runtime" exec "$n" sh -c 'nsenter -t "$(crictl inspect -o go-template --template "{{.info.pid}}" "$1")" -n ss -uanpH' sh "${id#containerd://}"
      done <<<"$pods"
    } >"$out/sockets/$n-$1.txt"
  done
}

# A script that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

up 1
step "the relay"
blocks
add_relay "$ns" relay-1 "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s || fail "relay-1 is not Ready"
wait_for 60 RelayEpoch epoch

step "MetalLB"
metallb
step "KubeVoIP"
kubevoip
sockets before

step "the call through relay-1"
call "$ns" relay-1 "$out/call-dra"
step "the call through KubeVoIP"
# call left relay-1's flags in flags.
kubevoip_flags
kubevoip_call "$out/call-kubevoip"
sockets after
step "done"
