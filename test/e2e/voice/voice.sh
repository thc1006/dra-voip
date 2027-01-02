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

# Usage: test/e2e/voice/voice.sh OUT_DIR
#
# Calls to the experimental voice-gateway on the kind cluster of
# test/e2e/g2's path case: caller, the chart's Kamailio, a relay on a DRA
# block, voice-gateway. The caller and the gateway each have a container on
# the cluster's network, at the addresses of ua-a and ua-b. Each call is a
# directory in OUT_DIR/calls with the caller's files, the gateway's events
# and its exit status:
#
#   sNN      VOICE_CALLS calls, 48 by default, with one interruption each
#   pjsua    a call from pjsua, which hangs up after 5 s and has to quit with
#            status 0 and a recording of the gateway's reply
#   ssrc     a call of 20 s, interrupted every 6 s, whose caller has another
#            SSRC from the second interruption on, and has to hear nothing
#            more, since the gateway takes only the first SSRC. The bridge's
#            capture has to show that the second interruption got there
#   other    a call whose gateway expects the relay of another node, and so
#            has to refuse it with 488
#   dN, fN   a call of 60 s, interrupted every 6 s, whose relay Pod is
#            deleted 12 s after the answer, in fN with --force and no grace
#            period, while the next relay starts on the node; then a call
#            dN-after or fN-after, which that relay has to carry. The caller
#            of dN has to have sound up to its BYE
#
#   tNN      VOICE_TWO calls, none by default, with one interruption each
#            and a relay on each node, both in the gateway's -relay. Both
#            have to carry calls, so let N be 12 or so
#
# VOICE_DRAINS and VOICE_KILLS are the numbers of dN and fN, 3 and 2 by
# default, and VOICE_SEED, 1 by default, is the seed of the interruptions.
# OUT_DIR/capture has the packets on the cluster's bridge and on the
# caller's interface, host.tsv the host's load each second. A caller or a
# gateway that fails is noted in steps.txt, and the run goes on and fails at
# its end. A caller fails with fewer than 30 packets of the reply to its
# first interruption, and with audio other than the gateway's replies. If the
# first call fails, the run ends there. CONTAINER_RUNTIME must be podman.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-voice}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/../g2/lib.sh"
# shellcheck source=test/e2e/g2/capture.sh
source "$root/test/e2e/g2/capture.sh"
[[ $runtime == podman ]] || fail "the capture runs through podman unshare; CONTAINER_RUNTIME must be podman"

seed=${VOICE_SEED:-1}
bins=$root/_output/voice-bin
uas=("$name-caller" "$name-voice")
captures=() failed=() sampler=''

end_run() {
  local rc=$?
  set +o errexit
  [[ -z $sampler ]] || kill "$sampler" 2>/dev/null
  stop_captures
  "$runtime" logs "${uas[1]}" >"$out/worker.log" 2>&1
  "$runtime" rm -f -t 2 "${uas[@]}" >/dev/null 2>&1
  (exit "$rc")
  finish
}

note() { echo "$(date +%T) $*" | tee -a "$out/steps.txt"; }

# flunk WHAT notes WHAT, and the run fails at its end.
flunk() {
  note "$1"
  failed+=("$1")
}

sample() {
  local psi load _
  while :; do
    read -r _ psi _ </proc/pressure/cpu
    read -r load _ </proc/loadavg
    printf '%s\t%s\t%s\n' "$(date +%s.%N)" "${psi#avg10=}" "$load"
    sleep 1
  done
}

# ua NAME LAST_OCTET COMMAND runs COMMAND in a container that has the binaries
# and the calls.
ua() {
  "$runtime" run -d --name "$1" --network "$name" --ip "${subnet%.*}.$2" --user 0 --memory=1g --memory-swap=1g \
    --tmpfs /run/pjsua:rw,size=256m,mode=1777 -v "$bins:/b:ro" -v "$out/calls:/calls" --entrypoint sh "$pjsua" -c "$3" >/dev/null
}

