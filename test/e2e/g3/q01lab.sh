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

# Usage: Q01_VARIANT=audit|reset KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/q01lab.sh OUT_DIR 3<LAB_LOCK
#
# Q01, the lab checks of the quiet window before a block is Available, on
# the G2 path that hack/lab/g3.sh installed. audit runs the stage's
# resetprobe as root on worker-a and worker-b and keeps what it prints in
# OUT_DIR/reset-WORKER.json: whether audit is on, and which records of
# the three nftables resets that keep a counter's handle reached the
# audit log. reset places the oracle call of lab m01 through relay-1 on
# worker-a and deletes relay-1's Pod. Once dra-voip-node there logs the
# quiet window of relay-1's block, named in OUT_DIR/block, it resets the
# counters of table inet dravoip there, between two reads of the VM's
# clock in OUT_DIR/reset.txt, and waits up to 300 s for the block to be
# Available or Quarantined. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge Q01 OUT_DIR reads.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"
variant=${Q01_VARIANT:-}

# probe runs resetprobe on worker $1 at $2.
probe() {
  log "resetprobe on $1"
  put "$2" "$stage/bin/resetprobe" /tmp/resetprobe
  on "$2" 'sudo /tmp/resetprobe' >"$out/reset-$1.json"
}

# block_event JQ: dra-voip-node on worker-a logged an event of $block
# that JQ selects.
block_event() { node_log worker-a | sed -n 's/^dravoip-event //p' | jq -s -e --arg b "$block" "any(.[]; .data.block == \$b and ($1))"; }
windowed() { block_event '.kind == "quiet-window"'; }
ended() { block_event '.kind == "block-state" and .data.from != "" and (.data.to == "Available" or .data.to == "Quarantined")'; }

case $variant in
audit)
  probe worker-a "$a"
  probe worker-b "$b"
  ;;
reset)
  g2_relay voip-ns1 relay-1 worker-a
  block=$(claim voip-ns1 relay-1 | jq -r '.status.allocation.devices.results[0].device')
  echo "$block" >"$out/block"
  g2_call call 20s
  log "relay-1's end"
  k delete -n voip-ns1 pod/relay-1 --wait=false
  # The judge reads the log for what did not come.
  if wait_for 180 windowed; then
    log "the reset"
    on "$a" 'date +%s%N && sudo nft reset counters table inet dravoip >/dev/null && date +%s%N' >"$out/reset.txt"
    wait_for 300 ended || true
  fi
  node_log worker-a >"$out/node-worker-a.log"
  ;;
*) echo "q01lab.sh: Q01_VARIANT is $variant, not audit or reset" >&2 && exit 2 ;;
esac
log "done"
