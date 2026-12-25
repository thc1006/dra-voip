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
# podman, and fails within its bound on one that ignores SIGINT; and that
# scans runs ss with PROC_ROOT=/proc. Set VERBOSE=1 to print passing
# checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name"
  fi
}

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

# One UDP datagram from 10.0.0.5:5060 to 10.0.0.4:25001 in a pcap file,
# with an NG offer's Call-ID, which a UA may start with "-".
# tcpdump reads it, as sharedip.sh does; without tcpdump the check is skipped.
if command -v tcpdump >/dev/null; then
  mkdir -p "$tmp/ng"
  payload='d7:call-id11:-Vo4a2B9c1D7:command5:offere'
  len=$((42 + ${#payload}))
  byte() { printf '\\x%02x' "$1"; }
  {
    printf '\xd4\xc3\xb2\xa1\x02\0\x04\0\0\0\0\0\0\0\0\0\xff\xff\0\0\x01\0\0\0'
    printf '\0\0\0\0\0\0\0\0%b\0\0\0%b\0\0\0' "$(byte "$len")" "$(byte "$len")"
    printf '\0\0\0\0\0\x01\0\0\0\0\0\x02\x08\0'
    printf '\x45\0\0%b\0\0\x40\0\x40\x11\0\0\x0a\0\0\x05\x0a\0\0\x04' "$(byte $((len - 14)))"
    printf '\x13\xc4\x61\xa9\0%b\0\0%s' "$(byte $((len - 34)))" "$payload"
  } >"$tmp/ng/worker.pcap"
  # shellcheck disable=SC2016 # expanded by the inner shell
  counts=$(env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    echo "$(ng 10.0.0.5 "{\"gate\": 25001}" -Vo4a2B9c1D) $(ng 10.0.0.5 "{\"gate\": 25002}" -Vo4a2B9c1D)"' ng "$hack/sharedip.sh" "$tmp/ng" 2>&1)
  check "ng counts a Call-ID that starts with - at its gate and not at another" test "$counts" == "1 0"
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