# gateway CALL [ARG...] starts a voice-gateway for CALL and waits until it
# has its SIP port. It takes audio from any block of the first worker, or of
# the nodes in relay_ip.
gateway() {
  mkdir -p "$out/calls/$1"
  (
    rc=0
    "$runtime" exec "${uas[1]}" /b/voice-gateway -sip "$callee:5060" -rtp "$callee:4000" -proxy "$cp_ip:5060" -relay "${relay_ip:-$ip}" \
      -port-min "$low" -port-max "$high" -live -worker http://127.0.0.1:18642 -limit 200s "${@:2}" \
      >"$out/calls/$1/events.jsonl" 2>"$out/calls/$1/gateway.err" || rc=$?
    echo "$rc" >"$out/calls/$1/gateway.rc"
  ) &
  gateway_pid=$!
  local end=$((SECONDS + 20))
  until "$runtime" exec "${uas[1]}" grep -q ':13C4 ' /proc/net/udp; do
    ((SECONDS < end)) || { note "$1: the gateway does not listen"; return 1; }
    sleep 0.2
  done
}

# caller CALL [ARG...] places CALL and notes how it went.
caller() {
  local rc=0
  "$runtime" exec "${uas[0]}" /b/caller -addr "$us:5060" -proxy "$cp_ip:5060" -to "sip:9910@$callee:5060" -seed "$seed" \
    -out "/calls/$1" "${@:2}" 2>"$out/calls/$1/caller.err" || rc=$?
  note "$1: caller $rc $(head -c 200 "$out/calls/$1/caller.err")"
  return "$rc"
}

# end_gateway CALL waits for the gateway of CALL; one that got no call is
# stopped.
end_gateway() {
  # shellcheck disable=SC2016 # the container's shell expands it
  timeout 5 tail --pid="$gateway_pid" -f /dev/null || "$runtime" exec "${uas[1]}" sh -c 'for p in /proc/[0-9]*; do
    [ "$(cat "$p/comm" 2>/dev/null)" != voice-gateway ] || kill "${p#/proc/}"; done' || true
  wait "$gateway_pid" || true
  local rc
  rc=$(cat "$out/calls/$1/gateway.rc")
  note "$1: gateway $rc $(head -c 200 "$out/calls/$1/gateway.err")"
  [[ $rc == 0 || $1 == other ]] || failed+=("$1: gateway $rc")
}

# single CALL NUMBER places a call with one interruption.
single() {
  local rc=0
  gateway "$1" || rc=1
  caller "$1" -call "$2" -trigger "$((4 + 6 * ($2 % 3)))" || rc=1
  end_gateway "$1"
  ((rc == 0)) || failed+=("$1: the caller failed")
  return "$rc"
}

# heard_reply WAV: of the gateway's reply, 30 frames of 660 Hz, the recording
# WAV has at least 25 clean ones in one run, and no other tone. The jitter
# buffer may blur the others. voice-receiver's report is kept beside WAV.
heard_reply() {
  local plan=${1%.wav}-plan.json report=${1%.wav}-report.json
  jq -n --argjson size "$(stat -c %s "$1")" \
    '{turns: [{start: 0, end: (($size - 44) / 2), expect: "odd", frames: 30}]}' >"$plan"
  "$bins/voice-receiver" -plan "$plan" -wav "$1" >"$report" || true
  jq -e '.turns[0] | .violations == null and .expected_frames >= 25' "$report"
}

pod_gone() { [[ -z $("${kubectl[@]}" get -n "$ns" pod "$1" --ignore-not-found -o name) ]]; }

answered() { grep -q 'send$' "$out/calls/$1/sip.log" && grep -q '^ACK ' "$out/calls/$1/sip.log"; }

# through CALL RELAY: CALL's audio went to the block of relay RELAY.
through() {
  jq -e --arg block "$(claim "$ns" "$2" | jq -r '.status.allocation.devices.results[0].device')" --slurpfile call "$out/calls/$1/call.json" '
    ($call[0].relay | split(":")) as [$ip, $port] | any(.items[].spec.blocks[]; .name == $block and .advertisedIP == $ip and
      .mediaFirst <= ($port | tonumber) and ($port | tonumber) <= .mediaLast)' "$out/endpointownerships.json"
}

