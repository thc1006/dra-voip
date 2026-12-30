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

# The steps that the drivers of the cases M06, M08, M09, M13, M14, M19 and
# NG13 to NG15 share. A driver sources this file first, which sets kase and the
# UAs' scripts, script_a and script_b, for SIPCASE_VARIANT. The driver then
# sets out and root; relays, with the relay's namespace and name; bin, where
# sipcase is; steps, ua-a's steps.jsonl; and ng, a capture of Kamailio's NG
# to the gate. It has the functions kc, which is kubectl, claim, relay_epoch,
# node_cat NODE FILE, node_sh NODE COMMAND, and for M06, M08 and M14 beside DIR
# ARG..., which places a call from ua-c to ua-d in OUT/DIR in the
# background, with ARGs for sipcase, and keeps the PID in beside_pid, and
# beside_end DIR, which waits for its end and notes a failure. M14 also wants
# gatefault in bin, and beside_steps, where in OUT/DIR ua-c's steps.jsonl is
# while the call goes on.

# shellcheck disable=SC2034,SC2154 # the driver sets and reads them

# limit is how long ua-a and ua-b may run, main the check that shows that the
# run was judged. held is the case whose faults the gate of the relay, its
# test build, is armed with.
script_b='' uas=2 limit=3m main=sip held=''
# The seconds after t0 of the triggers and queries, with the BYE's in bye,
# and what the variant needs of the chart. A query names the codec with the
# most packets in the call so far, so M09's have to come when that is the last
# one. M08 and M14 use neither plan nor bye.
plan=(10:reinvite-1 20:reinvite-2 25:query) chartargs=() bye=30
case ${SIPCASE_VARIANT:-} in
m09-change)
  kase=m09-change script_a=m09-change-ua-a.json
  plan=(5:reinvite-1 13:query 15:reinvite-2 27:query) chartargs=(--set kamailio.codecChange=true)
  ;;
m09-refused)
  kase=m09-refused script_a=m09-refused-ua-a.json script_b=m09-refused-ua-b.json
  plan=(5:reinvite-1 13:query 14:refuse 16:reinvite-2 18:query 20:reinvite-3 22:query 25:reinvite-4 28:query) chartargs=(--set kamailio.codecChange=true)
  ;;
m09-restart)
  kase=m09-restart script_a=m09-restart-ua-a.json script_b=m09-restart-ua-b.json
  # The restart may take about a minute.
  plan=(5:reinvite-1 13:query 14:refuse 15:restart 82:reinvite-2 85:query) chartargs=(--set kamailio.codecChange=true) bye=90
  ;;
m13-refuse | m13-slow-refusal) kase=m13 script_a=m13-ua-a.json script_b=${SIPCASE_VARIANT}-ua-b.json ;;
m19-refuse | ng15-untracked | ng15-node | ng15-controller | ng15-pod | ng15-kamailio | ng15-resend | ng15-late | ng15-race)
  kase=${SIPCASE_VARIANT%%-*} script_a=m13-ua-a.json script_b=m13-refuse-ua-b.json
  plan=(8:sockets-before 10:reinvite-1 15:sockets-after-1 20:reinvite-2 25:query 26:sockets-after-2)
  case $SIPCASE_VARIANT in
  ng15-node | ng15-controller | ng15-pod | ng15-kamailio) plan=("2:restart-${SIPCASE_VARIANT#ng15-}" "${plan[@]}") ;;
  ng15-resend) plan+=(27:resend) ;;
  ng15-late) script_a=ng15-late-ua-a.json held=NG15/late ;;
  ng15-race) script_a=ng15-late-ua-a.json script_b=ng15-race-ua-b.json held=NG15/race ;;
  esac
  ;;
m19-mixed)
  kase=m19 script_a=m13-ua-a.json script_b=m13-refuse-ua-b.json uas=4
  plan=(1:landed 5:held-reinvite 8:sockets-before 10:reinvite-1 11:image-back 15:sockets-after-1 20:reinvite-2 25:query 26:sockets-after-2)
  ;;
ng13-refused) kase=ng13 script_a=ng13-refused-ua-a.json plan=(10:reinvite-1 20:reinvite-2) ;;
ng14-cancel) kase=ng14 script_a=ng14-cancel-ua-a.json script_b=ng14-cancel-ua-b.json ;;
m06-long) kase=m06-long script_a=m06-long-ua-a.json main=media limit=65m plan=() bye=3700 ;;
m06-hold)
  kase=m06-hold script_a=m06-hold-ua-a.json main=resume uas=4 limit=15m
  # The held call's entry has expired by 301 s after the reply to its offer.
  plan=(10:hold 305:second 340:resume) chartargs=(--set kamailio.hashTableTout=300) bye=600
  ;;
