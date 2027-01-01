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

# Usage: hack/demo/sharedip_test.sh
#
# Checks, in a shell that sources hack/demo/sharedip.sh: that end_run,
# its EXIT trap, runs demo.sh's finish, which deletes the cluster,
# whatever stop_capture returns, with the status the run ended with;
# that ng counts the NG requests with a Call-ID that starts with "-" in a
# capture written here; that stop_capture stops the capture without
# podman, and fails within its bound on one that ignores SIGINT; that
# scans runs ss with PROC_ROOT=/proc; and what scanned, packets and sdp
# make of sockets and captures written here. Set VERBOSE=1 to print
# passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/../lib/selftest.sh"

# end STOP STATUS: a run that exits with STATUS, under end_run with a
# stop_capture that returns STOP. It sets rc to the shell's exit status
# and saw to the status finish read, or to nothing.
end() {
  rm -rf "$tmp/out" && mkdir "$tmp/out"
  rc=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    stop=$3 status=$4
    . "$1" "$2"
    stop_capture() { return "$stop"; }
    finish() {
      local rc=$?
      echo "$rc" >"$out/finish"
      exit "$rc"
    }
    trap end_run EXIT
    exit "$status"' end "$hack/sharedip.sh" "$tmp/out" "$1" "$2" >/dev/null 2>&1 || rc=$?
  saw=$(cat "$tmp/out/finish" 2>/dev/null) || saw=
}

end 1 3
check "a failing stop_capture still runs finish" test "$saw" == 3
check "a failing run keeps its status" test "$rc" -eq 3
end 0 4
check "finish gets the failing run's status" test "$saw" == 4
end 1 0
check "a passing run with a failing stop_capture passes finish 0" test "$saw" == 0
check "a passing run exits 0" test "$rc" -eq 0

