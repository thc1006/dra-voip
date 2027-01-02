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

# m04lab.sh runs M04 of docs/cases/g2.md on the lab host, as m04.sh does on
# kind, and judges it with m04 judge: the main variant, or with
# M04_WORKERB=1 the worker-b variant, or with M04_LOAD=1 the load variant.
#
#   m04lab.sh STAGE OUT
#
# The lab is handled as hack/lab/g2path.sh does: a revert, the lab lock,
# the mark to revert, QUIET and the remote gate's jobs drained. One block
# a worker, from DEMO_SEED or the current time; relay-1 alone, on
# worker-a. ua-a on ua-1 calls ua-b on ua-2 for 150 s with the stage's
# g0run; 20 s after relay-1 carries it, dra-voip-plan add-block adds a
# block to relay-1's record, and once it is Available relay-3 takes it.
# With M04_WORKERB=1 call A lasts 200 s, relay-2 starts on worker-b once
# relay-1 carries it, and the block goes to relay-2's record on worker-b.
# With M04_LOAD=1 each block has 3072 media ports, and from the first
# records to 5 s after the block is Available the stage's SIPp on ua-1, at
# ua-c's address, places 32 calls a second through Kamailio to one on ua-2,
# at ua-d's. After call A, ua-a calls ua-b for 15 s, at most 30 times, until
# relay-3 carries a call. OUT gets what m04 judge reads, with each setting of
# g2.cfg, read back before the blocks and after the calls, in
# record/g2/cfg-reads.json, verdict.txt and run.json, which has M04_PURPOSE,
# check unless set to formal, as its purpose. A formal run places its calls as
# attempt M04_ATTEMPT of series M04_SERIES, each 1 unless set, of the plan
# M04_PLAN, with a netem delay of 150 ms and a jitter of 70 ms, and has them
# judged by the oracle M04_ORACLE. It stops before the revert unless STAGE
# matches its SHA256SUMS. A check with M04_ORACLE has it judge the
# calls, too, without netem. STAGE is g2stage.sh's. Each SIPp gets
# M04_STOP_SECONDS, 150 unless set, to end, and is then removed. A run that
# stops early waits as long for call A to stop, then kills it, writes
# stopped.json with the reason and is judged on what OUT has, unless the lab
# was locked, not marked for its revert or not drained.
# The times of OUT's samples are this host's and the events' the VMs'.
# Exit status: 0 when the run passed, 1 when it did not, 2 for a usage
# error or an OUT that holds a run, 75 when the lab is locked or remote
# jobs did not drain. After 75 a new try needs a new OUT, too.

# Commands for the VMs and for wait_for expand there, not here, and
# wait_for calls the waits' functions.
# shellcheck disable=SC2016,SC2317
set -o errexit -o nounset -o pipefail

(($# == 2)) || {
  echo "usage: m04lab.sh STAGE OUT" >&2
  exit 2
}
seed=${DEMO_SEED:-$(date +%s)} stop=${M04_STOP_SECONDS:-150} purpose=${M04_PURPOSE:-check}
workerb=${M04_WORKERB:-} variant=main a_seconds=150
load=${M04_LOAD:-}
[[ -z $load || -z $workerb ]] || {
  echo "m04lab.sh: M04_LOAD and M04_WORKERB exclude each other" >&2
  exit 2
}
[[ -z $workerb ]] || variant=worker-b a_seconds=200
[[ -z $load ]] || variant=load
[[ $seed =~ ^[1-9][0-9]*$ ]] || {
  echo "m04lab.sh: DEMO_SEED $seed is not a positive integer" >&2
  exit 2
}
[[ $stop =~ ^[1-9][0-9]*$ ]] || {
  echo "m04lab.sh: M04_STOP_SECONDS $stop is not a positive integer" >&2
  exit 2
}
oracle=${M04_ORACLE:-} call=()
[[ -z $oracle ]] || call=(-case M01 -purpose check -oracle "$oracle" -seed "$seed")
case $purpose in
check) ;;
formal)
  [[ -s $oracle && -s ${M04_PLAN:-} ]] || {
    echo "m04lab.sh: a formal run needs the files M04_ORACLE and M04_PLAN" >&2
    exit 2
  }
  call=(-case M04 -variant "$variant" -purpose formal -oracle "$oracle" -seed "$seed" -plan "$M04_PLAN"
    -series "${M04_SERIES:-1}" -attempt "${M04_ATTEMPT:-1}" -netem-delay-ms 150 -netem-jitter-ms 70)
  ;;
