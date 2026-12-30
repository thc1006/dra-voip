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

# The functions of X04's lab driver, x04lab.sh, which sources this file
# after workerdrv.sh.

# shellcheck disable=SC2154,SC2016 # workerdrv.sh sets out; jq's variables

# x04_watch keeps in OUT_DIR a watch of each kind of object X04 judges,
# watch-KIND.json, and lists the cluster about once a second (x04_list)
# until the driver exits.
x04_watch() {
  local kind
  watch_to watch-resourceclaims.json resourceclaims -A
  watch_to watch-pods-voip-ns1.json pods -n voip-ns1
  watch_to watch-pods-voip-ns2.json pods -n voip-ns2
  for kind in setauthorities relayepochs relaydrains blockquarantines; do
    watch_to "watch-$kind.json" "$kind"
  done
  watch_to watch-events.json events -A
  bg x04_lists
}

# keep FILE COMMAND... writes COMMAND's output to FILE, which is not made
# unless COMMAND succeeds.
keep() {
  local f=$1
  shift
  if "$@" >"$f.part"; then
    mv "$f.part" "$f"
  else
    rm -f "$f.part"
    return 1
  fi
}

# x04_list appends one list of the claims and sets to lists.jsonl, and
# after it the host's CLOCK_REALTIME in ns to heartbeat.txt, which
# x04.Stalls reads; a list that fails gives no beat.
x04_list() {
  local l
  l=$(kc get resourceclaims,setauthorities -A -o json) || return 0
  jq -c . <<<"$l" >>"$out/lists.jsonl"
  date +%s%N >>"$out/heartbeat.txt"
}

x04_lists() {
  while :; do
    x04_list
    sleep 1
  done
}

# clocks appends "IP HOST VM HOST" to clocks.txt for the VMs of the UAs,
# which time the call steps: the VM's CLOCK_REALTIME in ns between two of
# the host's.
clocks() {
  local ip before vm
  for ip in 10.78.0.21 10.78.0.22; do
    before=$(date +%s%N)
    if vm=$(on "$ip" 'date +%s%N'); then echo "$ip $before $vm $(date +%s%N)" >>"$out/clocks.txt"; fi
  done
}

# cap is the limit in seconds of each wait, X04_CAP or 120; up lists the
# calls set up and not yet ended, the last one first.
cap=${X04_CAP:-120} up=()
declare -A uids=() # g2_relay's

# seen FILTER [JQ_ARGS...]: the jq condition FILTER holds for the events
# dra-voip-node on worker-a logged so far, a list in boottime order. A
# line that is cut short does not count, and one that node_seen read again
# counts once.
seen() {
  local f=$1
  shift
  sed -n 's/^dravoip-event //p' "$out"/node-worker-a-*.log | jq -R 'fromjson?' | jq -s -e "$@" "unique | sort_by(.boottime, .seq) | $f" >/dev/null
}

# node_stream keeps the log of dra-voip-node's Pod on worker-a in
# node-worker-a-POD.log, as the log of a deleted Pod is gone.
node_stream() {
  local p
  p=$(node_pod worker-a)
  bg kc_watch logs -f -n dra-voip-system "$p" >"$out/node-worker-a-${p#pod/}.log"
}

# node_seen FILTER [JQ_ARGS...] waits until seen holds, at most cap
# seconds. After that it reads the node's log again, as node_stream's
# may have ended early, and asks once more.
node_seen() {
  local p
  ! try_await "$cap" seen "$@" || return 0
  p=$(node_pod worker-a) || fail "worker-a has no Pod of dra-voip-node"
  keep "$out/node-worker-a-${p#pod/}-again.log" kc logs -n dra-voip-system "$p" || fail "the log of $p cannot be read"
  seen "$@"
}

# relay_stream NS NAME keeps relay NAME's log in log-NAME.log, and
# connects NAME prints how often that log says the relay connected to
# dra-voip-node.
relay_stream() { bg kc_watch logs -f -n "$1" "$2" -c relay >"$out/log-$2.log"; }
connects() { grep -c 'msg="connected to dra-voip-node"' "$out/log-$1.log" || true; }

