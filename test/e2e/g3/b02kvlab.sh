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

# Usage: B02_ARM=ARM KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/b02kvlab.sh OUT_DIR 3<LAB_LOCK
#
# An arm of B02 with KubeVoIP on the lab, on an install of hack/lab/g3.sh
# with its option kubevoip and without our relays: a third replica is added
# to KubeVoIP's relays while a call runs through its gateway and probe
# calls are placed. In the arm kubevoip-widen the media range grows by one
# replica's 256 ports, so the old replicas keep theirs; in
# kubevoip-replicas only the count changes, and KubeVoIP splits the same
# range again. B02_BEFORE, B02_PERIOD and B02_AFTER are those of b02lab.sh,
# and the probes go on for B02_AFTER once each relay and the gateway have
# rolled out, or have not in time but the new replica is Ready, and then
# until one went through the added relay, as probes_through in callslib.sh.
# When they have not rolled out within B02_WAIT seconds, 300 by default,
# OUT_DIR/gave-up has the time at which the driver stopped waiting. OUT_DIR
# gets b02lab.sh's files, with KubeVoIP's objects before and after the
# change.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=hack/lab/kubevoip.sh
. "$root/hack/lab/kubevoip.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
. "$root/test/e2e/g3/f02lib.sh"
# shellcheck source=test/e2e/g3/callslib.sh
. "$root/test/e2e/g3/callslib.sh"
before=${B02_BEFORE:-30} period=${B02_PERIOD:-5} after=${B02_AFTER:-120} limit=${B02_WAIT:-300} arm=${B02_ARM:-}
case $arm in
kubevoip-widen) change='{"spec": {"replicas": 3, "media": {"end": 22767}}}' ;;
kubevoip-replicas) change='{"spec": {"replicas": 3}}' ;;
*) echo "b02kvlab.sh: B02_ARM is kubevoip-widen or kubevoip-replicas, not $arm" >&2; exit 2 ;;
esac
kinds=(mediarelays deployments services endpointslices pods)
all=$(IFS=,; echo "${kinds[*]}")
# Without k's request timeout, which would end the watches.
# shellcheck disable=SC2034 # f02lib.sh reads it
kubectl=(kubectl --kubeconfig "$kc")

# shellcheck disable=SC2329 # the trap calls it
finish() {
  calls_stop
  f02_unwatch
}
trap finish EXIT

replica_ready() {
  k get -n "$kv_ns" pods -l app.kubernetes.io/instance=relay-2 -o json |
    jq -e 'any(.items[].status.conditions[]?; .type == "Ready" and .status == "True")' >/dev/null
}

jq -n --arg arm "$arm" --argjson before "$before" --argjson period "$period" --argjson after "$after" \
  '{arm: $arm, relays: 2, before: $before, period: $period, after: $after}' >"$out/plan.json"
kv_login
# The callees' numbers in deployments/baselines/kubevoip/gateway.yaml.
# shellcheck disable=SC2034 # callslib.sh reads them
call_to=("${login[@]}" -number 102) probe_to=("${login[@]}" -number 104)
k get -n "$kv_ns" "$all" -o json >"$out/before.json"
for f in "${kinds[@]}"; do f02_timed "$out/$f-watch.json" "$f" -n "$kv_ns"; done
# Each kind has objects already, so a watch has started once its file has a line.
for f in "${kinds[@]}"; do wait_for 30 "test -s '$out/$f-watch.json'"; done

log "the call and the probes"
call_start
probes_start "$period"
sleep "$before"

log "replica 2, $arm"
k patch -n "$kv_ns" mediarelay relay --type merge -p "$change"
# A replica 2 that is Ready but not in the gateway's configuration gets the
# probes too, and the judge finds none through it.
ready=1
if ! wait_for "$limit" "kv_replicas 3"; then
  date -u +%FT%T.%NZ >"$out/gave-up"
  replica_ready || ready=''
fi
k get -n "$kv_ns" "$all" -o json >"$out/after.json"
flags=(-kubevoip 2)
if m=$(jq -er 'first(.items[] | select(.kind == "MediaRelay") | .status.relays[] | select(.replica == 2)) |
  "\(.externalAddress):\(.media.start)-\(.media.end)"' "$out/after.json"); then
  echo "$m" >"$out/added-media"
  flags+=(-media "$m")
fi
[[ -z $ready ]] || probes_through "$after" "${flags[@]}" "$out" relay
probes_end
call_end
f02_unwatch
(cd "$root" && go run ./test/e2e/g3/cmd/expansion "${flags[@]}" -call call "$out" relay) >"$out/expansion.json" ||
  log "expansion.json lacks what could not be read"
log "done"
