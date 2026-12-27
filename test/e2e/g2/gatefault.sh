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

# Usage: [GATEFAULT_CASE=CASE [GATEFAULT_ARM=0] [GATEFAULT_VARIANT=V]] test/e2e/g2/gatefault.sh OUT_DIR
#
# The gate fault cases of docs/cases/g2.md on the kind cluster of the
# path case, with rootless podman; gatefault-lab.sh runs its run_case on
# the lab. R, relay-3 on the first worker, runs a
# voip-relay faults image that gatefault-image.sh builds; relay-1 is
# drained first, so R and relay-2 on the second worker are Kamailio's
# candidates. The driver captures R's gate and RTPengine's port, writes
# CASE's faults.json into R's journal directory unless GATEFAULT_ARM is 0,
# and places call X until its first offer reaches R's gate, at most 8
# times; an armed run also waits for the fault's hit. Every way out
# releases each hold and removes faults.json. OUT_DIR gets the files the
# gatefault command judges, and its verdict in verdict.txt.
#
# M16: after X, R must end and its block go to Quarantined; relay-4 then
# takes the first worker's other block, and relay-5 must wait for one.
#
# M10: R starts as the only candidate and carries call A, 120 s from ua-a
# to ua-b, before relay-2 joins; X goes from ua-c to ua-d. While X's offer
# is held, R is drained as GATEFAULT_VARIANT says, sigterm by deleting
# its Pod or planned by a RelayDrain, and the hold ends once R's
# admission closed. The run ends with A and R's epoch.
#
# M11: R's Pod is deleted while its drain is held before it closes
# admission; X's first offer is held after admission, and the helper
# releases the drain, waits for drain requested and 50 ms, and releases
# X. The run ends with R's epoch. Its control deletes the Pod after X
# landed.
#
# NG11 with GATEFAULT_VARIANT delete-delay: no fault. R is drained 2 s
# after Kamailio deleted X, whose session RTPengine then keeps for 30 s.
# With early, X is a call of sipcase that ua-b never answers and ua-a
# cancels after 25 s, and R is drained 5 s after X's offer. With
# tombstone, the reply to X's offer comes too late, X moves to relay-2,
# and the gate's own delete of X and Kamailio's are held until 1 s after
# R's admission closed. dialogs.log samples Kamailio's dialogs from before
# X to R's end.
#
# M17 with GATEFAULT_VARIANT before-child: faults.json goes into R's
# journal directory as soon as Prepare made it, so R waits at
# relay/before-child before it starts RTPengine. A socket that does not
# listen then takes RTPengine's port, R is released and must end, and
# the run goes on as M16's after X; no call X is placed. Its control
# starts R unarmed, so the squatter's bind, after R is Ready, fails
# beside RTPengine's listener.

# R's node expands $d and $f in what r_sh and node_sh send it.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
case_id=${GATEFAULT_CASE:-} arm=${GATEFAULT_ARM:-1} r_pod=relay-3
# X's call: path's -uas and -call, and the last bytes of its UAs' addresses.
x_call=(-uas 2 -call path) x_hosts=(221 222) a_call='' placing_a='' placing=()
if [[ $case_id == M10 ]]; then
  [[ ${GATEFAULT_VARIANT:-} == @(sigterm|planned) ]] || {
    echo "gatefault.sh: M10 needs GATEFAULT_VARIANT sigterm or planned" >&2
    exit 2
  }
  # relay-2 joins after A; ua-c and ua-d place X beside A.
  g2_relays=1 drv_uas=4 x_call=(-uas 4 -call new) x_hosts=(223 224)
fi
# judged names the case, or M17's variant, to the gatefault command.
judged=$case_id bc=''
if [[ $case_id == M17 && ${GATEFAULT_VARIANT:-} == before-child ]]; then
  judged=M17/before-child bc=1
