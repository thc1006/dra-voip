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

# Usage: STAGE=DIR LAB_STATE=DIR test/e2e/g3/f01lab.sh OUT_DIR 3<LAB_LOCK
#
# F01 on the lab, on the G2 path that hack/lab/g3.sh installed without
# relays. ua-a places two calls to ua-b through relay-a on worker-a, the
# only candidate. Then relay-b on worker-b joins, and ua-c calls ua-d
# until a call lands on relay-b. relay-a's RTPengine is killed with
# SIGKILL, and from then on ua-c places a call of 2 s every second,
# F01_CALLS of them, 60 by default. The callers of the three calls then
# hang up. OUT_DIR gets the UAs' files of each call in held and other,
# marks.tsv with the host's time around the kill, the captures of labcap,
# topology.json with relay-a as relay-1 and relay-b as relay-2,
# dialogs.log with Kamailio's dialogs each second, and the watches and
# logs of the end of relay-a's block and set. A run of ua-c's calls that was
# given up, as relay-b had no media of its first call, is in other-1, other-2
# and so on, with the time of its end in marks.tsv.

set -o errexit -o nounset -o pipefail

[[ -n ${STAGE:-} ]] || {
  echo "usage: STAGE=DIR LAB_STATE=DIR f01lab.sh OUT_DIR" >&2
  exit 2
}
# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/../g2/workerdrv.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/f02lib.sh"
new_calls=${F01_CALLS:-60}
# Without k's request timeout, which would end the watches.
# shellcheck disable=SC2034 # f02lib.sh reads it
kubectl=(kubectl --kubeconfig "$kc")

mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }

# The runs of sipcase lab by their directory in OUT_DIR.
declare -A calls=()

# calls_start DIR CALLER CALLEE [ARG...] places the calls of DIR.json.
calls_start() {
  "$STAGE/bin/sipcase" lab -ssh "$build/ssh" -sipua "$STAGE/bin/sipua" -out "$out/$1" -calls "$out/$1.json" \
    -a-ua "$2" -b-ua "$3" -limit 30m "${@:4}" >"$out/$1.log" 2>&1 3<&- &
  calls[$1]=$!
}

# calls_wait DIR keeps the exit status of DIR's run in DIR.exit.
calls_wait() {
  local rc=0
  wait "${calls[$1]}" || rc=$?
  unset "calls[$1]"
  echo "$rc" >"$out/$1.exit"
}

# calls_stop DIR... ends the runs of DIRs; sipcase stops its UAs on TERM.
calls_stop() {
  local d
  for d in "$@"; do
    kill "${calls[$d]}" 2>/dev/null || true
    calls_wait "$d"
  done
}

# answered DIR UA N: N calls of UA in DIR have a 200 to their INVITE.
answered() {
  jq -se --argjson n "$3" '[.[] | select(.id == "call" and (.result | startswith("SIP/2.0 200")))] | length >= $n' \
    "$out/$1/live/$2/steps.jsonl"
}

# confirmed NS RELAY prints how many peer addresses RTPengine in RELAY has
# confirmed: two for each call, for the RTP of both sides. The UAs' sipua
# sends no RTCP.
confirmed() { k logs -n "$1" "$2" -c relay | grep -c 'Confirmed peer address' || true; }

# media NS RELAY N: RELAY has confirmed N peer addresses.
media() { (($(confirmed "$1" "$2") >= $3)); }

# other_start tries runs of ua-c's calls until its first call lands on
# relay-b: Kamailio starts at the candidate that the Call-ID picks.
other_start() {
  local n had
  jq -n --argjson n "$new_calls" '[{id: "call", action: "invite"}] as $c |
    {call: ($c + [{id: "bye", action: "bye", file: "/triggers/end", timeout: "30m"}])} +
    ([range($n) | {key: "new-\(.)", value: [($c[0] + {file: "/triggers/kill", timeout: "30m", delay: "\(.)s"}), {id: "bye", action: "bye", delay: "2s"}]}] | from_entries)' \
    >"$out/other.json"
  for n in {1..8}; do
    had=$(confirmed voip-ns2 relay-b)
    calls_start other ua-c ua-d -beside "$(<"$out/held/run-id")"
    try_await 120 answered other ua-c 1 || fail "ua-c's call was not answered; see $out/other.log"
    ! try_await 5 media voip-ns2 relay-b $((had + 2)) || return 0
    touch "$out/other/triggers/end"
    try_await 30 grep -q '"id":"bye"' "$out/other/live/ua-c/steps.jsonl" || true
    calls_stop other
    mv "$out/other" "$out/other-$n"
    mark "other-$n"
  done
  fail "none of $n calls landed on relay-b"
}

