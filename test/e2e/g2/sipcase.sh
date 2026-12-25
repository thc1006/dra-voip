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
# One variant of the G2 cases M13 and NG13 on the kind cluster of the
# path case, which test/e2e/g2/lib.sh makes, in a new OUT_DIR:
# m13-refuse, m13-slow-refusal or ng13-refused. sipcase kind places the
# variant's scripted UAs, with ua-a's INVITE sent to ua-b's address on
# the cluster's network. Counted from the end of ua-a's call step in its
# steps.jsonl, the driver creates the files that start ua-a's re-INVITEs
# at 10 s and 20 s and its BYE at 30 s. tcpdump records the network's
# bridge: SIP, RTP and Kamailio's NG to the gates in
# capture/bridge.pcap, the NG alone in capture/ng.pcap, and the UAs'
# packets on the relay's interface, in the network namespace its Pod
# shares with its node, in capture/relay.pcap. Meanwhile host.tsv gets
# the host's CPU pressure (some avg10) and load1 every second, and
# capture/cgroup.tsv the CPU pressure totals of the host, the relay's
# container and its node, and their cpu.stat, every 100 ms; steps.txt
# says the longest time between two of its rows and when it began.
# Evidence has the name .part until the command that wrote it
# succeeded. For M13 the driver queries the call's relay at 25 s
# through sipcase query. Then it keeps the relay's journal, the
# cluster's objects and logs, and sipcase judge's observations in
# verdict.txt, and exits 1 unless the UAs met every step and all hold,
# or for m13-slow-refusal unless the run could be judged. The capture
# runs through podman unshare, so CONTAINER_RUNTIME must be podman.

set -o errexit -o nounset -o pipefail

case ${SIPCASE_VARIANT:-} in
m13-refuse | m13-slow-refusal) kase=m13 a=m13-ua-a.json b=${SIPCASE_VARIANT}-ua-b.json ;;
ng13-refused) kase=ng13 a=ng13-refused-ua-a.json b= ;;
*)
  echo "sipcase.sh: SIPCASE_VARIANT is m13-refuse, m13-slow-refusal or ng13-refused" >&2
  exit 2
  ;;
esac
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-sipcase}
# The cgroup mount; set before lib.sh, so that sipcase_test.sh's fake one
# can move it.
cgroupfs=/sys/fs/cgroup
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
[[ ! -e $out/scripts ]] || fail "$out holds an earlier run"
if [[ $runtime != podman ]]; then
  fail "the capture runs through podman unshare; CONTAINER_RUNTIME must be podman"
fi

# called: ua-a's call step has ended.
called() {
  jq -e -s 'any(.[]; .id == "call")' "$out/ua-a/out/steps.jsonl"
}

# at SECONDS COMMAND... runs COMMAND at t0 plus SECONDS.
at() {
  sleep "$(awk -v t0="$t0" -v s="$1" -v now="$(date +%s.%N)" 'BEGIN { w = t0 + s - now; printf "%.3f\n", (w > 0 ? w : 0) }')"
  "${@:2}"
}

# trigger NAME creates the trigger file NAME that a script waits for.
trigger() {
  touch "$out/triggers/$1"
}

# relay_block writes relay.json: the relay's name, Claim UID, epoch, node
# and block.
relay_block() {
  local n p
  read -r n p <<<"${relays[0]}"
  relay_epoch "$(claim "$n" "$p" | jq -r .metadata.uid)" | jq --arg name "$p" --slurpfile eos "$out/endpointownerships.json" \
    '.spec as $s | {name: $name, claimUID: $s.claimUID, epoch: $s.epoch, node: $s.node,
      block: first($eos[0].items[].spec.blocks[] | select(.name == $s.block))}' >"$out/relay.json"
}

# query asks the relay about the call from Kamailio's node. sipcase query
# sends nothing unless the capture shows the call's offer to the relay.
query() {
  local gate uid epoch
  read -r gate uid epoch < <(jq -r '"\(.block.advertisedIP):\(.block.gateIngress.port) \(.claimUID) \(.epoch)"' "$out/relay.json")
  "$bin/sipcase" query -capture "$out/capture/ng.pcap.part" -relay "$gate" -claim "$uid" -epoch "$epoch" -call "$call" -out "$out" \
    "$runtime" exec "$name-control-plane" /usr/local/bin/ngquery
}