fi
if [[ $case_id == NG11 ]]; then
  [[ ${GATEFAULT_VARIANT:-} == @(delete-delay|early|tombstone) ]] || {
    echo "gatefault.sh: NG11 needs GATEFAULT_VARIANT delete-delay, early or tombstone" >&2
    exit 2
  }
  [[ $arm != 0 ]] || {
    echo "gatefault.sh: NG11 has no unarmed control" >&2
    exit 2
  }
  judged=NG11/$GATEFAULT_VARIANT
fi

gatefault() { (cd "$root" && go run ./test/e2e/g2/gatefault/cmd/gatefault "$@"); }

# r_sh CMD runs CMD in R's node with d, R's journal directory there.
r_sh() { node_sh "$worker" "d=/var/lib/dra-voip/journal/$uid; $1"; }

# capture NAME IFACE FILTER... runs tcpdump in R's node's network
# namespace, writing OUT_DIR/NAME, and waits until it listens. With -A in
# FILTER it writes the packets as text, a line each. tcpdump runs below
# podman unshare's own process, which the exit's stop does not reach, so
# the exit stops it by its PID file. -B is in KiB: tcpdump's default of
# 2 MiB has room for only eight packets on any.
capture() {
  # shellcheck disable=SC2016 # expanded by sh
  bg podman unshare sh -c 'echo $$ >"$1"; p=$2 i=$3; shift 3; exec nsenter -t "$p" -n tcpdump -i "$i" -l -U --immediate-mode -B 16384 -s 0 "$@"' _ \
    "$out/$1.pid" "$("$runtime" inspect --format '{{.State.Pid}}' "$worker")" "$2" "${@:3}" >"$out/$1" 2>"$out/$1.stderr"
  capture_started "$1"
}

# capture_started NAME has the exit stop capture NAME, waits until its
# tcpdump listens, and has it print its counts: the packets that it
# received before its filter was set.
capture_started() {
  at_exit "capture_kill $1"
  await 10 "capture $1" grep -q "listening on" "$out/$1.stderr"
  capture_signal "$1" USR1
  await 10 "the first counts of capture $1" grep -q "^tcpdump: .* captured, " "$out/$1.stderr"
}

# capture_signal NAME SIGNAL signals capture NAME's tcpdump.
capture_signal() { kill "-$2" "$(<"$out/$1.pid")"; }

# capture_kill NAME sends capture NAME's tcpdump SIGINT, which it answers
# with its counts, and forgets its PID; podman unshare's own kill would be
# refused.
capture_kill() {
  [[ -s $out/$1.pid ]] || return 0
  kill -INT "$(<"$out/$1.pid")" 2>/dev/null || true
  rm "$out/$1.pid"
}

# capture_stop NAME stops capture NAME and waits for its counts.
capture_stop() {
  capture_kill "$1"
  await 10 "the end of capture $1" grep -Eq "^[0-9]+ packets? captured" "$out/$1.stderr"
}

# disarm releases every hold of faults.json, then removes it, so that no
# hold outlives the driver. Once it succeeded it does nothing: the exit
# must not create the release files again after the run removed them.
disarm() {
  [[ -s $out/faults.json && -z ${disarmed:-} ]] || return 0
  r_sh 'for f in '"$(jq -r '[.[].file // empty | sub(".*/"; "")] | join(" ")' "$out/faults.json")"'; do touch "$d/$f"; done; rm -f "$d/faults.json"' || return
  disarmed=1
}

# leaks writes leaked-faults: each faults.json in a journal directory
# of either worker that the run did not write.
leaks() {
  for w in "$worker" "$worker2"; do
    node_sh "$w" 'for f in /var/lib/dra-voip/journal/*/faults.json; do [[ ! -e $f ]] || echo "'"$w"' $f"; done'
  done >"$out/leaked-faults"
}

