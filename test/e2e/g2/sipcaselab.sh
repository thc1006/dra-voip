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
# One variant of the cases M06, M08, M09, M09-MVP, M13, M14, M19 and NG13 to
# NG15 on the lab, as sipcase.sh runs all but M19 and NG15 on kind, after
# hack/lab/g3.sh installed the G2 path without relays, and for m06-hold with
# hash-table-tout=300.
# The G3 runner starts it and holds the lab lock. The driver starts
# relay-1 alone, on worker-a, since the approved oracle bounds the transit
# of ua-a's call only there. sipcase lab places the variant's scripted UAs
# on the UA VMs, labcap captures the media bridge, and the queries, which
# NG13 and a killed relay do not get, go out from cp. M08's calls beside ua-a's run in calls/NAME, and tcpdump on
# worker-a records the gate's connection to RTPengine for that case, for
# ng15-race and for ng15-resend, which sends the call's rollbacks again from
# cp. For M14 one call runs there, and tcpdump records the gate's NG too; in retransmit
# and cancel-in-offer the gate, whose test build the runner installs then,
# holds the call's offer; in ng15-late, ng15-race and ng15-past-drain it holds
# the reply to a rollback. The second call of m06-hold runs in second. M19 and
# NG15 need an install with rollback, and ng15-untracked one with untracked.
# m19-mixed has the steps of m19mixed.sh, whose held call runs in held.
# OUT_DIR gets what the runner's judges read.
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
# shellcheck source=test/e2e/g2/m19mixed.sh
source "$here/m19mixed.sh"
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

# restart_layer node|controller|pod|kamailio deletes the Pod of dra-voip-node
# on worker-a, the relay's node, of voip-controller or of relay-1, or ends
# Kamailio, whose container then restarts in its Pod. OUT/restart gets the
# Pod before it, the time, and the time when Kamailio was seen gone.
restart_layer() {
  local ns pod node
  mkdir -p "$out/restart"
  if ! layer_pods "$1" >"$out/restart/before.json" ||
    ! read -r ns pod node < <(jq -r '.items[] | "\(.metadata.namespace) \(.metadata.name) \(.spec.nodeName)"' "$out/restart/before.json"); then
    step "no Pod of the $1, so no restart"
    return
  fi
  date +%s.%N >"$out/restart/deleted-at.txt"
  if [[ $1 == kamailio ]]; then
    # The oldest kamailio process is the container's first, which ends last.
    # shellcheck disable=SC2016 # expanded on the node
    { node_sh "$node" 'p=$(pgrep -o -x kamailio) && kill -TERM "$p" && for _ in {1..600}; do [[ -e /proc/$p ]] || exit 0; sleep 0.05; done; exit 1' &&
      date +%s.%N >"$out/restart/ended-at.txt" && try_await 60 kamailio_back; } || step "Kamailio did not end within 30 s or was not back 60 s later"
    # The next step is at 8 s, 3 s or more after Kamailio is back.
    t0=$(awk -v t0="$t0" -v now="$(date +%s.%N)" 'BEGIN { printf "%.9f\n", (now - 5 > t0 ? now - 5 : t0) }')
    return
  fi
  kc delete pod -n "$ns" "$pod" --wait=false || step "the $1's Pod was not deleted"
}

# kamailio_back: Kamailio is Ready, and its container restarted.
kamailio_back() {
  layer_pods kamailio | jq -e --slurpfile b "$out/restart/before.json" 'def n: [.items[].status.containerStatuses[].restartCount] | add;
    n > ($b[0] | n) and any(.items[].status.conditions[]; .type == "Ready" and .status == "True")'
}

# layer_pods node|controller|pod|kamailio prints the layer's Pods.
layer_pods() {
  case $1 in
  node) kc get pod -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector spec.nodeName=worker-a -o json ;;
  controller) kc get pod -n dra-voip-system -l app.kubernetes.io/name=voip-controller -o json ;;
  pod) kc get pod -n voip-ns1 --field-selector metadata.name=relay-1 -o json ;;
  kamailio | kamailio-lost) kc get pod -n kamailio -l app.kubernetes.io/name=kamailio -o json ;;
  esac
}

# relay_procs lists the processes of relay-1's container.
relay_procs() {
  local s
  s=$(node_sh worker-a "crictl pods --name relay-1 --namespace voip-ns1 --state ready -q") && [[ -n $s ]] &&
    node_sh worker-a "$procs; procs $s" >"$out/procs-before.txt"
}

# kill_relay rtpengine|gate kills relay-1's rtpengine, or the voip-relay
# that is its gate, and keeps the host's time before and after.
kill_relay() {
  local comm=rtpengine from
  [[ $1 != gate ]] || comm=voip-relay
  from=$(date +%s.%N)
  kill_listed worker-a procs-before.txt "$comm" kill.json &&
    echo "$from $(date +%s.%N)" >"$out/kill-times.txt"
}

