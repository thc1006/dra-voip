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
# Failures the G1 objects stop, shown on the cluster that DEMO_KEEP=1
# hack/demo/demo.sh OUT_DIR left. First, while relay-2 runs and its block
# is Starting with no BlockQuarantine, a process of worker2's node binds
# a port in the media range of the block: within two scans the block
# is Quarantined with one BlockQuarantine, relay-2 is killed, and once
# relay-2 is deleted the device stays Quarantined, so relay-4, which only
# worker2 may run, cannot be scheduled. Then, with relay-2 gone, a
# copy of relay-3 with a second container on the same claim, where a
# second process would ask for the block's epoch, is denied by the chart's
# admission policy, also to voip-controller, and the administrator may
# not create even a plain copy, since only voip-controller creates relay
# Pods. dra-voip-node
# would refuse that process too, with AlreadyAuthorized; the cluster
# cannot reach that path any more, so unit tests cover it: internal/node's
# TestAuthorizeSameProcessAgain, TestAuthorizeOtherBootOrPID and
# TestAuthorizeTwiceOneEpoch, and cmd/voip-relay's TestAuthorizeLogsRefusal
# for the relay's log of the refusal. The kubelet's Prepare of relay-3's
# claim, sent twice more from inside the worker with hack/demo/prepare,
# gets the same reply both times, with the CDI device in the kubelet's DRA
# checkpoint; the record's generation, the claim's files and the block's
# state stay as they were. relay-3, which the demo left on
# relay-1's block, holds the one RelayEpoch of its claim, and is deleted.
# While its block is
# still tainted, dra-voip-node leaves the worker, the worker's state.db is
# removed and the node comes back: the EndpointOwnership remembers that the
# block was granted, so the node stops on row 9 of the reconcile table
# before it registers and writes no slice. The worker's slices that list
# the block, before and after, go to OUT_DIR/slices-before-loss.json and
# OUT_DIR/slices-after-loss.json. Each check goes to OUT_DIR/failures.txt.
# The cluster is deleted at the end. CONTAINER_RUNTIME selects podman
# (default) or docker, as in hack/demo/demo.sh.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
name=dravoip-g1-demo
worker=$name-worker
worker2=$name-worker2
ns=voip-ns1
runtime=${CONTAINER_RUNTIME:-podman}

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
# worker_eo prints the worker's EndpointOwnership.
worker_eo() {
  "${kubectl[@]}" get endpointownerships -o json |
    jq --arg n "$worker" 'first(.items[] | select(.spec.owners[-1].nodeName == $n))'
}
# held SUFFIX writes what a repeated Prepare must leave as it is: the
# generation of the worker's EndpointOwnership and the sha256 of the
# CDI spec and endpoint.json of relay-3's claim.
held() {
  { worker_eo | jq .status.generation && "$runtime" exec "$worker" sha256sum "${files[@]}"; } >"$out/held-$1.txt"
}
# node_events prints the event lines of dra-voip-node on the worker.
node_events() {
  "${kubectl[@]}" logs -n dra-voip-system "$("${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    --field-selector "spec.nodeName=$worker" -o name)" | sed -n 's/^dravoip-event //p'
}
granted_slices() {
  "${kubectl[@]}" get resourceslices -o json | jq --arg n "$worker" --arg d "$device" '[.items[] | select(.spec.nodeName == $n) |
    {name: .metadata.name, resourceVersion: .metadata.resourceVersion, device: (.spec.devices[]? | select(.name == $d))}]'
}

# slice_shows STATE: worker2's slice, saved to OUT_DIR, shows $device2 in
# STATE.
slice_shows() {
  "${kubectl[@]}" get resourceslices --field-selector "spec.nodeName=$worker2" -o json >"$out/slices-$worker2.json" &&
    jq -e --arg d "$device2" --arg s "$1" \
      'any(.items[].spec.devices[]?; .name == $d and any(.taints[]?; .key == "dra.voip/state" and .value == $s))' \
      "$out/slices-$worker2.json" >/dev/null
}

say "a foreign socket in a block"
eo2=$("${kubectl[@]}" get endpointownerships -o json |
  jq --arg n "$worker2" 'first(.items[] | select(.spec.owners[-1].nodeName == $n))')
device2=$(jq -r '.spec.blocks[0].name' <<<"$eo2")
addr=$(jq -r '"\(.spec.localIP):\(.spec.blocks[0].mediaLast)"' <<<"$eo2")
# Otherwise a quarantine of relay-2's own sockets would pass for the
# foreign socket's.
slice_shows Starting || fail "$device2 is not Starting before the bind; see $out/slices-$worker2.json"
"${kubectl[@]}" get blockquarantines -o json >"$out/blockquarantines-before.json"
jq -e --arg d "$device2" 'all(.items[]; .spec.block != $d)' "$out/blockquarantines-before.json" >/dev/null ||
  fail "$device2 has a BlockQuarantine before the bind; see $out/blockquarantines-before.json"