# arm_new OLD writes OUT_DIR/faults.json into the first journal directory
# on R's node that is not in the list OLD, within 300 s, and prints its
# PID line and then, before it writes, the directory's name, the claim's
# UID. It fails when it cannot write the file. A directory that is still
# root's is not taken yet: faults.json gets the directory's owner, and the
# relay could not read root's.
arm_new() {
  node_sh "$worker" 'read -r st <"/proc/$$/stat"
read -ra s <<<"${st##*) }"
echo "# pid $$ ${s[19]}"
j=/var/lib/dra-voip/journal end=$((SECONDS + 300)) old=" '"$1"' "
until ((SECONDS >= end)); do
  for n in $(cd $j && echo *); do
    [[ -d $j/$n && $old != *" $n "* && $(stat -c %u $j/$n) != 0 ]] || continue
    echo $n
    f=$j/$n/faults.json
    printf %s '"$(printf %q "$(<"$out/faults.json")")"' >$f.tmp && chown --reference=$j/$n $f.tmp && chmod 0600 $f.tmp && mv $f.tmp $f
    exit
  done
  sleep 0.01
done
exit 1'
}

# landed: an offer reached R's gate; X is its Call-ID, the first one
# other than call A's. R carries no other call, and pings have no Call-ID.
landed() {
  local l n id
  x=''
  grep -q '7:command5:offer' "$out/gate-live.txt" || return
  while read -r l; do
    n=${l#7:call-id} n=${n%%:*} l=${l#*:*:}
    id=${l:0:n}
    [[ -z $id || $id == "$a_call" ]] || {
      x=$id
      return 0
    }
  done < <(grep -o '7:call-id[0-9]*:[^ ]*' "$out/gate-live.txt")
  return 1
}

# quarantined: R's relay container ended and its block has a
# BlockQuarantine.
quarantined() {
  kc get -n "$ns" pod "$r_pod" -o json | jq -e 'any(.status.containerStatuses[]?; .name == "relay" and .state.terminated)' &&
    kc get blockquarantines -o json | jq -e --arg n "$worker" --arg b "$(<"$out/r-block")" \
      'any(.items[]; .spec.node == $n and .spec.block == $b)'
}

# tainted: R's worker's slice has R's block Quarantined.
tainted() {
  kc get resourceslices -o json | jq -e --arg n "$worker" --arg b "$(<"$out/r-block")" 'any(.items[] | select(.spec.nodeName == $n) |
    .spec.devices[]; .name == $b and any(.taints[]?; .key == "dra.voip/state" and .value == "Quarantined"))'
}

# kept, as M16 has it and NG05 takes it, waits up to 120 s for R's end
# and quarantine, a bound the judge fails, not the driver, and up to 30 s
# more for the slice's taint. The watches start from there. The reuse
# check then takes R's worker's other block with relay-4 and leaves
# relay-5 waiting for 180 s. If one of them does otherwise, the run goes
# on, and reuse-missed.txt tells the judge; it says none when both did
# as planned.
kept() {
  local end=$((SECONDS + 120)) missed=
  until quarantined >/dev/null 2>&1 || ((SECONDS >= end)); do sleep 2; done
  end=$((SECONDS + 30))
  until tainted >/dev/null 2>&1 || ((SECONDS >= end)); do sleep 2; done
  watch_to slices-watch.json resourceslices
  watch_to claims-watch.json resourceclaims -A
  add_relay "$ns" relay-4 "$worker"
  kc wait -n "$ns" --for=condition=Ready pod/relay-4 --timeout=300s || missed="relay-4 is not Ready"
  add_relay "$ns" relay-5 "$worker"
  try_await 60 unschedulable "$ns" relay-5 || missed=${missed:-"relay-5 did not stay without a block"}
  relays+=("$ns relay-4" "$ns relay-5")
  sleep 180
  end_watches
  echo "${missed:-none}" >"$out/reuse-missed.txt"
}

# helper is the hold helper that runs on R's node.
helper=$(<"$here/gatefault-hold.sh")

