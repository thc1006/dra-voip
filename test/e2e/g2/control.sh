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

# Usage: test/e2e/g2/control.sh OUT_DIR
#
# The kind cases term-fence, drain-sigterm, end-calls, kamailio-restart,
# force-stop, all-draining and node-drain of docs/cases/g2.md, in that order
# on one cluster of the path case, with ua-c, ua-d and the probe on Kamailio's
# address list too.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-control by default,
# and DEMO_SEED is the seed of the inventory, the current time by default.
# relay-1 and relay-2 carry the calls until relay-3 joins in
# drain-sigterm, and each drain leaves one relay less, none for
# all-draining, which has its own three. node-drain drains the third of
# those with a relay beside it. OUT_DIR has a directory for each
# case, which go run ./test/e2e/g2/cmd/path judge -control OUT_DIR reads,
# and in summary the logs of the cluster's parts, also when the run stops
# early.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-control}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

term() { "${kubectl[@]}" get controlterm kamailio-0 -o json; }

# as_controller ARG... runs kubectl as voip-controller.
as_controller() { "${kubectl[@]}" --as system:serviceaccount:dra-voip-system:voip-controller "$@"; }

# sets_in_kamailio prints Kamailio's table of the sets.
sets_in_kamailio() {
  "${kubectl[@]}" exec -n kamailio deploy/kamailio -c kamailio -- kamcmd htable.dump cand | LC_ALL=C sort
}

controllers() {
  "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller -o name
}

no_controller() {
  local pods
  pods=$(controllers) && [[ -z $pods ]]
}

# refused SET: the executor logged that it refused a revision of SET.
refused() {
  "${kubectl[@]}" logs -n kamailio deploy/kamailio -c executor >"$out/term-fence/executor.log"
  grep -q "set $1: refused term" "$out/term-fence/executor.log"
}

# term_above N: the executor fenced to a term above N.
term_above() { term | jq -e --argjson n "$1" '.spec.term > $n and .status.fenceAck.term == .spec.term'; }

term_fence() {
  local d=$out/term-fence n uid set replicas i
  mkdir -p "$d"
  term >"$d/controlterm-before.json"
  "${kubectl[@]}" get controlterms --watch --output-watch-events -o json >"$d/controlterms-watch.json" &
  watcher+=("$!")
  "${kubectl[@]}" get setauthorities --watch --output-watch-events -o json >"$d/sets-watch.json" &
  watcher+=("$!")
  uid=$(claim "$ns" relay-1 | jq -r .metadata.uid)
  set=$("${kubectl[@]}" get setauthorities -o json | jq -r --arg c "$uid" '.items[] | select(.spec.claimUID == $c) | .spec.setID')
  replicas=$("${kubectl[@]}" get deploy -n dra-voip-system voip-controller -o jsonpath='{.spec.replicas}')
  "${kubectl[@]}" scale deploy -n dra-voip-system voip-controller --replicas=0
  wait_for 90 "end of voip-controller" no_controller

  # What the next leader does first.
  n=$(jq .spec.term "$d/controlterm-before.json")
  sets_in_kamailio >"$d/cand-before.txt"
  term | jq '.spec.term += 1' | as_controller replace -f -
  wait_for 60 "fence to term $((n + 1))" term_above "$n"
  term >"$d/controlterm-raised.json"
  # What a leader of the term before may still write.
  "${kubectl[@]}" get setauthority "set-$set" -o json |
    jq 'del(.metadata.resourceVersion) | .spec.revision += 1 | .spec.candidate = false' |
    as_controller replace -o json -f - >"$d/stale.json"
  jq 'del(.metadata.resourceVersion) | .spec.revision -= 1' "$d/stale.json" | as_controller replace -f - >"$d/older.txt" 2>&1 || true
  # An executor that applies the write logs no refusal; the judge says so.
  for i in {1..15}; do
    ! refused "$set" || break
    sleep 2
  done
  echo "the executor's log was read $i times" >>"$out/steps.txt"
  sets_in_kamailio >"$d/cand-after.txt"
  "${kubectl[@]}" get setauthority "set-$set" -o json >"$d/stale-after.json"

  "${kubectl[@]}" scale deploy -n dra-voip-system voip-controller --replicas="$replicas"
  wait_for 120 "fence to a term above $((n + 1))" term_above "$((n + 1))"
  wait_for 60 "read-back of every set from Kamailio" acked
  wait_for 60 "candidate set of relay-1 in Kamailio" candidate "$uid"
  "${kubectl[@]}" get setauthorities -o json >"$d/sets-after.json"
  term >"$d/controlterm-after.json"
}