*)
  echo "m04lab.sh: M04_PURPOSE $purpose is not check or formal" >&2
  exit 2
  ;;
esac
stage=$(realpath -e "$1") out=$2
for b in m04 dra-voip-plan g0run nftrules path; do
  [[ -x $stage/bin/$b ]] || {
    echo "m04lab.sh: $stage/bin/$b is missing" >&2
    exit 2
  }
done
[[ -z $load || -s $stage/load/uac.xml ]] || {
  echo "m04lab.sh: $stage has no load/ with SIPp's scenarios" >&2
  exit 2
}
[[ ! -e $out/run.json ]] || {
  echo "m04lab.sh: $out holds a run already" >&2
  exit 2
}
mkdir -p "$out/summary"
out=$(realpath -e "$out")
exec 2> >(tee -a "$out/stderr.txt" >&2)
# shellcheck source=hack/lab/lib.sh
. "$stage/lib.sh"
if [[ $purpose == formal ]] && ! stage_matches; then
  log "the stage does not match its SHA256SUMS"
  exit 1
fi

relay_log() { k logs -n "$1" "$2" -c relay >"$out/summary/relay-$2.log"; }
carried() { relay_log "$1" "$2" && grep -q 'Confirmed peer address' "$out/summary/relay-$2.log"; }
# available NODE BLOCK: dra-voip-node on NODE added BLOCK as Available.
available() {
  k logs -n dra-voip-system "$(node_pod "$1")" --all-containers | sed -n 's/^dravoip-event //p' |
    jq -e -s --arg b "$2" 'any(.[]; .kind == "block-state" and .data.block == $b and .data.from == "" and .data.to == "Available")'
}

# records DIR writes the records and slices to OUT/DIR.
records() {
  mkdir -p "$out/$1"
  k get endpointownerships -o json >"$out/$1/endpointownerships.json"
  k get resourceslices -o json >"$out/$1/resourceslices.json"
}

# The ua VMs on lab-mgmt.
ua1=10.78.0.21 ua2=10.78.0.22
# load_put puts the stage's SIPp and its scenarios on the ua VMs, and sets
# sipp to the image's name.
load_put() {
  local vm f
  mkdir "$out/load"
  for vm in "$ua1" "$ua2"; do
    on "$vm" 'mkdir -m 0777 /tmp/load'
    for f in uac.xml uas.xml; do put "$vm" "$stage/load/$f" /tmp/load/; done
    sipp=$(sipp_load "$vm")
  done
}

# sipp_ua NAME VM IP ARG... runs SIPp with ARGs on VM at IP in the
# background, for 10 minutes at most, its output in OUT/load/NAME.out.
sipp_ua() {
  local name=$1
  on "$2" "sudo podman run --rm --name load-$name --network host --cpus 1 -v /tmp/load:/load -w /load $sipp \
    sipp -i $3 -p 5060 -nostdin -timeout 600 -trace_err -error_file $name.err -sf $name.xml ${*:4}" </dev/null >"$out/load/$name.out" 2>&1 9>&- &
  loading+=("$!")
}

