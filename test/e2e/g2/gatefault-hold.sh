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
# the point and the release file, both empty in a control run. It writes
# hold.log's lines, the node's time in ns and the event. It waits for the
# point's hit, or in a control run for the file kill in the directory,
# then kills R's RTPengine, waits until its PID is gone from /proc and
# releases the point; past 1.5 s from the hit it releases anyway and
# writes a timeout. Its PID and start ticks go first to stderr, for the
# driver's exit; it kills RTPengine only while its PID has the start
# ticks procs listed.

read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}" >&2
ev() { echo "$(date +%s%N) $*"; }
d=$1 sandbox=$2 point=$3 file=$4 end=$((SECONDS + 300))
until if [[ -n $point ]]; then grep -qx "$point pause" "$d/fault-hits.log"; else [[ -e $d/kill ]]; fi 2>/dev/null; do
  ((SECONDS < end)) || {
    ev timeout hit
    exit 0
  }
  sleep 0.01
done
t0=$(date +%s%N)
[[ -z $point ]] || ev hit "$point"
read -r pid ticks < <(procs "$sandbox" | awk '$3 == "rtpengine" {print $1, $2; exit}')
read -r st <"/proc/$pid/stat" && read -ra f <<<"${st##*) }" && [[ ${f[19]} == "$ticks" ]] && kill -9 "$pid" && ev killed "$pid"
while [[ -e /proc/$pid ]] && (($(date +%s%N) - t0 < 1500000000)); do sleep 0.01; done
if [[ -e /proc/$pid ]]; then ev timeout gone; else ev gone "$pid"; fi
# The gate may write before date returns: the release time comes first.
if [[ -n $point ]]; then r=$(date +%s%N) && touch "$d/$file" && echo "$r released $point"; fi
