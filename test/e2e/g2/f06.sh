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

# Usage: test/e2e/g2/f06.sh OUT_DIR
#
# F06's exec variant of docs/cases/g2.md, on kind or on the lab as
# workerdrv.sh picks. A second voip-relay starts in relay-1's running
# relay container with the argv of its first process, and its exit and
# output go to exec.json. Then relay-1's RTPengine is killed, and the
# driver waits up to 300 s for the container's end and up to 120 s for
# dra-voip-node to quarantine the block. OUT_DIR gets what F06 in test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"

# The node's script that starts, in container $1, a second process with
# the argv of the container's first. With no argv to start it exits 126,
# as a shell does for a command it cannot run.
# shellcheck disable=SC2016 # the node's shell expands it
second='c=$1
pid=$(crictl inspect -o go-template --template "{{.info.pid}}" "$c") && [[ -n $pid ]] &&
  mapfile -d "" -t argv <"/proc/$pid/cmdline" && ((${#argv[@]})) || exit 126
timeout 30 crictl exec "$c" "${argv[@]}"'

# started: relay-1's relay container runs an rtpengine; sandbox is its
# pod sandbox.
started() {
  sandbox=$(node_sh "$node" "crictl pods --name relay-1 --namespace voip-ns1 --state ready -q") && [[ -n $sandbox ]] &&
    node_sh "$node" "$procs; procs $sandbox" >"$out/procs-before.txt" && grep -q ' rtpengine$' "$out/procs-before.txt"
}

ended() {
  kc get -n voip-ns1 pod relay-1 -o json |
    jq -e 'any(.status.containerStatuses[]?; .name == "relay" and .state.terminated != null)' >/dev/null
}

# quarantined: after the mark, dra-voip-node moved the block to Quarantined.
quarantined() {
  node_log "$node" | sed -n 's/^dravoip-event //p' | jq -se --arg b "$block" --argjson seq "$(jq .seq "$out/mark.json")" \
    'any(.[]; .seq > $seq and .kind == "block-state" and .data.block == $b and .data.to == "Quarantined")' >/dev/null
}

drv_up
step "relay-1"
kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1-before.json"
node=$(jq -r .spec.nodeName "$out/relay-1-before.json")
claim=$(jq -r '.status.resourceClaimStatuses[0].resourceClaimName' "$out/relay-1-before.json")
kc get -n voip-ns1 resourceclaim "$claim" -o json >"$out/claim-relay-1.json"
block=$(jq -r '.status.allocation.devices.results[0].device' "$out/claim-relay-1.json")
await 60 "relay-1's rtpengine" started
container=$(node_sh "$node" "crictl ps --pod $sandbox --name relay --state running -q" | head -n 1)
node_mark "$node" mark.json
# Longer than the waits below; the exit ends it.
samples "$node" "$sandbox" 1200 samples-relay-1.tsv
await 60 "a sample of relay-1's rtpengine" grep -q ' rtpengine$' "$out/samples-relay-1.tsv"

step "a second voip-relay in relay-1's relay container"
rc=0
output=$(node_sh "$node" "set -- $container
$second" 2>&1) || rc=$?
jq -n --arg c "$container" --argjson rc "$rc" --arg out "$output" '{container: $c, rc: $rc, output: $out}' >"$out/exec.json"

step "the kill of relay-1's rtpengine"
kill_listed "$node" procs-before.txt rtpengine kill.json
try_await 300 ended || step "relay-1's relay container did not end within 300 s"
try_await 120 quarantined || step "$block not Quarantined within 120 s"

step "what the run left"
kc get -n voip-ns1 pod relay-1 -o json >"$out/relay-1.json"
node_log "$node" >"$out/node-end.log"
mkdir -p "$out/objects"
kc get blockquarantines -o json >"$out/objects/blockquarantines.json"
step "done"