# start_helper [PORT [MODE LOG]] starts the hold helper before X is
# placed; with MODE race it holds faults.json's first two points.
start_helper() {
  local point='' file='' point2='' file2='' sandbox
  if [[ -s $out/faults.json ]]; then
    point=$(jq -r '.[0].point' "$out/faults.json") file=$(jq -r '.[0].file | sub(".*/"; "")' "$out/faults.json")
    point2=$(jq -r '.[1].point // empty' "$out/faults.json") file2=$(jq -r '.[1].file // empty | sub(".*/"; "")' "$out/faults.json")
  fi
  sandbox=$(node_sh "$worker" "crictl pods --name $r_pod --namespace $ns --state ready -q")
  [[ -n $sandbox ]] || fail "no ready pod sandbox of $r_pod"
  bg node_sh "$worker" "$procs
set -- /var/lib/dra-voip/journal/$uid $sandbox '$point' '$file' '${1:-}' '${2:-}' '${3:-}' '$point2' '$file2'
$helper" >"$out/hold.log" 2>"$out/hold.stderr"
  at_exit "samples_stop $worker hold.stderr"
}

# squatter starts, before X, a holder of RTPengine's port that waits on
# R's node for the helper's file gone, then runs workerdrv.sh's holder
# script in listen mode with hold's log: starting it after the kill took
# more than the helper's 1.5 s on a kind run. Its PID line comes first,
# so the exit stops it while it still waits. squatter MODE FILE runs the
# holder in MODE once the helper wrote FILE.
squatter() {
  bg node_sh "$worker" 'd=/var/lib/dra-voip/journal/'"$uid"' end=$((SECONDS + 600))
read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}"
until [[ -e $d/'"${2:-gone}"' ]]; do ((SECONDS < end)) || exit 0; sleep 0.01; done
exec perl -MSocket -e '"'$holder'"' '"${1:-listen} $backend" >"$out/squatter.log"
  at_exit "samples_stop $worker squatter.log"
}

# answered: RTPengine in R replied to X's offer.
answered() { grep -qF "[$x]: [control] Replying to 'offer'" "$out/relay-R.log"; }

# m10_a places call A on R while R is the only candidate, then adds
# relay-2 on the second worker.
m10_a() {
  a_start
  # Nothing orders R's log, which a_start read, and the capture.
  await 10 "offer of call A at R's gate" landed
  a_call=$x x=''
  echo "$a_call" >"$out/a-call-id"
  r2_add
  relays+=("$ns2 relay-2")
}

# a_start places call A and waits until R carries its media.
a_start() {
  path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -uas 4 -call active -out "$out/call-a" >"$out/call-a.log" 2>&1 &
  placing_a=$!
  await 60 "$r_pod's media of call A" carried "$ns" "$r_pod"
}

# r2_add adds relay-2 on the second worker and waits until it is a
# candidate.
r2_add() {
  add_relay "$ns2" relay-2 "$worker2"
  kc wait -n "$ns2" --for=condition=Ready pod/relay-2 --timeout=300s || fail "relay-2 is not Ready"
  await 120 "candidate set of relay-2 in Kamailio" candidate "$(claim "$ns2" relay-2 | jq -r .metadata.uid)"
}

# calls_stop stops the calls A and X that the run did not wait for: on
# kind, path runs go run in a subshell, so a call is a grandchild of its
# PID. On the lab, path lab-call holds the runner's lab lock until it ends.
# Bash reaps a call that ended, so its PID may be another process's now.
calls_stop() {
  local p
  for p in ${placing_a:+"$placing_a"} "${placing[@]}"; do
    [[ $(ps -o ppid= -p "$p") -eq $$ ]] || continue
    kill_tree "$p"
    wait "$p" 2>/dev/null || true
  done
  placing_a='' placing=()
}
at_exit calls_stop

# kill_tree PID kills PID's descendants, deepest first, and then PID.
kill_tree() {
  local c
  for c in $(pgrep -P "$1"); do kill_tree "$c"; done
  kill "$1" 2>/dev/null || true
}