# sipp_stop NAME VM SIGNAL PID ends the SIPp that sipp_ua started as PID and
# returns its exit status. SIGNAL is sent until its container, which may
# still be starting, has had it once: a second USR1 cuts the calls. After
# $stop s the container is removed.
sipp_stop() {
  local end=$((SECONDS + stop))
  while kill -0 "$4" 2>/dev/null; do
    if ((SECONDS >= end)); then
      log "load-$1 did not stop in $stop s; removed"
      on "$2" "sudo timeout -k 5 20 podman rm -f -t 0 load-$1" >/dev/null || true
      # The ssh, and the shell that waits for it.
      pkill -P "$4" || true
      kill "$4" 2>/dev/null || true
      break
    fi
    on "$2" "[ -e /tmp/load/$1.told ] || { sudo timeout -k 5 10 podman kill --signal $3 load-$1 && touch /tmp/load/$1.told; }" >/dev/null || true
    sleep 1
  done
  wait "$4"
}

# load_start starts the calls. load_stop ends the new ones, waits for the
# UAC to end the rest, then ends the UAS.
load_start() {
  echo "$seed-m04load-" >"$out/load/prefix.txt"
  sipp_ua uas "$ua2" 10.77.0.24
  sipp_ua uac "$ua1" 10.77.0.23 "10.77.0.10:5060 -key callee 10.77.0.24:5060 -set media 0 -cid_str $seed-m04load-%u@%s \
    -r 32 -rp 1000 -d 2000 -trace_stat -stf stat.csv -fd 1"
}
load_stop() {
  local uac=0 uas=0
  sipp_stop uac "$ua1" USR1 "${loading[1]:-}" || uac=$?
  sipp_stop uas "$ua2" TERM "${loading[0]:-}" || uas=$?
  loading=()
  echo "uac $uac uas $uas" >"$out/load/rc.txt"
  on "$ua1" 'cat /tmp/load/stat.csv' >"$out/load/stat.csv" || log "no statistics of the load"
}

# sample prints call A's items now as a line of samples.jsonl, as m04.sh's
# sample does: a failed read prints none, an absent item is written as
# absent or null.
sample() {
  local eps re sa claims dev sha
  eps=$(k get relayepochs -o json) || return 1
  re=$(jq -c --arg c "$uid" 'first(.items[] | select(.spec.claimUID == $c)) // null' <<<"$eps")
  sa=$(k get setauthority "set-$set1" -o json --ignore-not-found) || return 1
  claims=$(k get -n voip-ns1 resourceclaims -o json) || return 1
  dev=$(jq -r --arg c "$uid" 'first(.items[] | select(.metadata.uid == $c)) | .status.allocation.devices.results[0].device // "absent"' <<<"$claims")
  sha=$(on "$a" "f=/var/lib/dra-voip/claims/$uid/endpoint.json; sudo test -e \$f || { echo absent; exit 0; }; sudo sha256sum \$f") || return 1
  jq -cn --argjson re "$re" --argjson sa "${sa:-null}" --arg dev "${dev:-absent}" --arg sha "${sha%% *}" '{at: now, device: $dev, endpointSHA: $sha,
    claimUID: $re.spec.claimUID, epoch: $re.spec.epoch, phase: $re.status.node.phase,
    setClaimUID: $sa.spec.claimUID, setEpoch: $sa.spec.epoch, setMember: $sa.spec.member}'
}

