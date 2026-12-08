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

# Usage: hack/demo/failures.sh OUT_DIR
#
# Two failures the G1 objects stop, shown on the cluster that
# DEMO_KEEP=1 hack/demo/demo.sh OUT_DIR left. A relay asks again for its
# epoch and gets it back with OK; then a second process of the same claim,
# in a second container of the relay Pod, asks for an epoch:
# dra-voip-node answers AlreadyAuthorized and one RelayEpoch stays.
# Then dra-voip-node leaves the worker, the worker's state.db is removed
# and the node comes back: the EndpointOwnership remembers that the block
# was granted, so the node stops on row 9 of the reconcile table before it
# registers and writes no slice. The worker's slices that list the block,
# before and after, go to OUT_DIR/slices-before-loss.json and
# OUT_DIR/slices-after-loss.json. Each check goes to OUT_DIR/failures.txt.
# The cluster is deleted at the end.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
name=dravoip-g1-demo
worker=$name-worker
ns=voip-ns1

if (($# != 1)) || [[ ! -f $1/manifests.yaml ]]; then
  echo "usage: $0 OUT_DIR, the directory of a DEMO_KEEP=1 run of hack/demo/demo.sh" >&2
  exit 2
fi
out=$(cd "$1" && pwd)
kubectl=(kubectl --kubeconfig "$out/cluster/kubeconfig")
trap '"$root/hack/kind/cluster.sh" delete "$name" "$out/cluster"' EXIT

say() { echo "failures: $*" | tee -a "$out/failures.txt"; }
fail() {
  say "$*" >&2
  exit 1
}
# granted_slices prints the worker's slices that list $device: name,
# resourceVersion and the device as published.
granted_slices() {
  "${kubectl[@]}" get resourceslices -o json | jq --arg n "$worker" --arg d "$device" '[.items[] | select(.spec.nodeName == $n) |
    {name: .metadata.name, resourceVersion: .metadata.resourceVersion, device: (.spec.devices[]? | select(.name == $d))}]'
}

say "a second process for one claim"
# The container again asks once the relay holds the epoch. It execs
# voip-relay, since the node answers only PID 1 of a container.
"${kubectl[@]}" create --dry-run=client -o json -f "$out/manifests.yaml" | jq 'select(.kind == "Pod") |
  .spec.containers[0] as $relay | .spec.containers = [
    ($relay | .command += ["--demo-authorize-twice"]),
    ($relay | .name = "again" | del(.readinessProbe) |
      .command = ["sh", "-c", "until \(.command[0]) probe; do sleep 1; done; exec \(.command[0]) authorize"])
  ]' >"$out/twice.json"
"${kubectl[@]}" apply -f "$out/twice.json"
tries=150
until "${kubectl[@]}" logs -n "$ns" relay-1 -c again >"$out/again.log" 2>/dev/null &&
  grep -q 'msg=AuthorizeStart' "$out/again.log"; do
  ((--tries)) || fail "the container again did not ask within 300 s; see $out/again.log"
  sleep 2
done
"${kubectl[@]}" logs -n "$ns" relay-1 -c relay >"$out/twice.log"
grep -q 'msg="second AuthorizeStart" result=OK' "$out/twice.log" ||
  fail "the relay's own second AuthorizeStart did not get OK; see $out/twice.log"
grep -q 'msg=AuthorizeStart result=AlreadyAuthorized' "$out/again.log" ||
  fail "the second process was not refused with AlreadyAuthorized; see $out/again.log"
# Nothing deletes a RelayEpoch yet, so the demo's first relay left one.
claim=$(sed -n 's/.*msg="holding an epoch" claim=\([^ ]*\).*/\1/p' "$out/twice.log")
[[ -n $claim ]] || fail "the relay logged no claim; see $out/twice.log"
epochs=$("${kubectl[@]}" get relayepochs -o json | jq --arg c "$claim" '[.items[] | select(.spec.claimUID == $c)] | length')
[[ $epochs == 1 ]] || fail "$epochs RelayEpochs of claim $claim, want 1"
"${kubectl[@]}" delete -n "$ns" pod/relay-1 --wait=true --timeout=120s

say "the node's records lost"
eo=$("${kubectl[@]}" get endpointownerships -o json)
record=$(jq -r '.items[0].metadata.name' <<<"$eo")
device=$(jq -r '.items[0].spec.blocks[0].name' <<<"$eo")
"${kubectl[@]}" patch -n dra-voip-system daemonset/dra-voip-node --type merge \
  -p '{"spec":{"template":{"spec":{"nodeSelector":{"dra.voip/demo":"away"}}}}}'
"${kubectl[@]}" wait -n dra-voip-system --for=delete pod -l app.kubernetes.io/name=dra-voip-node --timeout=120s
# What the node wrote last stays in the API after it left.
granted_slices >"$out/slices-before-loss.json"
podman exec "$worker" rm /var/lib/dra-voip/state.db
"${kubectl[@]}" patch -n dra-voip-system daemonset/dra-voip-node --type json \
  -p '[{"op":"remove","path":"/spec/template/spec/nodeSelector/dra.voip~1demo"}]'
# Its record in the API says that this incarnation wrote it, and
# state.db has none: the local state went back.
want="record $record: reconcile row 9 is not handled yet"
tries=60
until stopped=$("${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node -o json |
  jq -r --arg n "$worker" 'first(.items[] | select(.spec.nodeName == $n) | .status.containerStatuses[]? |
    (.state.terminated // .lastState.terminated // empty) | .message // .reason)') && [[ -n $stopped ]]; do
  ((--tries)) || fail "dra-voip-node did not come back on $worker and stop within 120 s"
  sleep 2
done
"${kubectl[@]}" logs -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --tail=-1 >"$out/node-after-loss.log" || true
[[ $stopped == "$want" ]] || fail "dra-voip-node stopped with \"$stopped\", not \"$want\"; see $out/node-after-loss.log"
granted_slices >"$out/slices-after-loss.json"
compare=(--slurpfile before "$out/slices-before-loss.json" "$out/slices-after-loss.json")
jq -e '($before[0] | map(.device.taints // []) | add // []) as $t | all(.[]; .device.taints // [] | contains($t))' "${compare[@]}" >/dev/null ||
  fail "$worker shows $device without the taints it had; see $out/slices-after-loss.json"
# A slice deleted since is no new write.
jq -e 'all(.[]; . as $s | $before[0] | any(.name == $s.name and .resourceVersion == $s.resourceVersion))' "${compare[@]}" >/dev/null ||
  fail "$worker publishes $device again after losing its records; see $out/slices-before-loss.json and $out/slices-after-loss.json"
say "done"
