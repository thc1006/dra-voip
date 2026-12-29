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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/b02lab.sh OUT_DIR 3<LAB_LOCK
#
# The DRA arm of B02 and, with B01_ARM=dra or baseline, an arm of B01 on
# the lab, on the G2 path that hack/lab/g3.sh installed with relay-1 on
# worker-a, relay-2 on worker-b and two blocks of 256 media ports on each,
# for the arm baseline with g3.sh's option of that name: relay-3 is added
# on worker-a while a call runs and probe calls are placed. The probes start B02_BEFORE seconds,
# 30 by default, before the request, one every B02_PERIOD seconds, 5 by
# default, and go on for B02_AFTER seconds, 120 by default, once relay-3
# is a candidate, or was Ready and no candidate within 120 s, and then
# until one went through it, as probes_through in callslib.sh. When it was
# not Ready, OUT_DIR/gave-up has the time at which the driver stopped
# waiting. OUT_DIR/plan.json has the relays, blocks and calls at the start,
# the planned times and the driver's deadlines, all times in seconds, and
# OUT_DIR/expansion.json when the watches saw each step, the probes and the
# call's media gaps.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge B02 OUT_DIR, or B01,
# reads.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
. "$root/test/e2e/g3/f02lib.sh"
# shellcheck source=test/e2e/g3/callslib.sh
. "$root/test/e2e/g3/callslib.sh"
before=${B02_BEFORE:-30} period=${B02_PERIOD:-5} after=${B02_AFTER:-120} ns=voip-ns1 arm=${B01_ARM:-dra}
watches=(relays pods) flags=()
case $arm in
dra) watches+=(claims) ;;
# lib.sh reads baseline.
baseline) baseline=1 flags+=(-baseline) ;;
*) echo "b02lab.sh: B01_ARM is dra or baseline, not $arm" >&2; exit 2 ;;
esac
# Without k's request timeout, which would end the watches.
# shellcheck disable=SC2034 # f02lib.sh reads it
kubectl=(kubectl --kubeconfig "$kc")

# shellcheck disable=SC2329 # the trap calls it
finish() {
  calls_stop
  f02_unwatch
}
trap finish EXIT

# media prints where relay $1 takes media, as IP:FIRST-LAST, from the block
# that the watch first saw its claim have, or its Pod name in the baseline:
# both may be gone by now.
media() {
  local block
  if [[ $arm == baseline ]]; then
    block=$(cut -d' ' -f2- "$out/pods-watch.json" | jq -ern --arg pod "$1" 'first(inputs.object |
      select(.metadata.name == $pod) | .metadata.annotations["dra.voip/block"] // empty)')
  else
    block=$(cut -d' ' -f2- "$out/claims-watch.json" | jq -ern --arg pod "$1" 'first(inputs.object |
      select(any(.metadata.ownerReferences[]?; .name == $pod)) | .status.allocation.devices.results[0].device // empty)')
  fi
  k get endpointownerships -o json |
    jq -er --arg b "$block" 'first(.items[].spec.blocks[] | select(.name == $b)) | "\(.advertisedIP):\(.mediaFirst)-\(.mediaLast)"'
}

relay_ready() { k get -n "$ns" pod relay-3 -o json | jq -e 'any(.status.conditions[]?; .type == "Ready" and .status == "True")' >/dev/null; }

# g2_relay waits these times.
pod_s=${pod_s:-60} ready_s=${ready_s:-300} candidate_s=${candidate_s:-120}
k get endpointownerships -o json | jq --arg arm "$arm" --argjson before "$before" --argjson period "$period" --argjson after "$after" \
  --argjson pod "$pod_s" --argjson ready "$ready_s" --argjson candidate "$candidate_s" \
  --argjson probing "$probes_limit" --argjson probes "$probes_most" --argjson length "$probe_s" \
  '{arm: $arm, relays: 2, blocks: ([.items[].spec.blocks[]] | length), before: $before, period: $period, after: $after,
    deadlines: {pod: $pod, ready: $ready, candidate: $candidate, probing: $probing, probes: $probes},
    load: {calls: 1, probes: 1, probeSeconds: $length}}' >"$out/plan.json"
f02_timed "$out/relays-watch.json" relays -n "$ns"
f02_timed "$out/pods-watch.json" pods -n "$ns"
[[ $arm == baseline ]] || f02_timed "$out/claims-watch.json" resourceclaims -n "$ns"
# relay-1 is in each, so a watch has started once its file has a line.
for f in "${watches[@]}"; do wait_for 30 "test -s '$out/$f-watch.json'"; done

log "the call and the probes"
call_start
probes_start "$period"
sleep "$before"

log "relay-3"
# A relay-3 that is Ready but no candidate gets the probes too, and the
# judge finds none through it.
ready=1
g2_relay "$ns" relay-3 worker-a || relay_ready || ready=''
[[ -n $ready ]] || date -u +%FT%T.%NZ >"$out/gave-up"
if m=$(media relay-3); then
  echo "$m" >"$out/added-media"
  flags+=(-media "$m")
fi
[[ -z $ready ]] || probes_through "$after" "${flags[@]}" "$out" relay-3
probes_end
call_end
f02_unwatch
(cd "$root" && go run ./test/e2e/g3/cmd/expansion "${flags[@]}" -call call "$out" relay-3) >"$out/expansion.json" ||
  log "expansion.json lacks what could not be read"
log "done"
