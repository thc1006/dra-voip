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

# Usage: [SAMEHOST_MODE=M] test/baselines/samehost.sh OUT_DIR
#
# The same-host baseline on kind (test/baselines/README.md, B03): the
# demo's cluster with relay-1 on the first worker's block, and KubeVoIP's
# relay on the same workers. In mode service (the default) that is the
# relay of test/baselines/kubevoip.sh in KubeVoIP's Service mode; in mode
# hostnetwork, that of deployments/baselines/kubevoip/relay-hostnetwork.yaml
# on the nodes' network, with replica 0 on the first worker, replica 1 on
# the second and a replica 2 that cannot be placed, whose scheduling
# events go to OUT_DIR/scheduling.json. The demo's call runs through
# relay-1, then through KubeVoIP's replica 0. OUT_DIR/sockets has, for
# each worker, the UDP sockets that ss shows in the node's network
# namespace and in that of each KubeVoIP Pod on it, before and after the
# calls. DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-samehost by
# default.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-samehost}
# shellcheck source=test/baselines/kubevoip.sh
source "$root/test/baselines/kubevoip.sh"
mode=${SAMEHOST_MODE:-service}
[[ $mode == service || $mode == hostnetwork ]] || fail "unknown SAMEHOST_MODE $mode"

# sockets WHEN writes OUT_DIR/sockets/NODE-WHEN.txt for each worker: the
# node's UDP sockets, then those of each KubeVoIP Pod on the node.
# PROC_ROOT keeps ss off sock_diag, which would load kernel modules.
sockets() {
  local n pods pod id
  mkdir -p "$out/sockets"
  for n in "$worker" "$worker2"; do
    pods=$("${kubectl[@]}" get -n "$kv_ns" pods -l app.kubernetes.io/name=rtpengine --field-selector "spec.nodeName=$n" \
      -o jsonpath='{range .items[*]}{.metadata.name} {.status.containerStatuses[0].containerID}{"\n"}{end}')
    {
      echo "# node $n"
      "$runtime" exec "$n" env PROC_ROOT=/proc ss -uanpH
      while read -r pod id; do
        [[ -n $pod ]] || continue
        echo "# pod $pod"
        # shellcheck disable=SC2016 # expanded in the node
        "$runtime" exec "$n" sh -c 'nsenter -t "$(crictl inspect -o go-template --template "{{.info.pid}}" "$1")" -n env PROC_ROOT=/proc ss -uanpH' sh "${id#containerd://}"
      done <<<"$pods"
    } >"$out/sockets/$n-$1.txt"
  done
}

# grow REPLICAS END ADDRESS... gives KubeVoIP's relay REPLICAS replicas on
# ports 22000 to END, replica i advertising the i-th ADDRESS.
grow() {
  local o
  o=$(jq -nc '[$ARGS.positional | to_entries[] | {replica: .key, externalAddress: .value}]' --args "${@:3}")
  "${kubectl[@]}" patch -n "$kv_ns" mediarelay relay --type merge \
    -p "{\"spec\": {\"replicas\": $1, \"media\": {\"end\": $2}, \"network\": {\"replicaOverrides\": $o}}}"
}

# placed INSTANCE NODE fails unless KubeVoIP's replica INSTANCE has one
# Pod, on NODE.
placed() {
  "${kubectl[@]}" get -n "$kv_ns" pods -l "app.kubernetes.io/instance=$1" -o json |
    jq -e --arg n "$2" '[.items[].spec.nodeName] == [$n]' >/dev/null || fail "KubeVoIP's $1 is not on $2 alone"
}

# scheduling writes replica 2's FailedScheduling events to
# OUT_DIR/scheduling.json and fails while there are none.
scheduling() {
  "${kubectl[@]}" get -n "$kv_ns" events --field-selector reason=FailedScheduling -o json |
    jq '.items |= map(select(.involvedObject.name | startswith("relay-rtpengine-2-")))' >"$out/scheduling.json"
  jq -e '.items | length > 0' "$out/scheduling.json"
}

# hostnetwork runs KubeVoIP's relay on the workers' network. The second
# worker is tainted while replica 0 starts, so it starts on the first;
# replica 1 then finds the first worker's control port taken, and so
# does replica 2 on both. Each range keeps its 8 ports as replicas are
# added, so no replica is rolled. The cluster's Pod Security level is
# baseline, which rejects Pods on the host network outside the exempt
# namespaces of hack/kind/pod-security.yaml, so KubeVoIP's namespace is
# made privileged first.
hostnetwork() {
  "${kubectl[@]}" create namespace "$kv_ns"
  "${kubectl[@]}" label namespace "$kv_ns" pod-security.kubernetes.io/enforce=privileged \
    pod-security.kubernetes.io/audit=privileged pod-security.kubernetes.io/warn=privileged
  "${kubectl[@]}" taint node "$worker2" dravoip.test/samehost=:NoSchedule
  kv_relay=$out/relay-hostnetwork.yaml
  sed "s|WORKER|${ips[0]}|" "$deploy/kubevoip/relay-hostnetwork.yaml" >"$kv_relay"
  kubevoip
  "${kubectl[@]}" taint node "$worker2" dravoip.test/samehost:NoSchedule-
  grow 2 22015 "${ips[0]}" "${ips[1]}"
  wait_for 120 "Deployment relay-rtpengine-1" "${kubectl[@]}" get -n "$kv_ns" deployment relay-rtpengine-1
  "${kubectl[@]}" rollout status -n "$kv_ns" deployment/relay-rtpengine-1 --timeout=300s
  placed relay-0 "$worker"
  placed relay-1 "$worker2"
  grow 3 22023 "${ips[0]}" "${ips[1]}" "${ips[0]}"
  wait_for 120 "FailedScheduling event" scheduling
}

# A script that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

up 1
step "the relay"
blocks
add_relay "$ns" relay-1 "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s || fail "relay-1 is not Ready"
wait_for 60 RelayEpoch epoch

if [[ $mode == service ]]; then
  step "MetalLB"
  metallb
  step "KubeVoIP"
  kubevoip
else
  step "KubeVoIP on the nodes' network"
  hostnetwork
fi
sockets before

step "the call through relay-1"
call "$ns" relay-1 "$out/call-dra"
step "the call through KubeVoIP"
kubevoip_call "$out/call-kubevoip"
sockets after
step "done"
