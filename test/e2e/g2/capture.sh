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

# The packet captures of the G2 cases' scripts, which source this after
# lib.sh. The script sets bridge to the interface of the cluster's network
# and captures and failed to empty arrays.
# shellcheck disable=SC2154 # lib.sh and the script set the rest

# capture NAME FILTER [PID DEV] records the network's bridge as G0a does,
# from the rootless network namespace, or with PID the interface DEV in the
# network namespace of PID, in capture/NAME.pcap.part, with tcpdump's pid and
# stderr beside it. SIGUSR1 makes tcpdump print its counts, which include
# packets from before its filter was set.
capture() {
  local netns=(--rootless-netns) enter=() dev=$bridge
  if (($# == 4)); then netns=() enter=(nsenter -t "$3" -n) dev=$4; fi
  # shellcheck disable=SC2016 # expanded by sh
  "$runtime" unshare "${netns[@]}" sh -c 'echo $$ >"$1"; shift; exec "$@"' _ "$out/capture/$1.pid" \
    "${enter[@]}" tcpdump -i "$dev" --immediate-mode -B 16384 -s 0 -U -w - "$2" >"$out/capture/$1.pcap.part" 2>"$out/capture/$1.stderr" &
  captures+=("$1 $!")
  wait_for 10 "$1 capture" grep -q "listening on" "$out/capture/$1.stderr"
  kill -USR1 "$(<"$out/capture/$1.pid")" || true # if it ended, the wait fails
  wait_for 10 "first counts of the $1 capture" grep -q "^tcpdump: .* captured, " "$out/capture/$1.stderr"
}

# stop_captures sends each tcpdump that runs SIGINT itself, as sharedip.sh
# does, and SIGKILL if it runs on for 10 s. One that then exited with 0
# leaves capture/NAME.pcap; any other, also one that ended by itself, goes
# to failed.
stop_captures() {
  local f p pid rc early
  for p in "${captures[@]}"; do
    read -r f p <<<"$p"
    early=" before it was stopped"
    if kill -0 "$p" 2>/dev/null; then
      early=
      pid=$(<"$out/capture/$f.pid")
      kill -INT "$pid" || true
      timeout 10 tail --pid="$p" -f /dev/null || kill -KILL "$pid" "$p" || true
    fi
    rc=0
    wait "$p" || rc=$?
    rm -f "$out/capture/$f.pid"
    if ((rc == 0)) && [[ -z $early ]]; then
      mv "$out/capture/$f.pcap.part" "$out/capture/$f.pcap"
    else
      failed+=("the $f capture's tcpdump exited with $rc$early")
    fi
  done
  captures=()
}