# confirmed NS POD prints how many sides' media RTPengine in relay POD
# confirmed so far.
confirmed() {
  relay_log "$1" "$2"
  grep -c 'Confirmed peer address' "$out/summary/relay-$2.log" || true
}

# carrying: a live relay confirmed media since call_up counted; relay is it.
carrying() {
  local r n p
  for r in "${live[@]}"; do
    read -r n p <<<"$r"
    if (($(confirmed "$n" "$p") > base[$p])); then
      relay=$r
      return
    fi
  done
  return 1
}

# hang_up UA has pjsua of UA end its call.
hang_up() { "$runtime" exec "$name-$1" sh -c 'echo h >/run/pjsua/stdin'; }

# call_up CASE SECONDS [CALL] has ua-a call ua-b for CASE in the background,
# or ua-c call ua-d if CALL is new. Once a relay carries the call, n, p and
# uid are its namespace, Pod and Claim UID, and CASE's directory gets its log.
call_up() {
  start_call "$@"
  follow_call "$1"
}

# start_call is call_up without the log and the wait after it.
start_call() {
  local r log=${1//\//-} uas=(221 222)
  [[ ${3:-} != new ]] || uas=(223 224)
  mkdir -p "$out/$1"
  fresh_neighbors "$log" "${uas[@]}"
  base=()
  for r in "${live[@]}"; do
    read -r n p <<<"$r"
    base[$p]=$(confirmed "$n" "$p")
  done
  "$bin/g2-path" call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -uas 4 -call "${3:-path}" -duration "$2s" -out "$out/$1/call" \
    >"$out/summary/$log-call.log" 2>&1 &
  placing+=("$!")
  wait_for 60 "relay that carries the call of $1" carrying
  read -r n p <<<"$relay"
  uid=$(claim "$n" "$p" | jq -r .metadata.uid)
}

follow_call() {
  "${kubectl[@]}" logs -f -n "$n" "$p" -c relay >"$out/$1/relay.log" 2>&1 &
  watcher+=("$!")
  # The judge wants 5 s of the call before what comes next.
  sleep 6
}
declare -A base=()

call_end() {
  wait "${placing[0]}" || fail "the call of $1 failed; see $out/summary/$1-call.log"
  placing=()
}

# short_call DIR has ua-c call ua-d for 10 s.
short_call() {
  fresh_neighbors "${1//\//-}" 223 224
  "$bin/g2-path" call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -uas 4 -call new -out "$out/$1"
}

# keep_relay UID DIR saves the RelayEpoch and the journal of Claim UID UID.
keep_relay() {
  mkdir -p "$out/$2"
  relay_epoch "$1" >"$out/$2/relayepoch.json"
  journal "$(jq -r .spec.node "$out/$2/relayepoch.json")" "$1" "$2/ng.journal"
}

# end_of CASE waits for the end of CASE's relay, which leaves live.
end_of() {
  local r left=()
  wait_for 180 "Ended RelayEpoch of $p" relay_ended "$uid"
  keep_relay "$uid" "$1"
  for r in "${live[@]}"; do [[ $r == "$n $p" ]] || left+=("$r"); done
  live=("${left[@]}")
}

withdrawn() { ! candidate "$1"; }

# serves POD waits until relay POD is Ready and has a candidate set.
serves() {
  "${kubectl[@]}" wait -n "$ns" --for=condition=Ready "pod/$1" --timeout=120s || fail "$1 is not Ready"
  wait_for 60 "candidate set of $1 in Kamailio" candidate "$(claim "$ns" "$1" | jq -r .metadata.uid)"
}

drain_sigterm() {
  local n2 p2
  call_up drain-sigterm 60
  "${kubectl[@]}" delete pod -n "$n" "$p" --wait=false
  wait_for 60 "Draining RelayEpoch of $p" draining "$uid"
  wait_for 30 "withdrawal of $p's set" withdrawn "$uid"
  short_call drain-sigterm/call-b
  for r in "${live[@]}"; do [[ $r == "$n $p" ]] || read -r n2 p2 <<<"$r"; done
  keep_relay "$(claim "$n2" "$p2" | jq -r .metadata.uid)" drain-sigterm/other
  add_relay "$ns" relay-3 "$(relay_epoch "$uid" | jq -r .spec.node)"
  relays+=("$ns relay-3")
  live+=("$ns relay-3")
  call_end drain-sigterm
  end_of drain-sigterm
  serves relay-3
}

end_calls() {
  call_up end-calls 300
  plan drain -relay "$n/$p"
  wait_for 60 "Draining RelayEpoch of $p" draining "$uid"
  # The drain alone must not end the call.
  sleep 10
  date +%s%N >"$out/end-calls/end-calls.txt"
  plan end-calls -relay "$n/$p"
  call_end end-calls
  end_of end-calls
}

# reopened: Kamailio is open in another incarnation than INCARNATION.
reopened() {
  term | jq -e --arg i "$1" '.status.incarnation != $i and .status.admission == "Open"'
}

probe=dravoip-g2-probe-$$

# make_probe LIMIT makes the probe's container.
make_probe() {
  "$runtime" create --rm --name "$probe" --network "$name" --ip "${subnet%.*}.225" -v "$bin:/in:ro" "$pjsua" \
    /in/g2-path probe -addr "${subnet%.*}.225:5060" -callee "${subnet%.*}.225:5070" -kamailio "$cp_ip:5060" -limit "$1" >/dev/null
}

kamailio_restart() {
  local d=$out/kamailio-restart
  # A block still Cleaning as Kamailio restarts can go to Quarantined.
  blocks_back drain-sigterm end-calls
  call_up kamailio-restart 60
  term >"$d/controlterm-before.json"
  make_probe 1m
  date +%s%N >"$d/restart.txt"
  # shellcheck disable=SC2016 # the node's shell expands it
  "$runtime" exec "$name-control-plane" sh -c 'crictl stop --timeout 10 "$(crictl ps -q --name "^kamailio$")"'
  "$runtime" start -a "$probe" >"$d/probe.jsonl" 2>"$d/probe.err" || echo "the probe failed; see $d/probe.err" >>"$out/steps.txt"
  wait_for 60 "Kamailio that is open again" reopened "$(jq -r .status.incarnation "$d/controlterm-before.json")"
  wait_for 60 "read-back of every set from Kamailio" acked
  term >"$d/controlterm-after.json"
  "${kubectl[@]}" get events -A -o json >"$d/events.json"
  step "Kamailio answered 503 for $(jq -s 'map(select(.Status == 503).At | sub("\\..*"; "Z") | fromdate) | last - first' "$d/probe.jsonl") s"
  short_call kamailio-restart/call-after
  call_end kamailio-restart
  keep_relay "$uid" kamailio-restart
}

# stopped CASE: relay p's container ended; its Pod is in CASE's directory.
stopped() {
  "${kubectl[@]}" get pod -n "$n" "$p" -o json >"$out/$1/pod.json" &&
    jq -e 'any(.status.containerStatuses[]; .name == "relay" and .state.terminated != null)' "$out/$1/pod.json"
}

force_stop() {
  call_up force-stop 60
  plan drain -relay "$n/$p"
  wait_for 60 "Draining RelayEpoch of $p" draining "$uid"
  plan force-stop -relay "$n/$p"
  wait_for 60 "end of $p's relay container" stopped force-stop
  end_of force-stop
  call_end force-stop
}

# blocks_back CASE... waits until the blocks of the CASEs' relays are
# Available again.
blocks_back() {
  local c node block
  for c in "$@"; do
    read -r node block < <(jq -r '"\(.spec.node) \(.spec.block)"' "$out/$c/relayepoch.json")
    wait_for 120 "Available block of $c again" freed "$node" "$block"
  done
}

# new_relay POD NODE starts relay POD on NODE and waits until it serves.
new_relay() {
  add_relay "$ns" "$1" "$2"
  relays+=("$ns $1")
  live+=("$ns $1")
  serves "$1"
}

# none_left CASE POD: once Kamailio has neither the relay of p nor that of
# p2, which both drain, the probe calls it until relay POD, started then,
# takes an INVITE. CASE's directory gets what each relay saw.
none_left() {
  local d=$out/$1 pid
  wait_for 60 "Draining RelayEpoch of $p" draining "$uid"
  wait_for 30 "withdrawal of $p's set" withdrawn "$uid"
  wait_for 30 "withdrawal of $p2's set" withdrawn "$uid2"
  journal "$(relay_epoch "$uid" | jq -r .spec.node)" "$uid" "$1/ng-before.journal"
  journal "$(relay_epoch "$uid2" | jq -r .spec.node)" "$uid2" "$1/other/ng-before.journal"
  fresh_neighbors "$1-probe" 225
  make_probe 2m
  "$runtime" start -a "$probe" >"$d/probe.jsonl" 2>"$d/probe.err" &
  pid=$!
  placing+=("$pid")
  wait_for 30 "answer to the probe" test -s "$d/probe.jsonl"
  add_relay "$ns" "$2" ""
  relays+=("$ns $2")
  wait "$pid" || echo "the probe failed; see $d/probe.err" >>"$out/steps.txt"
  serves "$2"
  keep_relay "$(claim "$ns" "$2" | jq -r .metadata.uid)" "$1/new"
}

# whole_node prints the worker that has both its blocks, as force-stop's
# relay ran on the other.
whole_node() {
  local n
  n=$(jq -r .spec.node "$out/force-stop/relayepoch.json")
  if [[ $n == "$worker" ]]; then echo "$worker2"; else echo "$worker"; fi
}

all_draining() {
  local d=$out/all-draining r n2 p2 uid2
  # Of the four blocks force-stop keeps one. The new relays leave relay-6 a
  # block of the whole node, for node-drain.
  new_relay relay-4 "$(jq -r .spec.node "$out/force-stop/relayepoch.json")"
  new_relay relay-5 "$(whole_node)"
  call_up all-draining 90
  for r in "${live[@]}"; do [[ $r == "$n $p" ]] || read -r n2 p2 <<<"$r"; done
  uid2=$(claim "$n2" "$p2" | jq -r .metadata.uid)
  mkdir -p "$d/other"
  "${kubectl[@]}" logs -f -n "$n2" "$p2" -c relay >"$d/other/relay.log" 2>&1 &
  watcher+=("$!")
  plan drain -relay "$n/$p"
  plan drain -relay "$n2/$p2"
  none_left all-draining relay-6
  call_end all-draining
  end_of all-draining
  wait_for 180 "Ended RelayEpoch of $p2" relay_ended "$uid2"
  keep_relay "$uid2" all-draining/other
  blocks_back all-draining all-draining/other
}

node_drain() {
  local d=$out/node-drain node p2 uid2 i
  node=$(whole_node)
  live=("$ns relay-6")
  new_relay relay-7 "$node"
  mkdir -p "$d/other"
  call_up node-drain/other 300 new
  p2=$p uid2=$uid
  # The Call-ID picks the relay, so ua-a calls until it gets the other one.
  for i in {1..10}; do
    start_call node-drain 90
    [[ $p == "$p2" ]] || break
    hang_up ua-a
    wait "${placing[1]}" || fail "try $i of ua-a's call failed; see $out/summary/node-drain-call.log"
    placing=("${placing[0]}")
    mv "$d/call" "$d/try-$i"
  done
  [[ $p != "$p2" ]] || fail "$p2 got each of $i calls of ua-a"
  follow_call node-drain
  "${kubectl[@]}" cordon "$node"
  plan drain -node "$node"
  wait_for 60 "Draining RelayEpoch of $p2" draining "$uid2"
  none_left node-drain relay-8
  wait "${placing[1]}" || fail "ua-a's call failed; see $out/summary/node-drain-call.log"
  wait_for 180 "Ended RelayEpoch of $p" relay_ended "$uid"
  keep_relay "$uid" node-drain
  date +%s%N >"$d/other/hang-up.txt"
  hang_up ua-c
  call_end node-drain-other
  wait_for 180 "Ended RelayEpoch of $p2" relay_ended "$uid2"
  keep_relay "$uid2" node-drain/other
  blocks_back node-drain node-drain/other
}

# A script that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

g2_extra_uas="225:5060 225:5070" g2_up 4
(cd "$root" && CGO_ENABLED=0 go build -o "$bin/g2-path" ./test/e2e/g2/cmd/path && go build -o "$bin/dra-voip-plan" ./cmd/dra-voip-plan)
live=("${relays[@]}")
"${kubectl[@]}" get relayepochs --watch --output-watch-events -o json >"$out/relayepochs-watch.json" &
watcher=("$!")
for c in term_fence drain_sigterm end_calls kamailio_restart force_stop all_draining node_drain; do
  step "${c//_/-}"
  "$c"
done

kill "${watcher[@]}" 2>/dev/null || true
watcher=()

step "the verdict"
evidence
"$bin/g2-path" judge -control "$out" | tee "$out/verdict.txt"
step "done"
