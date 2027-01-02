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

# Usage: test/e2e/g2/soak/soak.sh OUT_DIR
#
# The soak case of docs/cases/g2.md, on a cluster of the path case with
# three blocks a worker. For SOAK_SECONDS, 1200 by default and at most that,
# as the API server ends a watch after 30 minutes, it runs rounds of one
# fault each, all faults once before any comes again, with one to three
# calls at a time before or after the fault, and waits for the cluster to
# settle. Then it drains every relay and looks for what is left. A wait that
# runs out or a drain, plan or eviction that fails goes to OUT_DIR/stuck.txt
# and the run goes on. Any other command that fails, such as kubectl cordon,
# ends the run without a verdict. DEMO_SEED is the
# seed of the inventory and of the rounds, the current time by default, and
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-soak by default.
# The verdict of go run ./test/e2e/g2/soak/cmd/soak judge OUT_DIR goes to
# verdict.txt.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-soak}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
soak=${SOAK_SECONDS:-1200}
if [[ ! $soak =~ ^[1-9][0-9]*$ ]] || ((soak > 1200)); then
  echo "soak.sh: SOAK_SECONDS $soak is not 1 to 1200" >&2
  exit 2
fi
g2_blocks=3
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/../lib.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
source "$root/test/e2e/g3/watchlib.sh"

# kubectl drops a watch or a log whose server does not answer a ping in time,
# 15 s by default. The API server pauses for up to 30 s.
export HTTP2_PING_TIMEOUT_SECONDS=60

fault=start round=0 calls=0 relay_n=2 adds=0
live=()            # "NS POD UID NODE BLOCK" of each relay that takes calls
going=()           # the same of each relay that ends
declare -A prior=() # "UID EPOCH" of the last relay that ended on a block

stuck() { echo "round $round, $fault: $*" | tee -a "$out/stuck.txt" >&2; }

# try SECONDS WHAT COMMAND... is wait_for, but notes a timeout and goes on.
try() { (wait_for "$@") 2>/dev/null || stuck "no $2 within $1 s"; }

now() { date -u +%Y-%m-%dT%H:%M:%S.%NZ; }

# available NODE BLOCK: NODE's slice offers BLOCK.
available() {
  slice "$1" | jq -s -e --arg b "$2" 'any(.[].spec.devices[]?; .name == $b and ((.taints // []) | length) == 0)'
}

quarantined() {
  "${kubectl[@]}" get blockquarantines -o json | jq -e --arg n "$1" --arg b "$2" 'any(.items[]; .spec.node == $n and .spec.block == $b)'
}

back() { available "$1" "$2" || quarantined "$1" "$2"; }

record_of() {
  "${kubectl[@]}" get endpointownerships -o json |
    jq -r --arg b "$1" '.items[] | select(any(.spec.blocks[]; .name == $b)) | .metadata.name'
}

retired() {
  "${kubectl[@]}" get endpointownership "$1" -o json | jq -e --arg b "$2" 'any(.status.retiredBlocks[]?; .name == $b)'
}

# take NS POD waits until relay POD takes calls, keeps its log and adds it
# to live.
take() {
  local uid re
  try 240 "Ready $2" "${kubectl[@]}" wait -n "$1" --for=condition=Ready "pod/$2" --timeout=1s
  uid=$(claim "$1" "$2" | jq -er .metadata.uid) || { stuck "no claim of $2"; return 0; }
  "${kubectl[@]}" logs -f -n "$1" "$2" -c relay >"$out/relays/$uid.log" 2>/dev/null &
  watcher+=("$!")
  try 90 "candidate set of $2" candidate "$uid"
  re=$(relay_epoch "$uid") || { stuck "no RelayEpoch of $2"; return 0; }
  live+=("$1 $2 $uid $(jq -r '"\(.spec.node) \(.spec.block)"' <<<"$re")")
}

# start NODE starts a relay of a new name, on NODE if not empty.
start() {
  local p=relay-$((++relay_n))
  (add_relay "$ns" "$p" "$1") || { stuck "no Pod $p"; return 0; }
  take "$ns" "$p"
}