"${kubectl[@]}" get pod relay-2 -n voip-ns2 -o json >"$out/relay-2-before.json"
jq -e '.status.containerStatuses[]? | select(.name == "relay") | .state.running' "$out/relay-2-before.json" >/dev/null ||
  fail "relay-2 does not run before the bind; see $out/relay-2-before.json"
# Not relay-2's: a process of the node, in its own PID namespace.
# shellcheck disable=SC2016 # expanded by perl
"$runtime" exec -d "$worker2" perl -MIO::Socket::INET -e \
  'my $s = IO::Socket::INET->new(Proto => "udp", LocalAddr => $ARGV[0]) or die "bind $ARGV[0]: $!\n"; sleep 600' "$addr"
# Two scans, 5 s apart, and the API's latency.
tries=15
until slice_shows Quarantined; do
  if ! ((--tries)); then
    "$runtime" exec "$worker2" cat /proc/net/udp >"$out/udp-$worker2.txt" || true
    "${kubectl[@]}" logs -n dra-voip-system --tail=-1 "$("${kubectl[@]}" get pods -n dra-voip-system -o name \
      -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$worker2")" >"$out/node-$worker2.log" || true
    fail "$device2 is not Quarantined 15 s after a socket was bound to $addr; see $out/udp-$worker2.txt and $out/node-$worker2.log"
  fi
  sleep 1
done
"${kubectl[@]}" get blockquarantines -o json >"$out/blockquarantines.json"
n=$(jq --arg d "$device2" '[.items[] | select(.spec.block == $d)] | length' "$out/blockquarantines.json")
[[ $n == 1 ]] || fail "$n BlockQuarantines of $device2, want 1; see $out/blockquarantines.json"
jq -e --arg d "$device2" --arg n "$worker2" 'any(.items[].spec; .block == $d and .node == $n and .reason == "ForeignSocket")' \
  "$out/blockquarantines.json" >/dev/null || fail "the BlockQuarantine of $device2 is not for ForeignSocket; see $out/blockquarantines.json"
tries=30
until "${kubectl[@]}" get pod relay-2 -n voip-ns2 -o json >"$out/relay-2.json" &&
  jq -e '.status.containerStatuses[]? | select(.name == "relay") | .state.terminated.exitCode == 137' "$out/relay-2.json" >/dev/null; do
  ((--tries)) || fail "relay-2 was not killed within 30 s of the quarantine; see $out/relay-2.json"
  sleep 1
done
"${kubectl[@]}" delete -n voip-ns2 pod/relay-2 --ignore-not-found --wait=true --timeout=120s
slice_shows Quarantined || fail "$device2 is no longer Quarantined once relay-2 is gone"
"${kubectl[@]}" patch -n voip-ns2 configmap voip-relays --type merge -p "{\"data\": {\"relay-4\": \"$worker2\"}}"
tries=60
until "${kubectl[@]}" get pod relay-4 -n voip-ns2 -o json >"$out/relay-4.json" &&
  jq -e '.spec.nodeName == null and any(.status.conditions[]?; .type == "PodScheduled" and .reason == "Unschedulable" and
    (.message | contains("cannot allocate all claims")))' "$out/relay-4.json" >/dev/null; do
  ((--tries)) || fail "relay-4 was not found unschedulable within 60 s; see $out/relay-4.json"
  sleep 1
done
"${kubectl[@]}" delete -n voip-ns2 pod/relay-4 --wait=true --timeout=120s

say "a second container for one claim"
# relay-3's spec as voip-controller made it, without what the scheduler set.
"${kubectl[@]}" get -n "$ns" pod relay-3 -o json | jq '{apiVersion, kind,
  metadata: {name: "relay-twice", namespace: .metadata.namespace}, spec: (.spec | del(.nodeName, .priority))}' >"$out/relay.json"
jq '.spec.containers += [.spec.containers[0] | .name = "again"]' "$out/relay.json" >"$out/twice.json"
if "${kubectl[@]}" create --dry-run=server --as=system:serviceaccount:dra-voip-system:voip-controller \
  -f "$out/twice.json" 2>"$out/twice.err"; then
  fail "admission let a second container use the relay's claim; see $out/twice.json"
fi
grep -qF "exactly one container of a relay Pod, init containers included, uses a claim" "$out/twice.err" ||
  fail "the Pod was denied for another reason; see $out/twice.err"

say "a relay Pod from the administrator"
if "${kubectl[@]}" create --dry-run=server -f "$out/relay.json" 2>"$out/admin.err"; then
  fail "admission let the administrator create a relay Pod; see $out/relay.json"