# m10_drain drains R as GATEFAULT_VARIANT says.
m10_drain() {
  kc get -n "$ns" pod "$r_pod" -o json >"$out/relay-pod.json"
  if [[ $GATEFAULT_VARIANT == sigterm ]]; then
    kc delete -n "$ns" pod "$r_pod" --wait=false >/dev/null
  else
    r_drain
  fi
}

# r_drain drains R by a RelayDrain. relay-1's goes first, since the drain
# function names each RelayDrain path.
r_drain() {
  kc delete relaydrain path >/dev/null
  drain "$ns" "$r_pod" >/dev/null
}

# r_log prints the path of R's container log on its node.
r_log() { echo "/var/log/pods/${ns}_${r_pod}_$(kc get -n "$ns" pod "$r_pod" -o jsonpath='{.metadata.uid}')/relay/0.log"; }

# m11_drain keeps R's Pod and RTPengine's argv, then deletes the Pod. It
# fails when procs lists no rtpengine.
m11_drain() {
  local sandbox
  kc get -n "$ns" pod "$r_pod" -o json >"$out/relay-pod.json"
  sandbox=$(node_sh "$worker" "crictl pods --name $r_pod --namespace $ns --state ready -q")
  node_sh "$worker" "$procs
p=\$(procs $sandbox | awk '\$3 == \"rtpengine\" {print \$1; exit}') && [[ -n \$p ]] && tr '\\0' ' ' </proc/\$p/cmdline" >"$out/rtpengine-argv"
  kc delete -n "$ns" pod "$r_pod" --wait=false >/dev/null
}

# dialogs samples Kamailio's dialogs into dialogs.log each second: "at"
# with the time, dlg.list, and "end" once kamcmd exited 0 within 5 s. It
# runs on Kamailio's node, as the image's date has no nanoseconds. A TERM
# ends it after the sample in progress.
dialogs() {
  knode=$(kc get pods -n kamailio -l app.kubernetes.io/name=kamailio -o jsonpath='{.items[0].spec.nodeName}')
  bg node_sh "$knode" 'end=$((SECONDS + 900)); trap "end=0" TERM
read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}" >&2
c=$(crictl ps --name "^kamailio$" --state running -q | head -n 1)
while ((SECONDS < end)); do
  echo "at $(date +%s%N)" || exit
  timeout 5 crictl exec "$c" kamcmd dlg.list </dev/null && echo end
  sleep 1
done' >"$out/dialogs.log" 2>"$out/dialogs.stderr"
  dialogs_pid=$!
  at_exit "samples_stop $knode dialogs.stderr"
  await 10 "a sample of Kamailio's dialogs" grep -qx end "$out/dialogs.log"
}

# dialogs_stop ends the samples and waits for the last one.
dialogs_stop() {
  samples_stop "$knode" dialogs.stderr
  wait "$dialogs_pid" || true
}

# ng11_drain drains R 5 s after X's offer in the early variant, 3 s after
# Kamailio's delete of X was held in the tombstone variant, else 2 s after
# that delete reached R's gate. In the tombstone variant it releases both
# deletes 1 s after admission closed: Kamailio answers no dlg.list while it
# pings a held gate.
ng11_drain() {
  kc get -n "$ns" pod "$r_pod" -o json >"$out/relay-pod.json"
  case $GATEFAULT_VARIANT in
  early) sleep 5 ;;
  tombstone) sleep 3 ;;
  *)
    await 60 "the delete of call X at R's gate" grep -q '7:command6:delete' "$out/gate-live.txt"
    sleep 2
    ;;
  esac
  r_drain
  [[ $GATEFAULT_VARIANT == tombstone ]] || return 0
  await 30 "the close of R's admission" grep -q 'msg="admission closed"' "$out/relay-R.log"
  sleep 1
  # The gate may act before date returns, so the time comes first.
  r_sh 'r=$(date +%s%N) && touch $d/release-gate-own-delete-held $d/release-gate-request-read && echo "$r released deletes"' >"$out/hold.log"
}

