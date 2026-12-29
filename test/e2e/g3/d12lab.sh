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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/d12lab.sh OUT_DIR 3<LAB_LOCK
#
# D12's revoked variant on the lab, as test/e2e/g3/d12.sh runs it on kind,
# on the G2 path that hack/lab/g3.sh installed with one block on each
# worker, and with hack/lab/lib.sh's access to the VMs: with worker-b
# cordoned and kubelet on worker-a stopped, relay-x is listed with no
# affinity, is bound to worker-a with its claim allocated, and its claim's
# UID is unprepared through dra-voip-node's plugin socket with STAGE's
# bin/prepare. Then kubelet goes on, worker-b is uncordoned, and the run
# watches voip-ns1 for D12_WINDOW seconds, 240 by default. After the
# window, M01's call of 20 s, a check by the approved oracle, goes through
# the relay that took relay-x's place; without one that is a candidate
# within D12_CANDIDATE seconds, 120 by default, there is no call, and
# OUT_DIR gets relay.exit and the Pods, claims and SetAuthorities read then.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge D12 OUT_DIR reads.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
window=${D12_WINDOW:-240}
ns=voip-ns1

claim() { k get -n "$ns" resourceclaim -o json "$(k get -n "$ns" pod relay-x -o jsonpath='{.status.resourceClaimStatuses[0].resourceClaimName}')"; }
bound() { k get -n "$ns" pod relay-x -o json | jq -e '.spec.nodeName != null' && claim | jq -e '.status.allocation != null'; }
# replaced: a Ready relay Pod other than relay-x has a claim, whose set is
# a candidate.
replaced() {
  local c
  c=$(k get -n "$ns" pods -o json | jq -er --slurpfile x "$out/pod-before.json" 'first(.items[] |
    select(.metadata.uid != $x[0].metadata.uid and any(.status.conditions[]?; .type == "Ready" and .status == "True")) |
    .status.resourceClaimStatuses[0].resourceClaimName)') || return
  candidate "$(k get -n "$ns" resourceclaim "$c" -o jsonpath='{.metadata.uid}')"
}
watcher=()
# shellcheck disable=SC2329 # the trap calls it
finish() {
  if ((${#watcher[@]})); then kill "${watcher[@]}" 2>/dev/null || true; fi
  on "$a" 'sudo systemctl kill --signal CONT kubelet' || true
  k uncordon worker-b || true
}
trap finish EXIT

log "relay-x bound, its claim revoked"
k cordon worker-b
on "$a" 'sudo systemctl kill --signal STOP kubelet'
jq -n --arg ns "$ns" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: "relay-x", namespace: $ns}, spec: {}}' >"$out/relay-x.json"
k create -f "$out/relay-x.json"
wait_for 30 bound
k get -n "$ns" pod relay-x -o json >"$out/pod-before.json"
claim >"$out/claim-before.json"
put "$a" "$stage/bin/prepare" /tmp/prepare
on "$a" "sudo timeout 60 /tmp/prepare -unprepare -namespace $ns -name $(jq -r .metadata.name "$out/claim-before.json") -uid $(jq -r .metadata.uid "$out/claim-before.json")" >"$out/unprepare.json"
# Not k: $! must be kubectl's own PID.
kubectl --kubeconfig "$kc" get pods -n "$ns" --watch --output-watch-events -o json >"$out/pods-watch.json" &
watcher=("$!")
# shellcheck disable=SC2016 # wait_for evaluates it
wait_for 30 '[[ -s $out/pods-watch.json ]]'
on "$a" 'sudo systemctl kill --signal CONT kubelet'
k uncordon worker-b

log "the window"
echo "$window" >"$out/window"
sleep "$window"
printf 'window-end\t%s\n' "$(date +%s.%N)" >"$out/marks.tsv"
if kill -0 "${watcher[0]}" 2>/dev/null; then touch "$out/watch-whole"; fi
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
k get -n "$ns" events -o json >"$out/events-after.json"
k get -n "$ns" resourceclaims -o json >"$out/claims-after.json"
k get relayepochs -o json >"$out/relayepochs-after.json"
# The log must reach this line, or it ends before the window did.
node_log worker-a --all-containers --tail=1 >"$out/node-mark.txt"
node_log worker-a --all-containers >"$out/node-after.log"

log "the call"
if wait_for "${D12_CANDIDATE:-120}" replaced; then
  g2_call call 20s -case M01 -purpose check -oracle "$approved_oracle"
else
  k get -n "$ns" pods -o json >"$out/relay-pods.json"
  k get -n "$ns" resourceclaims -o json >"$out/relay-claims.json"
  k get setauthorities -o json >"$out/relay-setauthorities.json"
  echo 1 >"$out/relay.exit"
fi
log "done"
