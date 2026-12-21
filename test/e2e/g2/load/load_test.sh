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

# Usage: test/e2e/g2/load/load_test.sh [IMAGE]
#
# Runs uac.xml against uas.xml on the loopback of one container of IMAGE
# (default the tagged SIPp image), first 4 calls with pattern 7 media, then
# 4 without, and checks SIPp's outputs: every call succeeded, each media
# call got at least 90 percent of its probes back, and the echo's tag rows
# carry the run's Call-IDs.
# CONTAINER_RUNTIME selects podman (default) or docker.

set -o errexit -o nounset -o pipefail

runtime=${CONTAINER_RUNTIME:-podman}
image=${1:-localhost/dra-voip/sipp:v3.8.1}
here=$(cd "$(dirname "$0")" && pwd)
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
# The image runs as UID 10001.
chmod 0777 "$out"

fails=0
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}

# run NAME MEDIA: 4 calls of 1 s from port 5070 to the UAS on 5080. Once
# the UAC is done, SIGTERM ends the UAS with any call it still waits on;
# SIGUSR1 would wait for those, and two sent at once can merge into one.
run() {
  mkdir -m 0777 "$out/$1"
  # shellcheck disable=SC2016 # expanded by the container's shell
  "$runtime" run --rm --name "dravoip-genload-$1-$$" --network none \
    -v "$here:/load:ro" -v "$out/$1:/out" -w /out "$image" sh -c '
      sipp -sf /load/uas.xml -i 127.0.0.1 -p 5080 -mi 127.0.0.1 \
        -min_rtp_port 31000 -max_rtp_port 31999 -nostdin -timeout 30s -trace_err -error_file uas-err.log \
        -trace_probe_tags -probe_tags_file tags.csv >uas.out 2>&1 &
      uas=$!
      sipp 127.0.0.1:5080 -sf /load/uac.xml -i 127.0.0.1 -p 5070 -mi 127.0.0.1 \
        -min_rtp_port 30000 -max_rtp_port 30999 -nostdin -timeout 30s -key callee 127.0.0.1:5080 \
        -set media "$1" -cid_str "loadtest-$2-%u@%s" -r 4 -m 4 -d 1000 \
        -trace_stat -stf stat.csv -fd 1 -trace_err -error_file uac-err.log -trace_msg -message_file msg.log \
        -trace_rtp_rtt -rtp_rtt_file rtt.csv -rtp_rtt_interval 0 >uac.out 2>&1
      echo $? >uac.rc
      kill "$uas"
      wait "$uas"
      echo $? >uas.rc' sh "$2" "$1"
}

# tags FILE prints the From and To tags of each 200 to an INVITE in
# FILE, the UAC's message log.
tags() {
  awk '{ sub(/\r$/, "") }
    /^UDP message / { got = /received/; ok = 0; next }
    got && /^SIP\/2\.0 200 / { ok = 1 }
    ok && /^From:/ { from = $0; sub(/.*;tag=/, "", from) }
    ok && /^To:/ { to = $0; sub(/.*;tag=/, "", to) }
    ok && /^CSeq: [0-9]+ INVITE$/ { print from, to; ok = 0 }' "$1"
}

# col FILE NAME prints column NAME of each row of a ;-separated FILE.
col() {
  awk -F';' -v n="$2" 'NR == 1 { for (i = 1; i <= NF; i++) if ($i == n) c = i; next } { print $c }' "$1"
}

run media 7
run plain 0

for r in media plain; do
  [[ $(<"$out/$r/uac.rc") == 0 ]] || fail "$r: the UAC exited $(<"$out/$r/uac.rc")"
  [[ $(col "$out/$r/stat.csv" 'SuccessfulCall(C)' | tail -1) == 4 ]] ||
    fail "$r: $(col "$out/$r/stat.csv" 'SuccessfulCall(C)' | tail -1) successful calls, want 4"
  # RTPengine refuses an answer whose To tag is the From tag.
  [[ $(tags "$out/$r/msg.log" | awk 'NF == 2 && $1 != $2' | sort -u | wc -l) == 4 ]] ||
    fail "$r: the 200s do not have 4 To tags apart from their From tags: $(tags "$out/$r/msg.log" | tr '\n' ,)"
done

rtt=$out/media/rtt.csv
[[ $(tail -n +2 "$rtt" | wc -l) == 4 ]] || fail "media: $(tail -n +2 "$rtt" | wc -l) round-trip rows, want 4"
# The echo works for a call when probes come back; a loaded runner's
# loopback may drop one, so 90 percent of them is enough.
awk -F';' 'NR == 1 { for (i = 1; i <= NF; i++) c[$i] = i; next }
  !($c["sent"] > 0 && $c["matched"] > 0 && 10 * $c["matched"] >= 9 * $c["sent"]) {
    print "FAIL: media: call " $c["call"] ": " $c["matched"] " of " $c["sent"] " probes came back"; bad = 1 }
  END { exit bad }' "$rtt" >&2 || fails=$((fails + 1))
diff <(col "$rtt" tag | sort) <(col "$out/media/tags.csv" tag | sort) >&2 ||
  fail "media: the echo's tags are not the sender's"
col "$out/media/tags.csv" call_id | grep -v '^loadtest-media-[1-4]@127\.0\.0\.1$' >&2 &&
  fail "media: a tag row has another Call-ID"
[[ ! -s $out/plain/rtt.csv || $(wc -l <"$out/plain/rtt.csv") == 1 ]] || fail "plain: probes were sent"

if ((fails)); then
  for f in "$out"/*/*.out "$out"/*/*-err.log; do echo "--- $f" && cat "$f"; done >&2
  exit 1
fi
echo "PASS: 4 calls with probes and 4 without, through uac.xml and uas.xml"