# kind_r builds the faults image, sets relay.image to it, drains relay-1
# and starts R as relay-3 on the first worker.
kind_r() {
  local release faults ref uid1
  step "the faults image"
  release=$(jq -r .image "$root/_output/images/voip-relay.json")
  faults=$("$here/gatefault-image.sh" "$release" "$out/image-build")
  ref=$("$root/hack/kind/cluster.sh" load "$name" "$faults")
  echo "${ref#*@}" >"$out/image/digest"
  git -C "$root" rev-parse HEAD >"$out/commit"
  "$helm" upgrade dra-voip "$root/deployments/helm/dra-voip" --kubeconfig "$out/cluster/kubeconfig" \
    --namespace dra-voip-system --reuse-values --wait --set "relay.image=$ref" >"$out/helm-faults.txt"
  local c
  c=$("$runtime" create "$faults")
  "$runtime" cp "$c:/usr/local/bin/voip-relay" "$out/image/voip-relay"
  "$runtime" cp "$c:/usr/share/dra-voip/build-inputs/sbom.txt" "$out/image/sbom.txt"
  "$runtime" rm "$c" >/dev/null

  step "R, after relay-1 drained"
  uid1=$(claim "$ns" relay-1 | jq -r .metadata.uid)
  drain "$ns" relay-1
  await 180 "Ended RelayEpoch of relay-1" relay_ended "$uid1"
  if [[ -n $bc && $arm != 0 ]]; then
    held_r
    return
  fi
  add_relay "$ns" relay-3 "$worker"
  kc wait -n "$ns" --for=condition=Ready pod/relay-3 --timeout=300s || fail "relay-3 is not Ready"
  await 120 "candidate set of relay-3 in Kamailio" candidate "$(claim "$ns" relay-3 | jq -r .metadata.uid)"
  relays+=("$ns relay-3")
}

# held_exit stops arm_new's loop and disarms the claim it armed, if any.
held_exit() {
  samples_stop "$worker" armed-uid
  uid=$(sed '/^# pid /d' "$out/armed-uid")
  [[ -z $uid ]] || disarm
}

# held_r starts R armed for relay/before-child and waits for the hit. It
# lists the journal directories before R can have one, and fails when it
# armed another relay's claim.
held_r() {
  local arming old
  leaks
  gatefault faults "$judged" >"$out/faults.json"
  old=$(node_sh "$worker" 'cd /var/lib/dra-voip/journal && echo *')
  bg arm_new "$old" >"$out/armed-uid"
  arming=$!
  at_exit held_exit
  await 10 "arm_new's start" grep -q '^# pid' "$out/armed-uid"
  add_relay "$ns" relay-3 "$worker"
  wait "$arming" || fail "R's journal directory was not armed"
  uid=$(sed '/^# pid /d' "$out/armed-uid")
  [[ $uid == "$(claim "$ns" relay-3 | jq -r .metadata.uid)" ]] || fail "claim $uid was armed, not R's"
  relays+=("$ns relay-3")
  await 120 "R's hold before RTPengine" r_sh 'grep -qx "relay/before-child pause" $d/fault-hits.log'
}

# x_start I places try I of call X in the background as placing,
# writing OUT_DIR/x-I and x-I.log.
x_start() {
  fresh_neighbors "x-$1" "${x_hosts[@]}"
  if [[ $judged == NG11/early ]]; then
    "$out/bin/sipcase" kind -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -sipua "$out/bin/sipua" -limit 25s \
      -a "$root/test/media/sipua/testdata/ng11-early-ua-a.json" -b "$root/test/media/sipua/testdata/ng11-early-ua-b.json" \
      -out "$out/x-$1" >"$out/x-$1.log" 2>&1 &
    placing=("$!")
    return
  fi
  path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" "${x_call[@]}" -duration 10s -out "$out/x-$1" >"$out/x-$1.log" 2>&1 &
  placing=("$!")
}

