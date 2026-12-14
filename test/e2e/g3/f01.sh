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

# Usage: test/e2e/g3/f01.sh OUT_DIR
#
# F01's check on kind, on the cluster that hack/demo/demo.sh makes with two
# blocks on each worker, with its CONTAINER_RUNTIME and DEMO_KEEP.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g3-f01 by default.
# relay-a in voip-ns1 and relay-b in voip-ns2 run on the first worker, each
# on a block of its own. g0run calls ua-b from ua-a through relay-a and, at
# the same time, ua-d from ua-c through relay-b. Once both relays have the
# media of both sides, relay-a's RTPengine is killed with SIGKILL. OUT_DIR
# gets what go run ./test/e2e/g3/cmd/judge F01 OUT_DIR reads: the calls,
# the marks around the kill, relay-a's processes before it, the relays'
# claims, a watch of voip-ns1's Pods, the RelayEpochs and BlockQuarantines
# at the end and the nodes' logs.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-f01}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"

mark() {
  printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"
}

# confirmed NS POD: RTPengine in POD has confirmed the RTP and RTCP
# addresses of both sides.
confirmed() {
  (($("${kubectl[@]}" logs -n "$1" "$2" -c relay | grep -c 'Confirmed peer address') >= 4))
}

# processes prints the PID of voip-relay in relay-a's container and of
# each RTPengine it started.
processes() {
  local id
  id=$("${kubectl[@]}" get -n "$ns" pod relay-a -o jsonpath='{.status.containerStatuses[?(@.name=="relay")].containerID}')
  # shellcheck disable=SC2016 # expanded in the worker
  "$runtime" exec "$worker" sh -c '
    pid=$(crictl inspect -o go-template --template "{{.info.pid}}" "$1")
    echo "relay $pid"
    for c in $(cat /proc/"$pid"/task/*/children); do
      if [ "$(cat "/proc/$c/comm")" = rtpengine ]; then echo "rtpengine $c"; fi
    done' _ "${id#containerd://}"
}

# kill_rtpengine kills relay-a's RTPengine once both relays have the
# media of both sides, between the marks kill and killed.
kill_rtpengine() {
  wait_for 240 "media of both sides at relay-a" confirmed "$ns" relay-a
  wait_for 30 "media of both sides at relay-b" confirmed "$ns2" relay-b
  processes >"$out/processes-a.txt"
  mark kill
  # shellcheck disable=SC2016 # expanded in the worker
  "$runtime" exec "$worker" sh -c 'kill -KILL "$1"' _ "$(awk '$1 == "rtpengine" {print $2; exit}' "$out/processes-a.txt")"
  mark killed
}

# ended: relay-a's Pod failed and its RelayEpoch has an end reason.
ended() {
  [[ $("${kubectl[@]}" get -n "$ns" pod relay-a -o jsonpath='{.status.phase}') == Failed ]] &&
    "${kubectl[@]}" get relayepochs -o json | jq -e --arg c "$(jq -r .metadata.uid "$out/claim-a.json")" \
      'any(.items[]; .spec.claimUID == $c and (.status.node.endReason // "") != "")' >/dev/null
}

up 2
step "the blocks"
blocks

step "relay-a and relay-b"
add_relay "$ns" relay-a "$worker"
add_relay "$ns2" relay-b "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-a --timeout=300s || fail "relay-a is not Ready"
"${kubectl[@]}" wait -n "$ns2" --for=condition=Ready pod/relay-b --timeout=300s || fail "relay-b is not Ready"
claim "$ns" relay-a >"$out/claim-a.json"
claim "$ns2" relay-b >"$out/claim-b.json"
jq -se --arg w "$worker" 'map(.status.allocation.devices.results[0]) | .[0].pool == $w and .[1].pool == $w and .[0].device != .[1].device' \
  "$out/claim-a.json" "$out/claim-b.json" >/dev/null || fail "relay-a and relay-b do not hold two blocks of $worker"

step "the calls and the kill"
: >"$out/marks.tsv"
"${kubectl[@]}" get -n "$ns" pods --watch --output-watch-events -o json >"$out/pods-watch.json" &
watcher=("$!")
wait_for 30 "watch of $ns's Pods" test -s "$out/pods-watch.json"
relay_flags "$ns2" relay-b
second=("${flags[@]}")
kill_rtpengine &
watcher+=("$!")
# ua-a's call fails its checks once its relay is gone.
rc=0
call "$ns" relay-a "$out/calls" -duration 30s "${second[@]}" || rc=$?
echo "$rc" >"$out/calls-rc.txt"
wait "${watcher[1]}" || fail "the kill of relay-a's RTPengine during the calls failed"

step "relay-a's end"
# What follows is judged, so waits that end without it do not stop the run.
for _ in {1..60}; do
  ended && break
  sleep 2
done
if kill -0 "${watcher[0]}" 2>/dev/null; then touch "$out/watch-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
"${kubectl[@]}" get relayepochs -o json >"$out/relayepochs-after.json"
"${kubectl[@]}" get blockquarantines -o json >"$out/blockquarantines.json"
snapshot 2-after "relay-a's RTPengine killed"
node_logs
step "done"
