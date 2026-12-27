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

# The hold helper of gatefault.sh, which runs it on R's node after
# workerdrv.sh's procs. ARGs are R's journal directory, its pod sandbox,
# the point and the release file, both empty in a control run,
# RTPengine's port if a squatter takes it, MODE, LOG, with MODE race a
# second point and its release file, and how many seconds it waits for the
# hit, 300 unless given. It writes hold.log's lines, the
# node's time in ns and the event. It waits for the point's hit, or in a
# control run for the file kill in the directory, then kills R's
# RTPengine and waits until its PID is gone from /proc. With a squatter
# it creates the file gone and waits until ss lists a process listening
# on the port, keeping the listing. Then it releases the point; past
# 1.5 s from the hit it releases anyway and writes a timeout. Its PID and
# start ticks go first to stderr, for the driver's exit; it kills
# RTPengine only while its PID has the start ticks procs listed. With
# MODE drain it kills nothing: after the hit it waits up to 30 s for R's
# container log, the file LOG, to show admission closed, which the
# driver's drain brings, and then releases the point. With MODE race,
# once the second point is hit too, it releases the first, waits for the
# drain requested line in LOG, then 50 ms more, and releases the second.
# Without that line 300 ms after the second hit it logs a timeout and
# still releases the second 50 ms later, so at 350 ms or later. With MODE
# squat it kills nothing either: it creates the file squat and waits, as
# for a squatter, until ss lists a process's socket on the port that
# does not listen.

read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}" >&2
ev() { echo "$(date +%s%N) $*"; }
# The gate may write before date returns: the release time comes first.
release() { r=$(date +%s%N) && touch "$d/$1" && echo "$r released $2"; }
d=$1 sandbox=$2 point=$3 file=$4 port=$5 mode=$6 log=$7 point2=${8:-} file2=${9:-} end=$((SECONDS + ${10:-300}))
until if [[ -n $point ]]; then grep -qx "$point pause" "$d/fault-hits.log"; else [[ -e $d/kill ]]; fi 2>/dev/null; do
  ((SECONDS < end)) || {
    ev timeout hit
    exit 0
  }
  sleep 0.01
done
t0=$(date +%s%N)
[[ -z $point ]] || echo "$t0 hit $point"
if [[ $mode == race ]]; then
  until grep -qx "$point2 pause" "$d/fault-hits.log"; do
    ((SECONDS < end)) || {
      ev timeout hit
      break
    }
    sleep 0.01
  done
  t1=$(date +%s%N)
  echo "$t1 hit $point2"
  release "$file" "$point"
  until grep -q 'msg="drain requested"' "$log" 2>/dev/null || (($(date +%s%N) - t1 >= 300000000)); do sleep 0.01; done
  if grep -q 'msg="drain requested"' "$log" 2>/dev/null; then ev drain requested; else ev timeout drain requested; fi
  sleep 0.05
  ev wait 50ms
  release "$file2" "$point2"
  exit 0
fi
if [[ $mode == drain ]]; then
  end=$((SECONDS + 30))
  until grep -q 'msg="admission closed"' "$log" 2>/dev/null; do
    ((SECONDS < end)) || {
      ev timeout closed
      break
    }
    sleep 0.01
  done
  release "$file" "$point"
  exit 0
fi
if [[ $mode == squat ]]; then
  touch "$d/squat"
  # A listener there is RTPengine's, not the squatter's.
  squatting() { grep -v '^LISTEN' "$d/ss-backend-squat.txt" | grep -q 'pid='; }
  until ss -Htanp "sport = :$port" >"$d/ss-backend-squat.txt" && squatting ||
    (($(date +%s%N) - t0 >= 1500000000)); do sleep 0.01; done
  if squatting; then ev squatting; else ev timeout squatting; fi
  [[ -z $point ]] || release "$file" "$point"
  exit 0
fi
read -r pid ticks < <(procs "$sandbox" | awk '$3 == "rtpengine" {print $1, $2; exit}')
read -r st <"/proc/$pid/stat" && read -ra f <<<"${st##*) }" && [[ ${f[19]} == "$ticks" ]] && kill -9 "$pid" && ev killed "$pid"
while [[ -e /proc/$pid ]] && (($(date +%s%N) - t0 < 1500000000)); do sleep 0.01; done
if [[ -e /proc/$pid ]]; then ev timeout gone; else ev gone "$pid"; fi
if [[ -n $port ]]; then
  touch "$d/gone"
  # PROC_ROOT keeps ss off sock_diag, which would load kernel modules.
  until PROC_ROOT=/proc ss -Htlnp "sport = :$port" >"$d/ss-backend-squat.txt" && grep -q 'pid=' "$d/ss-backend-squat.txt" ||
    (($(date +%s%N) - t0 >= 1500000000)); do sleep 0.01; done
  if grep -q 'pid=' "$d/ss-backend-squat.txt"; then ev listening; else ev timeout listening; fi
fi
[[ -z $point ]] || release "$file" "$point"
