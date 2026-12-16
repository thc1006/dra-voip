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

# Usage: hack/demo/timeline_test.sh
#
# Runs hack/demo/timeline.sh on the records of a made-up run of
# hack/demo/handover.sh, with a fake tcpdump that prints the relay's RTP
# to each side, and compares each step of timeline.tsv with the one the
# records give. The relay's RTP to ua-b stops for 0.5 s during the
# restart of dra-voip-node. Then it takes out or moves a step and wants
# timeline.sh to fail.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
o=$tmp/out
mkdir -p "$o/summary" "$o/call-a" "$o/call-b" "$tmp/bin"

# ev PROCESS SEQ SECONDS KIND DATA: an event line at SECONDS after
# 1800000000 on both clocks.
ev() {
  printf 'dravoip-event {"seq": %s, "process": "%s", "bootID": "b1", "boottime": %s, "realtime": %s, "kind": "%s", "data": %s}\n' \
    "$2" "$1" "$((5000 + $3))000000000" "$((1800000000 + $3))000000000" "$4" "$5"
}
{
  echo "a log line"
  ev P1 1 0 self-check '{}'
  # A scan before relay-a holds the block; the release comes after its delete.
  ev P1 2 5 socket-set '{"block": "d1", "sockets": []}'
  ev P1 3 10 prepare-result '{"claim": "ua", "cdiID": "x"}'
  ev P1 4 11 authorize-result '{"claim": "ua", "result": "OK", "epoch": "e1"}'
  ev P1 5 30 stop '{}'
} >"$o/summary/node-w-old.log"
{
  ev P2 1 31 self-check '{}'
  ev P2 2 35 socket-set '{"block": "d1", "sockets": [{"inode": 7}]}'
  ev P2 3 50 block-state '{"block": "d1", "from": "Starting", "to": "Cleaning"}'
  ev P2 4 51 block-state '{"block": "d1", "from": "Cleaning", "to": "Cooling"}'
  ev P2 5 52 socket-set '{"block": "d1", "sockets": []}'
  ev P2 6 53 unprepare-result '{"claim": "ua"}'
  ev P2 7 80 block-state '{"block": "d1", "from": "Cooling", "to": "Available"}'
  ev P2 8 81 prepare-result '{"claim": "ub", "cdiID": null}'
  ev P2 9 82 prepare-result '{"claim": "ub", "cdiID": "y"}'
  ev P2 10 83 authorize-result '{"claim": "ub", "result": "OK", "epoch": "e2"}'
} >"$o/summary/node-w.log"
printf '%s\t%s\n' relay-b-pending 1800000005.5 identity-before 1800000025.0 node-delete 1800000026.0 \
  node-ready 1800000033.0 identity-after 1800000034.0 relay-a-delete 1800000049.0 >"$o/marks.tsv"
printf '%s\t%s\t%s\t%s\n' claim 1800000079.9 1800000080.0 - pod 1800000080.0 1800000080.1 - \
  claim 1800000080.1 1800000080.3 d1 pod 1800000080.3 1800000080.4 - \
  claim 1800000080.4 1800000080.5 d1 pod 1800000080.5 1800000080.6 w >"$o/relay-b-reads.tsv"
printf '%s\n' "epoch e1 abc" "relay 100 5" "gate 7" | tee "$o/identity-before.txt" >"$o/identity-after.txt"
echo '{"status": {"conditions": [{"type": "PodScheduled", "reason": "Unschedulable",
  "message": "0/3 nodes are available: 1 cannot allocate all claims."}]}}' >"$o/relay-b-pending.json"
