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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/q02lab.sh OUT_DIR 3<LAB_LOCK
#
# Q02 on the lab, a call with one side cut off (#2945), on the G2 path
# that hack/lab/g3.sh installed: ua-a calls ua-b for 30 s through relay-1
# on worker-a. Once media flows, the lab bridge drops the BYEs between
# Kamailio and ua-b and ua-b's RTP and RTCP for 320 s, so that ua-b goes
# on sending after ua-a hung up. relay-1's Pod is deleted once it got the
# call's delete. ua-b sends for 290 s from the call's start. OUT_DIR gets
# what go run ./test/e2e/g3/cmd/judge Q02 OUT_DIR reads: block, marks.tsv
# (when the Pod was deleted and gone and the log read), cut, call, and
# dra-voip-node's log and the BlockQuarantines after the drops ended.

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

g2_relay voip-ns1 relay-1 worker-a
block=$(claim voip-ns1 relay-1 | jq -r '.status.allocation.devices.results[0].device')
echo "$block" >"$out/block"
log "the call"
g2_pair -duration 30s -hold 290s
wait_for 120 'relay_media voip-ns1 relay-1'
log "the cut"
cut_ua ua-b 320s -media
# shellcheck disable=SC2016 # wait_for evaluates it
wait_for 120 'k logs -n voip-ns1 relay-1 -c relay | grep "Received command .delete" >/dev/null'
log "relay-1's end"
mark deleted
# The node's log is read also after a step that failed.
rc=0
k delete -n voip-ns1 pod/relay-1 --wait=false || rc=$?
if k wait -n voip-ns1 --for=delete pod/relay-1 --timeout=180s; then mark gone; else rc=1; fi
wait "$pair" || rc=$?
pair=
wait "$cut" || rc=$?
cut=
# shellcheck disable=SC2016 # wait_for evaluates it
wait_for 300 'block_ended worker-a "$block"' || true
mark read
node_log worker-a >"$out/node-worker-a.log" || rc=$?
k get blockquarantines -o json >"$out/blockquarantines.json" || rc=$?
log "done"
((rc == 0))
