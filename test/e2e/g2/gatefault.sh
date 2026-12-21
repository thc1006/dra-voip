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

# Usage: [GATEFAULT_CASE=CASE [GATEFAULT_ARM=0]] test/e2e/g2/gatefault.sh OUT_DIR
#
# The gate fault cases of docs/cases/g2.md on the kind cluster of the
# path case, with rootless podman. R, relay-3 on the first worker, runs a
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

# R's node expands $d and $f in what r_sh and node_sh send it.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
case_id=${GATEFAULT_CASE:-} arm=${GATEFAULT_ARM:-1}

gatefault() { (cd "$root" && go run ./test/e2e/g2/gatefault/cmd/gatefault "$@"); }

# r_sh CMD runs CMD in R's node with d, R's journal directory there.
r_sh() { node_sh "$worker" "d=/var/lib/dra-voip/journal/$uid; $1"; }

# capture NAME IFACE FILTER... runs tcpdump in R's node's network
# namespace, writing OUT_DIR/NAME, and waits until it listens. With -A in
# FILTER it writes the packets as text, a line each. tcpdump runs below
# podman unshare's own process, which the exit's stop does not reach, so
# the exit stops it by its PID file.
capture() {
  # shellcheck disable=SC2016 # expanded by sh
  bg podman unshare sh -c 'echo $$ >"$1"; p=$2 i=$3; shift 3; exec nsenter -t "$p" -n tcpdump -i "$i" -l -U --immediate-mode -s 0 "$@"' _ \
    "$out/$1.pid" "$("$runtime" inspect --format '{{.State.Pid}}' "$worker")" "$2" "${@:3}" >"$out/$1" 2>"$out/$1.stderr"
  at_exit "[[ ! -s '$out/$1.pid' ]] || kill -INT \$(<'$out/$1.pid') 2>/dev/null || true"
  await 10 "capture $1" grep -q "listening on" "$out/$1.stderr"
}

# capture_stop NAME stops capture NAME with SIGINT, which tcpdump
# answers with its counts; podman unshare's own kill would be refused.
capture_stop() {
  kill -INT "$(<"$out/$1.pid")" 2>/dev/null || true
  await 10 "the end of capture $1" grep -q "packets captured" "$out/$1.stderr"
  rm "$out/$1.pid"
}

# disarm releases every hold of faults.json, then removes it, so that no
# hold outlives the driver. Once it succeeded it does nothing: the exit
# must not create the release files again after the run removed them.
disarm() {
  [[ -s $out/faults.json && -z ${disarmed:-} ]] || return 0
  r_sh 'for f in '"$(jq -r '.[].file // empty | sub(".*/"; "")' "$out/faults.json")"'; do touch "$d/$f"; done; rm -f "$d/faults.json"' || return
  disarmed=1
}

# landed: an offer reached R's gate; X is its Call-ID. R carries no other
# call, and pings have no Call-ID.
landed() {
  local l n
  grep -q '7:command5:offer' "$out/gate-live.txt" || return
  l=$(grep -o -m 1 '7:call-id[0-9]*:.*' "$out/gate-live.txt") || return
  n=${l#7:call-id} n=${n%%:*} l=${l#*:*:}
  x=${l:0:n}
  [[ -n $x ]]
}

# quarantined: R's relay container ended and its block has a
# BlockQuarantine.
quarantined() {
  kc get -n "$ns" pod relay-3 -o json | jq -e 'any(.status.containerStatuses[]?; .name == "relay" and .state.terminated)' &&
    kc get blockquarantines -o json | jq -e --arg n "$worker" --arg b "$(<"$out/r-block")" \
      'any(.items[]; .spec.node == $n and .spec.block == $b)'
}

# tainted: the first worker's slice has R's block Quarantined.
tainted() {
  slice "$worker" | jq -e -s --arg b "$(<"$out/r-block")" 'any(.[].spec.devices[]; .name == $b and
    any(.taints[]?; .key == "dra.voip/state" and .value == "Quarantined"))'
}

