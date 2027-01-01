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

# Usage: D03_POINTS='POINT...' test/e2e/g3/d03.sh OUT_DIR
#
# D03's crash check on kind, on the cluster that hack/demo/demo.sh makes,
# with its CONTAINER_RUNTIME and DEMO_KEEP. DRAVOIP_DEMO_CLUSTER names the
# cluster, dravoip-g1-g3-d03 by default. dra-voip-node runs a build with
# the dravoip_faults tag, and the first worker's faults.json kills it once
# at each fault point of D03_POINTS. relay-1 and, once it is on a node or
# after 60 s, relay-2 are listed on that worker, whose one block relay-2
# waits for. Once relay-1 is Ready and its block tainted, or after 600 s
# and 30 s, it is deleted, and the run waits up to 600 s for relay-2 to be
# Ready. OUT_DIR gets the files for
# go run ./test/e2e/g3/cmd/judge D03 OUT_DIR: faults.json, fault-hits.log
# and its copy from just before relay-1 is deleted,
# fault-hits-relay-1.log, dra-voip-node's Pod on the worker at the end,
# watches of the worker, of its slices and of the relays' Pods from before
# relay-1 on, watch-whole when those of the slices and the Pods ran
# throughout and end with the objects as they are then, and
# node-watch-whole when the worker's did. To judge a run by hand, name
# OUT_DIR for the variant and set D03_POINTS to its points in the order of
# D03Points in d03.go.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-d03}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
source "$root/test/e2e/g3/watchlib.sh"

# ready NS POD: POD is Ready.
ready() {
  "${kubectl[@]}" get -n "$1" pod "$2" -o json | jq -e 'any(.status.conditions[]?; .type == "Ready" and .status == "True")' >/dev/null
}

# until_ready SECONDS NS POD waits for POD to be Ready, and does not stop
# the run when it is not: that is judged.
until_ready() {
  local end=$((SECONDS + $1))
  until ready "$2" "$3" || ((SECONDS >= end)); do sleep 2; done
}

# fault_image builds dra-voip-node with the dravoip_faults tag into an
# image and sets faults to the image's ID.
fault_image() {
  local ctx=$out/image-faults
  mkdir -p "$ctx"
  (cd "$root" && CGO_ENABLED=0 go build -tags dravoip_faults -trimpath -o "$ctx/dra-voip-node" ./cmd/dra-voip-node)
  printf 'FROM %s\nCOPY dra-voip-node /usr/local/bin/dra-voip-node\n' "$(jq -r .image "$root/_output/images/dra-voip-node.json")" >"$ctx/Containerfile"
  faults=$("$runtime" build -q -f "$ctx/Containerfile" -t localhost/dra-voip/dra-voip-node:g3-d03-faults "$ctx")
}

# put_faults puts faults.json on worker by a rename, as dra-voip-node may
# read it at any time.
put_faults() {
  "$runtime" cp "$out/faults.json" "$worker:/var/lib/dra-voip/faults.json.tmp"
  "$runtime" exec "$worker" mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json
}

# last_look removes the fault build, which the next run's would leave
# dangling; by ID, as another run may hold the tag by then.
# shellcheck disable=SC2329 # demo.sh's exit trap calls it
last_look() {
  if [[ -n ${faults:-} ]]; then "$runtime" rmi "$faults" >/dev/null || true; fi
}

fault_hits() { "$runtime" exec "$worker" sh -c 'cat /var/lib/dra-voip/fault-hits.log 2>/dev/null || true'; }

# A script that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

up 1
step "the blocks"
blocks

step "the fault build of dra-voip-node"
fault_image
digest=$("$root/hack/kind/cluster.sh" load "$name" localhost/dra-voip/dra-voip-node:g3-d03-faults)
"$helm" upgrade dra-voip "$root/deployments/helm/dra-voip" --kubeconfig "$out/cluster/kubeconfig" \
  --namespace dra-voip-system --reuse-values --wait --timeout 5m --set "images.node=$digest" \
  --set relay.startDeadlineSeconds=0
"${kubectl[@]}" rollout status -n dra-voip-system daemonset/dra-voip-node --timeout=300s
read -ra points <<<"${D03_POINTS:?}"
jq -n '[$ARGS.positional[] | {point: ., action: "kill", count: 1}]' --args "${points[@]}" >"$out/faults.json"
put_faults

step "the relays"
"${kubectl[@]}" get resourceslices --field-selector "spec.nodeName=$worker" --watch --output-watch-events -o json \
  >"$out/slices-watch.json" &
watcher=("$!")
"${kubectl[@]}" get pods -n "$ns" --watch --output-watch-events -o json >"$out/pods-watch.json" &
watcher+=("$!")
wait_for 30 "watch of the slices" test -s "$out/slices-watch.json"
"${kubectl[@]}" get nodes "$worker" --watch --output-watch-events -o json >"$out/node-watch.json" &
watcher+=("$!")
wait_for 30 "watch of the worker" test -s "$out/node-watch.json"
add_relay "$ns" relay-1 "$worker"
# relay-1 goes first. If it is on no node after 60 s, that is judged.
for _ in {1..30}; do
  [[ -n $("${kubectl[@]}" get -n "$ns" pod relay-1 --ignore-not-found -o jsonpath='{.spec.nodeName}') ]] && break
  sleep 2
done
add_relay "$ns" relay-2 "$worker"
until_ready 600 "$ns" relay-1
# The taint is on the slice before relay-1 is Ready; one never seen is judged.
for _ in {1..15}; do
  slice "$worker" | jq -s -e 'any(.[].spec.devices[]?; (.taints // []) != [])' >/dev/null && break
  sleep 2
done

step "relay-1's end"
fault_hits >"$out/fault-hits-relay-1.log"
"${kubectl[@]}" delete -n "$ns" pod/relay-1 --wait=false
until_ready 600 "$ns" relay-2
# The block's last state reaches the slice within 10 s.
sleep 15
if kill -0 "${watcher[0]}" 2>/dev/null && kill -0 "${watcher[1]}" 2>/dev/null &&
  watch_current "$out/slices-watch.json" "${kubectl[@]}" get resourceslices --field-selector "spec.nodeName=$worker" -o json &&
  watch_current "$out/pods-watch.json" "${kubectl[@]}" get pods -n "$ns" -o json; then touch "$out/watch-whole"; fi
if kill -0 "${watcher[2]}" 2>/dev/null && watch_current "$out/node-watch.json" "${kubectl[@]}" get nodes "$worker" -o json; then touch "$out/node-watch-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
fault_hits >"$out/fault-hits.log"
"${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$worker" \
  -o json >"$out/node-pods.json"
"${kubectl[@]}" get blockquarantines -o json >"$out/blockquarantines.json"
snapshot 2-end "relay-1 deleted, relay-2 waited for"
node_logs
step "done"
