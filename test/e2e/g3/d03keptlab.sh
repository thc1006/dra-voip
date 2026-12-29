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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR D03_GROUP=create test/e2e/g3/d03keptlab.sh OUT_DIR
#
# D03's crashes that leave no proof, on the chart that hack/lab/g3.sh
# installed with dra-voip-node's fault build and one block on each worker.
# relay-1 runs on worker-a. In create, state.db is removed there while
# dra-voip-node is stopped, and faults.json kills it at each fault point as
# it makes state.db again. The run waits up to 300 s for the block's
# BlockQuarantine. OUT_DIR gets the files for
# go run ./test/e2e/g3/cmd/judge D03 OUT_DIR, those of a worker in a
# directory named for it, and state-WORKER.db, state.db from before.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
. "$root/test/e2e/g3/watchlib.sh"
ns=voip-ns1 group=${D03_GROUP:-} db=/var/lib/dra-voip/state.db
declare -A ip=([worker-a]=$a) relay=([worker-a]=relay-1) points
case $group in
create) points[worker-a]="create/after-open create/before-rename" ;;
*) echo "d03keptlab.sh: D03_GROUP is $group, not create" >&2 && exit 2 ;;
esac
workers=(worker-a)

tainted() {
  k get resourceslices -o json | jq -e --arg w "$1" --arg d "$(cat "$out/$1/block")" \
    'any(.items[] | select(.spec.nodeName == $w) | .spec.devices[]?; .name == $d and (.taints // []) != [])'
}
quarantined() {
  k get blockquarantines -o json |
    jq -e --arg w "$1" --arg d "$(cat "$out/$1/block")" 'any(.items[].spec; .node == $w and .block == $d)'
}
# lose_state changes state.db of worker $1 while kubelet and dra-voip-node
# are stopped, and starts kubelet again. The file set says that it did.
lose_state() {
  local w=$1
  # dra-voip-node may read faults.json at any time.
  on "${ip[$w]}" 'sudo tee /var/lib/dra-voip/faults.json.tmp >/dev/null && sudo mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json' <"$out/$w/faults.json"
  node_state "${ip[$w]}" "$w"
  on "${ip[$w]}" "sudo rm $db" && touch "$out/$w/set"
  on "${ip[$w]}" 'sudo systemctl start kubelet'
}
watcher=()
# shellcheck disable=SC2329 # the trap calls it
finish() { if ((${#watcher[@]})); then kill "${watcher[@]}" 2>/dev/null || true; fi; }
trap finish EXIT

echo "$group" >"$out/variant"
k get endpointownerships -o json >"$out/endpointownerships-before.json"
# Not k: $! must be kubectl's own PID.
kubectl --kubeconfig "$kc" get resourceslices --watch --output-watch-events -o json >"$out/slices-watch.json" &
watcher=("$!")
kubectl --kubeconfig "$kc" get pods -n "$ns" --watch --output-watch-events -o json >"$out/pods-watch.json" &
watcher+=("$!")
wait_for 30 '[[ -s $out/slices-watch.json ]]'

log "the relays"
for w in "${workers[@]}"; do
  mkdir "$out/$w"
  g2_relay "$ns" "${relay[$w]}" "$w" nowait
  k wait -n "$ns" --for=condition=Ready "pod/${relay[$w]}" --timeout=300s
  claim "$ns" "${relay[$w]}" | jq -er '.status.allocation.devices.results[0].device' >"$out/$w/block"
  wait_for 30 'tainted "$w"'
done

log "the crashes of $group"
for w in "${workers[@]}"; do
  read -ra p <<<"${points[$w]}"
  jq -n '[$ARGS.positional[] | {point: ., action: "kill", count: 1}]' --args "${p[@]}" >"$out/$w/faults.json"
  lose_state "$w"
done
# What follows is judged, so a wait that ends without it does not stop the run.
for w in "${workers[@]}"; do wait_for 300 'quarantined "$w"' || true; done
# The block's last state reaches the slice within 10 s.
sleep 15
if kill -0 "${watcher[0]}" 2>/dev/null && kill -0 "${watcher[1]}" 2>/dev/null &&
  watch_current "$out/slices-watch.json" k get resourceslices -o json &&
  watch_current "$out/pods-watch.json" k get pods -n "$ns" -o json; then touch "$out/watch-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()

log "what the run left"
k get blockquarantines -o json >"$out/blockquarantines.json"
k get endpointownerships -o json >"$out/endpointownerships-after.json"
k get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node -o json >"$out/node-pods.json"
for w in "${workers[@]}"; do
  on "${ip[$w]}" 'sudo cat /var/lib/dra-voip/fault-hits.log 2>/dev/null || true' >"$out/$w/fault-hits.log"
  # The judge voids a run with an empty log, as of a read that failed.
  node_log "$w" --previous >"$out/$w/killed.log" || : >"$out/$w/killed.log"
done
log "done"
