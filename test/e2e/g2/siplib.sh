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

# The steps that the drivers of the G2 cases M13 and NG13 share. A driver
# sources this file first, which sets kase and the UAs' scripts, script_a
# and script_b, for SIPCASE_VARIANT. The driver then sets out and root;
# relays, with the relay's namespace and name; bin, where sipcase is;
# steps, ua-a's steps.jsonl; and ng, a capture of Kamailio's NG to the
# gate. It has the functions claim, relay_epoch, node_cat NODE FILE, and for
# M08 beside DIR ARG..., which places a call from ua-c to ua-d in OUT/DIR in
# the background, with ARGs for sipcase, and beside_end DIR, which waits for
# its end and notes a failure.

# shellcheck disable=SC2034,SC2154 # the driver sets and reads them

# limit is how long ua-a and ua-b may run.
script_b='' uas=2 limit=3m
case ${SIPCASE_VARIANT:-} in
m13-refuse | m13-slow-refusal) kase=m13 script_a=m13-ua-a.json script_b=${SIPCASE_VARIANT}-ua-b.json ;;
ng13-refused) kase=ng13 script_a=ng13-refused-ua-a.json ;;
m08) kase=m08 script_a=bystander-ua-a.json uas=4 limit=6m ;;
*)
  echo "${0##*/}: SIPCASE_VARIANT is m13-refuse, m13-slow-refusal, ng13-refused or m08" >&2
  exit 2
  ;;
esac

# called: ua-a's call step has ended.
called() {
  jq -e -s 'any(.[]; .id == "call")' "$steps"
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

# drive_call COMMAND... reads the Call-ID, creates the triggers of the
# re-INVITEs 10 s and 20 s after t0, which the driver sets, and of the BYE
# at 30 s, and for M13 queries through COMMAND at 25 s. For M08 it runs
# m08_calls and creates the trigger of the BYE after that, at 125 s or later:
# the judge wants ua-a's call to last two minutes.
drive_call() {
  call=$(call_id "$steps")
  if [[ $kase == m08 ]]; then
    m08_calls "$@"
    at 125 trigger bystander-bye
    return
  fi
  at 10 trigger "$kase-reinvite-1"
  at 20 trigger "$kase-reinvite-2"
  [[ $kase != m13 ]] || at 25 query "$call" "$@"
  at 30 trigger "$kase-bye"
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
}
