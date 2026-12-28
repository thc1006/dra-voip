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

# Usage: LAB_STATE=DIR STAGE=DIR test/e2e/g3/f04late.sh OUT_DIR 3<LAB_LOCK
#
# F04's late variants on the lab, on the G2 path that hack/lab/g3.sh
# installed with one block of 4 media ports on each worker. ua-a calls
# ua-b through relay-1 on worker-a. relay-1 ends, its block cools, and
# relay-2 takes it. ua-c then calls ua-d through relay-2, where ua-d rings
# for 3 s. From before that call until after it, the injection point sends
# what ua-a and ua-b sent in the first call again, from their addresses, to
# the same ports. OUT_DIR gets the UAs' files of the calls in first and
# new, the captures of labcap, the claims, media.txt, and the times of the
# late packets in replay-UA.txt.

set -o errexit -o nounset -o pipefail

[[ -n ${STAGE:-} ]] || {
  echo "usage: LAB_STATE=DIR STAGE=DIR f04late.sh OUT_DIR" >&2
  exit 2
}
# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/../g2/workerdrv.sh"
# shellcheck disable=SC2034 # f04lib.sh reads them
kubectl=(k) worker=worker-a
# shellcheck source=test/e2e/g3/f04lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/f04lib.sh"

# call DIR CALLER CALLEE places the call of DIR-CALLER.json and
# DIR-CALLEE.json and keeps its files in DIR. sipcase takes the place of the
# shell, so that a signal to that stops the UAs.
call() {
  exec "$STAGE/bin/sipcase" lab -ssh "$build/ssh" -sipua "$STAGE/bin/sipua" -out "$out/$1" -a-ua "$2" -b-ua "$3" \
    -a "$out/$1-$2.json" -b "$out/$1-$3.json" -limit 5m >"$out/$1.log" 2>&1 3<&-
}

# late UA sends again, 20 ms apart, the first 2000 RTP packets that UA
# sent to relay-1.
late() {
  local from to
  read -r from to < <(cut -f 2,3 "$out/first/$1/out/rtp-out.tsv" | sed -n '1p')
  # shellcheck disable=SC2024 # OUT_DIR is the user's
  sudo -n ip netns exec dravoip-lab-injector "$STAGE/bin/injector" replay -pcap "$out/capture/bridge.pcap" \
    -from "$from" -to "$to" -first 0 -count 2000 >"$out/replay-$1.txt" 2>"$out/replay-$1.stderr" 3<&-
}

available() { [[ $(state "$block") == Available ]]; }

[[ -x $STAGE/bin/injector ]] || fail "no injector in the stage"
drv_up
step "relay-1 and the call of 45 s through it"
g2_relay voip-ns1 relay-1 worker-a || fail "relay-1 is not a Ready candidate"
claim voip-ns1 relay-1 >"$out/claim-1.json"
block=$(jq -er '.status.allocation.devices.results[0].device' "$out/claim-1.json")
media_config
echo '[{"id": "call", "action": "invite"}, {"id": "bye", "action": "bye", "delay": "45s"}]' >"$out/first-ua-a.json"
echo '[{"id": "answer", "action": "answer"}]' >"$out/first-ua-b.json"
(call first ua-a ua-b) || fail "the call through relay-1 failed; see $out/first.log"

step "relay-1's end, and relay-2 on its block"
k delete -n voip-ns1 pod/relay-1 --wait=false
try_await 120 cooling "$block" || fail "$block is not Cooling in the slice"
try_await 120 available || fail "$block is not Available again"
g2_relay voip-ns1 relay-2 worker-a || fail "relay-2 is not a Ready candidate"
media_config
claim voip-ns1 relay-2 >"$out/claim-2.json"

step "the call through relay-2, and the late packets"
echo '[{"id": "call", "action": "invite", "file": "/triggers/call", "timeout": "2m"}, {"id": "bye", "action": "bye", "delay": "10s"}]' >"$out/new-ua-c.json"
echo '[{"id": "answer", "action": "answer", "delay": "3s"}]' >"$out/new-ua-d.json"
call new ua-c ua-d &
new=$!
# shellcheck disable=SC2016 # the exit expands it
at_exit '[[ -z $new ]] || { kill "$new" && wait "$new"; }'
# sipcase looks for triggers once it starts the UAs.
try_await 120 test -e "$out/new/triggers.tsv" || fail "the UAs of the second call did not start; see $out/new.log"
late ua-a &
late_a=$!
late ua-b &
late_b=$!
sleep 2
touch "$out/new/triggers/call"
rc=0
wait "$new" || rc=$?
new=
# The late packets may break the call, which is for the judge.
echo "$rc" >"$out/new.exit"
{ wait "$late_a" && wait "$late_b"; } || fail "the late packets were not all sent; see $out/replay-ua-a.stderr and $out/replay-ua-b.stderr"
labcap_stop
step "done"
