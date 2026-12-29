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

# Usage: O01_VARIANT=maintenance KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/o01lab.sh OUT_DIR 3<LAB_LOCK
#
# O01 on the lab: "Maintenance of a node with relays" of docs/operations.md
# for worker-a, by the guide's own commands, on the G2 path that
# hack/lab/g3.sh installed with two blocks on each worker. relay-1 on
# worker-a carries a call of 120 s while worker-a is cordoned and its relays
# are asked to drain, and relay-w, which only worker-a may run, is asked for
# after the cordon.
# After the uncordon a call of 20 s goes through relay-w.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge O01 OUT_DIR reads;
# commands.jsonl there has each command, its times, status and output.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?} variant=${O01_VARIANT:?} node=worker-a
[[ $variant == maintenance ]] || {
  echo "o01lab.sh: O01_VARIANT is $variant, not maintenance" >&2
  exit 2
}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
export PATH=$stage/bin:$PATH KUBECONFIG=$kc
step() { log "$*"; }
fail() {
  log "$*"
  exit 1
}
# shellcheck source=test/e2e/g3/o01lib.sh
. "$root/test/e2e/g3/o01lib.sh"

ask_waiting() { g2_relay voip-ns2 relay-w "$node" nowait; }
call_end() {
  wait "$call" || true
  call=
}

call='' watcher=''
# shellcheck disable=SC2329 # the trap calls it
finish() {
  unwatch
  # g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
  [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true
}
trap finish EXIT

echo "$variant" >"$out/variant"
step "relay-1 and its call"
g2_relay voip-ns1 relay-1 "$node"
claim voip-ns1 relay-1 >"$out/claim-1.json"
words=([node]=$node [record]=$(k get endpointownerships -o json |
  jq -er --arg n "$node" '.items[] | select(.spec.owners[-1].nodeName == $n) | .metadata.name'))
g2_call call 120s &
call=$!
wait_for 90 'relay_media voip-ns1 relay-1'
maintain

step "step 6, a relay on the node again"
if wait_for 180 'k get -n voip-ns2 pod relay-w -o json | jq -e ".spec.nodeName != null"' &&
  k wait -n voip-ns2 --for=condition=Ready pod/relay-w --timeout=120s &&
  uid=$(claim voip-ns2 relay-w | jq -r .metadata.uid) && wait_for 120 'candidate "$uid"'; then
  wait_for 30 watched || true
  unwatch
  claim voip-ns2 relay-w >"$out/claim-w.json"
  g2_call call-after 20s
else
  echo "no candidate relay-w after the uncordon" >>"$out/unmet.txt"
fi
node_log "$node" --all-containers >"$out/node-$node.log"
step "done"