# ng READ [GREP]: ng with a tcpdump that prints nothing and returns READ,
# and a grep that returns GREP if given. It sets count to what ng printed
# and status to its status.
ng_read() {
  status=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  count=$(env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    read=$3 grep=$4
    . "$1" "$2"
    tcpdump() { return "$read"; }
    if [[ -n $grep ]]; then grep() { return "$grep"; }; fi
    ng 10.0.0.5 "{\"gate\": 25002}" -Vo4a2B9c1D' ng "$hack/sharedip.sh" "$tmp/read" "$1" "${2:-}" 2>/dev/null) || status=$?
}

mkdir -p "$tmp/read"
: >"$tmp/read/worker.pcap"
ng_read 0
check "ng counts 0 for a read without the Call-ID" test "$status/$count" == 0/0
ng_read 44
check "ng fails when tcpdump cannot read the capture" test "$status" -eq 44
ng_read 0 2
check "ng fails when grep fails" test "$status" -ne 0

# run FUNCTION ARG... runs FUNCTION of sharedip.sh with OUT_DIR $tmp/calls.
# It sets status to its status and got to what it printed.
run() {
  status=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  got=$(env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    "${@:3}"' run "$hack/sharedip.sh" "$tmp/calls" "$@" 2>/dev/null) || status=$?
}

# Two relays on 10.0.0.4. good is a scan in which each has two media
# sockets, its gate, its backend listener and a connection to it.
mkdir -p "$tmp/calls/calls/capture"
echo '[{"pod": "relay-a", "ip": "10.0.0.4", "gate": 25001, "backend": 2223, "mediaFirst": 20000, "mediaLast": 20099},
  {"pod": "relay-b", "ip": "10.0.0.4", "gate": 25002, "backend": 2224, "mediaFirst": 20100, "mediaLast": 20199}]' >"$tmp/calls/blocks.json"
sockets() { # RELAY GATE BACKEND MEDIA...
  local p
  for p in "$2" "${@:4}"; do echo "$1 udp UNCONN 10.0.0.4:$p 0.0.0.0:* x"; done
  echo "$1 tcp LISTEN 127.0.0.1:$3 0.0.0.0:* x"
  echo "$1 tcp ESTAB 127.0.0.1:$3 127.0.0.1:40000 x"
  echo "$1 tcp ESTAB 127.0.0.1:40000 127.0.0.1:$3 x"
}
good=$(echo "scan 1" && sockets relay-a 25001 2223 20000 20099 && sockets relay-b 25002 2224 20100 20199)

# scan NAME WANT SED MIN: scanned, with MIN, on good and then good changed
# by SED, returns and prints WANT.
scan() {
  { echo "$good" && sed "$3" <<<"$good"; } >"$tmp/calls/sockets.txt"
  run scanned "$tmp/calls/sockets.txt" "$4"
  check "scanned $1" test "$status/$got" == "$2"
}
scan "counts the scans with each relay's media" 0/2 '' 2
scan "leaves out a scan in which one relay lacks media" 0/1 '/:20199 /d' 2
scan "fails when no scan has the media" 1/0 '' 3
scan "fails on the port before a relay's media ports" 1/2 '1a relay-b udp UNCONN 10.0.0.4:20099 0.0.0.0:* x' 2
scan "fails on the port after a relay's media ports" 1/2 '1a relay-a udp UNCONN 10.0.0.4:20100 0.0.0.0:* x' 2
scan "fails on a media port of another address" 1/2 '1a relay-a udp UNCONN 0.0.0.0:20001 0.0.0.0:* x' 2
scan "fails on a second gate socket" 1/2 '/:25002 /p' 2
scan "fails without a gate socket" 1/2 '/:25002 /d' 2
scan "fails on a gate socket on every address" 1/2 's/10.0.0.4:25002 /0.0.0.0:25002 /' 2
scan "fails without a backend listener" 1/2 '/LISTEN 127.0.0.1:2224 /d' 2
scan "fails on a backend that listens on every address" 1/2 's/LISTEN 127.0.0.1:2223 /LISTEN 0.0.0.0:2223 /' 2
scan "fails on a second backend listener" 1/2 '/LISTEN 127.0.0.1:2224 /p' 2
scan "fails on a connection to the other relay's backend" 1/2 '1a relay-a tcp ESTAB 127.0.0.1:40001 127.0.0.1:2224 x' 2

# udp SRC PORT DST PORT PAYLOAD prints a pcap record of one UDP datagram
# from 10.0.0.SRC to 10.0.0.DST; PAYLOAD has at most 213 bytes.
byte() { printf '\\x%02x' "$@"; }
udp() {
  local len=$((42 + ${#5}))
  printf '\0\0\0\0\0\0\0\0%b\0\0\0%b\0\0\0' "$(byte "$len")" "$(byte "$len")"
  printf '\0\0\0\0\0\x01\0\0\0\0\0\x02\x08\0'
  printf '\x45\0\0%b\0\0\x40\0\x40\x11\0\0\x0a\0\0%b\x0a\0\0%b' "$(byte $((len - 14)))" "$(byte "$1")" "$(byte "$3")"
  printf '%b\0%b\0\0%s' "$(byte $(($2 >> 8)) $(($2 & 255)) $(($4 >> 8)) $(($4 & 255)))" "$(byte $((len - 34)))" "$5"
}
pcap_header() { printf '\xd4\xc3\xb2\xa1\x02\0\x04\0\0\0\0\0\0\0\0\0\xff\xff\0\0\x01\0\0\0'; }

# tcpdump reads the captures, as sharedip.sh does; without tcpdump the
# checks are skipped. A UA may start a Call-ID with "-".
if command -v tcpdump >/dev/null; then
  mkdir -p "$tmp/ng"
  { pcap_header && udp 5 5060 4 25001 'd7:call-id11:-Vo4a2B9c1D7:command5:offere'; } >"$tmp/ng/worker.pcap"
  # shellcheck disable=SC2016 # expanded by the inner shell
  counts=$(env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    echo "$(ng 10.0.0.5 "{\"gate\": 25001}" -Vo4a2B9c1D) $(ng 10.0.0.5 "{\"gate\": 25002}" -Vo4a2B9c1D)"' ng "$hack/sharedip.sh" "$tmp/ng" 2>&1)
  check "ng counts a Call-ID that starts with - at its gate and not at another" test "$counts" == "1 0"

  # ua-a, 10.0.0.21, sends relay-a two packets and gets one.
  { pcap_header && udp 21 4000 4 20010 x && udp 21 4000 4 20010 x &&
    udp 4 20010 21 4000 x && udp 22 4000 4 20110 x; } >"$tmp/calls/worker.pcap"
  run packets "host 10.0.0.21 and host 10.0.0.4 and portrange 20000-20099"
  check "packets counts both directions of a call" test "$status/$got" == 0/3
  run packets "host 10.0.0.21 and portrange 20100-20199"
  check "packets counts 0 where none match" test "$status/$got" == 0/0

  # The blocks of a nightly run: relay-b's holds 4000 and 4001, the ports
  # ua-a and ua-b send from.
  relay='{"ip": "10.0.0.4"}'
  { pcap_header && udp 21 4000 4 3000 x && udp 4 3000 21 4000 x && udp 21 4001 4 3001 x &&
    udp 22 4000 4 3002 x && udp 23 4000 4 3700 x && udp 4 3700 23 4000 x; } >"$tmp/calls/worker.pcap"
  run block_packets 10.0.0.21 10.0.0.22 "$relay" "portrange 2986-3461"
  check "block_packets counts a call at its own relay" test "$status/$got" == 0/4
  run block_packets 10.0.0.21 10.0.0.22 "$relay" "portrange 3652-4087" "port 16826"
  check "block_packets leaves out a UA port that is in the other block" test "$status/$got" == 0/0
  { udp 21 4000 4 3700 x && udp 4 3702 22 4000 x && udp 22 4000 4 16826 x; } >>"$tmp/calls/worker.pcap"
  run block_packets 10.0.0.21 10.0.0.22 "$relay" "portrange 3652-4087" "port 16826"
  check "block_packets counts a call's packets to and from the other relay" test "$status/$got" == 0/3
  : >"$tmp/calls/worker.pcap"
  run packets udp
  check "packets fails on a capture it cannot read" test "$status" -ne 0

  # Kamailio, 10.0.0.5, sends ua-a an SDP twice, one with a second c= line
  # after m= and a reply without SDP; ua-b gets another, ua-a sends one,
  # and ua-b sends ua-a one.
  sdp=$'INVITE x\r\n\r\nc=IN IP4 10.0.0.4\r\nm=audio 20010 RTP/AVP 0\r\n'
  { pcap_header && udp 5 5060 21 5060 "$sdp" && udp 5 5060 21 5060 "$sdp" &&
    udp 5 5060 21 5060 $'SIP/2.0 200 OK\r\n\r\nc=IN IP4 10.0.0.9\r\nm=audio 20012 RTP/AVP 0\r\nc=IN IP4 10.0.0.4\r\n' &&
    udp 5 5060 21 5060 $'SIP/2.0 100 Trying\r\n\r\n' && udp 5 5060 22 5060 "${sdp/20010/20014}" &&
    udp 21 5060 5 5060 "${sdp/20010/4000}" && udp 22 5060 21 5060 "${sdp/20010/4002}"; } >"$tmp/calls/calls/capture/bridge.pcap"
  run sdp 10.0.0.5 10.0.0.21
  check "sdp prints each address that one host sent the other" test "$status/$got" == $'0/10.0.0.4:20010\n10.0.0.4:20012'
  run sdp 10.0.0.5 10.0.0.23
  check "sdp prints nothing where no SDP was sent" test "$status/$got" == 0/
fi

# stop_capture signals tcpdump itself: a podman whose unshare kill fails,
# as AppArmor makes it fail, must not keep the capture running. The fake
# capture is python3, which sets its own SIGINT handler as tcpdump does (a
# background shell would ignore SIGINT), and records the signal.
mkdir -p "$tmp/stop/bin" "$tmp/stop/out"
printf '#!/bin/sh\necho "$*" >>"%s"\nexit 1\n' "$tmp/stop/podman.args" >"$tmp/stop/bin/podman"
chmod +x "$tmp/stop/bin/podman"
cat >"$tmp/stop/capture.py" <<'PY'
import os, signal, sys, time
def stop(*_):
    open(sys.argv[1] + "/signal", "w").write("int")
    sys.exit(0)
signal.signal(signal.SIGINT, stop)
open(sys.argv[1] + "/worker-tcpdump.pid", "w").write(str(os.getpid()))
time.sleep(30)
PY
# shellcheck disable=SC2016 # expanded by the inner shell
stopped=$(PATH="$tmp/stop/bin:$PATH" env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER timeout -k 5 40 bash -c '
  set -o errexit -o nounset -o pipefail
  . "$1" "$2"
  python3 "$3" "$2" >/dev/null 2>&1 &
  capture=$!
  until [[ -s $2/worker-tcpdump.pid ]]; do sleep 0.1; done
  stop_capture && echo stopped' stop "$hack/sharedip.sh" "$tmp/stop/out" "$tmp/stop/capture.py" 2>&1) || true
check "stop_capture stops the capture with its own SIGINT" test "$stopped" == stopped
check "the capture got SIGINT" test "$(cat "$tmp/stop/out/signal" 2>/dev/null)" == int
check "stop_capture does not run podman" test ! -e "$tmp/stop/podman.args"

# A capture that ignores SIGINT; stop_capture's bound is lowered to 1 s.
mkdir -p "$tmp/stuck"
sed 's/signal.signal(signal.SIGINT, stop)/signal.signal(signal.SIGINT, signal.SIG_IGN)/' "$tmp/stop/capture.py" >"$tmp/stuck/capture.py"
# shellcheck disable=SC2016 # expanded by the inner shell
stuck=$(env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER timeout -k 5 20 bash -c '
  set -o errexit -o nounset -o pipefail
  . "$1" "$2"
  stop_tries=5
  python3 "$3" "$2" >/dev/null 2>&1 &
  capture=$!
  until [[ -s $2/worker-tcpdump.pid ]]; do sleep 0.1; done
  start=${EPOCHREALTIME/./} rc=0
  stop_capture 2>"$2/err" || rc=$?
  kill -KILL "$capture"
  echo "$rc $(((${EPOCHREALTIME/./} - start) / 1000))"' stuck "$hack/sharedip.sh" "$tmp/stuck" "$tmp/stuck/capture.py") || true
check "stop_capture fails on a capture that ignores SIGINT" test "${stuck% *}" == 1
check "stop_capture says the capture did not stop" grep -qF "did not stop within 1 s of SIGINT" "$tmp/stuck/err"
check "stop_capture returns within its bound" test "${stuck#* }" -lt 3000

# scans runs ss with PROC_ROOT=/proc. The fake podman runs the worker's
# script here, crictl names this shell as relay-a's process, and ss lists
# a socket of it only with PROC_ROOT=/proc.
mkdir -p "$tmp/scan/bin"
printf '#!/bin/sh\nshift 2\nexec "$@"\n' >"$tmp/scan/bin/podman"
printf '#!/bin/sh\necho %s\n' "$$" >"$tmp/scan/bin/crictl"
cat >"$tmp/scan/bin/ss" <<EOF
#!/bin/sh
[ "\$PROC_ROOT" = /proc ] && echo 'udp UNCONN 0 0 10.0.0.4:25001 0.0.0.0:* users:(("x",pid=$$,fd=3))'
EOF
chmod +x "$tmp/scan/bin/podman" "$tmp/scan/bin/crictl" "$tmp/scan/bin/ss"
# shellcheck disable=SC2016 # expanded by the inner shell
scan=$(PATH="$tmp/scan/bin:$PATH" env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
  set -o errexit -o nounset -o pipefail
  . "$1" "$2"
  relays=("{\"pod\": \"relay-a\", \"container\": \"containerd://c1\"}")
  scans 1' scans "$hack/sharedip.sh" "$tmp/scan" 2>&1 | sed 1d) || true
check "scans lists relay-a's socket from ss with PROC_ROOT=/proc" test "$scan" == \
  "relay-a udp UNCONN 10.0.0.4:25001 0.0.0.0:* $(cat "/proc/$$/comm")"

if ((fails)); then
  echo "sharedip_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "sharedip_test: $passes checks passed"
