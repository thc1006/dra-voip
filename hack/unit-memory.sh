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

# Usage: hack/unit-memory.sh LOG
#
# Runs make test, with its output in LOG too, and prints the peak memory of
# the cgroup v2 it is called in, with the limits that hold there. To measure
# the unit job, give it a cgroup of its own with the job's limits, and a
# TMPDIR in memory:
#
#   systemd-run --user --scope -p MemoryMax=9G -p MemorySwapMax=0 \
#     -p CPUQuota=800% taskset -c 0-7 \
#     env TMPDIR=/dev/shm hack/unit-memory.sh /tmp/unit.log
#
# The peak counts the page cache, which the kernel drops at a limit. In the
# memory.events of a level, max rises when memory.max is reached, high when
# memory.high is, and oom when memory.max was too low. They count the cgroups
# below too, so above this cgroup other processes show there. Exits with the
# status of make test, or with 1 if that is 0 and the peak is from before
# the run.

set -o errexit -o nounset -o pipefail

log=${1:?usage: hack/unit-memory.sh LOG}
cgroup=/sys/fs/cgroup$(sed -n 's/^0:://p' /proc/self/cgroup)
before=$(<"$cgroup/memory.peak")
echo "commit $(git describe --always --abbrev=64 --exclude='*' --dirty)"
echo "$(nproc) CPUs, GOMAXPROCS ${GOMAXPROCS:-unset}, TMPDIR on $(stat -f -c %T "${TMPDIR:-/tmp}")"
# levels: this cgroup and those above it that have a limit.
levels=()
d=$cgroup
while [[ $d == /sys/fs/cgroup/* ]]; do
  limits=$(grep -s -v '^max' "$d"/{cpu.max,memory.max,memory.high,memory.swap.max}) || true
  if [[ -n $limits ]]; then echo "$limits"; fi
  if [[ -n $limits || $d == "$cgroup" ]]; then levels+=("$d"); fi
  d=${d%/*}
done
events() {
  local d
  for d in "${levels[@]}"; do echo "$d/memory.events $1: $(paste -sd' ' "$d/memory.events")"; done
}
events before

: >"$log"
rc=0
make test 2>&1 | tee "$log" || rc=$?

peak=$(<"$cgroup/memory.peak")
echo "make test: exit $rc after $SECONDS s"
grep -E '^(ok|FAIL)\s+\S+/test/e2e/g2/(sip|x04)\s' "$log" || true
events after
echo "memory.peak $peak ($(numfmt --to=iec-i "$peak")B), before the run $before"
if ((rc == 0 && peak <= before)); then
  echo "unit-memory.sh: the peak is from before the run" >&2
  exit 1
fi
exit "$rc"
