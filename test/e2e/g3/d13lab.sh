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

# Usage: D13_VARIANT=node-kept KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/d13lab.sh OUT_DIR 3<LAB_LOCK
#
# D13 on the lab, on the chart that hack/lab/g3.sh installed: relay-1 is
# Ready on worker-a, and labctl makes worker-c with the stage's images.
# One g0run faults run then holds every cut of the run at fixed times
# from its start: worker-c's lab-media from 0 s to 1500 s, and worker-a's
# lab-mgmt from 0 s to 600 s (T1) and from 780 s to 1380 s (T2). In T1,
# once worker-a has been NotReady for 50 s, worker-c joins as Node
# worker-a; node-kept leaves the Node as it was. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge D13 OUT_DIR reads.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
. "$root/test/e2e/g3/f02lib.sh"
variant=${D13_VARIANT:-}
case $variant in
node-kept) ;;
*) echo "d13lab.sh: D13_VARIANT is $variant, not node-kept" >&2 && exit 2 ;;
esac
c=10.78.0.13 ns=voip-ns1 worker=worker-a
# Without k's request timeout, which would end the watches.
kubectl=(kubectl --kubeconfig "$kc")

lab() { "$state/bin/current/labctl" "$@" -state "$state" -lock-fd 3; }
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
eo() { k get endpointownerships -o json | jq -e 'first(.items[] | select(.spec.owners[-1].nodeName == "worker-a"))'; }
conflicts() { eo | jq '.status.conflicts // [] | length'; }
cut=
# shellcheck disable=SC2329 # the trap calls it
finish() {
  f02_unwatch
  if [[ -n $cut ]]; then
    kill "$cut" 2>/dev/null || true
    wait "$cut" || true
  fi
}
trap finish EXIT

echo "$variant" >"$out/variant"
f02_timed "$out/nodes-watch.json" nodes
f02_timed "$out/pods-watch.json" pods -n dra-voip-system
f02_timed "$out/slices-watch.json" resourceslices
k get node worker-a -o json >"$out/node-before.json"
k get -n dra-voip-system "$(node_pod worker-a)" -o json >"$out/node-pod-before.json"
eo >"$out/eo-applied.json"

log "relay-1"
jq -n --arg ns "$ns" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: "relay-1", namespace: $ns},
  spec: {nodeNames: ["worker-a"]}}' >"$out/relay-1.json"
k create -f "$out/relay-1.json"
wait_for 60 'k get -n "$ns" pod relay-1'
k wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s

log "worker-c"
lab create-worker-c -evidence "$out/evidence"
cp "$out"/evidence/lab-build/*/worker-c.json "$out/worker-c.json"
images "$c" >"$out/images-worker-c.txt"
on "$c" 'sudo install -d -o root -g root -m 0700 /var/lib/dra-voip'

log "the cuts"
jq -n '[["media-worker-c", "lm-worker-c", "0s", "1500s"], ["t1-worker-a", "lg-worker-a", "0s", "600s"],
  ["t2-worker-a", "lg-worker-a", "780s", "1380s"]] |
  {steps: [.[] | {id: .[0], match: "iifname \"\(.[1])\"", on: .[2], off: .[3]}, {id: (.[0] + "-in"), match: "oifname \"\(.[1])\"", on: .[2], off: .[3]}]
    | map({kind: "port-block"} + .)}' >"$out/plan.json"
t0=$(($(date +%s) + 5))
"$stage/bin/g0run" faults -plan "$out/plan.json" -out "$out" -start "$(date -u -d "@$t0" +%FT%TZ)" -state "$state" -lock-fd 3 \
  >"$out/faults.txt" 2>&1 &
cut=$!
wait_for 120 notready
sleep 50
mark join
lab join-worker-c -node worker-a
mark joined
k get node worker-a -o json >"$out/node-after-join.json"
# What follows is judged, so a wait that ends without it does not stop the run.
wait_for 120 '(($(conflicts) > $(jq ".status.conflicts // [] | length" "$out/eo-applied.json")))' || true
eo >"$out/eo-after-join.json"
wait "$cut" || log "g0run faults: $(tail -1 "$out/faults.txt")"
cut=
log "done"