# guard CALL CLAIM EPOCH waits until x04 guard holds for CLAIM and EPOCH,
# at most cap seconds, and keeps in guard-CALL.txt its last reasons and
# then held or timeout. A guard that timed out is the judges' to weigh.
guard() {
  local r=held
  try_await "$cap" guard_holds "$@" || r=timeout
  echo "$r" >>"$out/guard-$1.txt"
}
guard_holds() { kc get setauthorities -o json | "$STAGE/bin/x04" guard "$2" "$3" >"$out/guard-$1.txt"; }

# call_pid, call_run and call_uas are the PID of sipcase lab, the run ID
# and the caller and callee of each call placed, by name; a call's
# directory is OUT_DIR/calls/NAME.
declare -A call_pid=() call_run=() call_uas=()

# call_start NAME CALLER CALLEE SCRIPT [FLAGS...] places call NAME, a, b
# or c, on the lab beside those placed before it: sipcase lab runs CALLER
# with the steps SCRIPT and CALLEE, which answers, with FLAGS added.
# call_file NAME FILE creates the file /triggers/FILE of its UAs, and
# call_done NAME STEP holds once CALLER's STEP ended with a 2xx.
call_start() {
  local d=$out/calls/$1 r beside=()
  mkdir -p "$d"
  printf '%s\n' "$4" >"$d/script.json"
  for r in "${call_run[@]}"; do beside+=(-beside "$r"); done
  call_run[$1]=$(date -u +%Y%m%dT%H%M%SZ)-000$1
  # shellcheck disable=SC2154 # hack/lab/lib.sh sets build
  "$STAGE/bin/sipcase" lab -ssh "$build/ssh" -sipua "$STAGE/bin/sipua" -out "$d" -a "$d/script.json" -a-ua "$2" -b-ua "$3" \
    -run "${call_run[$1]}" -limit 30m "${beside[@]}" "${@:5}" >"$d/sipcase.log" 2>&1 3<&- &
  call_pid[$1]=$! call_uas[$1]="$2 $3"
  at_exit "call_stop $1"
}
call_file() { : >"$out/calls/$1/triggers/$2"; }
call_done() {
  cat "$out/calls/$1"/live/*/steps.jsonl | jq -s -e --arg s "$2" 'any(.[]; .id == $s and (.result | startswith("SIP/2.0 2")))' >/dev/null
}

# call_end NAME waits until call NAME's UAs have ended, and keeps their
# files.
call_end() {
  try_await "$cap" call_over "$1" || fail "the UAs of call $1 did not end within $cap s"
  call_keep "$1"
}
call_over() { ! kill -0 "${call_pid[$1]}"; }

# call_keep NAME waits until sipcase lab has removed call NAME's UAs,
# keeps its exit status in calls/NAME/exit, and copies the UAs' files to
# ua/NAME-caller and ua/NAME-callee, with the steps last seen of a UA
# whose own steps.jsonl did not come back.
call_keep() {
  local rc=0 d=$out/calls/$1 caller callee r to
  wait "${call_pid[$1]}" || rc=$?
  unset "call_pid[$1]"
  echo "$rc" >"$d/exit"
  read -r caller callee <<<"${call_uas[$1]}"
  for r in "caller $caller" "callee $callee"; do
    to=$out/ua/$1-${r% *}
    mkdir -p "$to"
    cp -r "$d/${r#* }/out/." "$to" || log "call $1 has no files of ${r#* }"
    [[ -e $to/steps.jsonl || ! -e $d/live/${r#* }/steps.jsonl ]] || cp "$d/live/${r#* }/steps.jsonl" "$to"
  done
}

# call_stop NAME stops call NAME if it is still up, and keeps its files.
call_stop() {
  [[ -n ${call_pid[$1]:-} ]] || return 0
  kill "${call_pid[$1]}" || true
  call_keep "$1"
}

# epoch_of UID prints the epoch of claim UID; device_of NS POD the block
# of POD's claim; claimed NS POD holds once POD has a claim, pending NS POD
# while POD waits for a block.
epoch_of() { kc get relayepochs -o json | jq -er --arg c "$1" 'first(.items[] | select(.spec.claimUID == $c)) | .spec.epoch'; }
device_of() { claim "$1" "$2" | jq -er '.status.allocation.devices.results[0].device'; }
claimed() { claim "$1" "$2" | jq -e .metadata.uid >/dev/null; }
pending() {
  kc get -n "$1" pod "$2" -o json | jq -e '.spec.nodeName == null and any(.status.conditions[]?;
    .type == "PodScheduled" and .reason == "Unschedulable" and (.message | contains("cannot allocate all claims")))' >/dev/null
}

# x04_ids keeps what is known so far in claims.json, each relay's claim by
# its call, and in handover.json: block 1, the claim C waits with (new),
# call c's Call-ID, and A's claim and epoch. x04-route asks for a journal
# of each claim named, so C's is there once C has block 1.
x04_ids() {
  local known='$ARGS.named | with_entries(select(.value != ""))'
  keep "$out/claims.json" jq -n --arg a "${a_claim:-}" --arg b "${uids[relay-b]:-}" --arg c "${c_claim:-}" "$known"
  keep "$out/handover.json" jq -n --arg block "${block1:-}" --arg new "${c_claim:-${c_waits:-}}" --arg call "${c_call:-}" \
    --arg old "${a_claim:-}" --arg oldEpoch "${a_epoch:-}" "$known"
}

# x04_left keeps, when a step ended the driver before the end of row 20,
# what the run left by then: the watches, call c's Call-ID and the gate
# journals. At every exit it then reads the clocks once more.
x04_left() {
  local c
  if [[ -z ${x04_whole:-} ]]; then
    end_watches
    # A last line cut short fails jq after it gave the Call-ID.
    [[ -z ${c_claim:-} ]] || call_c || true
    [[ -z ${c_call:-} ]] || x04_ids
    for c in "${a_claim:-}" "${uids[relay-b]:-}" "${c_claim:-}"; do
      [[ -z $c || -e $out/journal-worker-a-$c.ng.journal ]] || journal "$c"
    done
  fi
  clocks
}

# call_c sets c_call to call c's Call-ID in the UAs' files.
call_c() { c_call=$(jq -er 'select(.id == "invite") | .callID | strings | select(. != "")' "$out/ua/c-caller/steps.jsonl"); }

# miss WHAT REASON ends the driver in order, with its evidence, when the
# product did not do in time what a row waits for: missed.txt keeps WHAT,
# cluster or call UA STEP, and REASON for the judges. With a node that is
# not Ready, or no answer to that, the lab may be at fault, and the driver
# fails.
miss() {
  kc wait node --all --for=condition=Ready --timeout=10s >/dev/null || fail "$2, and not every node is Ready"
  log "missed $1: $2"
  echo "$1: $2" >>"$out/missed.txt"
  exit 0
}

# Row 0: the watches, the node's log, the slices x04-topology reads and the
# EndpointOwnerships that name each gate.
row_0() {
  at_exit x04_left
  clocks
  x04_watch
  node_stream
  keep "$out/slices.json" kc get resourceslices -o json
  keep "$out/endpointownerships.json" kc get endpointownerships -o json
}

# Row 1: relay A in voip-ns1, which takes block 1.
row_1() {
  g2_relay voip-ns1 relay-a "" || fail "relay-a did not start"
  relay_stream voip-ns1 relay-a
  a_claim=${uids[relay-a]}
  a_epoch=$(epoch_of "$a_claim") || fail "relay-a has no RelayEpoch"
  block1=$(device_of voip-ns1 relay-a) || fail "relay-a has no block"
  x04_ids
}

# Row 2: call a from ua-a to ua-b through A; with rows 7 to 9 it holds,
# resumes and ends on files hold, resume and bye-a, else it ends on bye-a.
row_2() {
  local s='[{"id": "invite", "action": "invite", "to": "sip:ua-b@10.77.0.22"},'
  if [[ " ${steps[*]} " == *" 7 "* ]]; then
    s+='{"id": "hold", "action": "reinvite", "dir": "inactive", "file": "/triggers/hold", "timeout": "30m"},
      {"id": "resume", "action": "reinvite", "dir": "sendrecv", "file": "/triggers/resume", "timeout": "30m"},'
  fi
  s+='{"id": "bye", "action": "bye", "file": "/triggers/bye-a", "timeout": "30m"}]'
  if [[ " ${steps[*]} " == *" replay "* ]]; then
    gate1=$(kc get endpointownerships -o json | jq -er --arg b "$block1" \
      'first(.items[].spec.blocks[] | select(.name == $b)) | "\(.gateIngress.bindIP):\(.gateIngress.port)"') || fail "no gateIngress of $block1"
    ng_capture "$gate1"
  fi
  guard a "$a_claim" "$a_epoch"
  call_start a ua-a ua-b "$s"
  try_await "$cap" call_done a invite || miss "call a-caller invite" "call a was not set up within $cap s"
}

# Row 3: relay B in voip-ns2, which takes block 2.
row_3() {
  g2_relay voip-ns2 relay-b "" || fail "relay-b did not start"
  x04_ids
  relay_stream voip-ns2 relay-b
  block2=$(device_of voip-ns2 relay-b) || fail "relay-b has no block"
  [[ $block2 != "$block1" ]] || miss cluster "relay-b took block 1, $block1, which relay-a holds"
}

# Row 4: relay C in voip-ns2 waits Pending for a block.
row_4() {
  g2_relay voip-ns2 relay-c "" nowait || fail "relay-c was not created"
  try_await "$cap" claimed voip-ns2 relay-c || fail "relay-c has no claim within $cap s"
  c_waits=$(claim voip-ns2 relay-c | jq -er .metadata.uid) || fail "relay-c has no claim"
  x04_ids
  try_await "$cap" pending voip-ns2 relay-c || fail "relay-c is not Pending for want of a block"
}

# Row refuse: in C's place, relay-new in voip-ns1 gets a claim with block
# 1's allocation while A holds the block. Once a Prepare of it came back,
# or cap ran out, which the judges weigh, worker-a is sampled.
row_refuse() {
  take_block voip-ns1 relay-a relay-new || fail "relay-new did not get $block1 written into its claim"
  c_waits=$(claim voip-ns1 relay-new | jq -er .metadata.uid) || fail "relay-new has no claim"
  x04_ids
  node_seen 'any(.[]; .kind == "prepare-result" and .data.claim == $c)' --arg c "$c_waits" ||
    step "worker-a had no Prepare of relay-new within $cap s"
  node_sample held
}

# node_sample NAME keeps, in refused/NAME.json, whether worker-a has a
# CDI spec and a config directory of relay-new's claim, and in
# refused/NAME.db its state.db, unless no two copies agree. from and
# boottime are boottimes in ns before and after all of them were read.
node_sample() {
  local f=$out/refused/$1 s from
  mkdir -p "$out/refused"
  from=$(node_sh worker-a "cut -d ' ' -f 1 /proc/uptime") || { step "refused/$1.json was not written"; return 0; }
  state_db "$a" "$f" || step "worker-a's state.db was not copied"
  cmp -s "$f.db" "$f-again.db" || rm -f "$f.db"
  s=$(node_sh worker-a "[[ -e /var/run/cdi/dra.voip-claim-$c_waits.json ]] && echo true || echo false
[[ -d /var/lib/dra-voip/claims/$c_waits ]] && echo true || echo false
cut -d ' ' -f 1 /proc/uptime") || { step "refused/$1.json was not written"; return 0; }
  # /proc/uptime is cut to 10 ms.
  keep "$f.json" jq -Rn --arg from "$from" '[inputs] | {from: (($from | tonumber) * 1e9 | floor), spec: (.[0] == "true"), config: (.[1] == "true"), boottime: ((.[2] | tonumber) * 1e9 + 1e7 | floor)}' <<<"$s" ||
    step "refused/$1.json was not written"
}

# Row confirm-refused: relay-new starts once block 1 is free. kubelet
# tries its Prepare again after up to about 2 min, so the limit is at
# least 300 s, or X04_NEW_CAP.
row_confirm-refused() {
  local limit=${X04_NEW_CAP:-$((cap > 300 ? cap : 300))}
  try_await "$limit" kc wait -n voip-ns1 --for=condition=Ready pod/relay-new --timeout=5s || miss cluster "relay-new is not Ready within $limit s"
  c_claim=$c_waits
  x04_ids
  try_await "$cap" candidate "$c_claim" || miss cluster "relay-new's set is not a candidate within $cap s"
  sleep 10
}

# draining UID PHASE...: the RelayEpoch of claim UID is in one of PHASEs.
draining() {
  kc get relayepochs -o json | jq -e --arg c "$1" 'any(.items[]; .spec.claimUID == $c and
    (.status.node.phase | IN($ARGS.positional[])))' --args "${@:2}" >/dev/null
}

# relay_drain NS NAME UID [PHASE...] drains relay NAME in NS, whose claim
# is UID, through a RelayDrain, as an operator would, and waits until it
# is Draining or in one of PHASEs.
relay_drain() {
  local pod user
  pod=$(kc get -n "$1" pod "$2" -o jsonpath='{.metadata.uid}') || fail "$2 has no Pod"
  user=$(kc auth whoami -o jsonpath='{.status.userInfo.username}') || fail "no user to name in the RelayDrain"
  jq -n --arg ns "$1" --arg name "$2" --arg uid "$pod" --arg user "$user" '{apiVersion: "dra.voip/v1alpha1", kind: "RelayDrain",
    metadata: {name: "x04-\($name)"}, spec: {target: {relay: {namespace: $ns, name: $name, uid: $uid}}, requester: $user}}' |
    kc create -f - || fail "the RelayDrain of $2 was not created"
  try_await "$cap" draining "$3" Draining "${@:4}" || miss cluster "$2 is not Draining within $cap s"
}

# Row 5: drain A.
row_5() { relay_drain voip-ns1 relay-a "$a_claim"; }

# Row 6: call b from ua-c to ua-d through B, until file bye-b. Calls a
# and b then talk for 10 s.
row_6() {
  local e
  e=$(epoch_of "${uids[relay-b]}") || fail "relay-b has no RelayEpoch"
  guard b "${uids[relay-b]}" "$e"
  call_start b ua-c ua-d '[{"id": "invite", "action": "invite", "to": "sip:ua-d@10.77.0.24"},
    {"id": "bye", "action": "bye", "file": "/triggers/bye-b", "timeout": "30m"}]'
  try_await "$cap" call_done b invite || miss "call b-caller invite" "call b was not set up within $cap s"
  up=(b "${up[@]}")
  sleep 10
}

# Row 7: ua-a holds call a.
row_7() {
  call_file a hold
  try_await "$cap" call_done a hold || miss "call a-caller hold" "call a was not held within $cap s"
}

# Row 8: dra-voip-node on worker-a restarts in the same boot; the new
# Pod's log is kept as the old one's was, and A's and B's identity is
# kept before and after. Once both are back at the new Pod, or cap ran
# out, which the judges weigh, worker-a's state.db goes to
# state-restarted.db.
row_8() {
  local r log
  local -A n=()
  identity before
  for r in relay-a relay-b; do
    try_await "$cap" connected_more "$r" 0 || fail "$r's log shows no connection to dra-voip-node"
    n[$r]=$(connects "$r")
  done
  node_restart worker-a "$cap" || fail "dra-voip-node on worker-a did not restart within $cap s"
  node_stream
  log=$(node_pod worker-a) log=$out/node-worker-a-${log#pod/}.log
  for r in relay-a relay-b; do
    try_await "$cap" back "$r" "${n[$r]}" "$log" || step "$r was not back at the new node within $cap s"
  done
  state_db "$a" "$out/state-restarted" || step "worker-a's state.db was not copied"
  identity after
}

connected_more() { (($(connects "$1") > $2)); }

# back NAME N LOG: relay NAME's log says it connected more than N times,
# which the relay writes without waiting for the node to accept, and the
# node's LOG has that connection.
back() {
  connected_more "$1" "$2" &&
    sed -n 's/^dravoip-event //p' "$3" | jq -s -e --arg c "${uids[$1]}" 'any(.[]; .kind == "relay-connected" and .data.claim == $c)' >/dev/null
}

# identity WHEN keeps what relay_ident prints on worker-a of relay A and
# of relay B in identity-WHEN-relay-a.txt and identity-WHEN-relay-b.txt,
# or no file when it cannot be read.
identity() {
  local r id
  for r in voip-ns1/relay-a voip-ns2/relay-b; do
    id=$(kc get -n "${r%/*}" pod "${r#*/}" -o jsonpath='{.status.containerStatuses[?(@.name=="relay")].containerID}') || continue
    keep "$out/identity-$1-${r#*/}.txt" node_sh worker-a "$(declare -f relay_ident)"$'\n'"relay_ident ${id#containerd://}" || true
  done
}

