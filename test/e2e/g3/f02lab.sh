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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/f02lab.sh OUT_DIR 3<LAB_LOCK
#
# F02's cut variant on the lab, as test/e2e/g3/f02.sh runs it on kind, on
# the chart that hack/lab/g3.sh installed with one block on each worker.
# The stage's g0run drops worker-a's lab-mgmt traffic both ways for 600 s,
# as one plan. Inside the cut the run waits for worker-a to be NotReady
# and 50 s more, lists the scheduler layer's probes, again once relay-a's
# Pod is evicted, and makes f02-target with relay-a's allocation. Over the
# run worker-a writes its relays' PIDs to its serial console every 2 s.
# After the cut the run watches for F02_WINDOW seconds, 180 by default.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge F02 OUT_DIR reads.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
. "$root/test/e2e/g3/f02lib.sh"
window=${F02_WINDOW:-180}
ns=voip-ns1 worker=worker-a worker2=worker-b
# Without k's request timeout, which would end the watches.
kubectl=(kubectl --kubeconfig "$kc")

# f02lib.sh's steps call these as demo.sh has them.
step() { log "$1"; }
fail() {
  log "$*"
  exit 1
}
wait_for() {
  local end=$((SECONDS + $1))
  until "${@:3}" >/dev/null 2>&1; do
    ((SECONDS < end)) || fail "no $2 within $1 s"
    sleep 2
  done
}
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
add_relay() {
  jq -n --arg ns "$1" --arg name "$2" --arg node "$3" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay",
    metadata: {name: $name, namespace: $ns}, spec: {nodeNames: [$node]}}' | k create -f -
  wait_for 60 "Pod $2 from voip-controller" k get -n "$1" pod "$2"
}
kubelet_signal() { on "$a" "sudo systemctl kill --signal $1 kubelet"; }

cut=
# shellcheck disable=SC2329 # the trap calls it
finish() {
  if [[ -n $cut ]]; then
    kill "$cut" 2>/dev/null || true
    wait "$cut" || true
  fi
  f02_restore
  on "$a" 'sudo systemctl stop g3-heartbeat' || true
}
trap finish EXIT

echo cut >"$out/variant"
k apply -f "$root/test/e2e/g3/f02-binder.yaml"
f02_watches
on "$a" 'cat >/tmp/g3-heartbeat.sh' <<'EOF'
while :; do
  echo "g3-heartbeat $(date -u +%FT%T.%NZ) voip-relay=$(pgrep -d, -x voip-relay) rtpengine=$(pgrep -d, -x rtpengine)" >/dev/ttyS0
  sleep 2
done
EOF
on "$a" 'sudo systemd-run --unit=g3-heartbeat sh /tmp/g3-heartbeat.sh'
f02_relays

step "the cut"
jq -n '{steps: [{id: "cut-worker-a", kind: "port-block", match: "iifname \"lg-worker-a\"", on: "0s", off: "600s"},
  {id: "cut-worker-a-in", kind: "port-block", match: "oifname \"lg-worker-a\"", on: "0s", off: "600s"}]}' >"$out/plan.json"
"$stage/bin/g0run" faults -plan "$out/plan.json" -out "$out" -state "$state" -lock-fd 3 >"$out/faults.txt" 2>&1 &
cut=$!
start=$(date +%s)
wait_for 120 "worker-a NotReady" notready
sleep 50
f02_step cut
f02_probes f02-probe
wait_for 420 "relay-a evicted" evicted
f02_probes f02-probe2
f02_unprobe
f02_target
wait "$cut" || fail "g0run faults: $(tail -1 "$out/faults.txt")"
cut=
mark release

step "the window"
sleep "$window"
f02_unwatch
f02_collect
node_log worker-a --all-containers >"$out/node-after.log"
on "$a" "sudo journalctl -u kubelet --no-pager --since @$start" >"$out/kubelet-worker-a.log" || true
on "$a" 'sudo systemctl stop g3-heartbeat'
# shellcheck disable=SC2024 # the copy is the run's, only the log needs root
sudo -n cat -- /var/lib/libvirt/images/dravoip-lab/worker-a-serial.log >"$out/serial-worker-a.log"
step "done"
