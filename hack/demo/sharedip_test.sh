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
# whatever stop_capture returns, with the status the run ended with; and
# that ng counts the NG requests with a Call-ID that starts with "-" in a
# capture written here. Set VERBOSE=1 to print passing checks too.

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

if ((fails)); then
  echo "sharedip_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "sharedip_test: $passes checks passed"