# end HOW N ends live's relay N, counted round, by a delete or an eviction
# of its Pod, or by a RelayDrain.
end() {
  local i n p rest
  ((${#live[@]})) || { stuck "no relay to $1"; return 0; }
  i=$(($2 % ${#live[@]}))
  read -r n p rest <<<"${live[i]}"
  going+=("${live[i]}")
  unset "live[$i]"
  live=("${live[@]}")
  case $1 in
    delete) "${kubectl[@]}" delete pod -n "$n" "$p" --wait=false ;;
    evict) jq -n --arg n "$n" --arg p "$p" '{apiVersion: "policy/v1", kind: "Eviction", metadata: {namespace: $n, name: $p}}' |
      "${kubectl[@]}" create --raw "/api/v1/namespaces/$n/pods/$p/eviction" -f - >/dev/null ;;
    drain) plan drain -relay "$n/$p" ;;
  esac || stuck "$1 of $p failed"
}

# gone waits for the end of the relays in going and for their blocks.
gone() {
  local r n p uid node block epoch
  for r in "${going[@]}"; do
    read -r n p uid node block <<<"$r"
    try 300 "Ended RelayEpoch of $p" relay_ended "$uid"
    try 180 "end of the cooling of $p's block" back "$node" "$block"
    journal "$node" "$uid" "relays/$uid.journal" || stuck "the journal of $p was not read"
    if epoch=$(relay_epoch "$uid" | jq -r .spec.epoch); then prior[$block]="$uid $epoch"; else stuck "no RelayEpoch of $p after its end"; fi
  done
  going=()
}

# A subshell has a RANDOM of its own, so the seed's draws are all made here.
any_worker() { if ((RANDOM % 2)); then node=$worker; else node=$worker2; fi; }

# state DIR keeps in OUT_DIR/DIR what an added block must not change.
state() {
  local k n
  mkdir -p "$out/$1"
  for k in endpointownerships resourceslices relayepochs; do
    "${kubectl[@]}" get "$k" -o json >"$out/$1/$k.json"
  done
  "${kubectl[@]}" get pods -A -o json | jq '.items |= map(select(.metadata.namespace | startswith("voip-ns")))' >"$out/$1/pods.json"
  for n in "$worker" "$worker2"; do
    # shellcheck disable=SC2016 # the node's shell expands it
    "$runtime" exec "$n" sh -c 'for f in /var/lib/dra-voip/claims/*/endpoint.json; do [ ! -e "$f" ] || sha256sum "$f"; done'
  done >"$out/$1/endpoints.txt"
}

# add_block NODE has the planner add a block to NODE's record, twice, as an
# administrator who runs it again would.
add_block() {
  local d=additions/$((++adds)) record block i
  record=$("${kubectl[@]}" get endpointownerships -o json | jq -r --arg n "$1" '.items[] | select(.spec.owners[-1].nodeName == $n) | .metadata.name')
  state "$d/before"
  "$bin/m04" plan "$out/$d/before/endpointownerships.json" "$record" >"$out/$d/plan.json"
  block=$(jq -r '.records[0].blocks[-1].name' "$out/$d/plan.json")
  echo "$block" >"$out/$d/block.txt"
  for i in 1 2; do
    plan add-block -plan "$out/$d/plan.json" -record "$record" -witness-source kamailio || stuck "run $i of add-block failed"
  done
  try 60 "Available block $block" available "$1" "$block"
  "${kubectl[@]}" get endpointownership "$record" -o json >"$out/$d/record.json"
  "$root/hack/kind/nft.sh" "$1" "$out/$d/record.json" >/dev/null
  state "$d/after"
}

# Each fault_F puts fault F on; each heal_F brings the cluster back after it.
fault_pod_delete() { end delete "$RANDOM"; }
fault_pod_evict() { end evict "$RANDOM"; }
heal_pod_delete() { gone; start ""; }
heal_pod_evict() { heal_pod_delete; }

fault_node_drain() {
  local i node
  any_worker
  drained=$node
  "${kubectl[@]}" cordon "$drained"
  plan drain -node "$drained" || stuck "the drain of $drained failed"
  for ((i = ${#live[@]} - 1; i >= 0; i--)); do
    [[ $(cut -d' ' -f4 <<<"${live[i]}") == "$drained" ]] || continue
    going+=("${live[i]}")
    unset "live[$i]"
  done
  live=("${live[@]}")
}
heal_node_drain() {
  gone
  "${kubectl[@]}" get relaydrains -o json | jq -r --arg n "$drained" '.items[] | select(.spec.target.node == $n) | .metadata.name' |
    xargs -r "${kubectl[@]}" delete relaydrain
  "${kubectl[@]}" uncordon "$drained"
  start "$drained"
}

reopened() {
  "${kubectl[@]}" get controlterm kamailio-0 -o json |
    jq -e --arg i "$incarnation" '.status.incarnation != $i and .status.admission == "Open"'
}
fault_kamailio_restart() {
  incarnation=$("${kubectl[@]}" get controlterm kamailio-0 -o jsonpath='{.status.incarnation}')
  # shellcheck disable=SC2016 # the node's shell expands it
  "$runtime" exec "$name-control-plane" sh -c 'crictl stop --timeout 10 "$(crictl ps -q --name "^kamailio$")"'
}
# retire NODE BLOCK retires BLOCK of NODE if it is Quarantined.
retire() {
  local record
  quarantined "$1" "$2" >/dev/null || return 0
  record=$(record_of "$2")
  plan retire -record "$record" -block "$2" -witness-source kamailio || stuck "retire of $2 failed"
  try 60 "Retired block $2" retired "$record" "$2"
}

# heal_kamailio_restart replaces every relay and its block, which no
# evidence of the new Kamailio can free.
heal_kamailio_restart() {
  local old=("${live[@]}") r node block
  try 120 "Kamailio that is open again" reopened
  try 60 "read-back of every set" acked
  for r in "${old[@]}"; do
    read -r _ _ _ node _ <<<"$r"
    add_block "$node"
    start "$node"
  done
  for r in "${old[@]}"; do end drain 0; done
  gone
  for r in "${old[@]}"; do
    read -r _ _ _ node block <<<"$r"
    retire "$node" "$block"
  done
}

# agent prints the ID of the ready dra-voip-node container on NODE that is
# not of a Pod being deleted.
agent() {
  "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$1" -o json |
    jq -er '.items[] | select(.metadata.deletionTimestamp == null) | .status.containerStatuses[]? | select(.name == "node" and .ready) | .containerID'
}
agent_replaced() { local id; id=$(agent "$1") && [[ $id != "$2" ]]; }

fault_agent_restart() {
  local node pod
  any_worker
  restarted=$node old_agent=$(agent "$node") || old_agent=
  if ((RANDOM % 2)); then
    pod=$("${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$node" -o name)
    "${kubectl[@]}" delete -n dra-voip-system "$pod" --wait=false
  else
    # shellcheck disable=SC2016 # the node's shell expands it
    "$runtime" exec "$node" sh -c 'crictl stop --timeout 10 "$(crictl ps -q --name "^node$")"'
  fi
}
heal_agent_restart() { try 180 "new dra-voip-node on $restarted" agent_replaced "$restarted" "$old_agent"; }

# fenced_above N: a leader of a term above N came, and Kamailio is open to it.
fenced_above() {
  "${kubectl[@]}" get controlterm kamailio-0 -o json |
    jq -e --argjson n "$1" '.spec.term > $n and .status.fenceAck.term == .spec.term and .status.admission == "Open"'
}
fault_controller_restart() {
  term=$("${kubectl[@]}" get controlterm kamailio-0 -o jsonpath='{.spec.term}')
  "${kubectl[@]}" delete pod -n dra-voip-system -l app.kubernetes.io/name=voip-controller --wait=false
}
heal_controller_restart() {
  try 180 "fence to the new leader's term" fenced_above "$term"
  try 60 "Ready voip-controller" "${kubectl[@]}" rollout status -n dra-voip-system deployment/voip-controller --timeout=1s
}

fault_block_add() {
  local node
  any_worker
  grown=$node
  add_block "$grown"
}
heal_block_add() {
  local n=$RANDOM # drawn in any case, as the scheduler decides how many relays there are
  start "$grown"
  if ((${#live[@]} > 3)); then end drain "$n"; fi
  gone
}

fault_api_pause() {
  local seconds=$((10 + RANDOM % 21))
  # shellcheck disable=SC2016 # the node's shell expands them
  "$runtime" exec "$name-control-plane" sh -c 'p=$(pgrep -x kube-apiserver) && kill -STOP $p && sleep "$1"; kill -CONT $p' pause "$seconds" &
  pause=$!
}
# led_since TIME: the scheduler, kube-controller-manager and voip-controller,
# which restart when they lose their Leases, hold them after TIME.
led_since() {
  "${kubectl[@]}" get leases -A -o json |
    jq -e --arg t "$1" '[.items[] | select(.metadata.name | IN("kube-scheduler", "kube-controller-manager", "voip-controller"))] |
      length == 3 and all(.spec.renewTime > $t)'
}
heal_api_pause() {
  local resumed
  wait "$pause" || stuck "the pause of the API server failed"
  resumed=$(now)
  try 120 "ready API server" "${kubectl[@]}" get --raw /readyz
  try 180 "leaders after the pause" led_since "$resumed"
  try 60 "Ready voip-controller" "${kubectl[@]}" rollout status -n dra-voip-system deployment/voip-controller --timeout=1s
  try 60 "fence to the leader's term" fenced
}

# fault_ua_lost has a callee end in its call without a BYE, after the calls
# that may use its address.
fault_ua_lost() {
  placed
  place $((RANDOM % 3)) 10 true -lose-callee
  lost=$(printf %03d "$calls")
  placed
}
# carrier CALL prints which of live's relays has CALL in its log.
carrier() {
  local i id uid
  id=$(sed -n '/^Call-ID: /{s///;s/\r$//;p;q}' "$out/calls/$1"/*/out/pjsua.log)
  [[ -n $id ]] || return 1
  for i in "${!live[@]}"; do
    read -r _ _ uid _ <<<"${live[i]}"
    if grep -qF "$id" "$out/relays/$uid.log"; then echo "$i" && return; fi
  done
  return 1
}
# heal_ua_lost replaces the relay that carried the call and its block, which
# gets no evidence that the callee stopped.
heal_ua_lost() {
  local i node block
  i=$(carrier "$lost") || { stuck "no relay has call $lost in its log"; return 0; }
  read -r _ _ _ node block <<<"${live[i]}"
  add_block "$node"
  start "$node"
  end drain "$i"
  gone
  retire "$node" "$block"
}

# place PAIR SECONDS SETTLED [-lose-callee] has pair PAIR of the UAs call in
# the background.
pairs=(path new third) hosts=("221 222" "223 224" "225 226") uas=("ua-a ua-b" "ua-c ua-d" "ua-e ua-f")
place() {
  local d caller callee host1 host2
  calls=$((calls + 1))
  d=$out/calls/$(printf %03d "$calls")
  mkdir -p "$d"
  echo "$calls" >"$out/placed.txt"
  read -r caller callee <<<"${uas[$1]}"
  read -r host1 host2 <<<"${hosts[$1]}"
  fresh_neighbors "call-$calls" "$host1" "$host2"
  (
    # A run that stops early ends the call, which then removes its UAs.
    trap 'kill "$path"; wait "$path"; exit 143' TERM
    "$bin/g2-path" call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -uas 6 -call "${pairs[$1]}" -duration "$2s" \
      "${@:4}" -out "$d" >"$out/summary/call-$calls.log" 2>&1 &
    path=$! rc=0
    wait "$path" || rc=$?
    jq -n --arg r "$caller" --arg e "$callee" --argjson s "$2" --argjson t "$3" --arg f "$fault" --argjson x "$rc" --argjson l "$(($# > 3))" \
      '{caller: $r, callee: $e, seconds: $s, settled: $t, lost: ($l == 1), fault: $f, exit: $x}' >"$d/call.json"
  ) &
  placing+=("$!")
}
place_some() {
  local i n=$((1 + RANDOM % 3))
  for ((i = 0; i < n; i++)); do place "$i" $((15 + RANDOM % 26)) false; done
}
placed() {
  ((${#placing[@]})) || return 0 # wait alone waits for the watchers too
  wait "${placing[@]}" || true
  placing=()
}

# ask BLOCK UID EPOCH prints the answer of BLOCK's gate to a query under
# UID and EPOCH, from Kamailio's node.
ask() {
  local at
  at=$("${kubectl[@]}" get endpointownerships -o json | jq -r --arg b "$1" '.items[].spec.blocks[] | select(.name == $b) | "\(.gateIngress.bindIP):\(.gateIngress.port)"')
  "$runtime" exec "$name-control-plane" ngquery -ng "$at" -call-id "soak-$round-$RANDOM" -key from-tag=soak -key dra-proto=2 \
    -key "dra-claim-uid=$2" -key "dra-relay-epoch=$3" -key "dra-request-id=soak-$round-$RANDOM" || true
}

# ask_stale asks each live relay on a used block under the epoch before it.
# A query under the relay's own epoch would end the relay, as its gate never
# saw the call.
ask_stale() {
  local r block old_uid old_epoch
  for r in "${live[@]}"; do
    read -r _ _ _ _ block <<<"$r"
    [[ -n ${prior[$block]:-} ]] || continue
    read -r old_uid old_epoch <<<"${prior[$block]}"
    jq -nc --arg b "$block" --arg c "$old_uid" --arg e "$old_epoch" --arg s "$(ask "$block" "$old_uid" "$old_epoch")" \
      '{block: $b, claimUID: $c, epoch: $e, stale: $s}' >>"$out/stale.jsonl"
  done
}

one_round() {
  local begun struck when=between
  fault=$1
  round=$((round + 1))
  if ((RANDOM % 2)); then when=during; fi
  step "round $round: $fault $when calls"
  begun=$(now)
  if [[ $when == during ]]; then
    place_some
    sleep $((3 + RANDOM % 10))
  fi
  "fault_${fault//-/_}"
  struck=$(now)
  if [[ $when == between ]]; then place_some; fi
  placed
  "heal_${fault//-/_}"
  ((${#live[@]} > 1)) || start ""
  place $((RANDOM % 3)) 10 true
  placed
  ask_stale
  jq -nc --argjson r "$round" --arg f "$fault" --arg w "$when" --arg s "$begun" --arg t "$struck" --arg e "$(now)" \
    '{round: $r, fault: $f, when: $w, start: $s, struck: $t, end: $e}' >>"$out/rounds.jsonl"
}

# stream NAME NS APP FIELD FLAG... follows the log of APP's newest Pod in NS
# that FIELD selects, in OUT_DIR/NAME.1.log and, once it ends, NAME.2.log and
# on: a deleted Pod's log is gone, and so is one from two restarts ago.
stream() {
  local file=$1 ns=$2 app=$3 field=$4 pod logs='' k=0
  shift 4
  trap '[[ -z $logs ]] || kill "$logs"; exit' TERM
  while :; do
    pod=$("${kubectl[@]}" get pods -n "$ns" -l "app.kubernetes.io/name=$app" --field-selector "$field" \
      --sort-by=.metadata.creationTimestamp -o name 2>/dev/null | tail -n 1) || true
    k=$((k + 1))
    if [[ -n $pod ]]; then
      "${kubectl[@]}" logs -f -n "$ns" "$pod" "$@" >"$out/$file.$k.log" 2>/dev/null &
      logs=$!
      wait "$logs" || true
      logs=
    fi
    sleep 1
  done
}

# disk_load writes the I/O pressure of the host and the figures of its disks
# each second, each line after the time.
disk_load() {
  local f l
  while :; do
    for f in /proc/pressure/io /proc/diskstats; do
      [[ -r $f ]] || continue
      while read -r l; do [[ $l == *" loop"* ]] || echo "$EPOCHREALTIME $l"; done <"$f"
    done
    sleep 1
  done
}

# log_slow_sql has PostgreSQL log each statement of 100 ms or more; its log
# is in OUT_DIR/summary.
log_slow_sql() {
  "${kubectl[@]}" exec -n kamailio deploy/kamailio -c postgres -- psql -h /run/postgresql -U kamailio -d kamailio -v ON_ERROR_STOP=1 \
    -c "ALTER SYSTEM SET log_min_duration_statement = '100ms'" -c 'SELECT pg_reload_conf()' >/dev/null
}

no_pods() { [[ -z $("${kubectl[@]}" get pods -n "$1" -o name) ]]; }

# leftovers keeps in OUT_DIR/end what is there after the last relay.
leftovers() {
  local n
  mkdir -p "$out/end"
  "${kubectl[@]}" get resourceclaims -A -o json >"$out/end/claims.json"
  "${kubectl[@]}" get pods -A -o json | jq '.items |= map(select(.metadata.namespace | startswith("voip-ns")))' >"$out/end/pods.json"
  "${kubectl[@]}" get endpointownerships -o json >"$out/end/endpointownerships.json"
  for n in "$worker" "$worker2"; do
    "$runtime" exec "$n" ps -eo pid=,comm=,args= | awk '$2 ~ /^(voip-relay|rtpengine)/' >"$out/end/processes-$n.txt"
    "$runtime" exec "$n" ss -H -a -n -u -t >"$out/end/sockets-$n.txt"
    # shellcheck disable=SC2016 # the node's shell expands it
    "$runtime" exec "$n" sh -c 'for f in /var/run/cdi/dra.voip-claim-* /var/lib/dra-voip/claims/*; do [ ! -e "$f" ] || echo "$f"; done' >"$out/end/files-$n.txt"
  done
}

g2_up 6
(cd "$root" && CGO_ENABLED=0 go build -o "$bin/ngquery" ./test/media/cmd/ngquery && go build -o "$bin/g2-path" ./test/e2e/g2/cmd/path &&
  go build -o "$bin/m04" ./test/e2e/g2/m04/cmd/m04 && go build -o "$bin/soak" ./test/e2e/g2/soak/cmd/soak &&
  go build -o "$bin/dra-voip-plan" ./cmd/dra-voip-plan)
"$runtime" cp "$bin/ngquery" "$name-control-plane:/usr/local/bin/ngquery"
mkdir -p "$out"/{calls,relays,node-logs,kamailio-logs,additions}
: >"$out/stuck.txt"
"${kubectl[@]}" get relayepochs --watch --output-watch-events -o json >"$out/epochs-watch.json" &
watcher=("$!")
"${kubectl[@]}" get resourceclaims -A --watch --output-watch-events -o json >"$out/claims-watch.json" &
watcher+=("$!")
for w in "$worker" "$worker2"; do
  stream "node-logs/$w" dra-voip-system dra-voip-node "spec.nodeName=$w" --all-containers &
  watcher+=("$!")
done
log_slow_sql
disk_load >"$out/disks.txt" &
watcher+=("$!")
stream kamailio-logs/kamailio kamailio kamailio status.phase=Running -c kamailio --timestamps &
watcher+=("$!")
for r in "${relays[@]}"; do
  read -r n p <<<"$r"
  take "$n" "$p"
done
relays=()

RANDOM=$DEMO_SEED
faults=(pod-delete pod-evict node-drain kamailio-restart agent-restart controller-restart block-add api-pause ua-lost)
end=$((SECONDS + soak))
while ((SECONDS < end)); do
  for ((i = ${#faults[@]} - 1; i > 0; i--)); do
    j=$((RANDOM % (i + 1))) f=${faults[i]}
    faults[i]=${faults[j]} faults[j]=$f
  done
  for f in "${faults[@]}"; do
    ((SECONDS < end)) || break
    one_round "$f"
  done
done

fault=end
step "the end of every relay"
while ((${#live[@]})); do end drain 0; done
gone
for n in "$ns" "$ns2"; do
  "${kubectl[@]}" delete relays -n "$n" --all
  try 120 "end of the Pods in $n" no_pods "$n"
done
leftovers
if watch_current "$out/epochs-watch.json" "${kubectl[@]}" get relayepochs -o json &&
  watch_current "$out/claims-watch.json" "${kubectl[@]}" get resourceclaims -A -o json; then touch "$out/watches-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
evidence
for n in "$worker" "$worker2"; do cp "$out/summary/node-$n.log" "$out/node-logs/$n.last.log"; done

step "the verdict"
"$bin/soak" judge "$out" | tee "$out/verdict.txt"
step "done"