# r_files keeps R's claim, block and ports, follows its log, checks for
# leaked faults.json files and starts the captures of R's gate and
# backend.
r_files() {
  claim_name=$(kc get -n "$ns" pod "$r_pod" -o jsonpath='{.status.resourceClaimStatuses[0].resourceClaimName}')
  kc get -n "$ns" resourceclaim "$claim_name" -o json >"$out/r-claim.json"
  uid=$(jq -r .metadata.uid "$out/r-claim.json")
  bg kc_watch logs -f -n "$ns" "$r_pod" -c relay >"$out/relay-R.log"
  # shellcheck disable=SC2034 # m05.sh stops it
  log_pid=$!
  jq -r '.status.allocation.devices.results[0].device' "$out/r-claim.json" >"$out/r-block"
  kc get resourceslices -o json | jq --arg n "$worker" --arg d "$(<"$out/r-block")" \
    'first(.items[] | select(.spec.nodeName == $n) | .spec.devices[] | select(.name == $d)) | .attributes' >"$out/r-attributes.json"
  gate=$(jq .gateIngressPort.int "$out/r-attributes.json") backend=$(jq .relayBackendPort.int "$out/r-attributes.json")
  echo "$backend" >"$out/backend-port"

  step "the leak check and the captures"
  [[ -e $out/leaked-faults ]] || leaks
  capture backend.pcap lo -w - tcp port "$backend"
  # Only a datagram's first fragment has its ports. The gate answers a long
  # reply in fragments.
  gate_ip=$(jq -r .localIP.string "$out/r-attributes.json")
  capture gate.pcap any -w - "udp port $gate or (udp and ip[6:2] & 0x1fff != 0 and host $gate_ip and host $cp_ip)"
  capture gate-live.txt any -A udp port "$gate"
}

# r_arm writes the faults.json of the judged case into R's journal
# directory, and has the exit disarm R.
r_arm() {
  step "arming R for $case_id"
  gatefault faults "$judged" >"$out/faults.json"
  at_exit disarm
  r_sh "printf %s $(printf %q "$(<"$out/faults.json")") >\$d/faults.json.tmp && chown --reference=\$d \$d/faults.json.tmp &&
    chmod 0600 \$d/faults.json.tmp && mv \$d/faults.json.tmp \$d/faults.json"
}

# r_left stops the captures, disarms R and keeps what R and its node
# left: the fault hits, the gate's journal, R's Pod, epoch and the
# quarantines.
r_left() {
  step "what the run left"
  capture_stop backend.pcap
  capture_stop gate.pcap
  capture_stop gate-live.txt
  disarm
  r_sh 'cat $d/fault-hits.log 2>/dev/null; rm -f $d/fault-hits.log $d/release-* $d/kill $d/gone $d/squat $d/ss-backend-squat.txt' >"$out/fault-hits.log"
  journal "$worker" "$uid" ng.journal
  # M10's sigterm variant deleted R's Pod; m10_drain kept it.
  if kc get -n "$ns" pod "$r_pod" -o json >"$out/relay-pod-end.json"; then mv "$out/relay-pod-end.json" "$out/relay-pod.json"; fi
  sed -n '/msg="holding an epoch"/{s/.* epoch=\([0-9a-f]*\).*/\1/p;q}' "$out/relay-R.log" >"$out/r-epoch"
  kc get blockquarantines -o json >"$out/quarantines.json"
  node_log "$worker" >"$out/node.log"
}

