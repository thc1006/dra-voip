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

# g2path_test.sh checks what g2path.sh refuses before it changes the lab.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
T=$(mktemp -d)
holder=
trap '[[ -z $holder ]] || kill "$holder"; rm -rf "$T"' EXIT
fails=0
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}
H=$T/home
export HOME=$H LAB_STATE=$T/state
mkdir -p "$H/dra-voip-remote" "$T/bin" "$T/stage/bin" "$T/stage/images" "$T/stage/chart/files" \
  "$T/state/builds/b1/ssh" "$T/state/bin/current"
echo b1 >"$T/state/current"
touch "$T/state/builds/b1/kubeconfig"

# g2path RUN [ARG...] runs g2path.sh with its stdin closed and puts its
# exit status in rc.
g2path() {
  rc=0
  PATH=$T/bin:$PATH "$root/hack/lab/g2path.sh" "$@" >"$T/out" 2>&1 </dev/null || rc=$?
}

# A usage error exits 2 and makes no OUT.
for args in "" "$T/stage" "$T/stage $T/run extra"; do
  # shellcheck disable=SC2086 # the words are the arguments
  g2path $args
  if ((rc != 2)) || ! grep -q '^usage: g2path.sh ' "$T/out" || [[ -e $T/run ]]; then
    fail "g2path.sh $args: exit $rc, $(cat "$T/out")"
  fi
done
DEMO_SEED=0 g2path "$T/stage" "$T/run"
if ((rc != 2)) || [[ -e $T/run ]]; then fail "seed 0: exit $rc, $(cat "$T/out")"; fi

# labctl revert takes the lab lock, as the real one does.
cat >"$T/state/bin/current/labctl" <<'SH'
#!/bin/bash
exec 8>>"$HOME/.dra-voip-lab.lock"
flock -n 8 || { echo "labctl: the lab is locked ($HOME/.dra-voip-lab.lock)"; exit 1; }
echo "$@" >>"$HOME/reverts"
SH
chmod +x "$T/state/bin/current/labctl"

# A lab lock that another process holds: exit 75, and its QUIET stays.
touch "$H/dra-voip-remote/QUIET"
timeout 60 flock "$H/.dra-voip-lab.lock" sleep 60 &
holder=$!
for _ in $(seq 50); do
  flock -n "$H/.dra-voip-lab.lock" true || break
  sleep 0.1
done
g2path "$T/stage" "$T/run"
((rc == 75)) || fail "with the lock held: exit $rc, $(cat "$T/out")"
[[ -e $H/dra-voip-remote/QUIET ]] || fail "with the lock held: QUIET removed"
grep -q 'the lab is locked' "$T/run/steps.txt" || fail "with the lock held: no step says so"
kill "$holder"
wait "$holder" || true
holder=
rm "$H/dra-voip-remote/QUIET"

((fails == 0)) && echo "g2path_test.sh: ok"
