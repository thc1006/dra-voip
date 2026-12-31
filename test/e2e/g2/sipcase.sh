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

# Usage: SIPCASE_VARIANT=VARIANT test/e2e/g2/sipcase.sh OUT_DIR
#
# One variant of the cases M06, M08, M09, M09-MVP, M13, M14, NG13 and NG14 on
# the kind cluster of the path case, which test/e2e/g2/lib.sh makes, in a new
# OUT_DIR: m09-change, m09-refused, m09-restart, m09 for M09-MVP, m13-refuse,
# m13-slow-refusal, ng13-refused, ng14-cancel, m06-long, m06-hold, m08 or,
# for M14, m14-retransmit, m14-cancel-in-offer, m14-crossing-cancel-first,
# m14-crossing-200-first or m14-reinvite-cancel. The first three install the
# chart with kamailio.codecChange=true. sipcase kind places the variant's
# scripted UAs, with ua-a's INVITE sent to ua-b's address on the cluster's
# network. Counted from the end of ua-a's call step in its steps.jsonl, the
# driver creates the files that start ua-a's re-INVITEs at the times of
# siplib.sh's plan and its BYE. For m09-restart it stops Kamailio's container
# between the two re-INVITEs. tcpdump records the network's
# bridge: SIP, RTP and Kamailio's NG to the gates in
# capture/bridge.pcap, the NG alone in capture/ng.pcap, and the UAs'
# packets on the relay's interface, in the network namespace its Pod
# shares with its node, in capture/relay.pcap. Meanwhile host.tsv gets
# the host's CPU pressure (some avg10) and load1 every second, and
# capture/cgroup.tsv the CPU pressure totals of the host, the relay's
# container and its node, and their cpu.stat, every 100 ms; steps.txt
# says the longest time between two of its rows and when it began.
# Evidence has the name .part until the command that wrote it
# succeeded. For M09, M13 and NG14 the driver queries the call's relay by
# the plan too, through sipcase query. For M08 the call has no re-INVITE. siplib.sh
# places the case's four calls beside it, in calls/NAME, and queries the
# relay about all five, while capture/backend.pcap gets the connection of
# the relay's gate to RTPengine. For M14 it places the variant's one call
# there, and capture/gate.pcap gets the NG at the gate, on the relay's node;
# in M14's first two variants the gate's test build holds the call's offer.
# For m06-hold it places a second call in second, whose Call-ID falls in the
# first one's row of the rtpengine module's hash table, and keeps the module's
# count of entries from before and after it. Then the driver keeps the
# relay's journal, Kamailio's counts of failed restores, the cluster's
# objects and logs, and sipcase judge's observations in verdict.txt, and
# exits 1 unless the UAs met every step and all hold, or for m13-slow-refusal
# unless the run could be judged. The capture runs through podman unshare, so
# CONTAINER_RUNTIME must be podman.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/siplib.sh
source "$(dirname "${BASH_SOURCE[0]}")/siplib.sh"
! rolls || { echo "sipcase.sh: $SIPCASE_VARIANT runs on the lab only" >&2; exit 2; }
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-sipcase}
# The cgroup mount; set before lib.sh, so that sipcase_test.sh's fake one
# can move it.
cgroupfs=/sys/fs/cgroup
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
# shellcheck source=test/e2e/g2/capture.sh
source "$(dirname "${BASH_SOURCE[0]}")/capture.sh"
[[ ! -e $out/scripts ]] || fail "$out holds an earlier run"
# shellcheck disable=SC2034 # siplib.sh reads them
bin=$out/bin steps=$out/ua-a/out/steps.jsonl beside_steps=ua-c/out/steps.jsonl ng=$out/capture/ng.pcap.part
if [[ $runtime != podman ]]; then
  fail "the capture runs through podman unshare; CONTAINER_RUNTIME must be podman"
fi

kc() { "${kubectl[@]}" "$@"; }
node_cat() { "$runtime" exec "$1" cat "$2"; }
node_sh() { "$runtime" exec "$1" sh -c "$2"; }

# beside and beside_end are as siplib.sh wants, for one call at a time. In
# placing, a run that stops early stops the call before the cluster goes.
beside() {
  "$bin/sipcase" kind -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -sipua "$bin/sipua" -out "$out/$1" -a-ua ua-c -b-ua ua-d \
    "${@:2}" >"$out/kind-${1##*/}.log" 2>&1 &
  beside_pid=$!
  placing+=("$beside_pid")
}

# M14's judge reads why a UA of its call failed, so that is only noted.
beside_end() {
  local rc=0
  wait "$beside_pid" || rc=$?
  if ((rc != 0)); then
    echo "sipcase kind of ${1##*/} exited with $rc" >>"$out/steps.txt"
    [[ $kase == m14 ]] || failed+=("sipcase kind of ${1##*/} exited with $rc")
  fi
  unset 'placing[1]'
}