# kept, as M16 has it and NG05 takes it, waits up to 120 s for R's end
# and quarantine, a bound the judge fails, not the driver, and up to 30 s
# more for the slice's taint. The watches start from there. The reuse
# check then takes the first worker's other block with relay-4 and
# leaves relay-5 waiting for 180 s.
kept() {
  local end=$((SECONDS + 120))
  until quarantined >/dev/null 2>&1 || ((SECONDS >= end)); do sleep 2; done
  end=$((SECONDS + 30))
  until tainted >/dev/null 2>&1 || ((SECONDS >= end)); do sleep 2; done
  watch_to slices-watch.json resourceslices
  watch_to claims-watch.json resourceclaims -A
  add_relay "$ns" relay-4 "$worker"
  kc wait -n "$ns" --for=condition=Ready pod/relay-4 --timeout=300s || fail "relay-4 is not Ready"
  add_relay "$ns" relay-5 "$worker"
  await 60 "relay-5 that no block is allocated to" unschedulable "$ns" relay-5
  relays+=("$ns relay-4" "$ns relay-5")
  sleep 180
  end_watches
}

# helper is the hold helper that runs on R's node.
helper=$(<"$here/gatefault-hold.sh")

# start_helper [PORT] starts the hold helper before X is placed.
start_helper() {
  local point='' file='' sandbox
  if [[ -s $out/faults.json ]]; then
    point=$(jq -r '.[0].point' "$out/faults.json") file=$(jq -r '.[0].file | sub(".*/"; "")' "$out/faults.json")
  fi
  sandbox=$(node_sh "$worker" "crictl pods --name relay-3 --namespace $ns --state ready -q")
  [[ -n $sandbox ]] || fail "no ready pod sandbox of relay-3"
  bg node_sh "$worker" "$procs
set -- /var/lib/dra-voip/journal/$uid $sandbox '$point' '$file' '${1:-}'
$helper" >"$out/hold.log" 2>"$out/hold.stderr"
  at_exit "samples_stop $worker hold.stderr"
}

# squatter starts, before X, a holder of RTPengine's port that waits on
# R's node for the helper's file gone, then runs workerdrv.sh's holder
# script in listen mode with hold's log: starting it after the kill took
# more than the helper's 1.5 s on a kind run. Its PID line comes first,
# so the exit stops it while it still waits.
squatter() {
  bg node_sh "$worker" 'd=/var/lib/dra-voip/journal/'"$uid"' end=$((SECONDS + 600))
read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}"
until [[ -e $d/gone ]]; do ((SECONDS < end)) || exit 0; sleep 0.01; done
exec perl -MSocket -e '"'$holder'"' listen '"$backend" >"$out/squatter.log"
  at_exit "samples_stop $worker squatter.log"
}

# answered: RTPengine in R replied to X's offer.
answered() { grep -qF "[$x]: [control] Replying to 'offer'" "$out/relay-R.log"; }

# A test that sources this file gets the functions and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

drv_up
step "the faults image"
release=$(jq -r .image "$root/_output/images/voip-relay.json")
faults=$("$here/gatefault-image.sh" "$release" "$out/image-build")
ref=$("$root/hack/kind/cluster.sh" load "$name" "$faults")
mkdir -p "$out/image"
echo "${ref#*@}" >"$out/image/digest"
git -C "$root" rev-parse HEAD >"$out/commit"
"$helm" upgrade dra-voip "$root/deployments/helm/dra-voip" --kubeconfig "$out/cluster/kubeconfig" \
  --namespace dra-voip-system --reuse-values --wait --set "relay.image=$ref" >"$out/helm-faults.txt"

