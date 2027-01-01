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

# Usage: KUBECONFIG=FILE STAGE=DIR D03_POINTS='POINT...' test/e2e/g3/d03lab.sh OUT_DIR
#
# D03's crash check on the lab, as test/e2e/g3/d03.sh runs it on kind, on
# the chart that hack/lab/g3.sh installed with dra-voip-node's fault build
# and one block on each worker, and with hack/lab/lib.sh's access to the
# VMs. worker-a's faults.json kills dra-voip-node once at each fault point
# of D03_POINTS. relay-1 and, once it is on a node or after 60 s, relay-2
# are listed on worker-a; once relay-1 is Ready and its block tainted, or
# after 600 s and 30 s, it is deleted, and the run waits up to 600 s for
# relay-2 to be Ready. OUT_DIR gets the files for
# go run ./test/e2e/g3/cmd/judge D03 OUT_DIR, as on kind and the
# EndpointOwnerships at the end and node-killed.log, the log of the last
# dra-voip-node container that worker-a restarted, and for the record the
# EndpointOwnerships before relay-1. To judge a run by hand, name OUT_DIR
# for the variant and set D03_POINTS to its points in the order of
# D03Points in d03.go.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
. "$root/test/e2e/g3/watchlib.sh"
ns=voip-ns1

ready() { k get -n "$ns" pod "$1" -o json | jq -e 'any(.status.conditions[]?; .type == "Ready" and .status == "True")' >/dev/null; }
# until_ready SECONDS POD does not stop the run when POD is not Ready: that is judged.
until_ready() {
  local end=$((SECONDS + $1))
  until ready "$2" || ((SECONDS >= end)); do sleep 2; done
}
add_relay() {
  jq -n --arg ns "$ns" --arg name "$1" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: $name, namespace: $ns},
    spec: {nodeNames: ["worker-a"]}}' >"$out/$1.json"
  k create -f "$out/$1.json"
}
fault_hits() { on "$a" 'sudo cat /var/lib/dra-voip/fault-hits.log 2>/dev/null || true'; }
watcher=()
# shellcheck disable=SC2329 # the trap calls it
finish() { if ((${#watcher[@]})); then kill "${watcher[@]}" 2>/dev/null || true; fi; }
trap finish EXIT

log "the faults"
read -ra points <<<"${D03_POINTS:?}"
jq -n '[$ARGS.positional[] | {point: ., action: "kill", count: 1}]' --args "${points[@]}" >"$out/faults.json"
# dra-voip-node may read it at any time.
on "$a" 'sudo tee /var/lib/dra-voip/faults.json.tmp >/dev/null && sudo mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json' <"$out/faults.json"
k get endpointownerships -o json >"$out/endpointownerships-before.json"

log "the relays"
# Not k: $! must be kubectl's own PID.
kubectl --kubeconfig "$kc" get resourceslices --field-selector spec.nodeName=worker-a --watch --output-watch-events -o json \
  >"$out/slices-watch.json" &
watcher=("$!")
kubectl --kubeconfig "$kc" get pods -n "$ns" --watch --output-watch-events -o json >"$out/pods-watch.json" &
watcher+=("$!")
# shellcheck disable=SC2016 # wait_for evaluates it
wait_for 30 '[[ -s $out/slices-watch.json ]]'
kubectl --kubeconfig "$kc" get nodes worker-a --watch --output-watch-events -o json >"$out/node-watch.json" &
watcher+=("$!")
# shellcheck disable=SC2016 # wait_for evaluates it
wait_for 30 '[[ -s $out/node-watch.json ]]'
add_relay relay-1
# relay-1 goes first. If it is on no node after 60 s, that is judged.
for _ in {1..30}; do
  [[ -n $(k get -n "$ns" pod relay-1 --ignore-not-found -o jsonpath='{.spec.nodeName}') ]] && break
  sleep 2
done
add_relay relay-2
until_ready 600 relay-1
# The taint is on the slice before relay-1 is Ready; one never seen is judged.
for _ in {1..15}; do
  k get resourceslices -o json | jq -e '[.items[] | select(.spec.nodeName == "worker-a") | .spec.devices[]? | (.taints // [])] | any(. != [])' \
    >/dev/null && break
  sleep 2
done

log "relay-1's end"
fault_hits >"$out/fault-hits-relay-1.log"
k delete -n "$ns" pod/relay-1 --wait=false
until_ready 600 relay-2
# The block's last state reaches the slice within 10 s.
sleep 15
if kill -0 "${watcher[0]}" 2>/dev/null && kill -0 "${watcher[1]}" 2>/dev/null &&
  watch_current "$out/slices-watch.json" k get resourceslices --field-selector spec.nodeName=worker-a -o json &&
  watch_current "$out/pods-watch.json" k get pods -n "$ns" -o json; then touch "$out/watch-whole"; fi
if kill -0 "${watcher[2]}" 2>/dev/null && watch_current "$out/node-watch.json" k get nodes worker-a -o json; then touch "$out/node-watch-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
fault_hits >"$out/fault-hits.log"
k get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector spec.nodeName=worker-a -o json >"$out/node-pods.json"
k get blockquarantines -o json >"$out/blockquarantines.json"
k get endpointownerships -o json >"$out/endpointownerships-after.json"
# The judge voids a run with an empty log, as of a read that failed or
# of a run with no kill.
node_log worker-a --previous >"$out/node-killed.log" || : >"$out/node-killed.log"
log "done"
