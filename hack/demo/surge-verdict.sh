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

# Usage: hack/demo/surge-verdict.sh OUT_DIR WORKER
#
# Judges the lock handover of dra-voip-node on WORKER in a run of
# test/e2e/g2/path.sh with DEMO_SURGE=1, from OUT_DIR/holders-WORKER.tsv,
# the sampler's lines, and the old and new dra-voip-node logs in
# OUT_DIR/summary. It fails when a sample shows two Pods with state.db
# open or two Pods writing one journal, when the samples saw fewer than two
# Pods hold state.db or no journal writer while one of them did, when the
# new node did not wait for the lock, opened state.db before the old one
# let go of the lock, never registered or registered before the old one's
# plugin stopped, or when 30 s or more passed between the old plugin's
# stop and the new one's registration. It writes the times it read to
# OUT_DIR/surge-WORKER.tsv.

# jq expands the $ names in the filters.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

if (($# != 2)); then
  echo "usage: $0 OUT_DIR WORKER" >&2
  exit 2
fi
out=$1 worker=$2

fail() {
  echo "surge-verdict: $*" >&2
  exit 1
}

# Each sample: at most one Pod with state.db open, and one writer of each
# journal. A journal writer must be seen while each Pod holds state.db.
awk -F '\t' '
  $2 == "db" { db[$1] = db[$1] ? db[$1] (index(db[$1], $3) ? "" : " " $3) : $3; pods[$3] = 1 }
  $2 == "journal" { k = $1 " " $5; j[k] = j[k] ? j[k] (index(j[k], $3) ? "" : " " $3) : $3; jt[$1] = 1 }
  $2 == "tick" { ticks++ }
  END {
    for (t in db) if (split(db[t], q, " ") > 1) { print "two Pods have state.db open at " t ": " db[t]; bad = 1 }
    for (k in j) if (split(j[k], q, " ") > 1) { print "two Pods write journal inode " k ": " j[k]; bad = 1 }
    n = 0; for (u in pods) n++
    if (n < 2) { print n " Pods seen with state.db open in " ticks " samples, want the old and the new one"; bad = 1 }
    for (t in jt) if (t in db) seen[db[t]] = 1
    for (u in pods) if (!(u in seen)) { print "no journal writer sampled while Pod " u " held state.db"; bad = 1 }
    exit bad
  }' "$out/holders-$worker.tsv" >&2 || fail "see $out/holders-$worker.tsv"

# first FILE KIND prints the realtime of the first event KIND without an
# error in FILE, the last with -l, or nothing.
first() {
  local pick=first
  if [[ $1 == -l ]]; then pick=last && shift; fi
  sed -n 's/^dravoip-event //p' "$1" | jq -s -r --arg k "$2" "[.[] | select(.kind == \$k and .data.error == null) | .realtime] | $pick // empty"
}
old=$out/summary/node-$worker-old.log new=$out/summary/node-$worker.log
unregistered=$(first -l "$old" unregistered) unlock=$(first -l "$old" unlock)
# The lock event comes once state.db is open, after the flock.
wait=$(first "$new" lock-wait) opened=$(first "$new" lock) registered=$(first "$new" register-result)
printf '%s\t%s\n' old-unregistered "${unregistered:--}" old-unlock "${unlock:--}" new-lock-wait "${wait:--}" \
  new-state-db-open "${opened:--}" new-registered "${registered:--}" >"$out/surge-$worker.tsv"
[[ -n $unregistered && -n $unlock && -n $opened ]] || fail "an event is missing; see $out/surge-$worker.tsv"
[[ -n $registered ]] || fail "the new dra-voip-node never registered; see $out/surge-$worker.tsv"
[[ -n $wait ]] || fail "the new dra-voip-node did not wait for the lock: the rollout did not overlap"
((opened > unlock)) || fail "the new dra-voip-node opened state.db at $opened, before the old one let go of the lock at $unlock"
((registered > unregistered)) || fail "the new dra-voip-node registered at $registered, before the old one's plugin stopped at $unregistered"
printf 'unlock-to-state-db-open-ms\t%s\n' $(((opened - unlock) / 1000000)) >>"$out/surge-$worker.tsv"
gap=$(((registered - unregistered) / 1000000))
printf 'no-plugin-ms\t%s\n' "$gap" >>"$out/surge-$worker.tsv"
((gap < 30000)) || fail "no plugin for $gap ms between the old plugin's stop and the new one's registration"
