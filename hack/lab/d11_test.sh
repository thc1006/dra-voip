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

# d11_test.sh checks what d11.sh refuses before it touches the lab.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0
# refused runs d11.sh with its arguments and wants exit status 2, the
# usage, and nothing made in OUT.
refused() {
  local rc=0
  LAB_STATE=$T/none "$root/hack/lab/d11.sh" "$@" >"$T/out" 2>&1 || rc=$?
  if ((rc != 2)) || ! grep -q '^usage: d11.sh ' "$T/out" || [[ -e $T/run ]]; then
    echo "FAIL: d11.sh $*: exit $rc, $(cat "$T/out")" >&2
    fails=$((fails + 1))
  fi
}
mkdir "$T/stage"
refused
refused starting "$T/stage"
refused starting "$T/stage" "$T/run" extra
refused restarting "$T/stage" "$T/run"
LAB_PURPOSE=robustness refused starting "$T/stage" "$T/run"

# labctl revert takes the lab lock, as the real one does; the state has
# no build.json, so a run that gets the lock stops at its first record.
H=$T/home
mkdir -p "$H/dra-voip-remote" "$T/state/builds/b1" "$T/state/bin/current"
echo b1 >"$T/state/current"
cat >"$T/state/bin/current/labctl" <<'SH'
#!/bin/bash
exec 8>>"$HOME/.dra-voip-lab.lock"
flock -n 8 || { echo "labctl: the lab is locked ($HOME/.dra-voip-lab.lock)"; exit 1; }
SH
chmod +x "$T/state/bin/current/labctl"
# d11 OUT runs d11.sh's variant starting into OUT and puts its status in rc.
d11() {
  rc=0
  HOME=$H LAB_STATE=$T/state "$root/hack/lab/d11.sh" starting "$T/stage" "$T/$1" >"$T/out" 2>&1 </dev/null || rc=$?
}

# With the lock held elsewhere, also by the revert: 75, QUIET stays.
touch "$H/dra-voip-remote/QUIET"
timeout -k 5 60 flock "$H/.dra-voip-lab.lock" sleep 60 &
holder=$!
for _ in $(seq 50); do
  flock -n "$H/.dra-voip-lab.lock" true || break
  sleep 0.1
done
d11 locked
((rc == 75)) || { echo "FAIL: with the lock held: exit $rc, $(cat "$T/out")" >&2; fails=$((fails + 1)); }
[[ -e $H/dra-voip-remote/QUIET ]] || { echo "FAIL: with the lock held: QUIET removed" >&2; fails=$((fails + 1)); }
kill "$holder"
wait "$holder" || true

# A run that stops keeps QUIET that another set and marks the lab to
# revert; one that set QUIET removes it.
d11 other
[[ -e $H/dra-voip-remote/QUIET ]] || { echo "FAIL: a run removed QUIET that another set" >&2; fails=$((fails + 1)); }
jq -e '.runID == "d11-starting"' "$T/state/builds/b1/needs-revert" >/dev/null ||
  { echo "FAIL: no needs-revert mark, exit $rc, $(cat "$T/out")" >&2; fails=$((fails + 1)); }
rm "$H/dra-voip-remote/QUIET"
d11 own
[[ ! -e $H/dra-voip-remote/QUIET ]] || { echo "FAIL: a run left its own QUIET" >&2; fails=$((fails + 1)); }
# A lab host without dra-voip-remote gets it.
rm -r "$H/dra-voip-remote"
d11 fresh
grep -q 'QUIET set' "$T/fresh/steps.txt" || { echo "FAIL: no dra-voip-remote: exit $rc, $(cat "$T/out")" >&2; fails=$((fails + 1)); }
# A SIGKILL leaves the mark, written before the first record, which
# blocks here on a FIFO in place of build.json.
rm -f "$T/state/builds/b1/needs-revert"
mkfifo "$T/state/builds/b1/build.json"
HOME=$H LAB_STATE=$T/state "$root/hack/lab/d11.sh" starting "$T/stage" "$T/killed" >"$T/out" 2>&1 </dev/null &
g=$!
for _ in $(seq 100); do
  [[ -e $T/state/builds/b1/needs-revert ]] && break
  sleep 0.1
done
kill -KILL "$g"
{ wait "$g"; } 2>/dev/null || true
# Unblock the reader the kill left behind.
# shellcheck disable=SC2016 # $1 is the inner shell's
timeout -k 5 5 sh -c 'echo "{}" >"$1"' sh "$T/state/builds/b1/build.json" || true
jq -e '.runID == "d11-starting"' "$T/state/builds/b1/needs-revert" >/dev/null ||
  { echo "FAIL: no needs-revert mark after a SIGKILL" >&2; fails=$((fails + 1)); }
((fails == 0)) && echo "d11_test.sh: ok"
