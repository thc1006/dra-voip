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

# Usage: F02_CUT_HOSTS=HOSTS [F02_VARIANT=V] test/e2e/g3/f02.sh OUT_DIR
#
# F02's check on kind (F03's with F02_VARIANT pod or claim), on the
# cluster that hack/demo/demo.sh makes with one block a worker, its
# CONTAINER_RUNTIME and DRAVOIP_DEMO_CLUSTER (dravoip-g1-g3-f02 by
# default). worker-a is the first worker, cut off from the control plane
# by test/e2e/g3/f02kind.sh for 600 s in cut, else 300 s. Inside the cut
# the variant's API step runs (cut: none; force-delete and pod: relay-a's
# Pod deleted with force; claim: relay-a's claim deleted and its
# finalizer removed; node-deleted: worker-a's Node deleted; out-of-service:
# the out-of-service taint), then the scheduler layer's probes, and
# f02-target with relay-a's allocation written by f02-binder. In
# node-deleted, kubelet is restarted after the cut and f02-target made
# once the Node is back. The run then watches for F02_WINDOW seconds, 180
# by default. OUT_DIR gets what go run ./test/e2e/g3/cmd/judge F02 (or
# F03) OUT_DIR reads.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-f02}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
source "$root/test/e2e/g3/f02lib.sh"
# shellcheck source=test/e2e/g3/f02kind.sh
source "$root/test/e2e/g3/f02kind.sh"
variant=${F02_VARIANT:-cut}
window=${F02_WINDOW:-180}
cut_for=300
case $variant in
  cut) cut_for=600 ;;
  force-delete | node-deleted | out-of-service | pod | claim) ;;
  *) fail "unknown F02_VARIANT $variant" ;;
esac

kubelet_signal() {
  "$runtime" exec "$worker" systemctl kill --signal "$1" kubelet
}

beat=
# last_look runs in demo.sh's exit trap, before the cluster goes.
# shellcheck disable=SC2329 # the trap calls it
last_look() {
  if [[ -n $beat ]]; then kill "$beat" 2>/dev/null || true; fi
  f02_node_log_stop
  if [[ -n $cut_on ]]; then (f02_cut_off) || true; fi
  f02_restore
}

# pids PROCESS lists its PIDs on worker-a, or says error when it could not
# look: pgrep ends with 1 when none runs.
pids() { "$runtime" exec "$worker" sh -c "pgrep -d, -x $1 || [ \$? = 1 ]" || echo error; }

# heartbeat writes worker-a's voip-relay and rtpengine PIDs every 2 s, as
# the lab's serial console does.
heartbeat() {
  while :; do
    printf 'g3-heartbeat %s voip-relay=%s rtpengine=%s\n' "$(date -u +%FT%T.%NZ)" \
      "$(pids voip-relay)" "$(pids rtpengine)"
    sleep 2
  done >>"$out/serial-worker-a.log"
}

# shellcheck disable=SC2329 # f02_listed calls it
serial_log() { cat "$out/serial-worker-a.log"; }

f02_cut_host
up 1
blocks
f02_cut_modules
echo "$variant" >"$out/variant"
"${kubectl[@]}" apply -f "$root/test/e2e/g3/f02-binder.yaml"
f02_watches
f02_node_log
heartbeat &
beat=$!
since=$(date -u +%FT%T.%NZ)
f02_relays
wait_for 60 "a heartbeat with relay-a's voip-relay" f02_listed "$since"

step "the cut"
f02_cut_on
start=$SECONDS
wait_for 120 "worker-a NotReady" notready
sleep 50
f02_step "$variant"
f02_probes f02-probe
if [[ $variant == cut ]]; then
  wait_for 420 "relay-a evicted" evicted
  f02_probes f02-probe2
fi
f02_unprobe
if [[ $variant != node-deleted ]]; then f02_target; fi
sleep $((cut_for - (SECONDS - start) > 0 ? cut_for - (SECONDS - start) : 0))
f02_cut_off
mark release

if [[ $variant == node-deleted ]]; then
  "$runtime" exec "$worker" systemctl restart kubelet
  mark kubelet-restart
  wait_for 120 "Node $worker back" "${kubectl[@]}" get node "$worker"
  "${kubectl[@]}" get node "$worker" -o json >"$out/node-back.json"
  f02_target
fi

step "the window"
sleep "$window"
if [[ $variant == claim ]]; then
  "${kubectl[@]}" delete -n "$ns" pod relay-a --wait=false
  # The run is judged also without relay-a's end or the heartbeat.
  # 60 s more than the judge gives the end, for relay-a to stop.
  (wait_for 660 "relay-a's end on record" f02_ended) || true
  since=$(date -u +%FT%T.%NZ)
  (wait_for 60 "a heartbeat after relay-a's end" f02_listed "$since" '=[0-9,]*$') || true
fi
mark collect
f02_unwatch
kill "$beat" 2>/dev/null || true
beat=
f02_collect
f02_node_after
"$runtime" exec "$worker" journalctl -u kubelet --no-pager >"$out/kubelet-worker-a.log" || true
step "done"