fi
grep -qF "only voip-controller creates Pods in a relay namespace" "$out/admin.err" ||
  fail "the administrator's Pod was denied for another reason; see $out/admin.err"

say "the same claim prepared again"
# The binary is no evidence, so it stays out of OUT_DIR.
bin=$(mktemp -d)
(cd "$root" && CGO_ENABLED=0 go build -o "$bin/prepare" ./hack/demo/prepare)
"$runtime" cp "$bin/prepare" "$worker:/usr/local/bin/dravoip-prepare"
rm -r "$bin"
claim3=$("${kubectl[@]}" get -n "$ns" pod relay-3 -o json | jq -r '.status.resourceClaimStatuses[0].resourceClaimName')
uid3=$("${kubectl[@]}" get -n "$ns" resourceclaim "$claim3" -o json | jq -r .metadata.uid)
files=("/var/run/cdi/dra.voip-claim-$uid3.json" "/var/lib/dra-voip/claims/$uid3/endpoint.json")
held before
node_events >"$out/events-before.jsonl"
for i in 1 2; do
  "$runtime" exec "$worker" timeout 60 dravoip-prepare -namespace "$ns" -name "$claim3" -uid "$uid3" >"$out/prepare-$i.json" ||
    fail "Prepare $i of claim $uid3 failed; see $out/prepare-$i.json"
done
held after
node_events >"$out/events-after.jsonl"
cmp -s "$out/prepare-1.json" "$out/prepare-2.json" ||
  fail "two Prepares of claim $uid3 got different replies; see $out/prepare-1.json and $out/prepare-2.json"
cdi=$(jq -r --arg u "$uid3" '.claims[$u].devices[0].cdi_device_ids[0]' "$out/prepare-1.json")
"$runtime" exec "$worker" cat /var/lib/kubelet/dra_manager_state >"$out/dra-checkpoint.json"
jq -e --arg u "$uid3" --arg c "$cdi" '.Data | fromjson | .ClaimInfoStateList[] | select(.ClaimUID == $u) |
  .DriverState["dra.voip"].Devices | map(.CDIDeviceIDs) == [[$c]]' "$out/dra-checkpoint.json" >/dev/null ||
  fail "the kubelet's DRA checkpoint does not hold $cdi for claim $uid3; see $out/dra-checkpoint.json"
cmp -s "$out/held-before.txt" "$out/held-after.txt" ||
  fail "a repeated Prepare changed the record's generation or the claim's files; see $out/held-before.txt and $out/held-after.txt"
# A grant commits a block-state change; dra-voip-node logged the two
# Prepares and nothing else that commits. A restarted node's events all
# came after.
jq -s -e --slurpfile b "$out/events-before.jsonl" '($b | last) as $m | [.[] | select(.process != $m.process or .seq > $m.seq) | .kind] |
  (map(select(. == "prepare-result")) | length) == 2 and all(. != "block-state")' "$out/events-after.jsonl" >/dev/null ||
  fail "dra-voip-node did not answer the two Prepares without a grant; see $out/events-after.jsonl"

say "relay-3 alone on its claim"
"${kubectl[@]}" logs -n "$ns" relay-3 -c relay >"$out/relay-3.log"
claim=$(sed -n 's/.*msg="holding an epoch" claim=\([^ ]*\).*/\1/p' "$out/relay-3.log")
[[ -n $claim ]] || fail "relay-3 logged no claim; see $out/relay-3.log"
# Nothing deletes a RelayEpoch yet, so relay-1 left one of its own.
epochs=$("${kubectl[@]}" get relayepochs -o json | jq --arg c "$claim" '[.items[] | select(.spec.claimUID == $c)] | length')
[[ $epochs == 1 ]] || fail "$epochs RelayEpochs of claim $claim, want 1"
"${kubectl[@]}" delete -n "$ns" pod/relay-3 --wait=true --timeout=120s

say "the node's records lost"
eo=$(worker_eo)
record=$(jq -r '.metadata.name' <<<"$eo")
device=$(jq -r '.spec.blocks[0].name' <<<"$eo")
"${kubectl[@]}" patch -n dra-voip-system daemonset/dra-voip-node --type merge \
  -p '{"spec":{"template":{"spec":{"nodeSelector":{"dra.voip/demo":"away"}}}}}'
"${kubectl[@]}" wait -n dra-voip-system --for=delete pod -l app.kubernetes.io/name=dra-voip-node --timeout=120s
# What the node wrote last stays in the API after it left.
granted_slices >"$out/slices-before-loss.json"
jq -e 'any(.[]; .device.taints // [] | length > 0)' "$out/slices-before-loss.json" >/dev/null ||
  fail "$worker lists $device without taints before the loss, so the check below cannot fail; see $out/slices-before-loss.json"
"$runtime" exec "$worker" rm /var/lib/dra-voip/state.db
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