# evidence writes the logs, journals and objects that explain the run to
# OUT, as g2path.sh's does, and last the workers' state.db.
evidence() {
  local pod node p c log ip
  k get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    -o jsonpath='{range .items[*]}{.metadata.name} {.spec.nodeName}{"\n"}{end}' |
    while read -r pod node; do
      log=$out/summary/node-$node.log
      k logs -n dra-voip-system "$pod" --all-containers >"$log" || { rm "$log"; continue; }
      # Its restart count shows whether an earlier container's log is missing.
      k get pod -n dra-voip-system "$pod" -o json >"$out/summary/node-$node-pod.json"
      sed -n 's/^dravoip-event //p' "$log" >"$out/summary/node-$node-events.jsonl"
    done
  relay_log voip-ns1 relay-1 || true
  relay_log "$tn" relay-3 || true
  [[ -z $workerb ]] || relay_log "$tn" relay-2 || true
  # relay-1 is on worker-a, the others on the node of the added block.
  for p in "${!uids[@]}"; do
    ip=$a
    [[ $p == relay-1 ]] || ip=$tip
    if on "$ip" "sudo cat /var/lib/dra-voip/journal/${uids[$p]}/ng.journal" >"$out/journal.part"; then
      mv "$out/journal.part" "$out/ng-$p.journal"
    else
      rm "$out/journal.part"
    fi
  done
  for c in kamailio executor postgres; do
    k logs -n kamailio deploy/kamailio -c "$c" >"$out/summary/kamailio-$c.log" || true
  done
  k logs -n dra-voip-system deploy/voip-controller >"$out/summary/voip-controller.log" || true
  for c in setauthorities controlterms relayepochs relaydrains blockquarantines resourceslices; do
    k get "$c" -o json >"$out/$c.json"
  done
  k get pods -A -o wide >"$out/summary/pods.txt"
  k get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json | jq '.items[0]' >"$out/kamailio-pod-at-call.json"
  k get nodes -o json >"$out/nodes.json"
  # relay-2 and relay-3 of the worker-b variant are in voip-ns2.
  k get relays -A -o json >"$out/relays.json"
  k get pods -A -o json >"$out/pods.json"
  g2_config "$out/record/g2" || log "g2.cfg was not read back at the end"
  "$stage/bin/path" cfg-reads "$out" || log "record/g2/cfg-reads.json lacks a setting of g2.cfg"
  previous_logs || log "the logs before a restart were not saved"
  node_state "$a" worker-a || log "worker-a's state.db was not copied"
  [[ -z $workerb ]] || node_state "$b" worker-b || log "worker-b's state.db was not copied"
  collected=1
}

# stopped WHY [RELAY [BLOCK]] logs WHY and writes it to stopped.json, with
# the relay, and its claim if g2_relay saw its Pod Ready, or the block that
# did not come up.
stopped() {
  local claim=
  log "$1"
  [[ -z ${2:-} ]] || claim=${uids[$2]:-}
  jq -n --arg why "$1" --arg relay "${2:-}" --arg claim "$claim" --arg block "${3:-}" \
    '{at: (now | todate), why: $why, relay: $relay, claim: $claim, block: $block}' >"$out/stopped.json"
}

# verdict judges OUT, adds the verdict to run.json and sets rc to the
# judge's exit status.
verdict() {
  rc=0
  "$stage/bin/m04" judge ${load:+-load} "$out" >"$out/verdict.txt" || rc=$?
  jq --arg verdict "$(head -1 "$out/verdict.txt")" --arg callA "$(cat "$out/call-a.exit" 2>/dev/null)" \
    --arg g2cfg "$(g2cfg_sha256 "$stage/chart/files/g2.cfg")" \
    '. + {g2cfgSHA256: $g2cfg, callAExit: ($callA | tonumber? // null), verdict: $verdict}' "$out/run.json" >"$out/run.json.new"
  mv "$out/run.json.new" "$out/run.json"
  log "done: $(head -1 "$out/verdict.txt")"
}

# stop_samplers stops each sampler's subshell and the ssh, kubectl or jq
# that it waits on, which would go on writing to OUT.
stop_samplers() {
  local p
  for p in "${samplers[@]}"; do
    pkill -P "$p" 2>/dev/null || true
    kill "$p" 2>/dev/null || true
  done
  samplers=()
}