m09) kase=m09 script_a=m09-ua-a.json main=direction plan=(10:hold 20:resume 30:reinvite-1 40:reinvite-2) bye=50 ;;
m08) kase=m08 script_a=bystander-ua-a.json uas=4 limit=6m ;;
m14-retransmit) kase=m14 script_d=m14-answer-ua-b.json held=M14 ;;
m14-cancel-in-offer) kase=m14 script_d=m08-ring-ua-b.json held=M14 ;;
m14-crossing-cancel-first) kase=m14 script_d=m14-cross-ua-b.json ;;
m14-crossing-200-first) kase=m14 script_d=m14-answer-ua-b.json ;;
m14-reinvite-cancel) kase=m14 script_d=m14-reinvite-cancel-ua-b.json ;;
ng15-past-drain)
  # The gate ends on the rollback, so no relay is left to query.
  kase=ng15 script_a=ng15-past-drain-ua-a.json script_b=ng15-killed-ua-b.json held=NG15/past-drain
  plan=(10:reinvite-1)
  ;;
ng15-rtpengine | ng15-gate)
  # The kill comes while ua-b holds its refusal. No relay is left to query.
  kase=ng15 script_a=ng15-killed-ua-a.json script_b=ng15-killed-ua-b.json
  plan=(8:procs 10:reinvite-1 "11:kill-${SIPCASE_VARIANT#ng15-}")
  ;;
ng15-kamailio-lost)
  # Kamailio restarts while ua-b holds its refusal.
  kase=ng15 script_a=ng15-killed-ua-a.json script_b=ng15-killed-ua-b.json
  plan=(10:reinvite-1 11:restart-kamailio)
  ;;
*)
  echo "${0##*/}: SIPCASE_VARIANT is m09-change, m09-refused, m09-restart, m13-refuse, m13-slow-refusal, m19-refuse, m19-mixed, ng13-refused, ng14-cancel, ng15-untracked, ng15-node, ng15-controller, ng15-pod, ng15-kamailio, ng15-resend, ng15-late, ng15-race, ng15-past-drain, ng15-rtpengine, ng15-gate, ng15-kamailio-lost, m06-long, m06-hold, m08, m09 or m14- and a variant of M14" >&2
  exit 2
  ;;
esac
[[ $kase != m14 ]] || script_a=bystander-ua-a.json uas=4 limit=6m

# rolls: the case is about rollbacks, on an install with rollback.
rolls() { [[ $kase == m19 || $kase == ng15 ]]; }