# capture NAME FILTER [PID] records the network's bridge as G0a does, from
# the rootless network namespace, or with PID eth0 in the network
# namespace of PID, in capture/NAME.pcap.part, with tcpdump's pid and
# stderr beside it.
capture() {
  local netns=(--rootless-netns) enter=() dev=$bridge
  if (($# == 3)); then netns=() enter=(nsenter -t "$3" -n) dev=eth0; fi
  # shellcheck disable=SC2016 # expanded by sh
  "$runtime" unshare "${netns[@]}" sh -c 'echo $$ >"$1"; shift; exec "$@"' _ "$out/capture/$1.pid" \
    "${enter[@]}" tcpdump -i "$dev" --immediate-mode -B 16384 -s 0 -U -w - "$2" >"$out/capture/$1.pcap.part" 2>"$out/capture/$1.stderr" &
  captures+=("$1 $!")
  wait_for 10 "$1 capture" grep -q "listening on" "$out/capture/$1.stderr"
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

# stop_captures sends each tcpdump that runs SIGINT itself, as sharedip.sh
# does, and SIGKILL if it runs on for 10 s. One that exited with 0 leaves
# capture/NAME.pcap; any other goes to failed.
stop_captures() {
  local f p pid rc
  for p in "${captures[@]}"; do
    read -r f p <<<"$p"
    if kill -0 "$p" 2>/dev/null; then
      pid=$(<"$out/capture/$f.pid")
      kill -INT "$pid" || true
      timeout 10 tail --pid="$p" -f /dev/null || kill -KILL "$pid" "$p" || true
    fi
    rc=0
    wait "$p" || rc=$?
    rm -f "$out/capture/$f.pid"
    if ((rc == 0)); then
      mv "$out/capture/$f.pcap.part" "$out/capture/$f.pcap"
    else
      failed+=("the $f capture's tcpdump exited with $rc")
    fi
  done
  captures=()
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
g2_relays=1
g2_up 2

step "the binaries"
bin=$out/bin
mkdir -p "$bin"
(cd "$root" && CGO_ENABLED=0 go build -o "$bin/sipua" ./test/media/cmd/sipua && go build -o "$bin/sipcase" ./test/e2e/g2/sipcase)

relay_block
if [[ $kase == m13 ]]; then
  (cd "$root" && CGO_ENABLED=0 go build -o "$bin/ngquery" ./test/media/cmd/ngquery)
  "$runtime" cp "$bin/ngquery" "$name-control-plane:/usr/local/bin/ngquery"
fi

step "the scripts"
mkdir -p "$out/scripts"
cp "$root/test/media/sipua/testdata/$a" "$out/scripts/ua-a.json"
scripts=(-a "$out/scripts/ua-a.json")
if [[ -n $b ]]; then
  cp "$root/test/media/sipua/testdata/$b" "$out/scripts/ua-b.json"
  scripts+=(-b "$out/scripts/ua-b.json")
fi

step "the captures"
mkdir -p "$out/capture"
bridge=$("$runtime" network inspect "$name" --format '{{.NetworkInterface}}')
ua_a=$(awk 'NR == 1 {print $2}' "$out/ua.list")
ua_b=$(awk 'NR == 2 {print $2}' "$out/ua.list")
# Only the first fragment of a datagram has its ports.
gates=$(jq -r '[.items[].spec.blocks[].gateIngress.port | "port \(.)"] + ["ip[6:2] & 0x1fff != 0"] | join(" or ")' "$out/endpointownerships.json")
captures=() samplers=() failed=()
trap end_run EXIT
# pcap filters give "and" and "or" the same precedence, left to right.
capture bridge "udp and (host $ua_a or host $ua_b or (host $cp_ip and ($gates)))"
capture ng "udp and host $cp_ip and ($gates)"
# A relay Pod uses its node's network.
node=$(jq -r .node "$out/relay.json")
capture relay "udp and (host $ua_a or host $ua_b)" "$("$runtime" inspect --format '{{.State.Pid}}' "$node")"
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
"$bin/sipcase" kind -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -sipua "$bin/sipua" -out "$out" "${scripts[@]}" \
  >"$out/kind.log" 2>&1 &
placing+=("$!")
wait_for 60 "end of ua-a's call step" called
t0=$(date -d "$(jq -r -s 'first(.[] | select(.id == "call")) | .end' "$out/ua-a/out/steps.jsonl")" +%s.%N)
call=$(jq -r -s 'first(.[] | select(.id == "call")) | .callID // ""' "$out/ua-a/out/steps.jsonl")
at 10 trigger "$kase-reinvite-1"
at 20 trigger "$kase-reinvite-2"
if [[ $kase == m13 ]]; then
  at 25 query || echo "the relay did not answer the query of the call; see $out/queries" >>"$out/steps.txt"
fi
at 30 trigger "$kase-bye"
kind=0
wait "${placing[0]}" || kind=$?
placing=()
# Kamailio deletes the call on its relay after the BYE (0.55 s later in
# one kind run); M13's judge needs that delete in the captures.
for _ in {1..20}; do
  [[ $(tcpdump -nn -A -r - <"$out/capture/ng.pcap.part" 2>/dev/null | grep -ac 'command6:delete') -gt 0 ]] && break
  sleep 0.5
done
stopped=$EPOCHREALTIME
stop_samplers
stop_captures
if [[ -e $out/capture/cgroup.tsv ]]; then
  # A long pause here points to a stall of the host.
  read -r most from < <(awk -F'\t' -v stopped="$stopped" 'function row(at) { if (at - t > most) { most = at - t; from = t } }
    NR > 2 { row($1) }
    { t = $1 }
    END { if (NR < 2) t = stopped; row(stopped); printf "%.0f %.6f\n", most * 1000, from ? from : t }' "$out/capture/cgroup.tsv")
  # Not %3N: the date of uutils drops its leading zeros.
  echo "the longest time between two rows of capture/cgroup.tsv: $most ms, want 100, from $(date -u -d "@$from" +%FT%T).${from: -6:3}Z" | tee -a "$out/steps.txt"
fi
echo "sipcase kind exited with $kind; see $out/kind.log" | tee -a "$out/steps.txt"
# The slow refusal is only recorded, whatever its UAs meet.
if ((kind != 0)) && [[ $SIPCASE_VARIANT != m13-slow-refusal ]]; then
  failed+=("sipcase kind exited with $kind")
fi

step "the verdict"
# The topology names the relay as its Pod, with the set of ua-a's calls.
jq --slurpfile r "$out/relay.json" '$r[0] as {$name, block: $b} | .G2 = true | .Sets = {"ua-a": $b.kamailioSetID} |
  .Relays = [{Name: $name, IP: $b.advertisedIP, SetID: $b.kamailioSetID, NGPort: $b.gateIngress.port, MediaMin: $b.mediaFirst, MediaMax: $b.mediaLast}]' \
  "$out/topology.json" >"$out/topology.json.part"
mv "$out/topology.json.part" "$out/topology.json"
mkdir -p "$out/journals"
read -r p uid < <(jq -r '"\(.name) \(.claimUID)"' "$out/relay.json")
if "$runtime" exec "$node" cat "/var/lib/dra-voip/journal/$uid/ng.journal" >"$out/journals/$p.journal.part"; then
  mv "$out/journals/$p.journal.part" "$out/journals/$p.journal"
else
  echo "no journal of $p" >>"$out/steps.txt"
fi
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
if grep -Eq "^$kase-(sip: holds|[a-z]+: fail)$" "$out/verdict.txt.part"; then
  mv "$out/verdict.txt.part" "$out/verdict.txt"
else
  failed+=("sipcase judge could not judge the run")
fi
if ((verdict != 0)) && [[ $SIPCASE_VARIANT != m13-slow-refusal ]]; then
  failed+=("sipcase judge exited with $verdict")
fi
((${#failed[@]} == 0)) || fail "$(printf '%s\n' "${failed[@]}")"
step "done"