step "R, after relay-1 drained"
uid1=$(claim "$ns" relay-1 | jq -r .metadata.uid)
drain "$ns" relay-1
await 180 "Ended RelayEpoch of relay-1" relay_ended "$uid1"
add_relay "$ns" relay-3 "$worker"
kc wait -n "$ns" --for=condition=Ready pod/relay-3 --timeout=300s || fail "relay-3 is not Ready"
uid=$(claim "$ns" relay-3 | jq -r .metadata.uid)
await 120 "candidate set of relay-3 in Kamailio" candidate "$uid"
relays+=("$ns relay-3")
bg kc logs -f -n "$ns" relay-3 -c relay >"$out/relay-R.log"
claim "$ns" relay-3 | jq -r '.status.allocation.devices.results[0].device' >"$out/r-block"
slice "$worker" | jq -s --arg d "$(<"$out/r-block")" 'first(.[].spec.devices[] | select(.name == $d)) | .attributes' >"$out/r-attributes.json"
gate=$(jq .gateIngressPort.int "$out/r-attributes.json") backend=$(jq .relayBackendPort.int "$out/r-attributes.json")
echo "$backend" >"$out/backend-port"

step "the leak check and the captures"
for w in "$worker" "$worker2"; do
  node_sh "$w" 'for f in /var/lib/dra-voip/journal/*/faults.json; do [[ ! -e $f ]] || echo "'"$w"' $f"; done'
done >"$out/leaked-faults"
capture backend.pcap lo -w - tcp port "$backend"
capture gate.pcap any -w - udp port "$gate"
capture gate-live.txt any -A udp port "$gate"

if [[ -n $case_id && $arm != 0 ]]; then
  step "arming R for $case_id"
  gatefault faults "$case_id" >"$out/faults.json"
  at_exit disarm
  r_sh "printf %s $(printf %q "$(<"$out/faults.json")") >\$d/faults.json.tmp && chown --reference=\$d \$d/faults.json.tmp &&
    chmod 0600 \$d/faults.json.tmp && mv \$d/faults.json.tmp \$d/faults.json"
fi

case $case_id in
NG05) start_helper ;;
M17)
  start_helper "$backend"
  squatter
  ;;
esac

step "call X until it lands on R"
x=
for i in {1..8}; do
  fresh_neighbors "x-$i" 221 222
  path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -duration 10s -out "$out/x-$i" >"$out/x-$i.log" 2>&1 &
  placing=("$!")
  until landed || ! kill -0 "${placing[0]}" 2>/dev/null; do sleep 0.2; done
  landed && break
  wait "${placing[0]}" || true
  placing=()
done
[[ -n $x ]] || fail "call X did not land on R in 8 tries"
echo "$x" >"$out/x-call-id"
if [[ -s $out/faults.json ]]; then
  await 30 "the fault's hit" r_sh 'test -s $d/fault-hits.log'
fi
wait "${placing[0]}" || true
placing=()
case $case_id in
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
  step "M17: RTPengine killed and its port taken while X's offer is held, R's end and the reuse check"
  if [[ ! -s $out/faults.json ]]; then
    await 30 "RTPengine's reply to X" answered
    r_sh 'touch $d/kill'
  fi
  kept
  samples_stop "$worker" squatter.log
  r_sh 'cat $d/ss-backend-squat.txt' >"$out/ss-backend-squat.txt"
  ;;
esac

step "what the run left"
capture_stop backend.pcap
capture_stop gate.pcap
capture_stop gate-live.txt
disarm
r_sh 'cat $d/fault-hits.log 2>/dev/null; rm -f $d/fault-hits.log $d/release-* $d/kill $d/gone $d/ss-backend-squat.txt' >"$out/fault-hits.log"
r_sh 'cat $d/ng.journal' >"$out/ng.journal"
kc get -n "$ns" pod relay-3 -o json >"$out/relay-pod.json"
kc get blockquarantines -o json >"$out/quarantines.json"
node_log "$worker" >"$out/node.log"
c=$("$runtime" create "$faults")
"$runtime" cp "$c:/usr/local/bin/voip-relay" "$out/image/voip-relay"
"$runtime" cp "$c:/usr/share/dra-voip/build-inputs/sbom.txt" "$out/image/sbom.txt"
"$runtime" rm "$c" >/dev/null
if [[ -n $case_id ]]; then
  # A control run must be INVALID.
  gatefault judge "$case_id" "$out" | tee "$out/verdict.txt" || ((arm == 0))
fi
step "done"
