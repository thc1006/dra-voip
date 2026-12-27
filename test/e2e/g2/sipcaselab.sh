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

# Usage: SIPCASE_VARIANT=VARIANT LAB_STATE=DIR STAGE=DIR KUBECONFIG=FILE test/e2e/g2/sipcaselab.sh OUT_DIR
#
# One variant of the cases M08, M13, M14, M19, NG13 and NG14 on the lab, as sipcase.sh
# runs all but M19 on kind, after hack/lab/g3.sh installed the G2 path without relays.
# The G3 runner starts it and holds the lab lock. The driver starts
# relay-1 alone, on worker-a, since the approved oracle bounds the transit
# of ua-a's call only there. sipcase lab places the variant's scripted UAs
# on the UA VMs, labcap captures the media bridge, and the queries go out
# from cp. M08's calls beside ua-a's run in calls/NAME, and tcpdump on
# worker-a records the gate's connection to RTPengine for that case. For M14
# one call runs there, and tcpdump records the gate's NG too; in retransmit
# and cancel-in-offer the gate, whose test build the runner installs then,
# holds the call's offer. M19 needs an install with rollback. OUT_DIR gets
# what the runner's judges read.
# In a formal run, or a check with SIPCASE_NETEM=1, labcap puts the formal
# runs' netem on the RTP ports of ua-a and ua-b for the whole call.
# The driver fails at once if relay-1, the start of the captures or the
# start of the call did, and if a capture failed later, once everything else
# is kept. The rest it notes in steps.txt, such as sipcase lab's exit status
# or a missing journal, is theirs to judge.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
: "${STAGE:?}"
# shellcheck source=test/e2e/g2/siplib.sh
source "$here/siplib.sh"
# shellcheck source=test/e2e/g2/workerdrv.sh
source "$here/workerdrv.sh"
[[ ! -e $out/scripts ]] || fail "$out holds an earlier run"
# siplib.sh and workerdrv.sh read these.
# shellcheck disable=SC2034
root=$(cd "$here/../../.." && pwd) bin=$STAGE/bin steps=$out/live/ua-a/steps.jsonl beside_steps=live/ua-c/steps.jsonl ng=$out/capture/bridge.pcap
relays=("voip-ns1 relay-1")

node_cat() { node_sh "$1" "cat $2"; }

# keep_objects KIND... keeps each KIND's objects in OUT/KIND.json.
keep_objects() {
  local o
  for o in "$@"; do
    if kc get "$o" -o json >"$out/$o.json.part"; then mv "$out/$o.json.part" "$out/$o.json"; else step "no $o"; fi
  done
}

lab='' beside_pid=''
# sip_stop ends each sipcase lab, which stops its UAs first.
sip_stop() {
  local p
  for p in $beside_pid $lab; do { kill "$p" && wait "$p"; } || true; done
}

# beside and beside_end are as siplib.sh wants, for one call at a time.
beside() {
  "$bin/sipcase" lab -ssh "$build/ssh" -sipua "$bin/sipua" -out "$out/$1" -a-ua ua-c -b-ua ua-d -beside "$(<"$out/run-id")" \
    "${@:2}" >"$out/lab-${1##*/}.log" 2>&1 3<&- &
  beside_pid=$!
}
beside_end() {
  local rc=0
  wait "$beside_pid" || rc=$?
  beside_pid=
  step "sipcase lab of ${1##*/} exited with $rc; see $out/lab-${1##*/}.log"
}

probes=()
# probes_stop ends the clock probes and waits until their records are whole.
probes_stop() {
  local p
  ((${#probes[@]})) || return 0
  kill "${probes[@]}" || true
  for p in "${probes[@]}"; do wait "$p" || step "a clock probe failed"; done
  probes=()
}

# shellcheck disable=SC2034 # drv_up reads it
[[ ${G3_PURPOSE:-} != formal && -z ${SIPCASE_NETEM:-} ]] || drv_labcap=(-netem "ua-a,ua-b")
drv_up
step "relay-1"
g2_relay voip-ns1 relay-1 worker-a || fail "relay-1 is not Ready with a candidate set"
keep_objects endpointownerships
relay_block
[[ $kase == ng13 ]] || node_put cp "$bin/ngquery" /tmp/ngquery
sip_scripts
[[ -z $held ]] || arm

# The judges allow for the clocks of the UAs' and the relay's VMs as far as
# these find them apart. They must not hold the lab lock, the runner's fd 3,
# after a killed driver.
mkdir -p "$out/clock"
at_exit probes_stop
for vm in worker-a ua-1 ua-2; do
  "$bin/probe" "$(node_ip "$vm")" 9500 2000 "$out/clock/probe-$vm.txt" 2>"$out/clock/probe-$vm.stderr" 3<&- &
  probes+=("$!")
done

captures=()
if [[ $kase == m08 || $kase == m14 ]]; then
  # shellcheck disable=SC2034 # capture's
  worker=$(jq -r .node "$out/relay.json")
  backend=$(kc get resourceslices -o json | jq -r --arg b "$(jq -r .block.name "$out/relay.json")" \
    'first(.items[].spec.devices[] | select(.name == $b)) | .attributes.relayBackendPort.int')
  capture capture/backend.pcap lo -w - tcp port "$backend"
  captures+=(capture/backend.pcap)
  if [[ $kase == m14 ]]; then
    filter=$(gate_filter)
    capture capture/gate.pcap any -w - "$filter"
    captures+=(capture/gate.pcap)
  fi
fi

step "the call"
at_exit sip_stop
"$bin/sipcase" lab -ssh "$build/ssh" -sipua "$bin/sipua" -out "$out" -limit "$limit" "${scripts[@]}" >"$out/lab.log" 2>&1 &
lab=$!
await 180 "end of ua-a's call step" called
# By the host's clock, as at reads that, and ua-a's may be apart.
t0=$(date +%s.%N)
drive_call ssh "${ssh_opts[@]}" "dravoip@$cp" /tmp/ngquery
rc=0
wait "$lab" || rc=$?
lab=
step "sipcase lab exited with $rc; see $out/lab.log"
deleted
probes_stop
# fail ends only the subshell: a judge misses the counts of a capture that
# did not stop.
for f in "${captures[@]}"; do (capture_stop "$f") || true; done
labcap_stop
# The judges read the bridge capture's stderr by the kind driver's name.
cp "$out/capture/tcpdump.stderr" "$out/capture/bridge.stderr" || step "no stderr of the bridge capture"

sip_topology
keep_journal
[[ $kase != m19 ]] || keep_relay
keep_objects relayepochs blockquarantines
[[ $(<"$out/labcap.exit") == 0 ]] || fail "labcap failed; see $out/labcap.stderr"
step "done"
