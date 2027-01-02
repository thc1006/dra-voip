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

# Checks hack/unit-memory.sh with a fake make and a fake cgroup.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/lib/selftest.sh"

cg=$T/cg/user.slice/run.scope
mkdir -p "$cg" "$T/bin"
printf '1:name=systemd:/other\n0::/user.slice/run.scope\n' >"$T/self"
sed "s#/sys/fs/cgroup#$T/cg#g; s#/proc/self/cgroup#$T/self#" "$hack/unit-memory.sh" >"$T/unit-memory.sh"
# The fake make prints $T/make.out, sets the peak to $PEAK, reaches the limit
# of the slice and exits with $RC.
cat >"$T/bin/make" <<'SH'
#!/bin/bash
[[ $* == test ]] || exit 9
cat "$T/make.out"
echo "$PEAK" >"$cg/memory.peak"
printf 'max 3\noom 0\n' >"$cg/../memory.events"
exit "$RC"
SH
chmod +x "$T/bin/make"
export T cg
m=github.com/thc1006/dra-voip/test/e2e/g2
printf '%s\n' "ok  	$m/sip	301.5s" "ok  	$m/sipcase	9s" "ok  	$m/x04	92.1s" "FAIL	$m/x04	93.1s" >"$T/make.out"

# run PEAK RC sets out and rc to what a run gives whose cgroup's peak goes
# to PEAK and whose make test exits with RC.
run() {
  printf 'max 0\noom 0\n' | tee "$cg/memory.events" >"$cg/../memory.events"
  rc=0
  out=$(cd "$hack" && PEAK=$1 RC=$2 PATH=$T/bin:$PATH bash "$T/unit-memory.sh" "$T/log" 2>&1) || rc=$?
}

echo 2048 >"$cg/memory.peak"
echo max >"$cg/memory.max"
echo 800000 100000 >"$cg/cpu.max"
echo 0 >"$cg/memory.swap.max"
echo 9663676416 >"$T/cg/user.slice/memory.max"
echo 8589934592 >"$T/cg/user.slice/memory.high"
run 5368709120 0
((rc == 0)) || fail "a run that passed: exit $rc"
for want in "$cg/cpu.max:800000 100000" "$cg/memory.swap.max:0" "$T/cg/user.slice/memory.max:9663676416" "$T/cg/user.slice/memory.high:8589934592" \
  "$cg/memory.events before: max 0 oom 0" "$cg/memory.events after: max 0 oom 0" \
  "$T/cg/user.slice/memory.events before: max 0 oom 0" "$T/cg/user.slice/memory.events after: max 3 oom 0" \
  "make test: exit 0 after " "memory.peak 5368709120 (5.0GiB), before the run 2048"; do
  [[ $out == *"$want"* ]] || fail "no '$want' in: $out"
done
[[ $out != *"$cg/memory.max:"* ]] || fail "a limit of max is printed: $out"
cmp "$T/make.out" "$T/log" || fail "the log is not the output of make test"
times=$(sed -n '/^make test: exit/,/memory.events after/p' <<<"$out" | grep "$m") || true
[[ $times == "$(grep -v sipcase "$T/make.out")" ]] || fail "the times are: $times"

# The events of a cgroup without limits are printed too, also after a failure.
echo 2048 >"$cg/memory.peak"
rm "$cg/cpu.max" "$cg/memory.swap.max"
run 5368709120 2
if ((rc != 2)) || [[ $out != *"$cg/memory.events after: max 0 oom 0"*"memory.peak 5368709120 "* ]]; then fail "a make test that exits with 2: exit $rc, $out"; fi
run 5368709120 0
if ((rc != 1)) || [[ $out != *"the peak is from before the run"* ]]; then fail "a peak that did not rise: exit $rc, $out"; fi
run 5368709120 2
((rc == 2)) || fail "a failed make test whose peak did not rise: exit $rc"
rm "$cg/memory.peak" "$T/log"
run 5368709120 0
if ((rc == 0)) || [[ -e $T/log ]]; then fail "without memory.peak: exit $rc, or make test ran"; fi

# A LOG that cannot be written ends the script before make test.
echo 2048 >"$cg/memory.peak"
mkdir "$T/log"
run 5368709120 0
if ((rc == 0)) || [[ $(<"$cg/memory.peak") != 2048 ]]; then fail "a LOG that is a directory: exit $rc, or make test ran"; fi

((fails == 0)) && echo "unit-memory_test.sh: ok"
