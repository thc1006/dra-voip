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

# Usage: GATEFAULT_VARIANT=planned|sigterm [GATEFAULT_ARM=0] test/e2e/g2/m05.sh OUT_DIR
#
# Case M05 of docs/cases/g2.md on the kind cluster of the path case, with
# gatefault.sh's R: relay-3 on the first worker, running the faults
# image, is the only candidate until relay-2 joins on the second worker.
# Each call is a pair of sipcase's scripted UAs, running the call's
# scripts in test/media/sipua/testdata. OUT_DIR/trigger.log gets the
# line "trigger N" when the driver saw the trigger of step N of the
# schedule and "action N" when it acted, each after the time in ns.
# m05lab.sh runs the same steps on the lab.

set -o errexit -o nounset -o pipefail

[[ ${GATEFAULT_VARIANT:-} == @(planned|sigterm) ]] || {
  echo "usage: GATEFAULT_VARIANT=planned|sigterm [GATEFAULT_ARM=0] m05.sh OUT_DIR" >&2
  exit 2
}
# shellcheck source=test/e2e/g2/gatefault.sh
source "$(dirname "${BASH_SOURCE[0]}")/gatefault${STAGE:+-lab}.sh"
# Ten UAs: those of c3 and c4 are up beside those of c1, c2 and c5.
case_id=M05 judged=M05 g2_relays=1 drv_uas=10

# mark WHAT N writes the line "WHAT N" to OUT_DIR/trigger.log.
mark() { echo "$(date +%s%N) $1 $2" >>"$out/trigger.log"; }

# place CALL TRY CALLER CALLEE places try TRY of CALL from UA CALLER to
# UA CALLEE with sipcase in the background, in OUT_DIR/CALL-TRY, until the
# exit stops it. The invite step gets a Call-ID of its own that starts
# "m05CALL-", for c3 and c4 one that
# r_first chose.
place() {
  local d=$out/$1-$2 id side scripts=()
  mkdir -p "$d/scripts"
  id=m05$1-$2-$(date +%s%N)
  [[ $1 != c[34] ]] || id=$(r_first "m05$1-$2-")
  for side in a b; do
    scripts+=("-$side" "")
    [[ -e $root/test/media/sipua/testdata/m05-$1-ua-$side.json ]] || continue
    jq --arg id "$id" 'map(if .action == "invite" then .callid = $id else . end)' \
      "$root/test/media/sipua/testdata/m05-$1-ua-$side.json" >"$d/scripts/ua-$side.json"
    scripts[-1]=$d/scripts/ua-$side.json
  done
  uas_call "$1-$2" "${scripts[@]}" -a-ua "$3" -b-ua "$4" -limit 10m
  placed[$1-$2]=$!
}
declare -A placed=()

# uas_call DIR ARG... starts sipcase in the background for the call in
# OUT_DIR/DIR.
uas_call() {
  bg "$out/bin/sipcase" kind -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -sipua "$out/bin/sipua" -out "$out/$1" \
    "${@:2}" >"$out/$1.log" 2>&1
}

