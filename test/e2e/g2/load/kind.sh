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

# Usage: test/e2e/g2/load/kind.sh OUT_DIR
#
# Load calls through Kamailio on the cluster of the path case, with
# relay-1 alone on the first worker's first block of LOAD_PORTS media
# ports (3072 by default). SIPp's UAS and UAC run in two containers of the
# SIPp image on the cluster's network, one CPU each, at the addresses of
# ua-b and ua-a, which Kamailio's address list holds. The UAC places
# LOAD_RATE calls a second (30 by default) for LOAD_SECONDS (20), each
# held 2 s and without RTP, then a SIGUSR1 stops it. DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-load by
# default, and DEMO_SEED is the seed of the inventory. OUT_DIR/load gets
# SIPp's files, ng-RELAY.journal each relay's gate journal, and
# offers-RELAY.txt the load calls whose first offer the relay answered ok,
# per second.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-load}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
rate=${LOAD_RATE:-30} seconds=${LOAD_SECONDS:-20}
g2_relays=1 g2_media_ports=${LOAD_PORTS:-3072}
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/../lib.sh"
# shellcheck source=test/e2e/g2/load/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

g2_up 2

step "the load"
load_start "${subnet%.*}.221" "${subnet%.*}.222" "$DEMO_SEED-load-" "$rate"
sleep "$seconds"
load_stop

step "the offers"
other_journals ""
for r in "${relays[@]}"; do
  read -r n p <<<"$r"
  relay_log "$n" "$p"
  (cd "$root" && go run ./test/e2e/g2/load/cmd/offers -prefix "$DEMO_SEED-load-" "$out/ng-$p.journal" \
    "$out/summary/relay-$p.log") >"$out/offers-$p.txt"
done
evidence
((uacrc == 0)) || fail "the UAC exited $uacrc; see $out/load"
step "done"