# Row 9: ua-a resumes call a, which then talks for 10 s.
row_9() {
  call_file a resume
  try_await "$cap" call_done a resume || miss "call a-caller resume" "call a was not resumed within $cap s"
  sleep 10
}

# Row 10: ua-a ends call a.
row_10() {
  call_file a bye-a
  try_await "$cap" call_done a bye || miss "call a-caller bye" "call a did not end within $cap s"
  call_end a
}

# Row forge: at least 1 s after call a's BYE, injector on ua-2 goes on with ua-b's
# RTP to A's port, from ua-b's address and port, for at most 15 min. The
# target must be a media port of block 1, which must not be Cleaning yet:
# RTPengine drops the call 30 s after its delete, and A's drain ends then.
# forge.txt has a line "# pid PID TICKS", then one for each packet.
row_forge() {
  local to ssrc seq ts ip first last
  read -r to ssrc seq ts <<<"$(tail -n 1 "$out/ua/a-callee/rtp-out.tsv" | cut -f 3-6 --output-delimiter=' ')"
  [[ -n ${ts:-} ]] || fail "ua-b sent no RTP in call a"
  read -r ip first last <<<"$(jq -r --arg b "$block1" 'first(.items[].spec.blocks[] | select(.name == $b)) |
    "\(.advertisedIP) \(.mediaFirst) \(.mediaLast)"' "$out/endpointownerships.json")"
  if ! [[ $to =~ ^"$ip":([1-9][0-9]*)$ ]] || ((BASH_REMATCH[1] < first || BASH_REMATCH[1] > last)); then
    fail "ua-b sent to $to, not to $block1 at $ip, ports $first to $last"
  fi
  [[ "$ssrc $seq $ts" =~ ^[0-9]+\ [0-9]+\ [0-9]+$ ]] || fail "ua-b's last packet has SSRC, sequence number and timestamp $ssrc $seq $ts"
  node_put ua-2 "$STAGE/bin/injector" /var/tmp/x04-injector
  sleep 1
  bg node_sh ua-2 'read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}"
exec /var/tmp/x04-injector forge -from 10.77.0.22:4000 -to '"$to -ssrc $ssrc -seq $seq -ts $ts"' -duration 15m' >"$out/forge.txt" 2>"$out/forge.stderr"
  forge=${drv_pids[-1]}
  at_exit "samples_stop ua-2 forge.txt"
  try_await "$cap" grep -q '^sent ' "$out/forge.txt" || fail "injector sent nothing within $cap s"
  ! seen "any(${a_turn}[]; $block1_state == \"Cleaning\")" --arg a "$a_claim" --arg b "$block1" || fail "$block1 went to Cleaning before injector sent"
}