# sample writes the time, the host's CPU pressure (some avg10) and load1
# every second.
sample() {
  local psi load _
  while :; do
    read -r _ psi _ </proc/pressure/cpu
    read -r load _ </proc/loadavg
    printf '%s\t%s\t%s\n' "$(date +%s.%N)" "${psi#avg10=}" "$load"
    sleep 1
  done
}

# pressure FILE prints the some and full totals of the PSI file FILE.
pressure() {
  local _ total
  while read -r _ _ _ _ total; do
    printf '\t%s' "${total#total=}"
  done <"$1"
}

# sample_cgroups writes the time, the host's CPU pressure totals and, for
# the cgroups relay_cg and node_cg, their CPU pressure totals and cpu.stat
# counters every 100 ms.
sample_cgroups() {
  local cg k v row
  local -A stat
  printf 'time\thost_some\thost_full'
  for cg in relay node; do
    printf '\t%s' "${cg}_some" "${cg}_full" "${cg}_usage_usec" "${cg}_nr_periods" "${cg}_nr_throttled" "${cg}_throttled_usec"
  done
  echo
  while :; do
    # One write, so that stop_samplers cannot cut a row.
    row=$(
      set -o errexit
      printf '%s' "$EPOCHREALTIME"
      pressure /proc/pressure/cpu
      for cg in "$relay_cg" "$node_cg"; do
        pressure "$cg/cpu.pressure"
        stat=()
        while read -r k v; do stat[$k]=$v; done <"$cg/cpu.stat"
        printf '\t%s' "${stat[usage_usec]:--}" "${stat[nr_periods]:--}" "${stat[nr_throttled]:--}" "${stat[throttled_usec]:--}"
      done
    )
    printf '%s\n' "$row"
    sleep 0.1
  done
}

# start_sampler FILE COMMAND runs the sampler COMMAND into FILE.part.
start_sampler() {
  "$2" >"$1.part" &
  samplers+=("$! $1")
}

# stop_samplers stops the samplers and names the files of those that ran
# until now.
stop_samplers() {
  local s p f
  for s in "${samplers[@]}"; do
    read -r p f <<<"$s"
    if kill "$p" 2>/dev/null; then mv "$f.part" "$f"; fi
    wait "$p" 2>/dev/null || true
  done
  samplers=()
}

# end_run is the EXIT trap from the captures on: finish reads the run's
# status from $?.
end_run() {
  local rc=$?
  set +o errexit
  stop_samplers
  stop_captures
  (exit "$rc")
  finish
}

# The approved oracle bounds the transit of a call of ua-a only through
# relay-1, and with both relays up Kamailio may pick either.
g2_relays=1 g2_relay_faults=$held
g2_up "$uas" "${chartargs[@]}"

step "the binaries"
mkdir -p "$bin"
(cd "$root" && CGO_ENABLED=0 go build -o "$bin/sipua" ./test/media/cmd/sipua && go build -o "$bin/sipcase" ./test/e2e/g2/sipcase)

relay_block
if [[ -n $held ]]; then
  (cd "$root" && go build -o "$bin/gatefault" ./test/e2e/g2/gatefault/cmd/gatefault)
  arm
fi
if [[ $kase == m08 || $kase == m14 || ${plan[*]} == *:query* ]]; then
  (cd "$root" && CGO_ENABLED=0 go build -o "$bin/ngquery" ./test/media/cmd/ngquery)
  "$runtime" cp "$bin/ngquery" "$name-control-plane:/usr/local/bin/ngquery"
fi

step "the scripts"
sip_scripts

step "the captures"
mkdir -p "$out/capture"
bridge=$("$runtime" network inspect "$name" --format '{{.NetworkInterface}}')
hosts=$(awk '{printf "%shost %s", sep, $2; sep = " or "}' "$out/ua.list")
# Only the first fragment of a datagram has its ports.
gates=$(jq -r '[.items[].spec.blocks[].gateIngress.port | "port \(.)"] + ["ip[6:2] & 0x1fff != 0"] | join(" or ")' "$out/endpointownerships.json")
captures=() samplers=() failed=()
trap end_run EXIT
# pcap filters give "and" and "or" the same precedence, left to right.
capture bridge "udp and ($hosts or (host $cp_ip and ($gates)))"
capture ng "udp and host $cp_ip and ($gates)"
# A relay Pod uses its node's network.
node=$(jq -r .node "$out/relay.json")
node_pid=$("$runtime" inspect --format '{{.State.Pid}}' "$node")
capture relay "udp and ($hosts)" "$node_pid" eth0
if [[ $kase == m08 || $kase == m14 ]]; then
  backend=$("${kubectl[@]}" get resourceslices -o json | jq -r --arg b "$(jq -r .block.name "$out/relay.json")" \
    'first(.items[].spec.devices[] | select(.name == $b)) | .attributes.relayBackendPort.int')
  capture backend "tcp port $backend" "$node_pid" lo
