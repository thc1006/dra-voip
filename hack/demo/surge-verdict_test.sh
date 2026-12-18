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

# Usage: hack/demo/surge-verdict_test.sh
#
# Runs hack/demo/surge-verdict.sh on the records of made-up runs: one that
# hands the lock over in order, and one for each way it can fail. Set
# VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0
o=$tmp/out

# ev SEQ SECONDS KIND [DATA]: an event line at SECONDS after 1800000000.
ev() {
  printf 'dravoip-event {"seq": %s, "process": "p", "realtime": %s, "kind": "%s", "data": %s}\n' "$1" "$((1800000000 + $2))000000000" "$3" "${4:-{\}}"
}

# records [NAME=SECONDS...] writes a run whose events are at the times
# given, or the defaults: the old node stops its plugin at 10 and lets go
# at 11, the new one waits from 5, locks at 12 and registers at 13.
records() {
  local unregistered=10 unlock=11 wait=5 lock=12 register=13 a
  for a in "$@"; do local "$a"; done
  rm -rf "$o" && mkdir -p "$o/summary"
  { echo "a log line"; ev 1 1 lock; ev 2 "$unregistered" unregistered; ev 3 "$unlock" unlock; ev 4 12 stop; } >"$o/summary/node-w-old.log"
  {
    if [[ $wait != - ]]; then ev 1 "$wait" lock-wait; fi
    ev 2 "$lock" lock
    ev 3 "$register" register-result
  } >"$o/summary/node-w.log"
  printf '1.0\ttick\n1.0\tdb\tpodold\t10\t7\n1.0\tjournal\tpodrelay\t20\t8\n1.2\ttick\n1.4\ttick\n1.4\tjournal\tpodrelay\t20\t8\n1.4\tdb\tpodnew\t30\t7\n' >"$o/holders-w.tsv"
}

# restarted puts the unregistered and unlock events of an earlier run
# first in the old node's log.
restarted() {
  { ev 0 2 unregistered; ev 0 3 unlock; cat "$o/summary/node-w-old.log"; } >"$o/old.log"
  mv "$o/old.log" "$o/summary/node-w-old.log"
}

# check NAME WANT: the verdict on the records passes if WANT is empty,
# else fails and says WANT.
check() {
  local err rc=0
  err=$("$hack/surge-verdict.sh" "$o" w 2>&1) || rc=$?
  if [[ -z $2 && $rc == 0 ]] || [[ -n $2 && $rc == 1 && $err == *"$2"* ]]; then
    if [[ ${VERBOSE:-} == 1 ]]; then echo "ok: $1"; fi
    return
  fi
  echo "FAIL: $1: rc $rc, $err; want ${2:-a pass}"
  fails=$((fails + 1))
}

records
check "in order" ""
if ! grep -qx $'no-plugin-ms\t3000' "$o/surge-w.tsv" || ! grep -qx $'unlock-to-state-db-open-ms\t1000' "$o/surge-w.tsv"; then
  echo "FAIL: surge.tsv $(cat "$o/surge-w.tsv"), want no-plugin-ms 3000 and unlock-to-state-db-open-ms 1000"
  fails=$((fails + 1))
fi

records
printf '1.2\tdb\tpodold\t10\t7\n1.2\tdb\tpodnew\t30\t7\n' >>"$o/holders-w.tsv"
check "two Pods with state.db" "two Pods have state.db open at 1.2"

records
printf '1.2\tdb\tpodold\t10\t7\n1.2\tdb\tpodold\t11\t7\n' >>"$o/holders-w.tsv"
check "the verifier child of the same Pod" ""

records
printf '1.4\tjournal\tpodrelay\t20\t8\n1.4\tjournal\tpodnew\t30\t8\n' >>"$o/holders-w.tsv"
check "two writers of a journal" "two Pods write journal inode 1.4 8"

records
sed -i '/journal/d' "$o/holders-w.tsv"
check "no journal writer sampled" "no journal writer sampled while Pod pod"

records
sed -i '/^1.4\tjournal/d' "$o/holders-w.tsv"
check "no journal writer while the new Pod held state.db" "no journal writer sampled while Pod podnew held state.db"

records
sed -i '/podnew/d' "$o/holders-w.tsv"
check "the new Pod never seen" "1 Pods seen with state.db open"

records wait=-
check "no wait" "did not wait for the lock"

records
printf '1.0\tjournal\tpodrelay\t21\t8\n' >>"$o/holders-w.tsv"
check "two processes of one Pod write a journal" ""

records lock=10
check "state.db before the old one let go" "opened state.db at 1800000010000000000, before the old one let go"

records lock=11
check "state.db at the old one's unlock" "opened state.db at 1800000011000000000"

records lock=8
restarted
check "state.db before the last unlock" "before the old one let go of the lock at 1800000011000000000"

records register=9 lock=12
check "register before the old plugin stopped" "registered at 1800000009000000000"

records register=9 lock=12
restarted
check "register before the last stop of the old plugin" "before the old one's plugin stopped at 1800000010000000000"

records
{ ev 1 5 lock-wait; ev 2 12 lock; ev 3 13 register-result '{"attempt": 1, "error": "listen: address already in use"}'; } >"$o/summary/node-w.log"
check "only a failed registration" "never registered"
ev 4 41 register-result '{"attempt": 2}' >>"$o/summary/node-w.log"
check "a failed registration, then a good one after 30 s" "no plugin for"

records register=40
check "30 s without a plugin" "no plugin for 30000 ms"

rm "$o/summary/node-w.log" && touch "$o/summary/node-w.log"
check "no events of the new node" "an event is missing"

if ((fails > 0)); then
  echo "surge-verdict_test: $fails failed"
  exit 1
fi
echo "surge-verdict_test: ok"