# run_case runs the case on R, from its files to the verdict.
run_case() {
  r_files
  [[ $case_id != M10 ]] || m10_a
  [[ -z $case_id || $judged == NG11/@(delete-delay|early) || $arm == 0 || -n $bc ]] || r_arm

  case $case_id in
  M10)
    if [[ -s $out/faults.json ]]; then
      start_helper "" drain "$(r_log)"
    else
      : >"$out/hold.log"
    fi
    ;;
  M11)
    if [[ -s $out/faults.json ]]; then
      start_helper "" race "$(r_log)"
      m11_drain
      await 30 "the hold of R's drain" r_sh 'grep -qx "drain/before-close pause" $d/fault-hits.log'
    else
      : >"$out/hold.log"
    fi
    ;;
  NG05) start_helper ;;
  NG11)
    watch_to relayepochs-watch.json relayepochs
    dialogs
    ;;
  M17)
    if [[ -n $bc ]]; then
      # Nothing delays the helper's 1.5 s here: the squatter waits first.
      squatter connected squat
      await 10 "the squatter's start" grep -q '^# pid' "$out/squatter.log"
      start_helper "$backend" squat
    else
      start_helper "$backend"
      squatter
    fi
    ;;
  esac

  # before-child places no call: R never serves.
  if [[ -z $bc ]]; then
    step "call X until it lands on R"
    x=
    for i in {1..8}; do
      x_start "$i"
      until landed || ! kill -0 "${placing[0]}" 2>/dev/null; do sleep 0.2; done
      landed && break
      wait "${placing[0]}" || true
      placing=()
    done
    [[ -n $x ]] || fail "call X did not land on R in 8 tries"
    echo "$x" >"$out/x-call-id"
    if [[ -s $out/faults.json ]]; then
      await 30 "the fault's hit" r_sh "grep -q '$(jq -r '.[-1].point' "$out/faults.json")' \$d/fault-hits.log"
    fi
    [[ $case_id != M10 ]] || m10_drain
    [[ $case_id != NG11 ]] || ng11_drain
    # Kamailio stops offering a draining R, so M11's control drains it after X.
    [[ $case_id != M11 || -s $out/faults.json ]] || m11_drain
    wait "${placing[0]}" || true
    placing=()
  fi
  case $case_id in
  M10)
    step "M10: the end of call A and of R's epoch"
    wait "$placing_a" || true
    placing_a=''
    await 300 "Ended RelayEpoch of $r_pod" relay_ended "$uid"
    ;;
  M11)
    step "M11: the end of R's epoch"
    await 300 "Ended RelayEpoch of $r_pod" relay_ended "$uid"
    ;;
  NG11)
    step "NG11: the end of R's epoch"
    await 300 "Ended RelayEpoch of $r_pod" relay_ended "$uid"
    dialogs_stop
    end_watches
    relay_epoch "$uid" >"$out/relayepoch.json"
    ;;
  M16)
    step "M16: R's end, its quarantine and the reuse check"
    kept
    ;;
  NG05)
    step "NG05: RTPengine killed while X's offer is held, R's end and the reuse check"
    if [[ ! -s $out/faults.json ]]; then
      await 30 "RTPengine's reply to X" answered
      r_sh 'touch $d/kill'
    fi
    kept
    ;;
  M17)
    step "M17 ${GATEFAULT_VARIANT:-replaced}: R's end, its quarantine and the reuse check"
    if [[ ! -s $out/faults.json ]]; then
      [[ -n $bc ]] || await 30 "RTPengine's reply to X" answered
      r_sh 'touch $d/kill'
    fi
    kept
    samples_stop "$worker" squatter.log
    r_sh 'cat $d/ss-backend-squat.txt' >"$out/ss-backend-squat.txt"
    ;;
  esac

  r_left
  if [[ -n $case_id ]]; then
    # A control run must be INVALID.
    gatefault judge "$judged" "$out" | tee "$out/verdict.txt" || ((arm == 0))
  fi
  step "done"
}

# A test that sources this file gets the functions and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

[[ $judged != NG11/early ]] || (cd "$root" && CGO_ENABLED=0 go build -trimpath -o "$out/bin/" ./test/e2e/g2/sipcase ./test/media/cmd/sipua)
drv_up
mkdir -p "$out/image"
kind_r
run_case