# replace CALL NUMBER OLD NEW [ARG...] deletes the Pod of relay OLD, with
# kubectl's ARGs, in the long call CALL and starts relay NEW, which has to be
# a candidate before CALL ends and to carry the call CALL-after.
replace() {
  local call=$1 number=$2 old=$3 new=$4 uid placed lost=()
  [[ $call != f* ]] || lost=(-lost-relay)
  uid=$(claim "$ns" "$old" | jq -r .metadata.uid)
  timeout 400 "${kubectl[@]}" logs -n "$ns" "$old" -c relay -f --timestamps >"$out/calls/$call-relay.log" 2>&1 &
  watcher=("$!")
  gateway "$call" -wav /b/long.wav || true
  caller "$call" -call "$number" -trigger 50 -every 6s -for 60s "${lost[@]}" &
  placed=$!
  wait_for 20 "answer of $call" answered "$call"
  sleep 12
  mark "$call-delete"
  "${kubectl[@]}" delete -n "$ns" pod "$old" --wait=false "${@:5}" 2>&1 | tee -a "$out/steps.txt"
  add_relay "$ns" "$new" "$worker"
  relays+=("$ns $new")
  "${kubectl[@]}" wait -n "$ns" --for=condition=Ready "pod/$new" --timeout=120s >/dev/null || note "$new is not Ready"
  mark "$call-new-ready"
  wait_for 120 "candidate set of $new in Kamailio" candidate "$(claim "$ns" "$new" | jq -r .metadata.uid)"
  mark "$call-new-candidate"
  "${kubectl[@]}" get -n "$ns" pod "$old" -o json >"$out/calls/$call-old-pod.json" 2>/dev/null || true
  relay_epoch "$uid" >"$out/calls/$call-epoch-during.json" || true
  kill -0 "$placed" 2>/dev/null || flunk "$call ended before $new was a candidate"
  wait "$placed" || failed+=("$call: the caller failed")
  mark "$call-end"
  end_gateway "$call"
  wait_for 120 "end of Pod $old" pod_gone "$old"
  mark "$call-old-gone"
  relay_epoch "$uid" >"$out/calls/$call-epoch-after.json" || true
  kill "${watcher[@]}" 2>/dev/null || true
  watcher=()
  single "$call-after" "$((number + 100))" || true
  through "$call-after" "$new" >/dev/null || flunk "$call-after did not go through $new"
}