fi
if [[ $kase == m14 ]]; then
  filter=$(gate_filter)
  capture gate "$filter" "$node_pid" any
fi
node_cg=$cgroupfs$("$runtime" inspect --format '{{.State.CgroupPath}}' "$node")
read -r relay_ns relay_pod <<<"${relays[0]}"
ctr=$("${kubectl[@]}" get -n "$relay_ns" pod "$relay_pod" -o jsonpath='{.status.containerStatuses[?(@.name=="relay")].containerID}')
relay_cg=$(find "$node_cg" -type d -name "*${ctr#*://}*" -print -quit 2>/dev/null) || true
[[ -n ${ctr#*://} && -n $relay_cg ]] || fail "the relay's container ($ctr) has no cgroup under $node_cg"
start_sampler "$out/host.tsv" sample
start_sampler "$out/capture/cgroup.tsv" sample_cgroups

step "the call"
# A pjsua container left on the network would take the UAs' addresses.
left=$("$runtime" ps --filter "network=$name" --filter "ancestor=$pjsua" --format '{{.Names}}')
[[ -z $left ]] || fail "pjsua containers run on $name: $left"
keep_kamailio before
"$bin/sipcase" kind -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -sipua "$bin/sipua" -out "$out" -limit "$limit" "${scripts[@]}" \
  >"$out/kind.log" 2>&1 &
placing+=("$!")
wait_for 60 "end of ua-a's call step" called
t0=$(date -d "$(jq -r -s 'first(.[] | select(.id == "call")) | .end' "$steps")" +%s.%N)
drive_call "$runtime" exec "$name-control-plane" /usr/local/bin/ngquery
kind=0
wait "${placing[0]}" || kind=$?
placing=()
deleted
keep_kamailio after
stopped=$EPOCHREALTIME
stop_samplers
stop_captures
# The judges read the stderr of these captures by the lab drivers' names.
for f in backend gate; do
  [[ ! -e $out/capture/$f.stderr ]] || mv "$out/capture/$f.stderr" "$out/capture/$f.pcap.stderr"
done
if [[ -e $out/capture/cgroup.tsv ]] && (($(wc -l <"$out/capture/cgroup.tsv") < 2)); then
  echo "capture/cgroup.tsv has no rows" | tee -a "$out/steps.txt"
elif [[ -e $out/capture/cgroup.tsv ]]; then
  # A long pause here points to a stall of the host.
  read -r most from < <(awk -F'\t' -v stopped="$stopped" 'function row(at) { if (at - t > most) { most = at - t; from = t } }
    NR > 2 { row($1) }
    { t = $1 }
    END { row(stopped); printf "%.0f %.6f\n", most * 1000, from ? from : t }' "$out/capture/cgroup.tsv")
  # Not %3N: the date of uutils drops its leading zeros.
  echo "the longest time between two rows of capture/cgroup.tsv: $most ms, want 100, from $(date -u -d "@$from" +%FT%T).${from: -6:3}Z" | tee -a "$out/steps.txt"
fi
echo "sipcase kind exited with $kind; see $out/kind.log" | tee -a "$out/steps.txt"
# The slow refusal is only recorded, whatever its UAs meet.
if ((kind != 0)) && [[ $SIPCASE_VARIANT != m13-slow-refusal ]]; then
  failed+=("sipcase kind exited with $kind")
fi

step "the verdict"
sip_topology
keep_journal
keep_restores
# A log that cannot be read does not cost the run its verdict. errexit
# would be off in evidence on the left of ||.
collected=1
set +o errexit
(set -o errexit && evidence)
kept=$?
set -o errexit
((kept == 0)) || failed+=("the cluster's objects and logs were not all kept")
for k in relayepochs blockquarantines; do
  [[ ! -s $out/$k.json ]] || continue
  if "${kubectl[@]}" get "$k" -o json >"$out/$k.json.part"; then mv "$out/$k.json.part" "$out/$k.json"; fi
done
# The approved oracle, with the batch of G0a's UAs on podman, as here.
verdict=0
"$bin/sipcase" judge -oracle d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae -env g0a-podman "$kase" "$out" >"$out/verdict.txt.part" || verdict=$?
cat "$out/verdict.txt.part"
# A run with no SIP judged and no failure was not judged.
if grep -Eq "^${kase%%-*}-($main: holds|[a-z]+: fail)$" "$out/verdict.txt.part"; then
  mv "$out/verdict.txt.part" "$out/verdict.txt"
else
  failed+=("sipcase judge could not judge the run")
fi
if ((verdict != 0)) && [[ $SIPCASE_VARIANT != m13-slow-refusal ]]; then
  failed+=("sipcase judge exited with $verdict")
fi
((${#failed[@]} == 0)) || fail "$(printf '%s\n' "${failed[@]}")"
step "done"