# called [FILE]: the call step in the steps.jsonl FILE, or ua-a's, has ended.
called() {
  jq -e -s 'any(.[]; .id == "call")' "${1:-$steps}"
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

# gate_filter prints the capture filter for the NG at the gate of relay.json's
# block, and fails without a block. Only a datagram's first fragment has its
# ports.
gate_filter() {
  jq -er '.block.gateIngress | "udp and host \(.bindIP) and (port \(.port) or ip[6:2] & 0x1fff != 0)"' "$out/relay.json"
}

# call_id FILE prints the Call-ID of the call step in the steps.jsonl FILE.
call_id() { jq -r -s 'first(.[] | select(.id == "call")) | .callID // ""' "$1"; }

# query CALL COMMAND... asks the relay about CALL with COMMAND, ngquery on
# Kamailio's node, and notes a query without an answer. sipcase query sends
# nothing unless the capture shows the call's offer to the relay.
query() {
  local gate uid epoch
  read -r gate uid epoch < <(jq -r '"\(.block.advertisedIP):\(.block.gateIngress.port) \(.claimUID) \(.epoch)"' "$out/relay.json")
  "$bin/sipcase" query -capture "$ng" -relay "$gate" -claim "$uid" -epoch "$epoch" -call "$1" -out "$out" "${@:2}" ||
    echo "the relay did not answer the query of call $1; see $out/queries" >>"$out/steps.txt"
}

# sip_scripts copies the variant's scripts to OUT/scripts and sets
# scripts to sipcase's flags for them.
sip_scripts() {
  mkdir -p "$out/scripts"
  cp "$root/test/media/sipua/testdata/$script_a" "$out/scripts/ua-a.json"
  scripts=(-a "$out/scripts/ua-a.json")
  if [[ -n $script_b ]]; then
    cp "$root/test/media/sipua/testdata/$script_b" "$out/scripts/ua-b.json"
    scripts+=(-b "$out/scripts/ua-b.json")
  fi
  if [[ $kase == m08 ]]; then cp "$root/test/media/sipua/testdata/"m08-*.json "$out/scripts/"; fi
  if [[ $kase == m14 ]]; then
    cp "$root/test/media/sipua/testdata/$SIPCASE_VARIANT-ua-a.json" "$out/scripts/ua-c.json"
    cp "$root/test/media/sipua/testdata/$script_d" "$out/scripts/ua-d.json"
  fi
}

# arm has the relay's gate hold the first offer of M14's call, or RTPengine's
# reply to the first rollback of NG15's. The hold ends by itself and comes
# once, so nothing disarms it.
arm() {
  local node uid
  read -r node uid < <(jq -r '"\(.node) \(.claimUID)"' "$out/relay.json")
  "$bin/gatefault" faults "$held" >"$out/faults.json"
  node_sh "$node" "cd /var/lib/dra-voip/journal/$uid && printf %s '$(<"$out/faults.json")' >faults.json.tmp &&
    chown --reference=. faults.json.tmp && chmod 0600 faults.json.tmp && mv faults.json.tmp faults.json"
}

# m08_calls COMMAND... places M08's four calls, one after the other, and then
# asks the relay about them and ua-a's through COMMAND. RTPengine keeps a
# deleted session for about 30 s, so the queries come 45 s after the last.
m08_calls() {
  local v dir ids=()
  for v in ringing:ring busy:busy early:ring timeout:timeout; do
    dir=calls/${v%:*}
    beside "$dir" -a "$out/scripts/m08-${v%:*}-ua-a.json" -b "$out/scripts/m08-${v#*:}-ua-b.json"
    beside_end "$dir"
    ids+=("$(call_id "$out/$dir/ua-c/out/steps.jsonl")") || true
  done
  sleep 45
  for v in "${ids[@]}" "$call"; do query "$v" "$@"; done
}

# m14_call COMMAND... places M14's call 5 s after ua-a's stood. 10 s after
# its end, for a delete that comes late, it asks the relay about ua-a's call
# through COMMAND.
m14_call() {
  local dir=calls/${SIPCASE_VARIANT#m14-} wait=3m
  # Its callee has no end of its own if the INVITE does not come.
  [[ $dir != */cancel-in-offer ]] || wait=30s
  at 5 beside "$dir" -limit "$wait" -a "$out/scripts/ua-c.json" -b "$out/scripts/ua-d.json"
  m14_triggers "$dir"
  beside_end "$dir"
  sleep 10
  query "$call" "$@"
}

# m14_triggers DIR creates the triggers of the call in OUT/DIR: of a
# re-INVITE 5 s after its call step, and of the BYE 10 s after the last of the
# two. It creates none for a call that ends with that step.
m14_triggers() {
  local s=0 t0
  until called "$out/$1/$beside_steps" >/dev/null 2>&1; do
    kill -0 "$beside_pid" 2>/dev/null || return 0
    sleep 0.2
  done
  t0=$(date +%s.%N)
  if [[ $1 == */reinvite-cancel ]]; then
    s=5
    at 5 touch "$out/$1/triggers/m14-reinvite"
  fi
  [[ $1 == */cancel-in-offer ]] || at $((s + 10)) touch "$out/$1/triggers/m14-bye"
}

# row CALL_ID prints CALL_ID's row in the rtpengine module's hash table of
# 256 rows (str_hash in rtpengine_hash.c at Kamailio 6.1.6).
row() {
  local h=5381 c i
  for ((i = 0; i < ${#1}; i++)); do
    printf -v c %d "'${1:i:1}"
    h=$(((h * 33 + c) & 0xffffffff))
  done
  echo $((h % 256))
}

# total FILE keeps the module's count of entries in FILE.
total() {
  kc exec -n kamailio deploy/kamailio -c kamailio -- kamcmd rtpengine.get_hash_total >"$1"
}

# m06_second places M06's second call, whose Call-ID is in the row of the
# held call's.
m06_second() {
  local want n=0
  want=$(row "$call")
  until [[ $(row "m06-second-$n") == "$want" ]]; do n=$((n + 1)); done
  jq -n --arg id "m06-second-$n" '[{id: "call", action: "invite", to: "sip:ua-d", callID: $id}, {id: "end", action: "bye"}]' >"$out/scripts/second.json"
  total "$out/total-before.txt" || true
  beside second -a "$out/scripts/second.json"
  beside_end second
  # Kamailio deletes the call on its relay soon after the BYE.
  for _ in {1..20}; do
    if total "$out/total-after.txt" && [[ $(<"$out/total-after.txt") == 0 ]]; then break; fi
    sleep 0.5
  done
}

# drive_call COMMAND... reads the Call-ID, creates plan's triggers after t0,
# which the driver sets, and the BYE's at bye, and queries through COMMAND or
# restarts Kamailio or, for NG15, restarts or kills a layer or sends the
# rollbacks again when plan says so. For M19 and NG15 it also counts the
# relay's sockets then, and m19mixed.sh has the events of m19-mixed. M13's
# scripts have its triggers, and M06's variants share theirs. For M06's held
# call it places the second one and, after the BYE, keeps Kamailio's Pod. For
# M08 it runs m08_calls and creates the trigger of the BYE after that, at
# 125 s or later: the judge wants ua-a's call to last two minutes. For M14 it
# does so with m14_call and at 45 s, as that judge wants 40 s.
drive_call() {
  local e t=${kase/#m06-*/m06}
  [[ $script_a != m13-* ]] || t=m13
  call=$(call_id "$steps")
  if [[ $kase == m08 ]]; then
    m08_calls "$@"
    at 125 trigger bystander-bye
    return
  fi
  if [[ $kase == m14 ]]; then
    m14_call "$@"
    at 45 trigger bystander-bye
    return
  fi
  for e in "${plan[@]}"; do
    case ${e#*:} in
    query) at "${e%%:*}" query "$call" "$@" ;;
    restart) at "${e%%:*}" restart_kamailio ;;
    second) at "${e%%:*}" m06_second ;;
    landed | held-reinvite | image-back) at "${e%%:*}" mixed_event "${e#*:}" ;;
    restart-*) at "${e%%:*}" restart_layer "${e#*:restart-}" ;;
    procs) at "${e%%:*}" relay_procs || echo "no processes of the relay" >>"$out/steps.txt" ;;
    kill-*) at "${e%%:*}" kill_relay "${e#*:kill-}" || echo "no record of the kill" >>"$out/steps.txt" ;;
    resend) at "${e%%:*}" resend_rollbacks ;;
    sockets-*) at "${e%%:*}" sockets "${e#*:sockets-}" ;;
    *) at "${e%%:*}" trigger "$t-${e#*:}" ;;
    esac
  done
  at "$bye" trigger "$t-bye"
  [[ $kase != m06-hold ]] || kc get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json >"$out/kamailio-pods.json" || true
}

