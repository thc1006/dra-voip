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
# its lab driver, f04lab.sh. The driver gives kubectl, out, worker (the
# node of relay-1), device (its block) and node_nft, which runs nft with
# its arguments on that node.

# shellcheck disable=SC2154 # the driver sets them

# packets TABLE COUNTER prints the count of an nft counter on the node.
packets() { node_nft list counter inet "$1" "$2" | sed -n 's/^[[:space:]]*packets \([0-9]*\) bytes.*/\1/p'; }

# inject IP PORT COMMAND... runs COMMAND, which sends to IP:PORT, and keeps
# its output, the block's media counter before and after it, and in
# node-seen.txt what a counter ahead of the media counter's rule saw. That
# counter's table is deleted also when COMMAND failed.
inject() {
  local to="ip daddr $1 udp dport $2" rc=0
  shift 2
  node_nft -f - <<<"add table inet f04
delete table inet f04
add table inet f04
add counter inet f04 seen
add chain inet f04 prerouting { type filter hook prerouting priority raw - 2; policy accept; }
add rule inet f04 prerouting $to counter name seen"
  packets dravoip "media-$device" >"$out/counter-before.txt" &&
    "$@" >"$out/injector.txt" &&
    packets dravoip "media-$device" >"$out/counter-after.txt" &&
    packets f04 seen >"$out/node-seen.txt" || rc=$?
  node_nft delete table inet f04
  return "$rc"
}

# media_config, for the lab, keeps in media.txt RTPengine's endpoint
# learning on worker-a and whether Kamailio asks for strict source. It
# fails unless they are F04_MEDIA, "heuristic strict" unless set. A build
# with another learning than heuristic has it after the commit in its
# version, which is read from the running binary: no one may exec into a
# relay Pod.
media_config() {
  local version kamailio learning strict=
  version=$(on "$a" "sudo grep -aoh 'git-[0-9a-f]\{40\}[ a-z=-]*' \"/proc/\$(pgrep -x rtpengine)/exe\"") || return
  learning=$(sed -n 's/.* endpoint-learning=//p' <<<"$version" | sort -u)
  kamailio=$(k get deployment -n kamailio kamailio -o json) || return
  jq -e 'any(.spec.template.spec.containers[].args[]?; . == "WITH_STRICT_SOURCE")' <<<"$kamailio" >/dev/null && strict=" strict"
  echo "${learning:-heuristic}$strict" >"$out/media.txt"
  [[ $(<"$out/media.txt") == "${F04_MEDIA:-heuristic strict}" ]] || {
    echo "the install has $(<"$out/media.txt"), not ${F04_MEDIA:-heuristic strict}" >&2
    return 1
  }
}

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
