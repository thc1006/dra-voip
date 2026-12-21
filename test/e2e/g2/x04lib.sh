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

# The functions of X04's lab driver, x04lab.sh, which sources this file
# after workerdrv.sh.

# shellcheck disable=SC2154 # workerdrv.sh sets out

# x04_watch keeps in OUT_DIR a watch of each kind of object X04 judges,
# watch-KIND.json, and lists the cluster about once a second (x04_list)
# until the driver exits.
x04_watch() {
  local kind
  watch_to watch-resourceclaims.json resourceclaims -A
  watch_to watch-pods-voip-ns1.json pods -n voip-ns1
  watch_to watch-pods-voip-ns2.json pods -n voip-ns2
  for kind in setauthorities relayepochs relaydrains blockquarantines; do
    watch_to "watch-$kind.json" "$kind"
  done
  watch_to watch-events.json events -A
  bg x04_lists
}

# x04_list appends one list of the claims and sets to lists.jsonl, and
# after it the host's CLOCK_REALTIME in ns to heartbeat.txt, which
# x04.Stalls reads; a list that fails gives no beat.
x04_list() {
  local l
  l=$(kc get resourceclaims,setauthorities -A -o json) || return 0
  jq -c . <<<"$l" >>"$out/lists.jsonl"
  date +%s%N >>"$out/heartbeat.txt"
}

x04_lists() {
  while :; do
    x04_list
    sleep 1
  done
}
