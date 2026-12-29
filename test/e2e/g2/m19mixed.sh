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

# The steps that sipcaselab.sh adds for m19-mixed. ua-c's call is held
# through relay-2 with RTPengine 26.3, while relay-1 with RTPengine 26.0 has
# ua-a's call and relay-3 gets 26.3 again. Each call has M13's two refused
# re-INVITEs.

# shellcheck disable=SC2034,SC2154 # sipcaselab.sh, siplib.sh and lib.sh share them

# on_held COMMAND... runs COMMAND, a function of siplib.sh, for the held call.
on_held() {
  local out=$out/held relays=("voip-ns2 relay-2")
  "$@"
}

# held_trigger NAME notes the host's time in marks.tsv and creates the held
# call's trigger of M13's step NAME.
held_trigger() {
  printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"
  on_held trigger "m13-$1"
}

# note_image RELAY notes the RTPengine image that voip-controller gives new
# relays, RELAY the next of them, and the host's time.
note_image() {
  local image
  image=$(kc get deployment -n dra-voip-system voip-controller -o json |
    jq -er 'first(.spec.template.spec.containers[].args[]? | select(startswith("--rtpengine-image=")) | ltrimstr("--rtpengine-image="))') || return
  printf '%s\t%s\t%s\n' "$1" "$image" "$(date +%s.%N)" >>"$out/images.tsv"
}

# relay_image IMAGE RELAY has voip-controller give new relays IMAGE, a name
# of the workers' images. Relays that run keep theirs.
relay_image() {
  helm upgrade dra-voip "$STAGE/chart" --kubeconfig "$kc" --namespace dra-voip-system --reset-then-reuse-values --wait --timeout 5m \
    --set "relay.rtpengineImage=$(digest "$1" "$out/images-worker-a.txt")" >>"$out/helm-images.log" 2>&1 && note_image "$2"
}

# mixed_relay NS NAME NODE starts a relay and keeps its Pod once it is Ready.
mixed_relay() {
  g2_relay "$1" "$2" "$3" || fail "$2 is not Ready with a candidate set"
  keep_pod "$1" "$2" ready
}

# keep_pod NS NAME WHEN keeps the Pod of relay NAME.
keep_pod() {
  mkdir -p "$out/pods"
  kc get -n "$1" pod "$2" -o json >"$out/pods/$2-$3.json" || step "no Pod of $2 $3"
}

# held_start starts relay-2 and the held call, and has the next relay run
# RTPengine 26.0.
held_start() {
  note_image relay-2 || fail "no RTPengine image of voip-controller"
  mixed_relay voip-ns2 relay-2 worker-b
  mkdir -p "$out/held"
  kc get endpointownerships -o json >"$out/held/endpointownerships.json"
  on_held relay_block
  # The triggers wait for two installs.
  jq 'map(if .timeout then .timeout = "20m" else . end)' "$out/scripts/ua-a.json" >"$out/scripts/ua-c.json"
  beside held -limit 30m -a "$out/scripts/ua-c.json" -b "$out/scripts/ua-b.json"
  await 180 "end of ua-c's call step" called "$out/held/$beside_steps"
  relay_image localhost/dra-voip/rtpengine:mr26.0.1.33 relay-1 || fail "the chart did not take RTPengine 26.0; see $out/helm-images.log"
}

# to_relay1 gives ua-a's call a Call-ID that takes it to relay-1, with
# relay-2 a candidate too. Kamailio's list has the sets in their order.
to_relay1() {
  local want n=0
  want=$(jq -s 'map(.block.kamailioSetID) | .[0] as $s | sort | index($s)' "$out/relay.json" "$out/held/relay.json")
  until [[ $(pick "m19-mixed-$n" 2) == "$want" ]]; do n=$((n + 1)); done
  jq --arg id "m19-mixed-$n" 'map(if .id == "call" then .callID = $id else . end)' "$out/scripts/ua-a.json" >"$out/scripts/ua-a.json.part"
  mv "$out/scripts/ua-a.json.part" "$out/scripts/ua-a.json"
  keep_pod voip-ns1 relay-1 ready
}

# on_relay1: relay-1's RTPengine logged ua-a's call.
on_relay1() { (($(kc logs -n voip-ns1 relay-1 -c relay | grep -cF -- "$call") > 0)); }

# mixed_event EVENT is an event of m19-mixed's plan.
back=''
mixed_event() {
  case $1 in
  landed) await 10 "sign of ua-a's call on relay-1" on_relay1 ;;
  held-reinvite) held_trigger reinvite-1 ;;
  image-back)
    # shellcheck disable=SC2016 # the exit expands it
    at_exit '[[ -z $back ]] || stop "$back"'
    # shellcheck source=/dev/null
    relay_image "$(. "$STAGE/images.env" && echo "$RTPENGINE_ROLLBACK")" relay-3 3<&- &
    back=$!
    ;;
  esac
}

# held_end COMMAND... starts relay-3 once new relays have RTPengine 26.3
# again, has the held call's second re-INVITE refused, asks relay-2 about the
# call through COMMAND, and hangs up.
held_end() {
  local rc=0
  wait "$back" || rc=$?
  back=''
  ((rc == 0)) || fail "the chart did not take RTPengine 26.3 again; see $out/helm-images.log"
  mixed_relay voip-ns1 relay-3 worker-a
  held_trigger reinvite-2
  sleep 5
  call=$(call_id "$out/held/$beside_steps")
  on_held query "$call" "$@"
  held_trigger bye
  beside_end held
  deleted
  on_held keep_relay
  keep_pod voip-ns1 relay-1 end
  keep_pod voip-ns2 relay-2 end
  keep_pod voip-ns1 relay-3 end
}

# held_path adds relay-2 to topology.json with the set of ua-c's calls, and
# keeps its journal beside relay-1's.
held_path() {
  jq --slurpfile r "$out/held/relay.json" '$r[0] as {$name, block: $b} | .Sets["ua-c"] = $b.kamailioSetID |
    .Relays += [{Name: $name, IP: $b.advertisedIP, SetID: $b.kamailioSetID, NGPort: $b.gateIngress.port, MediaMin: $b.mediaFirst, MediaMax: $b.mediaLast}]' \
    "$out/topology.json" >"$out/topology.json.part"
  mv "$out/topology.json.part" "$out/topology.json"
  on_held keep_journal
  mv "$out/held/journals/relay-2.journal" "$out/journals/" || step "no journal of relay-2"
}

# pick CALL_ID N prints the index in a list of N sets at which g2.cfg's
# SELECT_SET starts for CALL_ID (core_hash in hashes.h at Kamailio 6.1.6).
pick() {
  local h=0 v=0 c i
  for ((i = 0; i < ${#1}; i++)); do
    printf -v c %d "'${1:i:1}"
    v=$((v << 8 | c))
    if ((i % 4 == 3 || i == ${#1} - 1)); then h=$((h + (v ^ v >> 3) & 0xffffffff)) v=0; fi
  done
  echo $(((h + (h >> 11) + (h >> 13) + (h >> 23) & 1023) % $2))
}