# topology writes topology.json, sipcase's with the two relays.
topology() {
  jq --slurpfile eos "$out/endpointownerships.json" --slurpfile a "$out/claim-a.json" --slurpfile b "$out/claim-b.json" '
    def relay($name; $c): $c[0].status.allocation.devices.results[0].device as $d | first($eos[0].items[].spec.blocks[] | select(.name == $d)) |
      {Name: $name, IP: .advertisedIP, SetID: .kamailioSetID, NGPort: .gateIngress.port, MediaMin: .mediaFirst, MediaMax: .mediaLast};
    .G2 = true | .Relays = [relay("relay-1"; $a), relay("relay-2"; $b)] |
    .Sets = {"ua-a": .Relays[0].SetID, "ua-c": .Relays[1].SetID}' "$out/other/topology.json" >"$out/topology.json"
}

# ended: relay-a's set is no candidate and its block is Quarantined.
ended() {
  k get setauthorities -o json | jq -e --arg c "${uids[relay-a]}" 'all(.items[]; .spec.claimUID != $c or (.spec.candidate | not))' &&
    k get blockquarantines -o json | jq -e --arg b "$block" 'any(.items[]; .spec.node == "worker-a" and .spec.block == $b)'
}

drv_up
at_exit f02_unwatch
# shellcheck disable=SC2016 # the exit expands it
at_exit 'calls_stop "${!calls[@]}"'
# shellcheck disable=SC2119 # the VMs of the UAs alone
probes_start
step "relay-a and the two calls through it"
g2_relay voip-ns1 relay-a worker-a || fail "relay-a is not a Ready candidate"
claim voip-ns1 relay-a >"$out/claim-a.json"
block=$(jq -er '.status.allocation.devices.results[0].device' "$out/claim-a.json")
jq -n '[{id: "call", action: "invite"}, {id: "bye", action: "bye", file: "/triggers/end", timeout: "30m"}] | {"held-1": ., "held-2": .}' >"$out/held.json"
calls_start held ua-a ua-b
try_await 120 answered held ua-a 2 || fail "the calls through relay-a were not answered; see $out/held.log"
try_await 30 media voip-ns1 relay-a 4 || fail "relay-a has not the media of two calls"

step "relay-b and the call through it"
g2_relay voip-ns2 relay-b worker-b || fail "relay-b is not a Ready candidate"
claim voip-ns2 relay-b >"$out/claim-b.json"
other_start
topology

step "the kill"
for r in pods setauthorities relayepochs blockquarantines resourceslices; do
  # The watch must not hold the lab lock after a killed driver.
  f02_timed "$out/$r-watch.json" "$r" -A 3<&-
done
await 30 "events of the sets and the Pods" test -s "$out/setauthorities-watch.json" -a -s "$out/pods-watch.json"
dialogs
sandbox=$(node_sh worker-a "crictl pods --name relay-a --namespace voip-ns1 --state ready -q")
node_sh worker-a "$procs; procs $sandbox" >"$out/procs-before.txt"
node_mark worker-a mark.json
mark kill
kill_listed worker-a procs-before.txt rtpengine kill.json
mark killed
touch "$out/other/triggers/kill"
jq -e .alive "$out/kill.json" >/dev/null || fail "no RTPengine of relay-a was killed"
sleep "$((new_calls + 10))"

step "the callers hang up"
mark hangup
touch "$out/held/triggers/end" "$out/other/triggers/end"
calls_wait held
calls_wait other
# What follows is judged, so a wait that ends without it does not stop the run.
try_await 120 ended || step "relay-a's block is not Quarantined or its set still a candidate"
dialogs_stop
f02_unwatch
[[ -e $out/watch-whole ]] || fail "a watch ended before the run"
probes_stop
labcap_stop
cp "$out/capture/tcpdump.stderr" "$out/capture/bridge.stderr" || step "no stderr of the bridge capture"

step "what the run left"
k get relayepochs -o json >"$out/relayepochs.json"
k get blockquarantines -o json >"$out/blockquarantines.json"
k logs -n dra-voip-system deploy/voip-controller --timestamps >"$out/controller.log"
for w in worker-a worker-b; do node_log "$w" >"$out/node-$w.log"; done
step "done"
