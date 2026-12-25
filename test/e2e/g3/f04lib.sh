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

# The Cooling steps of F04, sourced by test/e2e/g3/f04.sh on kind and by
# its lab driver, f04lab.sh. The driver gives kubectl, out and worker,
# the node of relay-1.

# shellcheck disable=SC2154 # the driver sets them

# state DEVICE prints the state that worker's slice gives DEVICE in its
# taint, or Available without one. It fails when it read no such device.
state() {
  "${kubectl[@]}" get resourceslices -o json | jq -er --arg n "$worker" --arg d "$1" '
    first(.items[] | select(.spec.nodeName == $n) | .spec.devices[]? | select(.name == $d)) |
    first(.taints[]? | select(.key == "dra.voip/state") | .value) // "Available"'
}

cooling() { [[ $(state "$1") == Cooling ]]; }

# left_cooling DEVICE succeeds when a read of the slice shows DEVICE in a
# state other than Cooling. last-state.txt keeps the state, and the start
# and the end in ns, of the last read that got one.
left_cooling() {
  local t s
  t=$(date +%s%N)
  s=$(state "$1") || return 1
  echo "$s $t $(date +%s%N)" >"$out/last-state.txt"
  [[ $s != Cooling ]]
}

# read_quarantines DEVICE keeps the BlockQuarantines. While none is of
# DEVICE on worker and the slice did not last show DEVICE Available, it
# reads again for up to 30 s: dra-voip-node tries every 5 s to make one that
# it could not.
read_quarantines() {
  local end=$((SECONDS + 30)) f=$out/blockquarantines.json
  until "${kubectl[@]}" get blockquarantines -o json >"$f" &&
    { grep -qs '^Available ' "$out/last-state.txt" ||
      jq -e --arg n "$worker" --arg d "$1" 'any(.items[]; .spec.node == $n and .spec.block == $d)' "$f" >/dev/null; }; do
    ((SECONDS < end)) || break
    sleep 2
  done
  jq -e .items "$f" >/dev/null
}

# read_record COMMAND... reads dra-voip-node's log with COMMAND and keeps
# the start of the read in record-read.txt, in ns.
read_record() {
  local t
  t=$(date +%s%N)
  "$@"
  echo "$t" >"$out/record-read.txt"
}
