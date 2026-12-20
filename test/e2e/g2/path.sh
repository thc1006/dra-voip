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

# Usage: test/e2e/g2/path.sh OUT_DIR
#
# The kind job's path case of docs/cases/g2.md, on the cluster that
# hack/demo/demo.sh makes, with its CONTAINER_RUNTIME and DEMO_KEEP.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-path by default,
# and DEMO_SEED is the seed of the inventory, the current time by default.
# The chart runs Kamailio, its PostgreSQL and the executor on the control
# plane node, from the chart's default images, which must be in the
# runtime's store and get a localhost/dra-voip name for the cluster.
# relay-1 runs on the first worker and relay-2 on the second, with
# protocol 2. ua-a calls ua-b through Kamailio for 20 s; then a RelayDrain
# drains the relay that carried the call. OUT_DIR gets what
# go run ./test/e2e/g2/cmd/path judge OUT_DIR reads, the other relay's
# journal as ng-RELAY.journal, and in summary the logs of the cluster's
# parts, also when the run stops early.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-path}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

g2_up 2

step "the call"
path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -out "$out/call"

step "the drain of the relay that carried the call"
relay=
for r in "${relays[@]}"; do
  read -r n p <<<"$r"
  if carried "$n" "$p"; then
    [[ -z $relay ]] || fail "both relays carried media of the one call"
    relay=$r
  fi
done
[[ -n $relay ]] || fail "no relay carried the call's media"
read -r n p <<<"$relay"
uid=$(claim "$n" "$p" | jq -r .metadata.uid)
"${kubectl[@]}" get relayepochs --watch --output-watch-events -o json >"$out/relayepochs-watch.json" &
watcher=("$!")
drain "$n" "$p"
wait_for 180 "Ended RelayEpoch of $p" relay_ended "$uid"
relay_epoch "$uid" >"$out/relayepoch.json"
node=$(jq -r .spec.node "$out/relayepoch.json")
# The block is cleaned and cooled for 30 s first.
wait_for 120 "Available block of $p again" freed "$node" "$(jq -r .spec.block "$out/relayepoch.json")"
# The watch may have ended by itself.
kill "${watcher[@]}" 2>/dev/null || true
watcher=()

step "the verdict"
"$runtime" exec "$node" cat "/var/lib/dra-voip/journal/$uid/ng.journal" >"$out/ng.journal"
other_journals "$p"
evidence
path judge "$out" | tee "$out/verdict.txt"
step "done"