echo "[1800000089.500000] INFO: [c]: [control] Received command 'offer' from 127.0.0.1:1" >"$o/relay-b.log"
# call-a lasts from 20.5 to 60.5 s, call-b from 90 to 110 s; each offer
# comes 0.4 s before its answer.
run_json() { # FILE OFFER ANSWER DELETE PORT_A PORT_B
  echo "{\"ngRequests\": [{\"command\": \"offer\", \"at\": \"$2\"}, {\"command\": \"answer\", \"at\": \"$3\"},
    {\"command\": \"delete\", \"at\": \"$4\"}], \"resolved\": {\"relayPorts\": [
    {\"ua\": \"ua-a\", \"component\": \"rtp\", \"port\": $5}, {\"ua\": \"ua-b\", \"component\": \"rtp\", \"port\": $6}]}}" >"$1"
}
run_json "$o/call-a/run.json" 2027-01-15T08:00:20.1Z 2027-01-15T08:00:20.5Z 2027-01-15T08:01:00.5Z 20232 20024
run_json "$o/call-b/run.json" 2027-01-15T08:01:29.6Z 2027-01-15T08:01:30Z 2027-01-15T08:01:50Z 20100 20300

# The relay sends RTP every 20 ms; in call-a not to ua-a from 22 to 23 s,
# before the restart, and not to ua-b from 28 to 28.5 s, during it.
cat >"$tmp/bin/tcpdump" <<'EOF'
#!/usr/bin/env bash
case "$4 ${*: -1}" in
  */call-a/*" 20232") seq -f '%.2f IP 10.0.0.3.20232 > 10.0.0.21.4000: UDP' 1800000020.60 0.02 1800000060.40 |
    awk '$1 <= 1800000022.00 || $1 >= 1800000023.00' ;;
  */call-a/*" 20024") seq -f '%.2f IP 10.0.0.3.20024 > 10.0.0.22.4000: UDP' 1800000020.60 0.02 1800000060.40 |
    awk '$1 <= 1800000028.00 || $1 >= 1800000028.50' ;;
  */call-b/*" 20100") seq -f '%.2f IP 10.0.0.3.20100 > 10.0.0.21.4000: UDP' 1800000090.10 0.02 1800000109.90 ;;
  */call-b/*" 20300") seq -f '%.2f IP 10.0.0.3.20300 > 10.0.0.22.4000: UDP' 1800000090.30 0.02 1800000109.90 ;;
esac
EOF
chmod +x "$tmp/bin/tcpdump"

fails=0 passes=0
PATH=$tmp/bin:$PATH "$hack/timeline.sh" "$o" w d1 ua ub || {
  echo "FAIL timeline.sh exits $?"
  exit 1
}
# want STEP FROM TO CLOCK SOURCE: timeline.tsv has the step as given; the
# clock and source are glob patterns.
want() {
  local got
  got=$(awk -F '\t' -v s="$1" '$1 == s' "$o/timeline.tsv")
  # shellcheck disable=SC2053 # the clock and source are patterns
  if [[ $got == "$1"$'\t'"$2"$'\t'"$3"$'\t'$4$'\t'$5 ]]; then
    passes=$((passes + 1))
  else
    fails=$((fails + 1))
    printf 'FAIL %s\n    got:  %s\n    want: %s\n' "$1" "$got" "$1 $2 $3 $4 $5"
  fi
}
node="CLOCK_REALTIME of dra-voip-node, CLOCK_BOOTTIME"
host="CLOCK_REALTIME of handover.sh"
capture="CLOCK_REALTIME of tcpdump*"
want relay-a-prepared 1800000010.000000000 1800000010.000000000 "$node 5010.000000000" "prepare-result *process P1 seq 3"
want relay-a-epoch 1800000011.000000000 1800000011.000000000 "$node 5011.000000000" "authorize-result *"
want relay-b-pending 1800000005.5 1800000005.5 "$host" "Unschedulable: 0/3 nodes are available: 1 cannot allocate all claims."
want relay-b-prepare - - - "not called*"
want relay-b-authorize - - - "not called*"
want call-a-answer 1800000020.500000000 1800000020.500000000 "$capture" "NG answer"
want relay-a-identity-before 1800000025.0 1800000025.0 "$host" "epoch e1 abc;relay 100 5;gate 7"
want node-delete 1800000026.0 1800000026.0 "$host" "*"
want node-old-stop 1800000030.000000000 1800000030.000000000 "$node 5030.000000000" "stop {}, process P1 seq 5"
want node-next-start 1800000031.000000000 1800000031.000000000 "$node 5031.000000000" "self-check {}, process P2 seq 1"
want node-ready 1800000033.0 1800000033.0 "$host" "*"
want relay-a-identity-after 1800000034.0 1800000034.0 "$host" "epoch e1 abc;relay 100 5;gate 7"
want call-a-media-in-restart 1800000026.0 1800000033.0 "$capture" \
  "to ua-a: 351 RTP packets, longest gap 20.0 ms; to ua-b: 327 RTP packets, longest gap 500.0 ms"
want call-a-bye 1800000060.500000000 1800000060.500000000 "$capture" "NG delete"
want call-a-last-forwarded 1800000060.40 1800000060.40 "$capture" "*"
want relay-a-delete 1800000049.0 1800000049.0 "$host" "*"
want block-cleaning 1800000050.000000000 1800000050.000000000 "$node 5050.000000000" "block-state *Cleaning*"
want block-cooling 1800000051.000000000 1800000051.000000000 "$node 5051.000000000" "block-state *Cooling*"
want relay-a-sockets-released 1800000035.000000000 1800000052.000000000 "CLOCK_REALTIME of dra-voip-node" "*"
want relay-a-unprepared 1800000053.000000000 1800000053.000000000 "$node 5053.000000000" "unprepare-result *"
want block-available 1800000080.000000000 1800000080.000000000 "$node 5080.000000000" "block-state *Available*"
want relay-b-allocated 1800000079.9 1800000080.3 "$host" "*: d1"
want relay-b-bound 1800000080.3 1800000080.6 "$host" "*: w"
want relay-b-prepared 1800000082.000000000 1800000082.000000000 "$node 5082.000000000" "prepare-result *seq 9"
want relay-b-gate-bound 1800000082.000000000 1800000083.000000000 "CLOCK_REALTIME of dra-voip-node" "*"
want relay-b-epoch 1800000083.000000000 1800000083.000000000 "$node 5083.000000000" "authorize-result *"
want relay-b-confirm-start - - - "not sent*"
want call-b-offer 1800000089.500000 1800000089.500000 "CLOCK_REALTIME of RTPengine" "*"
want call-b-answer 1800000090.000000000 1800000090.000000000 "$capture" "NG answer"
want call-b-media 1800000090.30 1800000090.30 "$capture" "*"
if (($(wc -l <"$o/timeline.tsv") != passes + fails + 1)); then
  fails=$((fails + 1))
  echo "FAIL timeline.tsv has $(wc -l <"$o/timeline.tsv") lines, want a header and $((passes + fails - 1)) steps"
fi

# refused WHY SED: timeline.sh fails and says WHY when SED edits marks.tsv.
refused() {
  local d=$tmp/refused err
  rm -rf "$d" && cp -r "$o" "$d" && sed -i "$2" "$d/marks.tsv"
  if err=$(PATH=$tmp/bin:$PATH "$hack/timeline.sh" "$d" w d1 ua ub 2>&1 >/dev/null); then
    fails=$((fails + 1))
    echo "FAIL timeline.sh passed when $1"
  elif [[ $err != *"$1"* ]]; then
    fails=$((fails + 1))
    printf 'FAIL timeline.sh said %s, want %s\n' "$err" "$1"
  else
    passes=$((passes + 1))
  fi
}
refused "relay-a-identity-before has no time" '/^identity-before\t/d'
refused "node-ready has no time" '/^node-ready\t/d'
late="the restart of dra-voip-node did not fall inside the call"
refused "$late" 's/^node-delete\t.*/node-delete\t1800000020.0/'
refused "$late" 's/^node-ready\t.*/node-ready\t1800000025.5/'
refused "$late" 's/^node-ready\t.*/node-ready\t1800000034.5/'
refused "$late" 's/^identity-after\t.*/identity-after\t1800000061.0/'

if ((fails)); then
  echo "timeline_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "timeline_test: $passes checks passed"