# reopened OLD prints Kamailio's incarnation once that is not OLD, the
# executor opened Kamailio and it applied every set there.
reopened() {
  local new
  new=$(kc get controlterm kamailio-0 -o json |
    jq -er --arg old "$1" '.status | select(.admission == "Open" and .incarnation != $old) | .incarnation // empty') || return
  kc get setauthorities -o json | jq -e --arg i "$new" '.items | length > 0 and
    all(.status.revision >= .spec.revision and .status.readBack == "Matched" and .status.incarnation == $i)' >/dev/null || return
  echo "$new"
}

# restart_kamailio stops Kamailio's container, which its Pod starts again,
# and waits about a minute at most until Kamailio is reopened. restart.json
# gets the incarnation and the host's time before the stop, and both again
# once it is reopened. A new Kamailio counts resf and resu from 0, so those
# before are kept first.
restart_kamailio() {
  local node old new from
  keep_restores -before
  old=$(kc get controlterm kamailio-0 -o json | jq -r '.status.incarnation // ""') || true
  node=$(kc get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json | jq -r '.items[0].spec.nodeName') || true
  from=$(date -u +%FT%T.%NZ)
  jq -n --arg before "$old" --arg from "$from" '{$before, $from}' >"$out/restart.json"
  # shellcheck disable=SC2016 # the node's shell expands it
  if ! node_sh "$node" 'crictl stop --timeout 10 "$(crictl ps -q --name "^kamailio$")"'; then
    # A new incarnation is then not the driver's.
    echo "Kamailio's container was not stopped" >>"$out/steps.txt"
    return
  fi
  for _ in {1..25}; do
    if new=$(reopened "$old"); then
      jq --arg after "$new" --arg to "$(date -u +%FT%T.%NZ)" '. + {$after, $to}' "$out/restart.json" >"$out/restart.json.part"
      mv "$out/restart.json.part" "$out/restart.json"
      return
    fi
    sleep 2
  done
  echo "Kamailio was not seen open again with every set" >>"$out/steps.txt"
}