# block1_state is the state that an event of seen's gives block $b, if any.
block1_state='(select(.kind == "block-state" and .data.block == $b) | .data.to)'
# a_turn is seen's events after the last Prepare of claim $a, A's, that
# succeeded: before it another claim may have had block 1.
a_turn='.[([.[] | .kind == "prepare-result" and .data.claim == $a and .data.cdiID != null] | rindex(true) // -1) + 1:]'

# Row quarantine: block 1 leaves Cleaning, and only then injector stops.
# Where the block went, or that it did not, is the judges' to weigh.
row_quarantine() {
  node_seen "[${a_turn}[] | $block1_state] | index([\"Cleaning\"]) as \$i | \$i != null and length > \$i + 1" --arg a "$a_claim" --arg b "$block1" ||
    step "$block1 did not leave Cleaning within $cap s"
  forging || fail "injector ended before it was stopped: $(tail -n 1 "$out/forge.stderr")"
  samples_stop ua-2 forge.txt
  try_await "$cap" forge_over || fail "injector was not stopped"
}

# forging holds while injector's ssh runs, forge_over once it ended.
forging() { kill -0 "$forge" 2>/dev/null; }
forge_over() { ! forging; }

# Row observe: C is watched until at least 150 s after the start of block
# 1's quiet window, which came before the row began. C may get no block
# while block 1 is Quarantined. One it gets otherwise is the judges' to
# weigh.
row_observe() {
  local b had=
  for _ in {1..31}; do
    sleep 5
    b=$(device_of voip-ns2 relay-c 2>/dev/null) || continue
    ! seen "[.[] | $block1_state] | last == \"Quarantined\"" --arg b "$block1" || miss cluster "relay-c got $b while $block1 was Quarantined"
    [[ -n $had ]] || step "relay-c got $b"
    had=1
  done
}

