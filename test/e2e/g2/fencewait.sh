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

# Usage: test/e2e/g2/fencewait.sh OUT_DIR
#
# The kind case fence-wait of docs/cases/g2.md, on a cluster of its own, as
# the executor loses the record that control.sh's cases go on with.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-fencewait by default.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-fencewait}
# shellcheck source=test/e2e/g2/control.sh
source "$(dirname "${BASH_SOURCE[0]}")/control.sh"

kamailio_pod=(-n kamailio -l app.kubernetes.io/name=kamailio)

# pod_state prints the status of the Kamailio Pod's Ready condition, then
# its ready containers.
pod_state() {
  "${kubectl[@]}" get pods "${kamailio_pod[@]}" -o json | jq -r '.items[0].status |
    "\(.conditions[] | select(.type == "Ready").status) \([.containerStatuses[] | select(.ready).name] | sort | join(" "))"'
}

others_ready() { [[ $(pod_state) == *"kamailio postgres" ]]; }

fence_wait() {
  "${kubectl[@]}" logs -n kamailio deploy/kamailio -c executor | grep 'waits for a fence above term'
}

g2_relays=1 g2_up 2

step "fence-wait"
"${kubectl[@]}" scale deploy -n dra-voip-system voip-controller --replicas=0
wait_for 90 "end of voip-controller" no_controller
# Without its record the executor waits for a new term, which only
# voip-controller raises.
"${kubectl[@]}" scale deploy -n kamailio kamailio --replicas=0
"${kubectl[@]}" wait "${kamailio_pod[@]}" --for=delete pod --timeout=120s
"$runtime" exec "$name-control-plane" rm /var/lib/dra-voip-executor/state.json
"${kubectl[@]}" scale deploy -n kamailio kamailio --replicas=1
wait_for 120 "executor that waits for a fence" fence_wait
wait_for 60 "ready Kamailio and PostgreSQL containers" others_ready
# The executor's probe runs every 2 s.
for _ in {1..5}; do
  state=$(pod_state)
  [[ $state == "False kamailio postgres" ]] ||
    fail "while the executor waits for a fence, the Kamailio Pod is '$state', want 'False kamailio postgres'"
  sleep 2
done
"${kubectl[@]}" exec -n kamailio deploy/kamailio -c kamailio -- kamcmd pv.shvGet auth_ready | tee "$out/auth-ready.txt"
grep -q 'value: 0' "$out/auth-ready.txt" || fail "auth_ready is not 0 while the executor waits for a fence"

step "voip-controller again"
"${kubectl[@]}" scale deploy -n dra-voip-system voip-controller --replicas=1
"${kubectl[@]}" wait "${kamailio_pod[@]}" --for=condition=Ready pod --timeout=240s ||
  fail "the Kamailio Pod is not Ready after voip-controller started again"
step "done"