# starts_at ID N prints which of N candidate sets, in the order of their
# IDs, Kamailio tries first for Call-ID ID: SELECT_SET of g2.cfg goes by
# core_hash.
starts_at() {
  local i j c v h=0
  for ((i = 0; i < ${#1}; i += 4)); do
    v=0
    for ((j = i; j < i + 4 && j < ${#1}; j++)); do
      printf -v c %d "'${1:j:1}"
      v=$((v << 8 | c))
    done
    h=$((h + (v ^ v >> 3) & 0xffffffff))
  done
  echo "$(((h + (h >> 11) + (h >> 13) + (h >> 23)) % 1024 % $2))"
}

# r_first PREFIX prints a Call-ID that starts with PREFIX and that
# Kamailio, with its candidates as they are now, offers to R first.
r_first() {
  local at n id=$1
  read -r at n < <(kc get setauthorities -o json | jq -r --arg r "$uid" \
    '[.items[].spec | select(.candidate)] | sort_by(.setID) | "\(map(.claimUID) | index($r)) \(length)"')
  [[ $at == [0-9]* ]] || fail "R is not a candidate"
  until [[ $id != "$1" && $(starts_at "$id" "$n") == "$at" ]]; do id=$1$(date +%s%N); done
  echo "$id"
}

# fire DIR NAME creates the trigger file m05-NAME that the scripts placed
# in OUT_DIR/DIR wait for. The directory is sipcase's, which refuses one
# that is there before it.
fire() {
  local i
  for i in {1..100}; do
    [[ ! -d $out/$1/triggers ]] || break
    sleep 0.1
  done
  touch "$out/$1/triggers/m05-$2" || fail "sipcase made no triggers directory in $1 within 10 s"
}

# got DIR UA RESPONSE: UA of DIR got RESPONSE, such as "180", to its
# INVITE.
got() { grep -q "recv SIP/2.0 $3 .*INVITE)" "$out/$1/$2/out/sip.log"; }

# steps_file DIR UA prints the path of the steps that UA of DIR did so far.
# sipua makes the file once it is up.
steps_file() { echo "$out/$1/$2/out/steps.jsonl"; }

# call_id DIR prints the Call-ID of the invite step placed in DIR.
call_id() { jq -r '.[0].callid' "$out/$1/scripts/ua-a.json"; }

# r2_bound is how long relay-2 may take to become a candidate while c2
# rings: the judge voids a run whose c2 got its answer 100 s or more after
# its INVITE.
r2_bound=60

# calls_up runs steps 1 to 4: c1 placed on R, the only candidate; on its
# media c2's INVITE and c5's call; on c2's 180 and c5's 200 relay-2
# added; once it is a candidate and the callers of c3 and c4 are up, c5's
# BYE.
calls_up() {
  local t
  mark trigger 1
  place c1 1 ua-a ua-b
  place c2 1 ua-c ua-d
  place c5 1 ua-e ua-f
  mark action 1
  await 60 "$r_pod's media of c1" carried "$ns" "$r_pod"
  mark trigger 2
  fire c2-1 c2-invite
  fire c5-1 c5-invite
  mark action 2
  await 30 "c2's 180 and c5's 200" eval 'got c2-1 ua-c 180 && got c5-1 ua-e 200'
  mark trigger 3
  t=$SECONDS
  mark action 3
  r2_add
  relays+=("$ns2 relay-2")
  ((SECONDS - t <= r2_bound)) || fail "relay-2 became a candidate after $((SECONDS - t)) s, over $r2_bound s"
  place c3 1 ua-g ua-h
  place c4 1 ua-i ua-j
  await 30 "c3's caller" test -e "$(steps_file c3-1 ua-g)"
  await 30 "c4's caller" test -e "$(steps_file c4-1 ua-i)"
  mark trigger 4
  fire c5-1 c5-bye
  mark action 4
}

# on_r ID: an offer of Call-ID ID reached R's gate.
on_r() { grep -F "$1" "$out/gate-live.txt" | grep -q '7:command5:offer'; }

# round_at prints when, in ns, dra-voip-node on R's node ran the round that
# moved relay-1's block to Draining. No block there was in Cleaning or Cooling
# yet, so that was one of its rounds every 5 s.
round_at() {
  node_log "$worker" --all-containers | sed -n 's/^dravoip-event //p' |
    jq -se 'map(select(.kind == "block-state" and .data.to == "Draining") | .realtime) | last' ||
    fail "dra-voip-node on $worker logged no block that went to Draining"
}

# fire_lag is how long, in ns, c4's trigger file takes to reach its UA.
fire_lag=0

# to_round ROUND sleeps until 0.8 s after a round, or not at all up to 0.5 s
# later. c3's INVITE goes out 0.2 s after that. The hold of c3's offer sets
# off R's drain, which took 2 to 3.3 s to reach the API in two runs, and
# reaches R in the next round. Kamailio gives up on the offer after 5 s, and
# from c3's INVITE that round comes after 4.
to_round() {
  local w=$((($1 + 800000000 - $(date +%s%N)) % 5000000000))
  ((w >= 0)) || w=$((w + 5000000000))
  ((w >= 4500000000)) || sleep "$((w / 1000000000)).$(printf %09d $((w % 1000000000)))"
}

# fire_c4_c3 sends c4's INVITE and 0.2 s later c3's. The gate then reads
# nothing more until c3 is released, so Kamailio's delete of c4, which
# comes after the gate's deadline of 0.5 s, waits until then.
fire_c4_c3() {
  fire c4-1 c4-invite
  sleep 0.2
  fire c3-1 c3-invite
}

# c3_lands runs step 5: once RTPengine in R answered c5's delete, the
# INVITEs of c4 and c3 go out, for a planned drain after to_round. If c3's
# offer does not reach R, late says so.
c3_lands() {
  local id round=''
  [[ $GATEFAULT_VARIANT == sigterm ]] || round=$(round_at)
  await 30 "RTPengine's reply to c5's delete" grep -qF "[$(call_id c5-1)]: [control] Replying to 'delete'" "$out/relay-R.log"
  mark trigger 5
  id=$(call_id c3-1)
  [[ -z $round ]] || to_round "$((round - fire_lag))"
  fire_c4_c3
  mark action 5
  for _ in {1..50}; do
    if on_r "$id"; then
      echo "$id" >"$out/c3-call-id"
      return
    fi
    sleep 0.2
  done
  late="c3 did not land on R"
}

# r_drains runs steps 6 and 7: on the hit of c3's offer, or in a control
# run on RTPengine's reply to it, R is drained as GATEFAULT_VARIANT says;
# then the driver waits for admission closed in R's log, td, which also
# makes the hold helper release c3.
r_drains() {
  if [[ -s $out/faults.json ]]; then
    await 30 "the hit of c3's offer" r_sh "grep -qx '$(jq -r '.[0].point' "$out/faults.json") pause' \$d/fault-hits.log"
  else
    x=$(<"$out/c3-call-id")
    await 30 "RTPengine's reply to c3" answered
  fi
  mark trigger 6
  m10_drain
  mark action 6
  await 60 "admission closed in R's log" grep -q 'msg="admission closed"' "$out/relay-R.log"
  mark trigger 7
  td=$SECONDS
  mark action 7
}

# after_td S sleeps until S seconds after td.
after_td() {
  local w=$((td + $1 - SECONDS))
  ((w <= 0)) || sleep "$w"
}

# calls_after runs the calls after td: n1 at 3 s, on the UAs of c5, once
# c3 and c4 are stopped; c2 answered at 5 s and ended at 15 s; c1 held at 5 s, resumed at
# 10 s and ended at 40 s. It stops n1 once c1 and c2 have ended.
calls_after() {
  after_td 3
  stop "${placed[c3-1]}" "${placed[c4-1]}"
  wait "${placed[c3-1]}" "${placed[c4-1]}" "${placed[c5-1]}" || true
  place n1 1 ua-e ua-f
  fire n1-1 n1-invite
  after_td 5
  fire c2-1 c2-answer
  fire c1-1 c1-hold
  after_td 10
  fire c1-1 c1-resume
  after_td 15
  fire c2-1 c2-bye
  after_td 40
  fire c1-1 c1-bye
  wait "${placed[c1-1]}" "${placed[c2-1]}" || true
  stop "${placed[n1-1]}"
  wait "${placed[n1-1]}" || true
}

# r_ends waits for R's epoch to end and its block to be free, step 8. late
# has the first of them that did not come: the judge must still see that
# run. The block is Available 30 s after the end, so an R that ends late
# gets the second wait too.
r_ends() {
  mark trigger 8
  try_await 300 relay_ended "$uid" || late="no Ended RelayEpoch of $r_pod within 300 s"
  try_await 120 freed "$worker" "$(<"$out/r-block")" || late=${late:-"no Available block of $r_pod again within 120 s"}
  mark action 8
}

# steps_5_on runs the schedule from step 5. Without c3 on R it ends there,
# and the judge voids the run, whose trigger log lacks steps.
steps_5_on() {
  step "M05 steps 5 to 7: c3 on R, R's drain and td"
  c3_lands
  [[ -z $late ]] || return 0
  r_drains
  step "M05: the calls after td and the end of R's epoch"
  calls_after
  r_ends
}

# verdict judges the run. verdict.txt starts with late, from steps_5_on or
# m05_files, which fails the run also when the judge passes it. The oracle
# is the approved one with the batch of G0a's UAs on podman, as here.
verdict() {
  # A control run must be INVALID.
  {
    [[ -z $late ]] || echo "the driver failed: $late"
    (cd "$root" && go run ./test/e2e/g2/m05/cmd/m05 \
      -oracle d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae -env g0a-podman "$out")
  } | tee "$out/verdict.txt" || ((arm == 0))
  [[ -z $late ]] || fail "$late"
}

# bridge starts bridge.pcap: the UDP of the control plane's node but
# DNS, which has the calls' SIP and Kamailio's NG to each gate, and
# rtp.pcap: the UAs' media on R's node, by their RTP port. capture enters
# the network namespace of $worker, R's node.
bridge() {
  worker=$name-control-plane capture bridge.pcap any -w - udp and not port 53
  capture rtp.pcap any -w - udp port 4000
}

# gates writes gates.json, R's and relay-2's gates by relay, from their
# SetAuthorities' members.
gates() {
  kc get setauthorities -o json | jq --arg r "$uid" --arg r2 "$(claim "$ns2" relay-2 | jq -r .metadata.uid)" '[.items[].spec |
    select(.claimUID == $r or .claimUID == $r2) | {key: (if .claimUID == $r then "R" else "R2" end), value: (.member | sub("^udp:"; ""))}] |
    from_entries' >"$out/gates.json"
}

# m05_files keeps, after r_left, the other files the M05 judge reads. R
# seals its journal before it logs drained, so the journal is read again
# once its log is no longer followed.
m05_files() {
  capture_stop bridge.pcap
  capture_stop rtp.pcap
  end_watches
  stop "$log_pid"
  wait "$log_pid" || true
  # shellcheck disable=SC2016 # expanded on R's node
  if r_sh 'cat $d/ng.journal' >"$out/ng.journal.new"; then
    mv "$out/ng.journal.new" "$out/ng.journal"
  else
    late+="${late:+; }ng.journal is an earlier copy, its last read failed"
  fi
  relay_epoch "$uid" >"$out/relayepoch.json"
  cp "$out/c1-1/topology.json" "$out/topology.json"
  cp "$out/quarantines.json" "$out/blockquarantines.json"
  sed -n 's/^dravoip-event //p' "$out/node.log" >"$out/node-events.jsonl"
  kamailio_log
}

# kamailio_run prints which run of the Kamailio container is up: its Pod's
# UID and its restart count.
kamailio_run() {
  kc get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json |
    jq -er '.items[] | "\(.metadata.uid) \(.status.containerStatuses[] | select(.name == "kamailio") | .restartCount)"'
}

# kamailio_log keeps Kamailio's log. kamailio.log.whole has the time the read
# began, and is there only when kubectl read the log to its end and the
# container is the one, $kamailio_was, that ran before the calls. If not,
# late says so.
kamailio_log() {
  local began
  rm -f "$out/kamailio.log.whole"
  began=$(date -u +%FT%T.%NZ)
  if kc logs -n kamailio deploy/kamailio -c kamailio >"$out/kamailio.log" && [[ $(kamailio_run) == "$kamailio_was" ]]; then
    echo "$began" >"$out/kamailio.log.whole"
  else
    late+="${late:+; }kamailio.log is not whole, or Kamailio restarted"
  fi
}

# m05_run runs the schedule on R, once it is up, and keeps what R left.
m05_run() {
  r_files
  bridge
  watch_to relayepochs-watch.json relayepochs
  [[ $arm == 0 ]] || r_arm
  kamailio_was=$(kamailio_run)
  step "M05 steps 1 to 4: c1, c2 and c5 on R, then relay-2"
  calls_up
  gates
  if [[ -s $out/faults.json ]]; then
    start_helper "" drain "$(r_log)"
  else
    : >"$out/hold.log"
  fi
  late=
  steps_5_on
  r_left
}

# A test that sources this file gets the functions and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

(cd "$root" && CGO_ENABLED=0 go build -trimpath -o "$out/bin/" ./test/e2e/g2/sipcase ./test/media/cmd/sipua)
drv_up
mkdir -p "$out/image"
kind_r
m05_run
m05_files
verdict
step "done"