: >"$out/marks.tsv"
g2_relays=1 g2_blocks=6 g2_media_ports=256 g2_up 2
us=${subnet%.*}.221 callee=${subnet%.*}.222
read -r low high < <(jq -r '[.items[].spec.blocks[]] |
  "\(map(.mediaFirst) | min) \(map(.mediaLast) | max)"' "$out/endpointownerships.json")
[[ $low =~ ^[0-9]+$ && $high =~ ^[0-9]+$ ]] || fail "no blocks in endpointownerships.json"

step "the binaries and the containers"
trap end_run EXIT
mkdir -p "$bins" "$out/calls" "$out/capture"
(cd "$root" && CGO_ENABLED=0 go build -o "$bins/" ./test/e2e/voice/caller ./experimental/voice/cmd/voice-{gateway,receiver,worker})
"$bins/caller" -long-tone "$bins/long.wav"
ua "${uas[0]}" 221 'exec sleep 7200'
ua "${uas[1]}" 222 'exec /b/voice-worker -http 127.0.0.1:18642'
{
  echo "host $(uname -n) kernel $(uname -r) cpus $(nproc)"
  sed -n 's/^model name.*: /cpu /p' /proc/cpuinfo | head -n 1
  echo "commit $head seed $seed demo seed $DEMO_SEED"
} >"$out/host.txt"
sample >"$out/host.tsv" &
sampler=$!

step "the captures"
bridge=$("$runtime" network inspect "$name" --format '{{.NetworkInterface}}')
gates=$(jq -r '[.items[].spec.blocks[].gateIngress.port | "port \(.)"] | join(" or ")' "$out/endpointownerships.json")
capture bridge "udp and (host $us or host $callee or (host $cp_ip and ($gates)))"
capture caller "udp" "$("$runtime" inspect --format '{{.State.Pid}}' "${uas[0]}")" eth0

step "the calls with one interruption"
single s00 0 || fail "the first call failed; see $out/calls/s00"
carried "$ns" relay-1 || fail "relay-1 carried no media of the first call"
for ((n = 1; n < ${VOICE_CALLS:-48}; n++)); do
  single "s$(printf %02d "$n")" "$n" || true
done

step "a call from pjsua"
gateway pjsua || true
"$runtime" exec "${uas[0]}" pjsua-wrapper /calls/pjsua --null-audio --clock-rate=8000 --rec-file=/run/pjsua/rec.wav --auto-rec --no-vad \
  '--dis-codec=*' --add-codec=PCMU --use-timer=0 "--bound-addr=$us" "--ip-addr=$us" --rtp-port=4000 --duration=5 \
  "--outbound=sip:$cp_ip;lr" --no-tcp --log-file=/run/pjsua/pjsua.log --log-level=5 "--id=sip:ua-a@$us" "sip:9910@$callee" \
  >"$out/calls/pjsua/wrapper.log" 2>&1 &
pjsua_pid=$!
sleep 9
"$runtime" exec "${uas[0]}" timeout 5 sh -c 'echo q >/run/pjsua/stdin' || true
if timeout 20 tail --pid="$pjsua_pid" -f /dev/null; then
  wait "$pjsua_pid" || flunk "pjsua: exit status $?"
  heard_reply "$out/calls/pjsua/rec.wav" >/dev/null || flunk "pjsua: no whole reply in rec.wav"
else
  flunk "pjsua did not quit"
fi
end_gateway pjsua

step "a call whose gateway expects another relay"
relay_ip=${ips[1]} gateway other || true
if caller other || ! grep -q ' got 488 ' "$out/calls/other/caller.err"; then failed+=("other: no 488"); fi
end_gateway other

step "a call that goes on from another SSRC"
gateway ssrc || true
caller ssrc -every 6s -for 20s -new-ssrc || failed+=("ssrc: the caller failed")
end_gateway ssrc

step "the calls whose relay is replaced"
last=1
for ((n = 1; n <= ${VOICE_DRAINS:-3}; n++)); do
  replace "d$n" "$((200 + n))" "relay-$last" "relay-$((last + 1))"
  last=$((last + 1))
done
for ((n = 1; n <= ${VOICE_KILLS:-2}; n++)); do
  replace "f$n" "$((300 + n))" "relay-$last" "relay-$((last + 1))" --force --grace-period=0
  last=$((last + 1))
done

if ((${VOICE_TWO:-0} > 0)); then
  step "the calls with a relay on each node"
  add_relay "$ns" relay-other "$worker2"
  relays+=("$ns relay-other")
  "${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-other --timeout=120s >/dev/null
  wait_for 120 "candidate set of relay-other in Kamailio" candidate "$(claim "$ns" relay-other | jq -r .metadata.uid)"
  for ((n = 0; n < VOICE_TWO; n++)); do
    relay_ip=$ip,${ips[1]} single "t$(printf %02d "$n")" "$((400 + n))" || true
  done
  n=$(jq -r '.relay // empty | split(":")[0]' "$out"/calls/t*/call.json | sort -u | wc -l) || true
  ((n == 2)) || failed+=("$n of the 2 relays carried calls")
fi

step "the records"
"${kubectl[@]}" get events -A -o json >"$out/events.json"
evidence
stop_captures
"$bins/caller" -captured "$out/capture/bridge.pcap" -out "$out/calls/ssrc" -gateway "$callee:4000" ||
  flunk "ssrc: the packets of the new SSRC did not all get to the gateway"
((${#failed[@]} == 0)) || fail "failed: $(printf '%s; ' "${failed[@]}")"
step "done"