# finish stops the load, the samplers and a call A still placed, removes
# QUIET if this run set it, then keeps a run that stops early its logs and has it
# judged. Once the calls have ended, only evidence can be missing, which
# the judge sees by itself.
finish() {
  local status=$? last
  last=$(tail -n 1 "$out/steps.txt")
  [[ -z ${loading[*]:-} ]] || load_stop
  stop_samplers
  if [[ -n ${call_a:-} ]]; then
    kill -- -"$call_a" 2>/dev/null || true
    wait "$call_a" || true
    local end=$((SECONDS + stop))
    while kill -0 -- -"$call_a" 2>/dev/null; do
      ((SECONDS < end)) || {
        log "call A did not stop in $stop s; killed"
        kill -KILL -- -"$call_a" 2>/dev/null || true
        break
      }
      sleep 0.2
    done
  fi
  [[ -z ${quiet:-} ]] || rm -f ~/dra-voip-remote/QUIET
  [[ -n ${collected:-} ]] || evidence || true
  if ((status != 75)) && [[ ! -s $out/verdict.txt ]]; then
    [[ -n ${called:-} || -e $out/stopped.json ]] || stopped "stopped after: ${last#* }" || true
    verdict || true
    # Not the status of a step that evidence has made good since.
    exit "${rc:-1}"
  fi
}

echo "$variant" >"$out/variant.txt"
jq -n --arg seed "$seed" --arg commit "$(cat "$stage/commit")" --arg purpose "$purpose" --arg variant "$variant" --arg oracle "$oracle" \
  '{case: "M04", $variant, purpose: $purpose, oracle: ($oracle != ""), judge: "m04 judge", seed: ($seed | tonumber), commit: $commit}' >"$out/run.json"
labctl=$state/bin/current/labctl
# The relay whose record gets the block, its namespace, its node and that
# node's address.
tn=voip-ns1 tw=worker-a tip=$a
[[ -z $workerb ]] || tn=voip-ns2 tw=worker-b tip=$b
log "revert"
"$labctl" revert -state "$state" >"$out/revert.txt" 2>&1 || {
  grep -q 'the lab is locked' "$out/revert.txt" && { log "the lab is locked"; exit 75; }
  stopped "revert failed"
  verdict
  exit 1
}
exec 9>>"$HOME/.dra-voip-lab.lock"
flock -n 9 || { log "the lab is locked"; exit 75; }
lock_fd=9
printf 'pid %d\ncommand m04lab\nstate %s\n' $$ "$state" >"$HOME/.dra-voip-lab.lock"
printf '{"schema": 1, "runID": "m04lab-%s", "reason": "m04lab.sh installs the chart", "at": "%s"}\n' \
  "$seed" "$(date -u +%FT%TZ)" >"$build/needs-revert"
samplers=() loading=()
trap finish EXIT
mkdir -p ~/dra-voip-remote
[[ -e ~/dra-voip-remote/QUIET ]] || quiet=1
touch ~/dra-voip-remote/QUIET
log "QUIET set"
drained

# Loading SIPp's image can unsettle a ua VM's clock, which call A's run waits for.
if [[ -n $load ]]; then
  log "SIPp"
  load_put
fi

# shellcheck disable=SC2034 # g2_relay's
candidate_s=600
blocks=1
# shellcheck disable=SC2034 # g2_manifests'
[[ -z $load ]] || media_ports=3072
g2_images
g2_manifests
# shellcheck disable=SC2153 # images.env sets NODE
g2_chart "$NODE"
g2_kamailio
g2_config "$out/record/g2-start"
g2_blocks

# record_of BLOCK prints the name of the record that has BLOCK.
record_of() {
  k get endpointownerships -o json | jq -r --arg b "$1" '.items[] | select(any(.spec.blocks[]; .name == $b)) | .metadata.name'
}

log "relay-1"
g2_relay voip-ns1 relay-1 worker-a || { stopped "relay-1 did not come up" relay-1; exit 1; }
uid=${uids[relay-1]}
block1=$(relay_epoch "$uid" | jq -r .spec.block)
record=$(record_of "$block1")
set1=$(k get endpointownership "$record" -o json | jq -r --arg b "$block1" '.spec.blocks[] | select(.name == $b) | .kamailioSetID')