# Row 11 does nothing yet: the driver takes no capture of call a's media.
row_11() { :; }

# Row 12: A's drain ends and block 1 goes to Cleaning. In refuse
# worker-a is sampled again.
row_12() {
  node_seen "any(${a_turn}[]; $block1_state == \"Cleaning\")" --arg a "$a_claim" --arg b "$block1" ||
    miss cluster "$block1 did not go to Cleaning within $cap s"
  [[ " ${steps[*]} " != *" refuse "* ]] || node_sample cleaning
}

# Row 13: block 1 is Available again after its Cleaning.
row_13() {
  node_seen "[${a_turn}[] | $block1_state] | index([\"Cleaning\"]) as \$i |
    \$i != null and (.[\$i:] | index([\"Available\"])) != null" --arg a "$a_claim" --arg b "$block1" || miss cluster "$block1 was not Available again within $cap s"
}

# Row 14: A's relay ended, so A's gate journal is kept and its Pod is
# deleted, unless voip-controller already did.
row_14() {
  try_await "$cap" ended voip-ns1 relay-a || miss cluster "relay-a did not end within $cap s"
  journal "$a_claim"
  kc delete -n voip-ns1 pod relay-a --wait=false --ignore-not-found || fail "relay-a's Pod was not deleted"
  try_await "$cap" gone voip-ns1 relay-a || miss cluster "relay-a's Pod is still there after $cap s"
}
# ended NS POD: relay POD ended, and its Pod may be gone.
ended() {
  local p
  p=$(kc get --ignore-not-found -n "$1" pod "$2" -o jsonpath='{.status.phase}') && [[ -z $p || $p == Succeeded ]]
}
gone() { ! kc get -n "$1" pod "$2" -o name >/dev/null 2>&1; }

# Row 15: C's claim gets block 1.
row_15() {
  local got
  try_await "$cap" took voip-ns2 relay-c || miss cluster "relay-c has no block within $cap s"
  got=$(device_of voip-ns2 relay-c) || fail "relay-c's block cannot be read"
  [[ $got == "$block1" ]] || miss cluster "relay-c did not take block 1, $block1"
  c_claim=$(claim voip-ns2 relay-c | jq -er .metadata.uid) || fail "relay-c has no claim"
  x04_ids
}
took() { device_of "$1" "$2" >/dev/null; }

# Row 16: C's Pod is Ready, after its Prepare, AuthorizeStart and
# ConfirmStart.
row_16() {
  try_await "$cap" kc wait -n voip-ns2 --for=condition=Ready pod/relay-c --timeout=5s || miss cluster "relay-c is not Ready within $cap s"
}

# Row 17: C's set is a candidate.
row_17() {
  try_await "$cap" candidate "$c_claim" || miss cluster "relay-c's set is not a candidate within $cap s"
  try_await "$cap" epoch_of "$c_claim" || miss cluster "relay-c has no RelayEpoch within $cap s"
  c_epoch=$(epoch_of "$c_claim") || fail "relay-c's RelayEpoch cannot be read"
}

# Row 18: drain B, which may end at once when it has no call.
row_18() {
  local ended=()
  [[ " ${up[*]} " == *" b "* ]] || ended=(DrainComplete Ended)
  relay_drain voip-ns2 relay-b "${uids[relay-b]}" "${ended[@]}"
}

# Row 19: call c from ua-a to ua-b through C on RTP port 4100, until file
# bye-c. It lasts at least 20 s, as its audio is judged only while both
# UAs send for 5 s or more.
row_19() {
  guard c "$c_claim" "$c_epoch"
  call_start c ua-a ua-b '[{"id": "invite", "action": "invite", "to": "sip:ua-b@10.77.0.22"},
    {"id": "bye", "action": "bye", "file": "/triggers/bye-c", "timeout": "30m"}]' -rtp 4100
  try_await "$cap" call_done c invite || miss "call c-caller invite" "call c was not set up within $cap s"
  up=(c "${up[@]}")
  sleep 20
}

# Row 20: the calls still up end, c's then b's. The UAs' files come back,
# with the gate journals of B and of C, or of A in stale-sender, and
# handover.json gets call c's Call-ID if there is a call c.
row_20() {
  local c now
  now=$(date +%s%N)
  for c in "${up[@]}"; do
    call_file "$c" "bye-$c"
    try_await "$cap" call_done "$c" bye || miss "call $c-caller bye" "call $c did not end within $cap s"
  done
  for c in "${up[@]}"; do call_end "$c"; done
  journal "${uids[relay-b]}"
  if [[ " ${steps[*]} " == *" observe "* ]]; then
    # C has no gate, and stale-sender has no row 14 to keep A's journal.
    journal "$a_claim"
  else
    journal "$c_claim"
  fi
  if [[ " ${steps[*]} " == *" 19 "* ]]; then
    call_c || fail "call c has no Call-ID in its steps.jsonl"
  fi
  x04_ids
  # The node's record must go on past this row's start.
  (node_seen 'any(.[]; .realtime > ($t | tonumber))' --arg t "$now") || step "worker-a logged no event after row 20 began within $cap s"
  end_watches
  x04_whole=1
}

# journal UID keeps the gate journal of claim UID on worker-a in
# journal-worker-a-UID.ng.journal, or no file if it cannot be read.
journal() {
  keep "$out/journal-worker-a-$1.ng.journal" node_sh worker-a "cat /var/lib/dra-voip/journal/$1/ng.journal" || true
}

# ng_capture IP:PORT captures on cp the UDP to IP:PORT in
# /var/tmp/x04-ng.pcap there, until the replay row or the exit stops it,
# which checks the PID and start ticks in ng-capture.txt first, and
# returns once tcpdump listens. Only the first fragment of a datagram has
# a port, so it takes every later one to IP. It is the replay's input,
# not evidence of the run.
ng_capture() {
  bg node_sh cp 'read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}"
exec tcpdump -i any --immediate-mode -B 16384 -U -Z root -w /var/tmp/x04-ng.pcap "udp and dst host '"${1%:*} and (dst port ${1##*:} or ip[6:2] & 0x1fff != 0)"'"' >"$out/ng-capture.txt" 2>"$out/ng-capture.stderr"
  at_exit "samples_stop cp ng-capture.txt"
  try_await "$cap" grep -q "listening on" "$out/ng-capture.stderr" || fail "tcpdump on cp did not listen within $cap s"
}

# Row replay (M12): 5 s after row 19, cp sends A's captured NG requests
# again, with A's Claim UID and epoch, to block 1's gateIngress, now C's
# gate. replies.jsonl keeps ngsend's record, replay.stderr what it says
# the capture lacks, and replay.exit its status, 2 when no request carried
# those keys or the capture is incomplete. Call c then runs 10 s more.
row_replay() {
  local rc=0
  sleep 5
  samples_stop cp ng-capture.txt
  node_put cp "$STAGE/bin/ngsend" /var/tmp/x04-ngsend
  node_sh cp "/var/tmp/x04-ngsend -ng $gate1 -replay /var/tmp/x04-ng.pcap -claim $a_claim -epoch $a_epoch" >"$out/replies.jsonl" 2>"$out/replay.stderr" || rc=$?
  echo "$rc" >"$out/replay.exit"
  sleep 10
}