# sockets WHEN keeps the UDP sockets of the relay's node in
# OUT/sockets/WHEN.txt and notes how many have a port of its block's media.
sockets() {
  local node first last
  mkdir -p "$out/sockets"
  read -r node first last < <(jq -r '"\(.node) \(.block.mediaFirst) \(.block.mediaLast)"' "$out/relay.json")
  if node_sh "$node" "ss -H -uan" >"$out/sockets/$1.txt"; then
    awk -v w="$1" -v f="$first" -v l="$last" '{ n = $4; sub(/.*:/, "", n); if (n + 0 >= f && n + 0 <= l) c++ }
      END { printf "media sockets of the relay %s: %d\n", w, c }' "$out/sockets/$1.txt" >>"$out/steps.txt"
  else
    echo "no sockets $1" >>"$out/steps.txt"
  fi
}

# keep_relay keeps the relay's Pod and its container's log, which the
# judges of M19 and NG15 read.
keep_relay() {
  local n p
  read -r n p <<<"${relays[0]}"
  if kc get -n "$n" pod "$p" -o json >"$out/relay-pod.json.part"; then
    mv "$out/relay-pod.json.part" "$out/relay-pod.json"
  else
    echo "no Pod of $p" >>"$out/steps.txt"
  fi
  if kc logs -n "$n" "$p" -c relay >"$out/relay.log.part"; then
    mv "$out/relay.log.part" "$out/relay.log"
  else
    echo "no log of $p" >>"$out/steps.txt"
  fi
}

# deleted waits up to 10 s for Kamailio's delete of ua-a's call on its relay,
# which the judges need in the captures, and 1 s more for the reply: 0.55 s
# after the BYE in one kind run. The calls beside have their own deletes.
deleted() {
  for _ in {1..20}; do
    if [[ $(tcpdump -nn -A -r - <"$ng" 2>/dev/null | grep -ac "call-id[0-9]*:$call.*command6:delete") -gt 0 ]]; then
      sleep 1
      break
    fi
    sleep 0.5
  done
}

# sip_topology adds the relay to topology.json, named as its Pod, with
# the set of ua-a's calls.
sip_topology() {
  jq --slurpfile r "$out/relay.json" '$r[0] as {$name, block: $b} | .G2 = true | .Sets = {"ua-a": $b.kamailioSetID} |
    .Relays = [{Name: $name, IP: $b.advertisedIP, SetID: $b.kamailioSetID, NGPort: $b.gateIngress.port, MediaMin: $b.mediaFirst, MediaMax: $b.mediaLast}]' \
    "$out/topology.json" >"$out/topology.json.part"
  mv "$out/topology.json.part" "$out/topology.json"
}

# keep_kamailio WHEN keeps, for M09's codec changes, the token of Kamailio's
# incarnation before or after the call in OUT/kamailio-boot-WHEN.txt, and its
# Pod, with the restarts of its containers, in OUT/kamailio-pods-WHEN.json.
keep_kamailio() {
  local f=$out/kamailio-boot-$1.txt pods=$out/kamailio-pods-$1.json
  [[ $kase == m09-* ]] || return 0
  if kc exec -n kamailio deploy/kamailio -c kamailio -- kamcmd htable.get tok boot >"$f.part"; then
    mv "$f.part" "$f"
  else
    echo "no incarnation of Kamailio $1 the call" >>"$out/steps.txt"
  fi
  if kc get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json >"$pods.part"; then
    mv "$pods.part" "$pods"
  else
    echo "no Pod of Kamailio $1 the call" >>"$out/steps.txt"
  fi
}

# keep_restores [SUFFIX] keeps Kamailio's tables resf and resu, counts by set
# of restores and re-INVITEs whose media may be wrong (see g2.cfg), each in
# OUT/kamailio-TABLESUFFIX.txt.
keep_restores() {
  local t
  for t in resf resu; do
    if kc exec -n kamailio deploy/kamailio -c kamailio -- kamcmd htable.dump "$t" >"$out/kamailio-$t${1:-}.txt.part"; then
      mv "$out/kamailio-$t${1:-}.txt.part" "$out/kamailio-$t${1:-}.txt"
    else
      echo "no $t${1:-} of Kamailio" >>"$out/steps.txt"
    fi
  done
}

# keep_journal keeps the relay's NG journal in OUT/journals.
keep_journal() {
  local p node uid
  mkdir -p "$out/journals"
  read -r p node uid < <(jq -r '"\(.name) \(.node) \(.claimUID)"' "$out/relay.json")
  if node_cat "$node" "/var/lib/dra-voip/journal/$uid/ng.journal" >"$out/journals/$p.journal.part"; then
    mv "$out/journals/$p.journal.part" "$out/journals/$p.journal"
  else
    echo "no journal of $p" >>"$out/steps.txt"
  fi
  [[ -z $held ]] || node_cat "$node" "/var/lib/dra-voip/journal/$uid/fault-hits.log" >"$out/fault-hits.log" ||
    echo "the gate held nothing" >>"$out/steps.txt"
}
