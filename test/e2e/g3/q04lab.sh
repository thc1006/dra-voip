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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/q04lab.sh OUT_DIR 3<LAB_LOCK
#
# Q04 on the lab, a relay port used again while an old sender still sends
# to it (#2946), on the G2 path that hack/lab/g3.sh installed with one
# block of 8 media ports on worker-a: ua-a calls ua-b for 20 s through
# relay-1, and the lab bridge drops the BYEs between Kamailio and ua-b, so
# that ua-b goes on sending. ua-c then calls ua-d until a call gets ua-b's
# relay port, at most 10 times. Once the calls ended, relay-1's Pod is
# deleted and the driver waits up to 300 s for the end of its block.
# OUT_DIR, named for the variant, gets what go run
# ./test/e2e/g3/cmd/judge Q04 OUT_DIR reads: block, marks.tsv, cut,
# Kamailio's Pods, reuse.json of g0run reuse, and dra-voip-node's log and
# the BlockQuarantines.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"

mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
pair='' cut=''
# shellcheck disable=SC2329 # the trap calls it
finish() {
  local p
  for p in $pair $cut; do { kill -TERM "$p" && wait "$p"; } 2>/dev/null || true; done
}
trap finish EXIT
# shellcheck disable=SC2329 # wait_for calls it
quarantined() { k get blockquarantines -o json | jq -e --arg b "$block" 'any(.items[]; .spec.block == $b)'; }

g2_relay voip-ns1 relay-1 worker-a
block=$(claim voip-ns1 relay-1 | jq -r '.status.allocation.devices.results[0].device')
echo "$block" >"$out/block"
k get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json >"$out/kamailio-pods.json"
log "the calls"
g2_pair -duration 20s -later 10 -hold 120s
wait_for 120 'relay_media voip-ns1 relay-1'
cut_ua ua-b 180s
# The node's log is read also after a step that failed.
rc=0
if wait "$pair"; then mark ended; else rc=1; fi
pair=
"$stage/bin/g0run" reuse -dir "$out/call" -g2 "$out" >"$out/reuse.json" || rc=$?
log "relay-1's end"
mark deleted
k delete -n voip-ns1 pod/relay-1 --wait=false || rc=$?
if k wait -n voip-ns1 --for=delete pod/relay-1 --timeout=180s; then mark gone; else rc=1; fi
wait "$cut" || rc=$?
cut=
# The judge says what did not come.
# shellcheck disable=SC2016 # wait_for evaluates it
wait_for 300 'block_ended worker-a "$block"' || true
wait_for 30 quarantined || true
mark read
node_log worker-a >"$out/node-worker-a.log" || rc=$?
k get blockquarantines -o json >"$out/blockquarantines.json" || rc=$?
log "done"
((rc == 0))