log "the samplers and call A"
# The samplers do not hold the lab's lock, so none can keep it after the run.
# k's request timeout would end the watch.
(kubectl --kubeconfig "$kc" get endpointownerships --watch --output-watch-events -o json |
  jq -c --unbuffered '{at: now, event: .}') >"$out/eo-watch.jsonl" 9>&- &
samplers+=("$!")
(while :; do sample >>"$out/samples.jsonl" || true; sleep 0.5; done) 9>&- &
samplers+=("$!")
on "$a" "for _ in \$(seq 1400); do echo \"\$(date +%s%N) \$(sudo nft list counter inet dravoip media-$block1 | grep -o 'packets [0-9]*')\"; sleep 1; done" \
  >"$out/counts.txt" 9>&- &
samplers+=("$!")
# Call A's g2_call and g0run get a process group of their own, which
# finish stops.
set -m
g2_call call-a "${a_seconds}s" "${call[@]}" </dev/null &
call_a=$!
set +m
call_media "$call_a" 'carried voip-ns1 relay-1' || { log "relay-1 carried no media of call A"; exit 1; }
trecord=$record
if [[ -n $workerb ]]; then
  log "relay-2"
  g2_relay "$tn" relay-2 "$tw" || { stopped "relay-2 did not come up" relay-2; exit 1; }
  trecord=$(record_of "$(relay_epoch "${uids[relay-2]}" | jq -r .spec.block)")
fi
sleep 10
records before
[[ -z $load ]] || load_start
relay_epoch "$uid" >"$out/before/relayepoch-1.json"
claim voip-ns1 relay-1 >"$out/before/claim-1.json"
if [[ -n $workerb ]]; then
  relay_epoch "${uids[relay-2]}" >"$out/before/relayepoch-2.json"
  claim "$tn" relay-2 >"$out/before/claim-2.json"
fi
sleep 10

log "the added block"
"$stage/bin/m04" plan "$out/before/endpointownerships.json" "$trecord" >"$out/plan-add.json"
block2=$(jq -r '.records[0].blocks[-1].name' "$out/plan-add.json")
date +%s%N >"$out/add-time.txt"
"$stage/bin/dra-voip-plan" add-block -plan "$out/plan-add.json" -record "$trecord" -witness-source kamailio \
  -kubeconfig "$kc" >"$out/add-block.txt" 2>&1 || { log "add-block failed; see $out/add-block.txt"; exit 1; }
wait_for 60 'available "$tw" "$block2"' || { stopped "block $block2 did not become Available" "" "$block2"; exit 1; }
k get endpointownership "$trecord" -o json >"$out/record-added.json"
"$stage/bin/nftrules" -node "$tw" <"$out/record-added.json" >"$out/nft-$tw-added.batch"
on "$tip" 'sudo nft -c -f -' <"$out/nft-$tw-added.batch"
on "$tip" 'sudo nft -f -' <"$out/nft-$tw-added.batch"
sleep 5
[[ -z $load ]] || load_stop
records after

log "relay-3"
g2_relay "$tn" relay-3 "$tw" || { stopped "relay-3 did not come up" relay-3; exit 1; }
uid3=${uids[relay-3]}

log "the end of call A"
wait "$call_a" || true
call_a=
[[ $(cat "$out/call-a.exit") == 0 ]] || log "call A: g0run exited $(cat "$out/call-a.exit")"
stop_samplers

# ua-a and ua-b place the new calls: the lab's g0run lab m01 places no
# other pair beside a call, so they come after call A.
log "the new calls"
# Kamailio picks one of up to three relays by the Call-ID: the odds that
# none of 30 calls goes to relay-3 are about 1 in 190,000.
for i in {1..30}; do
  g2_call "call-n$i" 15s "${call[@]}"
  if carried "$tn" relay-3; then break; fi
done
called=1
relay_epoch "$uid3" >"$out/relayepoch-3.json"

log "the verdict"
evidence
verdict
exit "$rc"