# resend_rollbacks sends the rollbacks of ua-a's call once more from cp, as
# the bridge capture has them. That capture goes on, and tcpdump copies its
# whole records. OUT/resend.jsonl gets the requests and replies.
resend_rollbacks() {
  local gate uid epoch
  read -r gate uid epoch < <(jq -r '"\(.block.advertisedIP):\(.block.gateIngress.port) \(.claimUID) \(.epoch)"' "$out/relay.json")
  tcpdump -r - -w - "udp and dst host ${gate%:*} and dst port ${gate#*:}" <"$ng" >"$out/resend.pcap" 2>/dev/null || true
  { node_put cp "$out/resend.pcap" /tmp/ng15-resend.pcap &&
    node_sh cp "/tmp/ngsend -ng $gate -replay /tmp/ng15-resend.pcap -claim $uid -epoch $epoch -call $(printf %q "dra-rollback:$call")" \
      >"$out/resend.jsonl" 2>"$out/resend.stderr"; } || step "the rollbacks were not all sent again; see $out/resend.stderr"
}

# keep_restarted keeps the Pod of the layer that restarted.
keep_restarted() {
  layer_pods "${SIPCASE_VARIANT#ng15-}" >"$out/restart/after.json" || step "no Pod after the restart"
}

quarantined() { kc get blockquarantines -o json | jq -e '.items != []'; }

lab='' beside_pid=''
# sip_stop ends each sipcase lab, which stops its UAs first.
sip_stop() {
  local p
  for p in $beside_pid $lab; do { kill "$p" && wait "$p"; } || true; done
  lab='' beside_pid=''
}

# beside and beside_end are as siplib.sh wants, for one call at a time.
beside() {
  local with=()
  [[ ! -e $out/run-id ]] || with=(-beside "$(<"$out/run-id")")
  "$bin/sipcase" lab -ssh "$build/ssh" -sipua "$bin/sipua" -out "$out/$1" -a-ua ua-c -b-ua ua-d "${with[@]}" "${@:2}" \
    >"$out/lab-${1##*/}.log" 2>&1 3<&- &
  beside_pid=$!
}
beside_end() {
  local rc=0
  wait "$beside_pid" || rc=$?
  beside_pid=
  step "sipcase lab of ${1##*/} exited with $rc; see $out/lab-${1##*/}.log"
}

# shellcheck disable=SC2034 # drv_up reads it
[[ ${G3_PURPOSE:-} != formal && -z ${SIPCASE_NETEM:-} ]] || drv_labcap=(-netem "ua-a,ua-b")
drv_up
probes_start worker-a
sip_scripts
if [[ $SIPCASE_VARIANT == m19-mixed ]]; then
  at_exit sip_stop
  held_start
fi
step "relay-1"
g2_relay voip-ns1 relay-1 worker-a || fail "relay-1 is not Ready with a candidate set"
keep_objects endpointownerships
relay_block
if [[ $kase == m08 || $kase == m14 || ${plan[*]} == *:query* ]]; then
  node_put cp "$bin/ngquery" /tmp/ngquery
fi
[[ $SIPCASE_VARIANT != ng15-resend ]] || node_put cp "$bin/ngsend" /tmp/ngsend
[[ -z $held ]] || arm
if [[ $SIPCASE_VARIANT == m19-mixed ]]; then
  to_relay1
  scripts+=(-beside "$(<"$out/held/run-id")")
fi

captures=()
if [[ $kase == m08 || $kase == m14 || $SIPCASE_VARIANT =~ ^ng15-(resend|race)$ ]]; then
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
# The exit runs the last one first: the calls end before what records them.
at_exit sip_stop
keep_kamailio before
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
# A relay that drains ends about 30 s after the call.
if [[ $SIPCASE_VARIANT == ng15-pod ]]; then
  keep_restarted
  keep_relay
fi
deleted
keep_kamailio after
[[ $SIPCASE_VARIANT != m19-mixed ]] || held_end ssh "${ssh_opts[@]}" "dravoip@$cp" /tmp/ngquery
probes_stop
# fail ends only the subshell: a judge misses the counts of a capture that
# did not stop.
for f in "${captures[@]}"; do (capture_stop "$f") || true; done
labcap_stop
# The judges read the bridge capture's stderr by the kind driver's name.
cp "$out/capture/tcpdump.stderr" "$out/capture/bridge.stderr" || step "no stderr of the bridge capture"

sip_topology
keep_journal
[[ $SIPCASE_VARIANT != m19-mixed ]] || held_path
! rolls || [[ $SIPCASE_VARIANT == ng15-pod ]] || keep_relay
if [[ -e $out/kill.json || $SIPCASE_VARIANT == ng15-past-drain ]]; then
  try_await 120 quarantined || step "no BlockQuarantine within 120 s"
fi
if [[ -e $out/kill.json || $SIPCASE_VARIANT =~ ^ng15-(past-drain|kamailio-lost)$ ]]; then
  if kc logs -n kamailio deploy/kamailio -c kamailio >"$out/kamailio.log.part"; then
    mv "$out/kamailio.log.part" "$out/kamailio.log"
  else
    step "no log of Kamailio"
  fi
fi
[[ ! -e $out/restart || $SIPCASE_VARIANT == ng15-pod ]] || keep_restarted
keep_restores
keep_objects relayepochs blockquarantines
[[ $(<"$out/labcap.exit") == 0 ]] || fail "labcap failed; see $out/labcap.stderr"
step "done"
