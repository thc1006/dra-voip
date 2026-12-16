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

# Usage: hack/demo/timeline.sh OUT_DIR WORKER DEVICE CLAIM_A CLAIM_B
#
# Writes OUT_DIR/timeline.tsv from the records of a run of
# hack/demo/handover.sh, in which relay-a held block DEVICE of node WORKER
# with claim UID CLAIM_A, and relay-b then with CLAIM_B. Each line is a
# step: from when to when it happened, in seconds since the epoch, the
# clock read and what it was read from; "-" for a time not known. The kind
# nodes run on the host's kernel, so every CLOCK_REALTIME is one clock.
# It fails when a step the demo takes has no time, or when the restart of
# dra-voip-node did not fall inside the call through relay-a.

# jq expands the $ names in the filters.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

if (($# != 5)); then
  echo "usage: $0 OUT_DIR WORKER DEVICE CLAIM_A CLAIM_B" >&2
  exit 2
fi
out=$1 worker=$2 device=$3 claim_a=$4 claim_b=$5
host="CLOCK_REALTIME of handover.sh"
capture="CLOCK_REALTIME of tcpdump on the kind network"

# row STEP FROM TO CLOCK SOURCE writes a step; TO is FROM if empty.
row() {
  printf '%s\t%s\t%s\t%s\t%s\n' "$1" "${2:--}" "${3:-${2:--}}" "$4" "$5"
}

# events prints the events of the worker's dra-voip-node: the old
# process's, then the next one's.
events() {
  cat "$out/summary/node-$worker-old.log" "$out/summary/node-$worker.log" | sed -n 's/^dravoip-event //p'
}

# event STEP FILTER writes as STEP the first event that FILTER selects.
# FILTER sees all events as $all, and $b, $a and $c as DEVICE, CLAIM_A
# and CLAIM_B.
event() {
  events | jq -s -r --arg step "$1" --arg b "$device" --arg a "$claim_a" --arg c "$claim_b" "
    def s: tostring | .[:-9] + \".\" + .[-9:];
    . as \$all | first(.[] | $2) // null |
    if . == null then [\$step, \"-\", \"-\", \"-\", \"no such event\"]
    else [\$step, (.realtime | s), (.realtime | s), \"CLOCK_REALTIME of dra-voip-node, CLOCK_BOOTTIME \(.boottime | s)\",
      \"\(.kind) \(.data | tojson), process \(.process) seq \(.seq)\"] end | @tsv"
}

# sockets prints the times of the last socket-set event that lists
# sockets in DEVICE and of the first after relay-a's delete that lists
# none. dra-voip-node writes one only when a scan finds another set.
sockets() {
  events | jq -s -r --arg b "$device" --arg d "$(mark relay-a-delete)" '
    def s: tostring | .[:-9] + "." + .[-9:];
    [.[] | select(.kind == "socket-set" and .data.block == $b)] |
    first(.[] | select(.realtime / 1e9 > ($d | tonumber) and .data.sockets == [])) as $gone |
    last(.[] | select(.realtime < $gone.realtime and .data.sockets != [])) as $seen |
    "\($seen.realtime | s)\t\($gone.realtime | s)"'
}

# mark NAME prints the time handover.sh recorded for NAME.
mark() {
  awk -F '\t' -v n="$1" '$1 == n {print $2; exit}' "$out/marks.tsv"
}

# ng CALL COMMAND prints the capture time of CALL's first NG request
# COMMAND.
ng() {
  date -u -d "$(jq -r --arg c "$2" 'first(.ngRequests[] | select(.command == $c)) | .at' "$out/$1/run.json")" +%s.%N
}

# rtp CALL FROM TO prints a line for each side of CALL: the side, the
# first and the last RTP packet the relay sent it, how many from FROM to
# TO, and the longest time in ms between two of them that overlaps FROM
# to TO.
rtp() {
  jq -r '.resolved.relayPorts[] | select(.component == "rtp") | "\(.ua) \(.port)"' "$out/$1/run.json" |
    while read -r ua port; do
      tcpdump -n -tt -r "$out/$1/capture/bridge.pcap" "udp and src port $port" 2>/dev/null |
        awk -v ua="$ua" -v from="$2" -v to="$3" '{t = $1}
          t >= from && t <= to {n++}
          p != "" && t >= from && p <= to && t - p > g {g = t - p}
          first == "" {first = t}
          {p = t}
          END {printf "%s %s %s %d %.1f\n", ua, first, p, n, g * 1000}'
    done
}

# reads WHAT prints from the last request that read relay-b's WHAT unset
# to the reply that first read it set, and what it read.
reads() {
  awk -F '\t' -v w="$1" '$1 == w && $4 == "-" {from = $2} $1 == w && $4 != "-" {print from, $3, $4; exit}' \
    "$out/relay-b-reads.tsv"
}

# rtpengine CALL COMMAND prints when RTPengine in CALL's relay received
# its first NG request COMMAND.
rtpengine() {
  sed -n "s/^\[\([0-9.]*\)\] .*Received command '$2'.*/\1/p" "$out/$1.log" | head -n 1
}

{
  printf 'step\tfrom\tto\tclock\tsource\n'
  event relay-a-prepared 'select(.kind == "prepare-result" and .data.claim == $a and .data.cdiID != null)'
  event relay-a-epoch 'select(.kind == "authorize-result" and .data.claim == $a and .data.result == "OK")'
  row relay-b-pending "$(mark relay-b-pending)" "" "$host" \
    "$(jq -r '.status.conditions[] | select(.type == "PodScheduled") | "\(.reason): \(.message)"' "$out/relay-b-pending.json")"
  row relay-b-prepare - - - "not called: relay-b's claim had no device while relay-a held it"
  row relay-b-authorize - - - "not called: relay-b had no container while relay-a held its block"

  answer=$(ng call-a answer) bye=$(ng call-a delete)
  row call-a-answer "$answer" "" "$capture" "NG answer"
  row relay-a-identity-before "$(mark identity-before)" "" "$host" "$(paste -sd ';' "$out/identity-before.txt")"
  row node-delete "$(mark node-delete)" "" "$host" "kubectl delete of the worker's dra-voip-node Pod"
  event node-old-stop 'select(.kind == "stop")'
  event node-next-start 'select(.process != $all[0].process)'
  row node-ready "$(mark node-ready)" "" "$host" "kubectl wait: the next dra-voip-node Pod is Ready"
  row relay-a-identity-after "$(mark identity-after)" "" "$host" "$(paste -sd ';' "$out/identity-after.txt")"
  row call-a-media-in-restart "$(mark node-delete)" "$(mark node-ready)" "$capture" \
    "$(rtp call-a "$(mark node-delete)" "$(mark node-ready)" | awk '{printf "%sto %s: %d RTP packets, longest gap %s ms", s, $1, $4, $5; s = "; "}')"
  row call-a-bye "$bye" "" "$capture" "NG delete"
  row call-a-last-forwarded "$(rtp call-a "$answer" "$bye" | sort -k3 | tail -n 1 | cut -d' ' -f3)" "" "$capture" \
    "the relay's last RTP to either side"

  row relay-a-delete "$(mark relay-a-delete)" "" "$host" "kubectl delete of relay-a"
  event block-cleaning 'select(.kind == "block-state" and .data.block == $b and .data.from == "Starting" and .data.to == "Cleaning")'
  event block-cooling 'select(.kind == "block-state" and .data.block == $b and .data.to == "Cooling")'
  read -r from to < <(sockets) || true
  row relay-a-sockets-released "$from" "$to" "CLOCK_REALTIME of dra-voip-node" \
    "the last socket-set event with sockets in the block and the first without"
  event relay-a-unprepared 'select(.kind == "unprepare-result" and .data.claim == $a)'
  event block-available 'select(.kind == "block-state" and .data.block == $b and .data.from == "Cooling" and .data.to == "Available")'
  read -r from to dev < <(reads claim) || true
  row relay-b-allocated "$from" "$to" "$host" "relay-b's ResourceClaim read again and again: $dev"
  read -r from to node < <(reads pod) || true
  row relay-b-bound "$from" "$to" "$host" "relay-b's spec.nodeName read again and again: $node"
  prepared=$(event relay-b-prepared 'select(.kind == "prepare-result" and .data.claim == $c and .data.cdiID != null)')
  epoch=$(event relay-b-epoch 'select(.kind == "authorize-result" and .data.claim == $c and .data.result == "OK")')
  echo "$prepared"
  row relay-b-gate-bound "$(cut -f2 <<<"$prepared")" "$(cut -f2 <<<"$epoch")" "CLOCK_REALTIME of dra-voip-node" \
    "after the Prepare and before AuthorizeStart, which found the gate held by voip-relay"
  echo "$epoch"
  row relay-b-confirm-start - - - "not sent: the demo's relays run RTPengine without ConfirmStart"

  answer=$(ng call-b answer)
  row call-b-offer "$(rtpengine relay-b offer)" "" "CLOCK_REALTIME of RTPengine" "the offer that opens the call's media ports"
  row call-b-answer "$answer" "" "$capture" "NG answer"
  row call-b-media "$(rtp call-b "$answer" "$(ng call-b delete)" | sort -k2 | tail -n 1 | cut -d' ' -f2)" "" "$capture" \
    "the later of the relay's first RTP to each side"
} >"$out/timeline.tsv"

# Three steps never happen in the demo.
awk -F '\t' '
  NR > 1 && $1 !~ /^relay-b-(prepare|authorize|confirm-start)$/ && ($2 == "-" || $3 == "-") {
    print "timeline.sh: " $1 " has no time" >"/dev/stderr"
    bad = 1
  }
  NR > 1 { t[$1] = $2 + 0 }
  END {
    if (!(t["call-a-answer"] < t["node-delete"] && t["node-delete"] <= t["node-ready"] &&
      t["node-ready"] <= t["relay-a-identity-after"] && t["relay-a-identity-after"] < t["call-a-bye"])) {
      print "timeline.sh: the restart of dra-voip-node did not fall inside the call through relay-a" >"/dev/stderr"
      bad = 1
    }
    exit bad
  }' "$out/timeline.tsv"
