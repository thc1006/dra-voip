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

# Usage: STAGE=DIR GATEFAULT_VARIANT=planned|sigterm test/e2e/g2/m05lab.sh OUT_DIR
#
# m05.sh's schedule on the lab, as the G3 runner runs it with STAGE and
# LAB_STATE set, after hack/lab/g3.sh installed the G2 path with
# relay-faults, ten-uas and two blocks a worker, but no relays. R is
# relay-1 on worker-a and relay-2 joins on worker-b. sipcase lab places the
# calls and labcap captures the bridge. OUT_DIR gets what the M05 judge
# reads; the runner runs it. When c3 did not land on R, the drain did not
# end or labcap failed, the driver keeps the rest and then fails.
# In a formal run, or a check with M05_NETEM=1, labcap puts the formal
# runs' netem on the RTP ports of c1's UAs for the whole run.

set -o errexit -o nounset -o pipefail

: "${STAGE:?}"
# gatefault-lab.sh, which m05.sh sources, reads it.
# shellcheck disable=SC2034
GATEFAULT_CASE=M05
# shellcheck source=test/e2e/g2/m05.sh
source "$(dirname "${BASH_SOURCE[0]}")/m05.sh"
# m05.sh reads both. The ssh of fire_c4_c3 takes some tenths of a second.
# shellcheck disable=SC2034
root=$(cd "$here/../../.." && pwd) fire_lag=300000000

# Each call of the schedule is a run of sipcase lab. All get their IDs
# here, since a run may start beside those of all the others.
declare -A run_id=()
i=0 stamp=$(date -u +%Y%m%dT%H%M%SZ)
for c in c1-1 c2-1 c3-1 c4-1 c5-1 n1-1; do run_id[$c]=$stamp-000$((++i)); done

# uas_call is m05.sh's, with sipcase lab.
uas_call() {
  bg "$STAGE/bin/sipcase" lab -ssh "$build/ssh" -sipua "$STAGE/bin/sipua" -run "${run_id[$1]}" \
    "${run_id[@]/#/-beside=}" -out "$out/$1" "${@:2}" >"$out/$1.log" 2>&1
}

# uas_stop stops the calls that still run and waits until sipcase lab has
# stopped their UAs.
uas_stop() {
  ((${#placed[@]})) || return 0
  kill "${placed[@]}" || true
  wait "${placed[@]}" || true
}

# got is m05.sh's: the callers run on ua-1, and their logs come here only
# at the end.
got() { node_sh ua-1 "grep -q 'recv SIP/2.0 $3 .*INVITE)' /var/lib/dravoip/runs/${run_id[$1]}/$2/out/sip.log"; }

# fire_c4_c3 is m05.sh's in one ssh to the callers' VM: sipcase lab looks
# for new trigger files only every 0.5 s.
fire_c4_c3() {
  local runs=/var/lib/dravoip/runs
  node_sh ua-1 "touch $runs/${run_id[c4-1]}/triggers/m05-c4-invite && sleep 0.2 && touch $runs/${run_id[c3-1]}/triggers/m05-c3-invite"
}

steps_file() { echo "$out/$1/live/$2/steps.jsonl"; }

carried() { grep -q 'Confirmed peer address' "$out/relay-R.log"; }

# round_at is m05.sh's, but no relay drained on R's node before R: the last
# heartbeat of dra-voip-node, which only the rounds 5 s apart write.
round_at() {
  node_log "$worker" --all-containers | sed -n 's/^dravoip-event //p' |
    jq -se 'map(select(.kind == "external-lock" and .data.holder == "heartbeat") | .realtime) | last' ||
    fail "dra-voip-node on $worker logged no heartbeat"
}

# labcap captures the bridge, and the media on R's node, from drv_up on.
bridge() { :; }

# bridge_files stops labcap and leaves its captures where m05.sh's are on
# kind. m05_files then has no capture left to stop.
bridge_files() {
  labcap_stop
  capture_stop() { :; }
  cp "$out/capture/bridge.pcap" "$out/bridge.pcap" || late+="${late:+; }no capture of the bridge"
  cp "$out/capture/tcpdump.stderr" "$out/bridge.pcap.stderr" || late+="${late:+; }no counts of the bridge's capture"
  cp "$out/capture/relay-$worker.pcap" "$out/rtp.pcap" || late+="${late:+; }no capture of the media on $worker"
  cp "$out/capture/relay-$worker.stderr" "$out/rtp.pcap.stderr" || late+="${late:+; }no counts of the media's capture"
  [[ $(<"$out/labcap.exit") == 0 ]] || late+="${late:+; }labcap failed; see $out/labcap.stderr"
}

# A test that sources this file gets the functions and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

# shellcheck disable=SC2034 # drv_up reads it
[[ ${G3_PURPOSE:-} != formal && -z ${M05_NETEM:-} ]] || drv_labcap=(-netem "ua-a,ua-b")
drv_up
at_exit uas_stop
mkdir -p "$out/image"
g2_relay "$ns" "$r_pod" "$worker" || fail "$r_pod is not a candidate"
lab_r
m05_run
bridge_files
m05_files
[[ -z $late ]] || fail "$late"
step "done"
